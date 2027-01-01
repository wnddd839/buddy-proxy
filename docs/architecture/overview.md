# Architecture Overview

## 目标

把 CodeBuddy 上游 `protocol_direct` 能力封装为 OpenAI 兼容网关：

```text
Client (OpenAI SDK / Codex CLI / curl / NewAPI / ZCode)
   │  /v1/chat/completions  or  /v1/responses  (SSE or JSON)
   │  /v1/images/generations  or  /v1/images/edits
   │  /v1/search  /v1/webfetch  /v1/agentic_search
   ▼
server ──► gateway ──► accounts pool + oauth refresh
                 │
                 ▼
              provider (protocol_direct)
                 │
                 ▼
         CodeBuddy upstream
         POST /v2/chat/completions
         POST /v2/images/generations
         POST /v2/images/edits
         POST /agenttool/v1/search
         POST /agenttool/v1/webfetch
         POST /agenttool/v1/agentic_search
         GET  /v3/config
```

## 包职责

| 包 | 职责 | 不应包含 |
|----|------|----------|
| `config` | 环境变量 / `.env` 解析，默认值与归一化 | 业务逻辑 |
| `accounts` | 账号池（内存权威 + 异步刷盘）、按额度选号、统计 | HTTP |
| `sessionpin` | 同会话钉在一个账号 + 复用上游会话 ID（进程内 TTL 表） | 号池轮询 |
| `usagejournal` | 用量明细环形缓冲、按日汇总、可选 `proxy-usage.json` 落盘 | HTTP / 管理台 HTML |
| `version` | 构建时 `-ldflags` 注入的发布号（`Makefile VERSION=`） | 业务逻辑 |
| `oauth` | OAuth 发起 / 轮询 / refresh / JWT 解析 | 路由 |
| `provider` | 上游请求头、SSE 解析、事件累积、Usage 归一化、官方 `/agenttool/v1/*` 搜索/抓取客户端 | 账号选择策略 |
| `models` | 模型发现与 public id 规范化 | 流式聊天 |
| `gateway` | 选号、额度快照探活、失败换号、会话粘滞调度、stats、用量 journal 记录、OAuth session、搜索/抓取调度、运行时配置（`atomic.Pointer`） | HTML |
| `server` | 路由、鉴权、流式写回 | 上游协议细节 |
| `admin` | 管理台页面字符串 | 业务状态机 |
| `billing` | Credits 查询（剩余 / 总额）、每日签到请求与通知码解析 | 账号写入 |
| `checkin` | 每账号自动签到规则文件与定时调度（北京时间、确定性随机窗口） | 账号池文件写入、HTML |
| `openai` | OpenAI chat/chunk/usage 与 Responses 协议翻译、上游错误分类 | 上游映射 |
| `strutil` | `First` / `Truncate` / `MaskSecret` / `RandomHex` / `Compact` | — |
| `httputil` | JSON/SSE/Cookie/Origin/CSRF | — |

## 设计原则

1. **单传输**：只维护 `protocol_direct`，不恢复 Node 时代多传输路径
2. **零第三方运行时依赖**（标准库优先，`go.mod` 无 require）
3. **上下文可取消**：上游请求绑定 `context.Context`，客户端断开即取消
4. **账号与用量写盘**：内存为权威 + 250ms 合并异步刷盘；账号凭据变更同步刷盘；`proxy-accounts.json` / `proxy-usage.json` 均为原子 temp + rename、文件 `0600`
5. **现代 Go**：遵循 JetBrains `use-modern-go`（Go 1.26）

## 请求生命周期（chat）

1. API Key 校验（`RequireAPIKey` 为真时）
2. 解析 model → 上游 ID（剥离 `codebuddy/` · `codebuddy:` 前缀，空归一为 `auto`）
3. 从账号池选号（按当前号池 site 过滤；`ExcludeIDs` 排除已试账号）。**同一会话钉在第一次成功的账号**上；无钉或钉已失效时，用缓存的剩余额度 `PreferQuota` 选最大者（无线额视为极大）。新会话会并行补探 **缺失或超过 5 分钟** 的额度快照（只打过期的号，整批最多 2.5s）；快照仍新鲜则不打 billing
4. 必要时 refresh token（默认提前 10 分钟窗口，鉴权失败可强制刷新）
5. 组装 protocol_direct headers + body（**端点以账号 site 为准**）。有会话钉时复用上游 `X-Conversation-ID`（账号不变即稳定，45 分钟空闲过期；换号/换站点/换产品即轮换），request/message ID 仍逐请求生成
6. 非流式：聚合为 JSON；流式：立即开 SSE + keep-alive + 增量 chunk。`POST /v1/responses` 在入口把 input/tools 译成 chat messages，回写时再译成 Response 对象或命名 SSE 事件；号池与会话钉与 chat 共用
7. 收尾写 usage chunk，回写账号统计、全局 stats，并追加 `usagejournal` 明细（可选落盘）

