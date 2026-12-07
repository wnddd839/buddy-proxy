# 免费模型守卫（Free Model Guard）

> 状态：已实现（2026-12-05）。
> 设计来源：`docs/architecture/free-model-guard-plan.md`。
> 本文描述**当前代码实际行为**，不是提案。

## 1. 背景

上游模型编目里的 `credits` / `creditMultiplier` 是实时值。以前网关对
「某个零倍率模型突然变成收费」没有任何反应：

- 请求照常成功，只是开始扣费；
- 管理台仍显示旧模型列表；
- 模型被下线时只剩上游 4xx，看不出「它以前是免费的」。

免费模型守卫要保证：**零倍率模型一旦被撤销或下线，请求立刻被阻断，
并且这件事在观测里留下 violation，不能静默。**

## 2. 判定口径

唯一判据是编目实时字段 `CreditMultiplier *float64`：

| 值 | 状态 | 含义 |
|---|---|---|
| `nil` | `unknown` | 上游没给这个字段 —— **未知，不等于免费** |
| `&0` | `free` | 明确零倍率 |
| `> 0` | `paid` | 明确收费 |
| 不在编目里且曾免费 | `gone` | 已从上游编目消失 |

不写死任何模型名单。展示名后缀 `-free`（前端）与免费判据共用同一份
`free` 布尔值，上游改回收费后后缀会自动消失。

## 3. 组件

### 3.1 `internal/freeguard`

内存状态机，按 `(site, model)` 保存历史观测。所有方法 nil 接收者安全。

| API | 用途 |
|---|---|
| `Observe(site, []Model) []Change` | 编目刷新时更新快照，返回变化 |
| `Lookup(site, modelID) (Status, bool)` | 请求路径只读查询 |
| `Revoked(site, modelID) (bool, reason)` | 是否应阻断：仅「曾免费 → 现 paid/gone」 |
| `Snapshot(site) []EntryView` | 管理台快照：所有曾免费条目（含 gone） |

`Observe` 的规则：

- `unknown` **不写入、不覆盖**已知结论（未知不是证据）；
- `free → paid` 产出 `Change{From: free, To: paid}`；
- 上一轮免费、这一轮整份编目里没有 → `Change{From: free, To: gone}`；
- `gone → free` 产出恢复变化，阻断自动解除；
- 条目带 `everFree`，用来区分「一直收费」与「曾免费、现收费」。

### 3.2 网关接线（`internal/gateway/service.go`）

- `Service.freeGuard *freeguard.State`，构造时 `freeguard.New()`。
- **编目喂入**：`listModelsForSite` 只在**真实拉取成功且来源完整**时调用
  `observeFreeCatalog`，且在写缓存之前 —— 缓存命中不会重复上报。
  只接受 `console` / `v3_config` 两种完整来源；`/v2/models` 兼容回退和
  `site_catalog` 的 `auto` 兜底不喂，否则会把真实存在的模型误判成下线。
- **后台刷新**：`RunFreeCatalogRefresh` 启动时拉一次各站编目，之后每
  5 分钟刷新；不依赖管理台或客户端流量，进程重启后也能尽快建立基线。
- **持久化**：快照原子写入 `<accounts 同目录>/freeguard-state.json`，只存
  曾免费过的条目；启动时加载。否则进程重启后，「曾免费、重启前已改成
  收费」的模型会被当成「一直收费」而放行。
- **上报**：`observeFreeCatalog` 对 `paid` / `gone` 变化写
  `decision.Record{Kind: KindFreeModel, FreeFrom, FreeTo}` 到既有
  invariant sink，并打一条 `slog.Warn`。
- **请求阻断**：`CompleteFromPool` 在模型路由与会话标题改写之后、选号
  之前调用 `checkFreeGuard`。检查按 **(site, model) 目标去重**：

  - 首次指向某目标：查；
  - 路由 fallback / onExhausted 跳转、会话标题改写换了目标：再查一次
    （这些递归的 `RetryDepth` 已大于 0，旧实现会漏掉）；
  - 同一目标的重试（传输层 / 11128 / 空回合）：不重复查，避免夹断
    已在途的请求链；
  - `FixedAccount` 也检查：账号绑定不改变「模型已开始收费」的事实。

  三种情况必须放行：从未观测（未知）、仍免费、同一目标的重试。
- **管理台标注**：`annotateFreeStatus` 在返回编目时复制一份并写
  `FreeStatus`（`free` / `revoked`），不改缓存；`FreeGone` 单独返回
  已下线条目（它们不在编目里，无法靠列表本身体现）。

### 3.3 断言 I13

`internal/invariant/checks_free.go`，注册进 `DefaultRegistry`：

- ID `I13`，级别 `violation`（配置前提失效，不是提示）；
- 只处理 `kind=free_model` 且 `FreeFrom=free`、`FreeTo∈{paid,gone}`；
- subject = `site/model`，detail 说明是「改为收费」还是「从编目消失」；
- 恢复免费、收费模型变贵、其他 kind 的记录都不会误报。

