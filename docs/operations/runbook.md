# Operations Runbook

## 启动 / 停止

```bash
cd go-codebuddy
make build
./bin/codebuddy-proxy
```

信号：`SIGINT` / `SIGTERM` 触发 graceful shutdown（默认宽限 10 分钟，可用
`CODEBUDDY_PROXY_SHUTDOWN_GRACE_MS` 调整；自更新交接仍是独立的 30 秒），
期间会强制 flush 账号池，避免丢失内存中的统计与凭据变更。宽限耗尽记 ERROR
但正常退出；Docker `stop_grace_period` / systemd `TimeoutStopSec` 需不小于宽限。

常用命令：

```bash
make fmt         # gofmt -w
make vet         # go vet ./...
make test        # go test ./...
make test-race   # go test -race ./...
make check       # fmt + vet + test-race
make release     # 交叉编译四平台 + SHA256SUMS.txt
```

CI（`.github/workflows/ci.yml`）在 push / PR 到 `main` 时执行 `gofmt` 检查 + `go vet` + `go test -race`。

## 健康检查

```bash
curl -fsS http://127.0.0.1:32126/health
# {"ok":true,"provider":"codebuddy","transport":"protocol_direct","version":"v0.4.9.4"}
# ok 只表示进程存活。上游挂掉时这里仍是 200。

curl -fsS http://127.0.0.1:32126/readyz
# ok 为 anyOK：任一探测区域可达即 200。两区都要活时看 upstream.allOk。
# 探测有 20s 缓存；管理台切 SITE / 产品会立刻清空。
```

`/health` 的 `watch` 段（开启 `CODEBUDDY_PROXY_WATCH=on` 后出现）给出推理缺失率、错误率与耗时基线，
详见 [波动监测与告警](monitoring.md)。

管理台 **05 / 用量与明细**（`#usage`）展示请求日志；默认持久化到 `CODEBUDDY_PROXY_USAGE_PATH`（缺省与账号池同目录的 `proxy-usage.json`）。`GET /direct-admin/api/usage` 见 `docs/api/http.md`。

## 日志

默认 JSON `slog` 到 stdout（**WARN** 级别；`CODEBUDDY_PROXY_LOG_LEVEL=info|debug` 可见启动细节）。关注字段：

- `codebuddy proxy starting` — 启动细节（默认 `CODEBUDDY_PROXY_LOG_LEVEL=warn` 不输出；设 `info`/`debug` 可见）
- `generated and saved gateway api key` — 首次启动自动生成 Key（**仅 debug**，不含明文；用户看管理台）
- `codebuddy oauth credential refreshed`
- `retrying codebuddy request with next account`
- `retrying codebuddy request after oauth refresh`
- `shutting down`

> 日志禁止输出完整 token，仅输出 `masked` 预览。

## 排障