**失败处理**：

- 鉴权类失败 → 强制 refresh 后重试同一账号一次
- **429·502·503·504·rate limit / 额度耗尽** 等可恢复上游故障 → 松开该会话的账号钉，标记 `failedRequests` + `lastError`，写入 `cooldownUntil`（6004 / rate-model 只写 `modelCooldowns[模型]`）；对仍可用的候选账号**并行探活额度**（只打 `/billing/meter/get-user-resource`，整批最多 2.5s，失败或超时保留缓存），再按 `PreferQuota` 选剩余最大者，用 `ExcludeIDs` 换号重试（单请求最多 16 个账号）。新会话的探活仍按第 3 步：只补 **缺失或超过 5 分钟** 的快照，快照新鲜则不打 billing。号池试尽或触达上限时回传真实上游错误，不用「重试深度超限」掩盖 429/503。后续普通请求不能通过全冷却兜底绕过当前模型的 6004 / rate-model 冷却；全部候选都被该模型限流时立即返回最早重置时间，不等待或重放
- 同区域**全部账号冷却** → 降级选 `cooldownUntil` 最小者（避免整体不可用）
- **传输层重放（有独立预算）**：`transport error`（建连/响应头前的连接层失败）与 `stream reset before first content`（已收到 200 头、但在任何正文或工具增量之前被上游掐断）**共同消耗** `maxResetReplays`（默认 2 次）预算。预算耗尽后不再换号，直接把最后一次错误交给客户端——避免 N 个账号全部拒连时放大成 N 次请求与 N 倍等待
- **空回合重放（独立预算）**：上游以 `finish_reason=stop` 收尾但既无正文也无工具调用时，允许**一次**换号重放；该预算用独立计数器，不会被 429 / 流重置 / OAuth 刷新等无关失败提前耗尽（全局「单请求最多 16 个账号」上限仍然优先）。`content_filter` / `refusal` 属合法噤声，`length` / `max_tokens`（推理耗尽输出预算）属合法完成，均不判空
- **已交付不重放**：只有**真的下发**给客户端的内容才算已交付——`text_delta` 需 `OnDelta`/`OnEvent` 非空，`tool_use` 需 `OnEvent` 非空，`tool_call_delta` 仅 Responses 流式（`DeliverToolDeltas`）计入；chat 流式忽略 `tool_call_delta`、非流式无回调，均不计为已交付。已交付的回合不再判空重放，即使归一化后 `ToolUses` 为空（截断工具被丢弃）
- `11140` / `11128` / `11101` / `11102` → **不换号**；失败仍写入冷却
- 客户端主动取消 → 按正常结束计，不计失败

## 请求生命周期（images）

1. API Key 校验（与 chat 相同）
2. `POST /v1/images/generations` 只接受 `prompt`；带 `image` / `image_url` 返回 400。`POST /v1/images/edits` 必须带参考图：`http(s)` / `image_url` 走上游 `image_url`，base64 与 `data:` URL 走 `image_data`
3. 选号、refresh、429/5xx 换号与 chat 相同，**不钉会话**、不复用 `X-Conversation-ID`
4. 上游始终只回一张 COS `url`；`n!=1` 与 `response_format=b64_json` 在入口拒绝。目录 `tags` 含 `text-to-image` 的模型标 `mode=image_generation`，chat 探活跳过这些模型
5. 收尾写 `usagejournal` 与全局 stats，与 chat 共用 `BeginRequest` / `RecordChat`

## 请求生命周期（search / fetch）

1. API Key 校验与区域解析与 chat 相同（`X-Site` > Key 绑定 > 进程默认）
2. `POST /v1/search` / `/v1/webfetch` / `/v1/agentic_search` 直接调用账号池的官方
   `/agenttool/v1/search`、`/agenttool/v1/webfetch`、`/agenttool/v1/agentic_search`，
   **不接独立第三方搜索服务**，沿用该账号的官方搜索配额及计费规则；积分单价未对账，不估算搜索 Credit
3. 选号、OAuth refresh、429/5xx 换号与 images 相同：不钉会话、不复用
   `X-Conversation-ID`；固定账号 Key 仍然禁止换号