### 3.4 管理台

- `GET /direct-admin/api/codebuddy/models?site=…` 的每个模型多一个
  `freeStatus`：
  - `free`：当前零倍率；
  - `revoked`：曾零倍率、上游已改为收费（卡片显示红色「已撤销」）；
  - 缺省：普通收费模型。
- 响应顶部多一个 `freeGone` 数组（`site` / `modelId` / `status=gone`），
  模型页以红色告警条列出「免费模型已下线（N）」，并提示改路由。
- 两站合并视图里 `revoked` 优先，另一站同名仍免费不会盖掉告警。

## 4. 用户可见行为

| 场景 | 以前 | 现在 |
|---|---|---|
| 零倍率模型被改为收费 | 静默继续请求，开始扣费 | 请求被拒绝（`免费模型已失效: …上游已把该模型从零倍率改为收费`），观测页出现 I13 |
| 零倍率模型从编目消失 | 上游 4xx，原因不明 | 请求被拒绝（`…已从上游编目消失`），模型页红色告警条，I13 |
| 一直收费的模型 | 正常请求 | 正常请求（`everFree=false` 永不阻断） |
| 从未观测过的新模型 | 正常请求 | 正常请求（未知 ≠ 撤销） |
| 上游改回免费 | — | 阻断自动解除，I13 不再新增 |

阻断只发生在**新请求入口**。已经在途的流式响应、同一目标的重试链
不会被中途切断。

轮询语义：上游变化到下一次后台刷新之间最多有 5 分钟窗口；进程刚重启、
首次刷新还没完成时有秒级窗口。这两个窗口内状态仍按上一份快照（含磁盘
基线）判定；磁盘上从未出现过的新模型仍按未知放行，直到首次刷新完成。

HTTP 表达：非流式 Chat Completions 与 Responses 请求返回 **409 Conflict**
（配置冲突，不是上游故障）。流式请求在网关内部检查前就已建立 `200` SSE，
因此以 `error` 事件表达失败（与「没有可用账号」等既有启动前错误一致），
客户端仍拿不到任何生成结果。判定本身在 `CompleteFromPool` 内部，与入口
形式无关。

## 5. 测试

- `internal/freeguard/freeguard_test.go`、`fg_snapshot_test.go`：
  判定口径、撤销/下线/恢复、未知不覆盖、站点隔离、nil 安全、快照；
  `fg_reappear_test.go`：消失后以未知倍率重现不再按 gone 阻断；
  `persist_test.go`：保存/加载往返、缺失/损坏文件、空路径。
- `internal/models/authoritative_test.go`：只有完整来源可用于判定。
- `internal/invariant/checks_free_test.go`：I13 命中与不误报。
- `internal/gateway/fg_gateway_test.go`：请求入口阻断/放行、站点隔离、
  阻断后不触达上游。
- `internal/gateway/fg_guard_flow_test.go`：按目标去重 —— 路由/标题改写
  换目标会复查、同一目标重试不夹断、固定账号也检查；不完整编目不喂。
- `internal/gateway/fg_persist_test.go`：`New` 加载磁盘基线后继续阻断。
- `internal/gateway/fg_catalog_test.go`：编目变化产出 I13、首次观测不报。
- `internal/gateway/fg_admin_test.go`：`freeStatus` 标注、标注不污染缓存、
  `FreeGone` 只列下线。
- `web/src/__tests__/panel-contract.test.ts`：模型页读 `freeStatus`、
  显示「已撤销」与下线告警、App 透传 `freeGone`。

`bash scripts/verify.sh`：Go 全量、`tsc --noEmit`、`vitest run`、
`vite build` 全通过（112 个前端测试）。

## 6. 运维与边界

- 看告警：管理台「观测」页的 I13；日志关键字 `free model revoked`。
- 处理方式：上游若已收费而仍要使用，把相关路由/会话标题模型改到其他
  免费模型；确认不使用就删掉指向它的路由。守卫本身不做自动改路由。
- 状态持久化到 `freeguard-state.json`，重启不丢「曾免费」基线；磁盘上
  没有的历史仍按未知处理，启动时的后台刷新会马上补齐。轮询间隔 5 分钟，
  意味着上游修改后最迟 5 分钟内发现；要更快只能缩短轮询。
- 编目按站点共享（同一站点不同账号视为同一份模型集）。如果上游按账号
  返回不同模型集，当前实现可能把某账号看不到的模型误判成下线；生产环境
  使用 `v3_config`，两站模型集实测一致。
- 只信任 `console` / `v3_config` 两种完整编目来源；兼容回退（`/v2/models`）
  和 `site_catalog` 的 `auto` 兜底不参与免费判定。
- 不重命名网关里的模型：`-free` 只是前端显示，请求与复制仍是上游原 id。
- 不新造监控：I13 走既有 `decision.Record` → invariant sink → 观测页链路。