| 现象 | 排查 |
|------|------|
| listen 失败 | 端口占用；换 `CODEBUDDY_PROXY_PORT` |
| `/health` 200 但聊天全 502 | `/health` 只表示进程存活。看 `/readyz` 或 `/health?deep=1`；`cause=upstream_infra` 就是上游 chat 后端挂了 |
| 401 API | Key 不匹配 / `REQUIRE_API_KEY`；管理台重新生成 Key 后客户端需同步更换 |
| 管理台密码保存返回 409 | 若 Docker / systemd 注入了 `CODEBUDDY_PROXY_ADMIN_PASSWORD`，请修改部署环境并重启；若关闭时提示密码会恢复，请先移除其他 `.env` 或启动环境里的同名设置或旧别名。拒绝时不会改变当前密码 |
| 无模型 | 未 OAuth；看 accounts path；点管理台「刷新模型」 |
| 上游 401/403 | 管理台 refresh-token，或重新 OAuth |
| 11140 / request illegal | site 与账号不匹配；检查账号 `site` 与 `CODEBUDDY_SITE` |
| 11128 / unapproved channel | 网关把客户端 `system`/`developer` 折进第一条 user（上游扫的是 system 里的竞品 CLI 指纹，不按 ZCode/Claude Code 逐家替换）。WARN 日志 `codebuddy upstream failure` 带脱敏请求指纹。也检查 `site=domestic` 时 endpoint 是否为 `copilot.tencent.com` |
| 国内账号却打到海外 / 反过来 | 已按**账号 site** 选端点，不看反代机器 IP，也不被进程级 `CODEBUDDY_BASE_URL` 带跑偏 |
| 11101 / tool_choice unmarshal | 客户端传了对象型 `tool_choice`；网关归一成 `auto`/`none`/`required`。Sub2API 只发 `"hi"` 探活时网关会自动补 system |
| 11102 / model service not found | 模型在列表里但上游无服务；换 `auto` 或其它可用模型 |
| Turn execution failed / reason=unknown | 看管理台 `stats.lastError`；多为上游 11128/11101 被客户端包装 |
| 跨域写管理台 API 报 403 | CSRF 保护生效；确认请求 `Origin` 与站点一致 |
| 账号统计丢失 | 进程被 `SIGKILL` 时内存中的 dirty 统计可能未落盘；正常退出会 flush |
| 每日签到失败 / 无反应 | 管理台「每日签到」作用于**当前激活号池**（跟随 `CODEBUDDY_SITE`，可切换号池后重试）；单账号总计 20s，批次上限 5 分钟（账号多时需等待）。上游 `active:false` → `supported` 缺省（不支持）；HTTP 401/单账号超时 → `failed` 且批次 `ok=false`；批次 deadline 耗尽、未执行的账号 → `skipped`（批次仍 `ok=false`）；`code=10001` → 幂等成功 |
| 自动签到没跑 | 在管理台「自动签到」章节检查保存状态与草稿提示；先确认总开关 `CODEBUDDY_PROXY_CHECKIN_AUTO` 已开启、规则里该账号 `enabled=true`、时间按**北京时间**填写；启动不补签，进程起来时已过点的窗口当天不会再跑，请手动点「每日签到」。跨零点窗口与 `end < start` 会被保存接口拒绝 |
| 回答说到一半截断 / 请求长时间假活 | 上游以 FIN 收尾却没给终止帧时，首内容前按传输层失败换号重放（最多 `maxResetReplays` 次），已下发正文则显式返回 `truncated` 错误，不再补 `finish_reason=stop` 伪装成功；上游连续 3 分钟不吐字节由 `provider.stallGuard` 收敛为失败；内容尚未下发（包括非流式已缓存部分正文）时可换号重放，已下发则显式报错。两者都不新增配置 |
| 自更新失败 | 见下方「自更新失败排查」 |

### 自更新失败排查

1. 看程序同目录的 `.buddy-update-*.log`：助手会写入失败原因、回滚结果和备份文件名；管理台的重连超时提示同样指向这些文件。
2. 备份是同目录的 `.buddy-update-backup-*`，被替换前的原程序完整保存在其中。需要手动恢复时先停掉服务，再把备份改名回原可执行文件名。
3. `安装目录不可写（不会提权）` 表示程序目录权限不足（常见于 `C:\Program Files` 或只读挂载）：把程序移到用户可写目录后重启，程序**不会**自动提权。
4. Windows 上杀毒软件/OneDrive 可能短时锁定 exe，替换会做 100ms→1.5s 的有限重试；仍失败时原程序保持不变，可稍后在管理台重新点「检查更新」。
5. 下载阶段可随时点「取消下载」；取消或校验失败都不会改动现有二进制。新版本启动失败会自动回滚并重启旧版本，管理台显示回滚原因。
6. 报 `unexpected EOF` / `更新文件下载中断（已重试 3 次）`：GitHub Release 响应体被中途掐断；程序会自动重取最多 3 次，仍失败通常是链路持续不稳，换网络或稍后重试即可，不会绕过校验或改用第三方镜像。
6. 不要重复启动第二个服务进程：若提示助手仍持有失败进程，先按 `.buddy-update-*.log` 里的 PID 排查，再重试。
7. 检查更新 HTTP 403 且提示限流，通常是共享代理出口耗尽匿名 GitHub API 额度。v0.6.2 起优先通过官方 Release 网页检查；v0.6.1 请手动替换为 v0.6.2，或换出口/等待额度恢复后升级。若网页也无法访问，检查代理连通性；不会绕过 TLS 校验或改用未知镜像。

## 账号池持久化