4. `agentic_search` 上游是 SSE；`stream=false` 时在网关聚合成 JSON，
   `stream=true` 时逐事件透传并在结尾补 `synthesis` 与 `[DONE]`
5. 下游必须显式请求：Chat `web_search_options:{}` 或内置搜索 tools 扩展，
   Responses `tools:[{type:"web_search"}]`。入口转换成保留内部名称的 function，
   服务端拦截模型调用、执行一轮官方搜索、回填 tool 消息后再跑一轮并移除搜索
   工具。`tool_choice:"none"` 优先关闭；无声明请求不注入工具、不自动检索。

## 并发模型

| 机制 | 位置 | 说明 |
|------|------|------|
| `atomic.Pointer[config.Config]` | `gateway.Service` | 运行时配置唯一快照，改 Key / 号池不重启 |
| 值快照 | `LiveOAuthSession()` / `CurrentOAuth()` | 不外泄可变 `*OAuthSession`，避免 data race |
| 锁内鉴权 | `OAuthLaunchAuthorized(id, token)` | launch / callback 在锁内比对，杜绝并发重置竞态 |
| singleflight | `modelsFlight` | 模型列表并发 cache miss 合并回源 |
| 常量时间比较 | `crypto/subtle` | API Key / admin 密码比对 |
| 异步刷盘 | `accounts.Pool.flushLoop` | 250ms 合并写，退出时强制 flush |
| 并发观测 | `concurrency.Tracker` | 按账号记录 in-flight、1/5/60 分钟 RPM 与 429 触发瞬间在途数；仅内存计数，不落盘、不额外发探针 |

## 账号池持久化

- `Select` / `MarkResult` 只改内存并标 dirty，由后台 goroutine 合并落盘
- OAuth / Upsert / Delete / Replace / SetEnabled 同步刷盘（凭据不可丢）
- 文件权限 `0600`（父目录尝试 `0700`），写入走 temp + rename 原子替换
- 同目录 sidecar：`<主文件>.bak`（默认 `proxy-accounts.json.bak`，上一版 last-good，硬链接 O(1) 轮转）、`.deleted.json`（删除墓碑，崩溃后不复活）、`.identity-drift.json`（身份漂移安全标记，写失败/损坏时自动选号 fail-closed 返回 503）、`.fetched-at.json`（画像 fetchedAt 覆盖）、`*.corrupt` / `*.corrupt-<ts>`（损坏 sidecar 隔离）。sidecar 损坏会被隔离并触发对应降级；主文件损坏时 fail-closed，不会覆盖，从 `.bak` 恢复
- 管理接口对账号池/存储错误统一脱敏映射：不存在 404、无凭据 400、禁用/冷却/额度/画像冲突 409、池关闭/主文件损坏/身份守卫生成降级 503、其他内部错误 500 通用文案；客户端响应不返回绝对路径或 sidecar 文件名，原始错误与诊断所需路径只写服务端日志
- `Pool.Close` / `Service.Close` / `Server.Shutdown` 强制 flush
- 内存为权威；Flush 按 id 吸收磁盘新增账号。仍建议一进程一文件（双实例同时删/加可能打架）

## 与 Node legacy 的关系

Go 子项目是唯一实现。新功能不要回写 Node，也不要恢复多传输默认路径。


## v0.7.5 调度与兼容约束

- `accounts.UsableForModel` 统一网关候选可用性判断（凭据、启用、账号/模型冷却、额度与积分下限）。额度查询候选另外允许最多 4 个 quota 来源冷却账号参与新会话补探；查询失败保留原状态。
- `CooldownSource` 区分 quota 与 upstream；只有明确恢复的额度快照才清 quota。旧记录通过冷却截止与 quota reset 相等识别额度来源；未知来源保守视为 upstream。余额刷新不抹真实限流。
- 模型路由在逻辑请求入口冻结原始链。`always` 立即消费首跳；`onExhausted` 延迟到源区用尽。两种链在选号失败和实际额度失败时都可推进，同站保留排除集，跨站重置排除集，不递归匹配新的路由表。
- 签到仍以 (prev, now] 窗口调度，串行处理完窗口才推进游标；启动不补签。日志计划时刻与执行时刻分离，历史读取及重试以执行时刻为准。
- 工具 Schema 兼容位于 provider，不改写调用方输入、不删除合法约束。失败转储默认关闭，环境配置仅由 config 读取，再注入 provider；转储是敏感本机诊断，不是公开日志或遥测。