- 内存为权威，`Select` / `MarkResult` 只改内存并标 dirty
- **冷却**：普通上游失败（429/5xx/11140 等）仍写入账号 `cooldownUntil`；6004 / rate-model 单独写入 `modelCooldowns[请求模型]`，只限制该模型。成功只清除当前模型的模型冷却；旧的账号级冷却记录保持原语义，等待到期
- **会话粘滞**：同一会话钉在第一次成功的账号；已知整号/当前模型冷却或配额阻塞时，请求前松钉回普通池。固定账号 Key 仍不换号
- **上游会话 ID**：有会话钉的请求复用上游 `X-Conversation-ID`（45 分钟空闲过期，随换号/站点/产品轮换）；request/message ID 仍逐请求随机。利于上游 prompt cache 命中；无会话键的请求行为不变
- **换号重试**：429/5xx/rate limit / 额度耗尽等可恢复错误会排除当前号。换号前对未冷却候选**并行刷新额度**（2.5s 超时，失败保留缓存），再选剩余额度最大者；单请求最多尝试 16 个账号。新会话只补探 **没有快照或超过 5 分钟** 的号（中途新登录的号、只查过部分 Credits 的号也会被补上），快照新鲜则不打 billing。全部失败时把最后一次上游错误返回给客户端，不会变成「重试深度超限」
- **传输层重放预算**：`transport error`（建连失败）与 `stream reset before first content` 共用 `maxResetReplays=2` 的预算，两类失败都计数；耗尽即停止换号。排查时注意：日志 `retrying codebuddy request with next account` 对**所有**换号重试都会打印（16 账号 429 链正常会有 15 条），不能只看条数；应筛同一请求内的 `transport error` / `stream reset before first content` 计数是否超过 2
- **空回合重放**：`empty completed turn` 只允许一次换号重放，且用独立计数器（429/流重置/OAuth 刷新不消耗它）；但全局「单请求最多 16 个账号」上限仍优先。若客户端收到空正文，先看 WARN 里的 `finish=`——`stop` 才是软截断，`length`/`max_tokens` 是合法的输出预算耗尽
- **不重放已交付内容**：只有真的写进客户端响应的内容才算已交付（chat 流式的 `tool_call_delta` 不下发、非流式无回调，均不计入）；`ToolUses` 为空可能只是截断工具被丢弃，不代表客户端没收到过正文或完整工具调用
- **全冷却降级**：普通账号级故障仍可选最快恢复账号（debug 日志）；6004 / rate-model 的当前模型冷却不参与降级，必须等到重置时间，其他模型不受影响。显式固定账号仍保留直接请求语义。所有候选账号都在模型冷却时立即失败，不在服务器内排队；Chat 错误返回 `Retry-After` / `retry_after`（秒）。
- 250ms 合并异步落盘，去掉每请求多次同步 IO
- OAuth / Upsert / Delete / Replace / SetEnabled **同步刷盘**（凭据不可丢）
- 原子写：temp 文件 + rename，权限 `0600`
- 备份：复制 `CODEBUDDY_PROXY_ACCOUNTS_PATH` 指向的 JSON

## 资源占用参考

本地冒烟（空闲）：

- 二进制约 **7–8MB**（`-ldflags="-s -w"`，按平台略有差异）
- 常驻内存显著低于 Node 版

## OAuth「登录入口已失效」

根因：launch/callback 在锁外读共享 `*OAuthSession`，与 `StartOAuth` 原地重置并发时 data race。

Go 版修复：

- launch/callback 用 `OAuthLaunchAuthorized(id, token)` 在锁内比对凭据
- 业务字段通过 `CurrentOAuth()` / `LiveOAuthSession()` **值快照**读取，不再外泄可变指针
- OAuth 会话 TTL 15 分钟；`reuseExisting=true` 且仍在 TTL 内会复用 `waiting` 会话

验证：重新点「开始认证」，用**新生成**的 launch 链接，应 302 到上游登录页。

## 请求体与空闲连接配置

- 长会话返回 413 时，可设置 `CODEBUDDY_PROXY_MAX_BODY_MB=128` 并重启。默认 64 MiB，需同时核对 Nginx/隧道上限及进程内存；该配置不会扩大模型上下文窗口。
- 可用 `CODEBUDDY_PROXY_SERVER_IDLE_TIMEOUT_MS` 调整服务端 keep-alive 空闲超时（默认 120000 毫秒）。它不控制活跃 SSE，也不控制客户端等待响应头的时间；不能仅凭此配置宣称修复隧道 FIN/连接复用故障。

## 出口回显检测与聊天可达性

管理台出口检测通过指定代理访问 `https://api.ipify.org?format=json`，与聊天使用同一个 `egress.Proxy.Transport` 代理构造逻辑，但目标站和请求超时不同。回显站 DNS、TLS、访问策略或超时失败，不能单凭 `dial tcp <目标IP>:443` 判定“绕过代理”或“聊天出口损坏”；HTTP 代理内部转发或 SOCKS 本地代理也可能报告目标地址的错误。请对照同一账号的聊天测试、代理日志和 `direct` 直连对照结果。未绑定出口的聊天保留进程代理环境，检测的直连对照刻意忽略环境代理。

6004 重置时间较远并不能单独证明日配额耗尽，独立出口也被限流不能证明不存在 IP 维度限制；按账号与模型记录实际重置时间，不按 `<1h` / `>12h` 猜测上游限流类别。

## 并发观测与 429 现场

`/direct-admin/api/status` 每 15 秒只返回 `concurrency` 的三个数字：`globalInFlight`、`accounts`（账号数）、`rateLimits`（事件数）。完整按账号水位与最近一小时限流事件走 `GET /direct-admin/api/concurrency`。限流事件在请求结束前记录，因此 `accountInFlight` 是触发瞬间的真实并发；若恒为 1，瓶颈更可能是账号池宽度或单账号 RPM，而非全局并发。`rpm1` / `rpm5` / `rpm60` 是最近 1/5/60 分钟内请求数除以对应窗口分钟数的平均每分钟速率（可带小数），按秒分桶；进程启动不足窗口时仍除以完整窗口，不是累计请求数。观测只在内存中，不写文件、不发探针请求，进程重启后清空。

## 隧道场景的 SSE 连接

经 nps / Nginx 等隧道或反代时，服务端关闭连接的 FIN 可能送不到客户端，客户端把死连接留在 keep-alive 池里，下一条请求会挂到自身的 `headersTimeout`。网关只在识别到转发头（`X-Forwarded-*` / `Forwarded` / `X-Real-IP`）时对 `/v1/chat/completions`、`/v1/responses`、`/v1/agentic_search` 的流式响应设 `Connection: close`；直连部署保持连接复用。若隧道未透传这些头，需要在反代层补 `X-Forwarded-For`，否则该保护不生效。


## v0.7.5：冷却、路由与签到审计排障

- **余额恢复但无法选号**：检查 `cooldownSource` 与 `modelCooldowns`。`quota` 冷却可在余额 > 0 / unlimited 时自愈；没有余额证据不清。`upstream` 与模型冷却是实际限流证据，刷新余额不清除，需到期或真实成功请求解除。手动刷新覆盖两站；15 秒轮询仍不主动拉 billing。
- **模型显示可用却请求失败**：模型标签只表示快照，包含账号/模型冷却、有效额度与积分下限；不保证账号拥有模型权限、网络可达或实时余额。先看失败请求的区域、模型与错误码。
- **路由没有立即改写**：`onExhausted` 先用源区，有同区备用账号只换号；源区用尽才消费原始规则链。旧配置仍按 `always`，固定账号与显式选区不套用规则；保存后核对规则的 `mode`。
- **签到看似按错时间**：`at` 是计划时刻，`ranAt` 是执行时刻；旧记录用 `at`。保留期和失败重试按执行时刻。进程延迟时串行处理当轮全部到点账号，不在重启时补当天漏签。随机分布更新会调整计划时刻，固定时刻不变。
- **上游 11129**：先排查 function Schema 与历史工具参数。代理只兼容明确的裸属性字典/布尔 required，合法 Schema 保留。确需完整证据时短期开启 `CODEBUDDY_PROXY_DUMP_FAILURES` 后重启；参见[配置参考](../guides/configuration.md#v075路由签到分布与失败转储)。文件含完整未脱敏对话，禁止原样贴到公开 Issue，用后关闭并清理。
