# 更新日记

> CodeBuddy Proxy（Go · `protocol_direct`）发布说明。  
> 仓库：[`wnddd839/buddy-proxy`](https://github.com/wnddd839/buddy-proxy)

---

## v0.10.1 · 2027-01-02 · 内网管理台与 Docker 更新检查

- **管理台同源请求（[#90](https://github.com/wnddd839/buddy-proxy/issues/90)）** 通过普通 HTTP 内网地址打开管理台时，刷新、查余额、自动签到和模型路由请求现在会向同源接口提供站点根地址，避免误报 `cross-origin admin mutation blocked`。跨站校验保持不变。反向代理改写 Host 时，仍需配置 `CODEBUDDY_PROXY_PUBLIC_BASE_URL`。

- **Docker 部署更新检查（[#91](https://github.com/wnddd839/buddy-proxy/pull/91)，感谢 [@240xu](https://github.com/240xu)）** 容器模式下管理台「检查更新」仍可查询官方 Release、显示当前与可用版本，并提供可复制的 `docker compose pull && docker compose up -d --no-build` 命令；不挂载 Docker socket、不在容器内自替换二进制，保持应用隔离安全边界。

## v0.10.0 · 2026-12-30 · 规范化模型目录、成长自动任务、用户画像与全面加固

- **规范化模型目录与免费保护（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)）**：新增统一严格定价分类器（`internal/modelprice`）并按模型族归并 `-paid`/`-sg`/`-free` 变体，零消耗统一暴露为 `<base>-free`、付费暴露为 `<base>`，网关按站点与产品隔离解析上游真实 ID；国际站补齐 WorkBuddy 桌面 `/v3/config` 与整日促销/试用模型维度；免费模型选号豁免积分下限与额度冷却；冷启动/切产品自动加载别名表，上游限免转收费时自动清理旧 `-free` 别名并拒发，避免非预期扣费。
- **签到、成长中心与自动活跃（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)、[#80](https://github.com/wnddd839/buddy-proxy/issues/80)）**：修复 48 小时签到计数按北京时间自然日去重封顶 2 与跨零点漏跑；国内新账号自动加入自动签到，国内/国际所有账号统一支持账号级手动签到；新增成长中心自动兑换奖励与自动点亮「今日活跃」（默认关闭，可在签到页开启）。
- **计费资源点包过滤（[#86](https://github.com/wnddd839/buddy-proxy/pull/86)、[#88](https://github.com/wnddd839/buddy-proxy/pull/88)）**：汇总 Credits 时过滤 `CapacityUnit=point` 等非积分资源包（修复余额虚高与误判不限量），同时保留上游缺失/空 `Accounts` 报错保护，避免把异常响应误记 0 余额封锁号池。
- **WorkBuddy 用户画像、企业分流与 WireProfile（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)）**：新增脱敏用户画像拉取/回填/漂移保护（`IdentityGuard`）与旧 PII 清理工具；企业号自动走企业用量端点并跳过个人签到/成长接口；新增可选 `CODEBUDDY_WIRE_PROFILE=workbuddy-cli`（默认仍为 `legacy`，字节级兼容旧请求）及客户端字段透传。
- **安全、并发、指纹与跨平台修复（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)、[#87](https://github.com/wnddd839/buddy-proxy/pull/87)、[#76](https://github.com/wnddd839/buddy-proxy/pull/76)、[#81](https://github.com/wnddd839/buddy-proxy/pull/81)）**：
  - 收录国内站 DeepSeek Harness Web GUI 的 11128 指纹句（[#87](https://github.com/wnddd839/buddy-proxy/pull/87)）；
  - 补充 Android/Termux 缺失 `/etc/resolv.conf` 时的 DNS 回退（[#76](https://github.com/wnddd839/buddy-proxy/pull/76)）；
  - 修复大量 P0/P1/P2 安全与并发问题（出口与签到日志凭据脱敏、管理台安全头/CSRF/IP 失败退避与密码强度校验、账号池/路由/签到并发落盘修复、Windows `atomicwrite` 并发重命名重试、SSE 上限与看门狗、前端竞态与无障碍优化）；
  - 新增 `.mailmap` 归并贡献者身份与轻量浏览器冒烟脚本（[#81](https://github.com/wnddd839/buddy-proxy/pull/81)）。

感谢 [@240xu](https://github.com/240xu)（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)、[#87](https://github.com/wnddd839/buddy-proxy/pull/87)、[#81](https://github.com/wnddd839/buddy-proxy/pull/81)、[#80](https://github.com/wnddd839/buddy-proxy/issues/80)）、[@Chu-Tong](https://github.com/Chu-Tong)（[#86](https://github.com/wnddd839/buddy-proxy/pull/86)）与 [@xm999n](https://github.com/xm999n)（[#76](https://github.com/wnddd839/buddy-proxy/pull/76)）的贡献与反馈。完整下载和升级说明见 [发布说明](releases/RELEASE-v0.10.0.md)。

## v0.9.1 · 2026-12-05 · 签到统计、同站备用链与上游思考档位

- **签到统计（[#83](https://github.com/wnddd839/buddy-proxy/issues/83)）**：管理台状态接口在普通刷新和强制刷新时都返回签到结果、48 小时签到次数与下次签到时间。自动签到统计只计入启用了已保存签到规则的账号；确认已签到时统一显示「今日已签到」。
- **同站备用链（[#82](https://github.com/wnddd839/buddy-proxy/issues/82)）**：同一个源模型可按顺序配置同站点的不同目标模型，仍拒绝完全重复的路由。
- **上游思考档位（[#80](https://github.com/wnddd839/buddy-proxy/issues/80)）**：用量明细记录每次尝试实际发送的 `reasoning_effort`（含重试），不再用客户端档位推算。该字段用于定位传参差异，不代表上游实际采纳的档位，也未确认长对话思考减少的原因。

完整下载和升级说明见 [发布说明](releases/RELEASE-v0.9.1.md)。

## v0.9.0 · 2026-11-29 · 静默体检、词表指纹与管理台体验更新

- **静默体检与词表指纹**：旁路记录选号、额度、消息与模型等决策，检测可能的静默失效；新增「静默体检」「词表指纹」和离线审计工具，支持排查异常并回看证据。指纹是诊断信号，不应单凭它认定模型被替换。
- **网关与控制台加固**：修正额度耗尽账号兜底、会话钉号和上游会话复用；新增本地 System Prompt 预览，补回标题改写路由，单独保存标题或路由规则时不覆盖另一项。
- **界面缩放与管理台密码**：「外观主题」新增 90%～140% 缩放档位；「客户端接入」可设置、轮换或关闭管理台密码。接口拒绝无效输入和重启后会被覆盖的变更，并串行更新磁盘与内存。

感谢 [@kylstwang](https://github.com/kylstwang) 提出的可读性和管理台登录建议（[#78](https://github.com/wnddd839/buddy-proxy/issues/78)），以及 [@240xu](https://github.com/240xu) 提交的静默失效检测与网关、管理台改进（[#79](https://github.com/wnddd839/buddy-proxy/pull/79)）。完整升级说明见 [发布说明](releases/RELEASE-v0.9.0.md)。

## v0.8.0 · 2026-11-21 · 全新管理台 UI（Atelier / Swiss 四主题）与 90 天历史全览

这是一次围绕「好看、顺手、长期可维护」做的里程碑式升级：我们把沿用至今的 4,000 行手写内联管理台彻底推倒，用 **Vite + React 19 + TypeScript + Tailwind CSS v4** 重新打造了一套全新控制台，同时继续坚守「单文件二进制、零外链 CDN、离线秒开」的初衷。

### 亮点与新功能

- **全新管理台 UI 架构（单文件内嵌）**：
  - 彻底移除 `internal/admin/page.go` 中近 4,000 行手写拼接 HTML/CSS/JS，迁移至 `web/` 模块化前端工程，构建产物自动打包为自包含单文件 `internal/admin/dist/index.html` 嵌入 Go 二进制；不引入任何外部字体或 CDN 请求，断网和内网环境照常秒开。
  - 同步焕新 OAuth 回调落地页样式，自动跟随系统深浅色并与新工作台视觉统一。
- **四套精调双系列主题随心切**：
  - 内置 **温润纸刊 · 亮**（`atelier-light`）、**暗墨工坊 · 暗**（`atelier-dark`）、**精密冷白 · 亮**（`swiss-light`）、**深邃黑曜 · 暗**（`swiss-dark`）四套主题；首次访问自动匹配系统深浅色，手动切换后本地持久化。
- **更克制、更清晰的信息架构与 Hero 趋势图**：
  - `md (>=768px)` 起左侧分组导航常驻固定、右侧内容独立滚动；顶部状态栏瘦身为 48px 轻量条，国内 / 国际与 CodeBuddy / WorkBuddy 切换高对比度、不再折行；次要说明移入侧滑抽屉，自更新器常驻侧栏底部。
  - **统计总览重构**：告别压迫感卡片墙，改为顶栏扁平细线指标条 + 全宽平滑单调曲线面积图（Fritsch-Carlson Monotone，展示 Token 与缓存命中趋势）+ 无边框双栏摘要。
  - **账号池与用量页体验整合**：账号池页直接汇总双站计数、Credits 余额、健康状态与问题筛选；请求明细页复用同一套趋势折线图。
- **支持「全部」历史范围查询（最长 90 天）**：
  - 后端 `usagejournal` 与 `gateway` 新增 `range=all` 查询支持，总览页与请求明细页同步新增「全部」时间档位，超过 30 天的保留记录现在也能完整回看趋势图与明细。

### 边界修复与运维增强

- **90 天历史保留边界精确裁切**：统一本地日历日 90 天保留起点（`retentionStart`），加载旧版持久化快照时，`range=all` 与按账号/模型筛选均严格排除超期条目，避免过期的历史记录拉长趋势图跨度或混入筛选统计。
- **Linux systemd 安全更新脚本**：新增 `scripts/update-linux-systemd.sh`，通过目录文件锁防并发更新，支持自动备份旧二进制、原子替换、重启后轮询 `/health` 校验，以及启动异常时自动回滚至备份版本。
- **工程协作与测试体系升级**：
  - 前端核心领域逻辑校验迁移至 Vitest，Playwright 浏览器端到端回归覆盖固定侧栏、Hero 折线图路径渲染、多主题与多端布局；
  - 新增 `CONTRIBUTING.md` 明确开发与本地验证规范，同步修复 `.githooks/pre-commit` 对根目录 Go 模块的 `gofmt` 与受影响包增量测试。

### 验证

`gofmt`、`go vet ./...`、`go test -race -count=1 ./...` 以及前端 `npm run typecheck`（`tsc --noEmit`）、`npm test`（Vitest）全部通过。

### 升级

直接替换对应平台二进制、在旧版管理台点击「检查更新 / 更新并重启」，或更新 Docker 镜像（`ghcr.io/wnddd839/buddy-proxy:v0.8.0`）。不覆盖 `.env`、账号池、签到配置与历史用量文件，平滑兼容 v0.7.x 数据。

---

## v0.7.6 · 2026-11-17 · 本地扣费记账、System Prompt 四档面板与流停滞看门狗

特别感谢 [@240xu](https://github.com/240xu) 在 [#72](https://github.com/wnddd839/buddy-proxy/pull/72)、[#73](https://github.com/wnddd839/buddy-proxy/pull/73)、[#74](https://github.com/wnddd839/buddy-proxy/pull/74) 提供线上取证、控制变量探测与核心实现。三个 PR 均经过多轮根因定位、独立编码审查与补修加固后依次合并纳入；以下说明以最终发布实现为准。

### 新功能与改进

- **请求后本地实时扣减余额（#74）**：`MarkResult` 按上游实际返回的 `Usage.Credit`（`>0` 且为有限数）立即扣减账号内存 `QuotaRemaining` 并累计 `QuotaSpentSinceCheck`，无需等待最长 6 小时的轮询即可让积分下限（`CODEBUDDY_PROXY_QUOTA_FLOOR_CREDITS`）在单次会话连续请求期间即时生效。新增探测前累计扣费基线（`QuotaBaseline` / `ApplyQuotaProbe`），防止慢速 billing 回包抹平探测在途期间刚发生的本地扣费；普通上游冷却降级恢复时保留有效正余额，低于积分下限且快照超过 5 分钟 TTL 的账号纳入新会话低频自动补探。
- **System Prompt 开发者面板（#72 / #73）**：管理台新增一级导航 `06 / System Prompt`（原 `06 用量与明细` 顺延为 `07`），支持四档策略热切换并串行持久化至 `.env`：
  - `auto`（默认）：直传 `system`，命中上游 `11128` 时锁定同账号自动折叠为 `<client_instructions>` 重放一次；
  - `keep`：只直传 `system`，被拒收如实返回错误且不把账号打进 5 分钟故障冷却；
  - `fold`：始终折叠改写；
  - `strip`：按站点精确剥离上游拒收的开头身份句（Claude Code 双站拦截句、DeepSeek Harness 国内站拦截句），其余 `system` 原位保留；若遇到未收录的新 `11128` 句子同样自动折叠兜底。
- **隐私安全与全链路事件回溯**：实时环形缓冲（500 条）与按天 `proxy-systemprompt-YYYYMMDD.jsonl`（保留 7 天）仅记录原始 `system` 的 SHA-256 前 8 位指纹、字节数、剥离字节数、客户端推断（`clientHint`）与会话键来源（`sessionSource`），绝不保存 `system` 或 `user` 明文；`07 用量与明细` 新增 `System` 列，支持按 `proxyRequestId` 互查（含多轮内置搜索形态独立回填与重试失败事件完整留痕）。
- **DeepSeek Harness 会话亲和修复（#73）**：针对 `x-deepseek-harness-session-id` 为进程内自增序号（重启归零）的特性，将其与持久化 `x-deepseek-harness-user-id` 及首条 `user` 消息确定性短哈希（覆盖纯图片首轮）组合为复合会话键，消除跨实例与同机进程重启后撞上旧 `session-1` 导致的账号钉及上游 `X-Conversation-ID` 串味。
- **两档流停滞看门狗（#72）**：新增 `CODEBUDDY_PROXY_STALL_TIMEOUT_MS`（首字节前）与 `CODEBUDDY_PROXY_STALL_AFTER_FIRST_BYTE_MS`（收到任意首字节后底层 `Read` 直接切换），默认均提升至 10 分钟（`600000`），避免长思考回合静默被 3 分钟阈值误杀，同时防止毫秒配置乘法溢出意外关闭看门狗。

### 审查加固与根因修复

- 修复 `deductQuotaLocked` 原地修改共享 `*float64` 指针导致的并发 Data Race，补齐 `cloneAccount`（含 `QuotaRemaining`、`ModelCooldowns`、`AuthStatus.LoggedIn`）与 `UpdateAccount` 回调入参克隆，以及 `QuotaSpentSinceCheck` 在重启读盘、重导入、OAuth 刷新与缓存清理四条路径的一致性。
- 修复 `strip` 模式跨递归重试共享累加 `StripReport` 导致同区重试字节数翻倍与跨区 `onExhausted` 降级假阳性的问题；修复多模态结构化 `[]any` 下原地修改调用方入参 `map` 的问题；将身份句归一化改为按最长规则有界前缀扫描，消除超长或重复前缀下的平方级开销并修正句末标点前空白剥离。
- 修复嵌套 `error` JSON 丢失 `code=11128` 以及本地代理端口 `:11128` 误触发渠道拦截判定的问题；修复管理台历史事件表漏「客户端」表头导致列错位的问题。

### 审核与验证

`gofmt`、`go vet ./...`、`go test -race -count=1 ./...` 全绿，真实二进制 + Playwright 浏览器端到端回归覆盖 7 个一级章节、System Prompt 四档切换持久化、双表 11 列对齐、模型可用数、草稿恢复、XSS 转义及桌面/390px 窄屏无横向溢出。

### 升级

替换对应平台二进制或更新 Docker 镜像；不覆盖 `.env`、账号池、签到配置及历史文件。未配置新环境变量时默认 `CODEBUDDY_PROXY_SYSTEM_PROMPT_MODE=auto`、两档看门狗各 10 分钟，平滑兼容旧版数据。

---

## v0.7.5 · 2026-11-15 · 签到审计、工具 Schema 与额度冷却自愈

特别感谢 [@240xu](https://github.com/240xu) 在 [#67](https://github.com/wnddd839/buddy-proxy/pull/67)、[#69](https://github.com/wnddd839/buddy-proxy/pull/69)、[#70](https://github.com/wnddd839/buddy-proxy/pull/70)、[#71](https://github.com/wnddd839/buddy-proxy/pull/71) 提供实测、根因分析与实现。四个 PR 均逐项审核并补修后纳入；以下说明以最终实现为准。

### 改进与修复

- **签到与推理**：同时转发客户端推理对象与生效的 `reasoning_effort`，仅传对象时提升其 effort；显式扁平字段优先，监测统计遵循相同口径。窗口随机改为均匀分布，全天模式使用小时权重；整批错开明确为每天相同的固定时刻。
- **不丢签到、不改变启动契约**：延迟窗口内的到点账号串行处理完再推进游标，避免单轮 `break` 永久丢失其余账号；仍然启动不补签。日志 `at` 记录计划时刻，新增 `ranAt` 记录执行时刻；保留期、重试间隔、排序和页面展示按执行时刻，旧记录回退 `at`。
- **工具 Schema**：修复裸属性字典及属性内布尔 `required`，消除这类定义触发的上游 11129；合法对象、数组、引用、组合及其他约束保持不变，不就地修改请求。并非所有 11129 都能据此解决。
- **额度冷却自愈**：区分 `quota` 与 `upstream` 来源，仅当余额恢复或 unlimited 有证据时解除额度冷却；旧数据依据重置时间指纹兼容。新会话补探允许纳入最多 4 个额度冷却账号，避免永久无法重探。
- **源区用尽才跳**：路由新增 `mode=onExhausted`，旧规则缺省仍是 `always`。有同区候选先换同区账号；用尽后才推进原始链，实际 429 也能消费备用跳。同站跳转保留失败账号排除列表，显式站点与固定账号不套用路由。
- **管理台可观测性**：手动刷新同时拉取两站启用账号余额，保留真实账号级与模型级限流；模型标签显示当前快照的可用、冷却、额度不足账号数，计入积分下限，不保证上游实时可用或支持该模型。
- **可选敏感转储**：新增 `CODEBUDDY_PROXY_DUMP_FAILURES`，默认关闭，配置后重启生效。失败请求可写入完整对话及诊断，最多保留最近 6 组、每份请求约 64 MiB；使用唯一文件名，并只清理自身前缀文件。此数据未经内容脱敏，不应上传公开 Issue。

### 审核与验证

`gofmt`、`go vet ./...`、`go test ./...`、`go test -race ./...` 与构建通过；PR CI 包含 Linux 构建与 Docker 启动/鉴权/持久化冒烟。真实二进制浏览器端到端回归覆盖配置保存、两种路由时机持久化、模型可用数、草稿/失败恢复、XSS 转义及桌面/窄屏。复现依赖隔离的上游模拟，不将贡献者生产实测冒称为本次在线实测。

### 升级

替换对应平台二进制或更新 Docker 镜像；不覆盖 `.env`、账号池、签到密钥及历史文件。现有路由默认不变；随机签到分布会变化，但固定时刻不变。新旧签到日志兼容，无需手动迁移。千问上游建议 [#21](https://github.com/wnddd839/buddy-proxy/issues/21) 仍为未实现需求，本版不包含 QwenWork 支持。

---

## v0.7.4 · 2026-11-09 · Editorial 2.0 管理台、独立签到与 PR #66 加固

特别感谢 [@240xu](https://github.com/240xu) 在 [#66](https://github.com/wnddd839/buddy-proxy/pull/66) 提出独立签到页、有方向的模型路由、选号积分下限，以及后续文档、环境变量、管理台鉴权与 `.env` 写入修复。PR 的完整提交链已纳入发布主线；最终 UI 按 Editorial 2.0 设计规格重整，并对已确认的后端回归做独立修复。未直接逐字节合并 PR 不影响贡献归属。

### 新功能

- **Editorial 2.0 六章节管理台**：概览与监控、账号池与授权、自动签到、客户端接入、模型与路由、用量与明细。独立签到章节包含分站统计、四种调度模式、整批错开、失败重试、出口回落、48h 审计；积分下限和模型路由均有独立保存状态、草稿保留与保存失败提示。
- **产品页与回调页统一设计**：`docs/index.html` 同步为 Issue No. 07，覆盖 8 项能力、6 个客户端示例、7 个平台二进制与 Docker；单色系统字体、六档字阶、无 Web Font、无外部静态请求。
- **有方向的模型路由与备用链**：路由只在逻辑请求入口匹配一次；同源站/源模型的多条规则按文件顺序构成备用链，仅在目标区域无账号或当前模型冷却时推进，不会在递归重试中把目标模型再次改写。
- **每账号自动签到**：四种模式、微调窗口、整批错开、北京时间 23:30 截止、失败重试与 48h 日志；签到章节与客户端接入完全解耦，统计区分服务端执行结果与本地草稿。
- **独立选号积分下限**：低额度账号是硬排除，不进入「全冷却」兜底；未知/过期额度快照先补探，恰好等于下限或无限额度账号仍可选。`GET` / `POST /direct-admin/api/quota-floor` 独立热更新。
- **PR #66 后续修复纳入**：管理台并发快照兼容、`.env` 换行转义、管理台只接受 admin 密码，以及新增环境变量/Admin API/CHANGELOG 文档。

### 修复

- 修复 `.env` 双引号值重复解码反斜杠，导致含字面 `\n` / `\r` 的管理密码等配置重启后被改成换行、无法按原值使用的问题。
- 修复递归重试时对已路由模型重复套用规则，导致第二次上游请求体被改成另一个模型的问题。
- 修复低于积分下限账号在没有未来重置时间时仍被选号，或进入全冷却兜底后仍服务请求的问题；覆盖轮询、会话软钉和固定账号。
- 恢复自动及手动 token refresh 对国际站专用 OAuth 出口的选择；未配置专用出口时沿用账号固定出口。
- 修复 Responses 直连 SSE 无条件关闭连接；仅带转发头的隧道场景要求 `Connection: close`。
- 修复签到 23:30 截止使用 UTC 截断构造北京时间的问题，并加强首次失败后 23:40 不再重试的回归。
- 恢复模型编目 60 秒 TTL、`fresh=1` 对负缓存的绕过，以及直连 SSE keep-alive。
- Windows 文件权限测试改为在非 POSIX 平台跳过，避免把 Unix 权限位断言误判为 Windows ACL 安全性结论。
- 修复 48h 边界日志测试因两次 `time.Now()` 读取产生毫秒漂移的偶发 race 失败。

### 验证

`gofmt` / `go vet ./...` / `go test ./...` / `go test -race ./...` / `go build ./...` 全绿。新增真实二进制 + Playwright 端到端测试，覆盖六章节、真实配置持久化、未保存草稿、保存失败保留输入、两站规则不丢失、旧锚点、XSS 转义、桌面/390px 窄屏与离线产品页。


---

## v0.7.3 · 2026-11-08 · 重连修复、OAuth 出口与并发观测

特别感谢 [@240xu](https://github.com/240xu) 通过 [#51](https://github.com/wnddd839/buddy-proxy/pull/51)、[#57](https://github.com/wnddd839/buddy-proxy/pull/57)、[#60](https://github.com/wnddd839/buddy-proxy/pull/60)、[#62](https://github.com/wnddd839/buddy-proxy/pull/62)、[#63](https://github.com/wnddd839/buddy-proxy/pull/63)、[#64](https://github.com/wnddd839/buddy-proxy/pull/64)、[#65](https://github.com/wnddd839/buddy-proxy/pull/65) 及 [Issue #54](https://github.com/wnddd839/buddy-proxy/issues/54) 提供问题报告、复现证据、实测数据与方案。主线自主实现不影响贡献归属；逐项致谢见 [发布说明](releases/RELEASE-v0.7.3.md#致谢)。

- **RPM 口径修正**：`rpm1` / `rpm5` / `rpm60` 按最近 1/5/60 分钟请求数计算平均每分钟速率，允许小数；采用秒级分桶，不再把窗口累计请求数当作 RPM，也不在整分钟边界清空 `rpm1`。

- **模型冷却与同号重连**：判断有无备用账号时排除当前模型仍在冷却的账号，避免唯一可用账号遇到 EOF 后错误换号而失败。

- **国际站首条 system**：`protocol_direct` 在 `site=global`（含空 site 默认归 global）且客户端未提供 system 时补一条 canonical system；显式 `site=domestic` 的既有请求体不变。已有 system 的折叠逻辑不变；新增端到端请求体回归。
- **单账号传输层抖动**：建连/首内容前断流且该站点没有其它可选账号时，改为同号重连，不再空换号把唯一账号打进冷却；仍受 `maxResetReplays` 统一预算约束，有备用账号时行为不变。
- **隧道场景 SSE 连接**：仅当请求带 `X-Forwarded-*`、`Forwarded` 或 `X-Real-IP` 时，三条流式入口设 `Connection: close` / `r.Close`，避免隧道丢 FIN 导致客户端复用死连接挂到 `headersTimeout`；直连保持 `keep-alive`，不增加本地建连开销。
- **模型目录刷新提速**：console 失败按 host 记 10 分钟负缓存，同一路径的多 host（含 CLI 补充目录）改为并发拉取；IDE 元数据补全仍在前序目录完成后执行；`fresh=1` 真正绕过负缓存。`/v1/models` 的 60 秒缓存 TTL 不变，不改变公开缓存行为。
- **国际站 OAuth 专用出口**：新增 `CODEBUDDY_PROXY_OAUTH_PROXY`，`auth/state`、`auth/token` 与 token refresh 全部走它；国内站与普通推理不变。非法值记 ERROR 并回退默认客户端，不把 global OAuth 变成 fail-closed。
- **优雅关闭与 500 重试**：`SIGINT`/`SIGTERM` 宽限由 10 秒改为默认 10 分钟（`CODEBUDDY_PROXY_SHUTDOWN_GRACE_MS` 可调），宽限耗尽记 ERROR 但正常退出；`compose.yaml` 的 `stop_grace_period` 同步 11m。**自更新交接仍保留 30 秒**。上游 `500 invoke model error` 纳入换号重试，其余 500 不重试。
- **按账号并发观测**：新增 `internal/concurrency`，记录 in-flight、1/5/60 分钟 RPM 与 429 触发瞬间的账号/全局在途数；`GET /direct-admin/api/concurrency` 返回完整快照，`/status` 只带三个**数字**汇总（15 秒轮询不搬运事件数组）。仅内存计数、不落盘、不发探针；管理台状态条显示在途与限流数。

## v0.7.2 · 2026-11-04 · 每账号自动签到与流式收尾加固

### 新功能 · 每账号自动签到

- 管理台「客户端接入 → 自动签到」为每个账号单独配置**固定时刻**或**时段随机**：`结束` 留空或等于 `开始` 即固定时刻，填更晚时间则每天在该时段内确定性地随机一个分钟（同一天跨重启稳定）。时间统一按**北京时间（UTC+8）**，不受进程本地时区影响。
- 每个账号到自己的时刻**单独签到**，不是整批跑；只对已启用且有凭据的账号生效。上游 `todayCheckedIn` / `code=10001` 提供幂等，重复触发不会重复领取。
- 总开关 `CODEBUDDY_PROXY_CHECKIN_AUTO`（默认关闭）；规则保存在账号池同目录的 `proxy-checkin.json`（原子写、`0600`），**不写入 `proxy-accounts.json`**，避免账号池被外部编辑或内存回写时互相覆盖。
- 管理台保存后立即生效、无需重启，同时回写 `.env`；新增 `GET` / `POST /direct-admin/api/checkin-config`。非法时间、重复账号、跨零点窗口（`end < start`）在保存时拒绝。
- **启动不补签**：进程启动前已错过的窗口当天不再追补，避免开机瞬间打上游；需要补签仍用「账号池 → 每日签到」手动跑一轮。原手动按钮与批量签到行为不变。

### 修复

- **回答说到一半被静默截断**：上游以 FIN 正常收尾却没有终止帧时，旧逻辑由 `FinishReasonFromTurn` 补一个 `finish_reason=stop`，把半截回答当完整结果。现在首内容前按传输层失败换号重放（共用 `maxResetReplays` 预算），已下发正文则显式返回 `truncated` 错误，不再伪装成功。
- **上游假活导致请求无限挂起**：新增 `provider.stallGuard`，流式响应连续 3 分钟收不到任何字节即收敛为可判定失败；按**实际上发状态**分流——内容尚未下发（包括非流式已缓存部分正文）仍可换号恢复，已下发则显式报错。固定常量，不新增环境变量。
- **#61 自更新报 `unexpected EOF`**：下载 `SHA256SUMS.txt` 等 Release 文件时响应体被中途掐断，旧逻辑直接把链路瞬断显示成更新失败。现在整段重取最多 3 次，读后按 `Content-Length` 校验实际字节数；重试耗尽返回带原始原因的明确错误。取消下载、SHA-256 校验失败、非官方重定向等保护都不变。

### 说明

- 流式修复吸收了 PR #60 的两个核心思路并在本仓库简化实现（PR 未合并）：未引入 #60 的两个新环境变量、10 分钟关闭宽限与 500 换号重试，避免与 `compose.yaml` 的 `stop_grace_period: 20s` 冲突。
- 保留 v0.7.1 的模型冷却、中文重置时间解析与部署配置，以及 v0.7.0 的波动监测、批量导入和固定出口。SSE 连接复用与账号出口策略不变。
- 感谢 [@240xu](https://github.com/240xu) 在 [#60](https://github.com/wnddd839/buddy-proxy/pull/60) 提供流式截断与停滞的实测数据，以及 [@ck629](https://github.com/ck629) 报告 [#61](https://github.com/wnddd839/buddy-proxy/issues/61)。

### 升级与验证

- 保留现有 `.env`、账号池、`proxies.json` 和用量文件，替换对应平台二进制，或在管理台手动检查更新。七个平台二进制附 `SHA256SUMS.txt`；`default.env.example` 仅供参考，**不要覆盖已有配置**。
- `proxy-checkin.json` 是本次新增的可选文件；不配置（或总开关关闭）时行为与 v0.7.1 完全一致。
- `gofmt` / `go vet` / `go test -race ./...` / `go build` 全绿；新增端对端回归覆盖自动签到规则保存与调度、流式截断/停滞分流、自更新下载瞬断自愈。

---

## v0.7.1 · 2026-11-03 · 模型冷却修复与部署配置

- 修复 #54：普通号池不再通过“全冷却降级”绕过当前模型的 6004 / rate-model 冷却；全部候选受限时立即失败，在 Chat 非流式错误中返回 `Retry-After` / `retry_after` 秒数，已打开的 SSE 在错误事件中返回 `retry_after`，不新增长时间排队。其他模型和固定账号直接请求语义不变。
- 补充中文“将在…重置”时间解析，避免有效的次日重置时间回退成固定两分钟。
- 适配 #52、#53：新增 `CODEBUDDY_PROXY_MAX_BODY_MB` 与 `CODEBUDDY_PROXY_SERVER_IDLE_TIMEOUT_MS`；保留 64 MiB / 120 秒默认值，413 文案显示实际上限。JSON 上限按服务实例作用于公开推理接口，管理接口限制不变；空闲超时不限制活跃 SSE。
- 保持既有连接复用与出口策略，没有将未复现的隧道故障或回显站超时宣称为已修复。删除本次冗余包装、重复检查和一次性调查测试，保留核心 HTTP 回归。
- 感谢 [@240xu](https://github.com/240xu) 提供 #52、#53 配置方案与 #54 限流实测反馈。

---

## v0.7.0 · 2026-11-02 · 监测、批量导入与固定出口

- 新增 `internal/watch`：从真实请求流取样，按进程自身滚动基线判断「错误率 / 推理字段缺失率 / 响应耗时」是否异常，不额外发探针请求、不消耗上游额度。
- 只统计客户端**明确要求推理**的请求（`reasoning_effort` / `reasoning` / `thinking`），避免客户端本就不需要思考时误报「思考消失」。
- 告警节奏为状态机：进入异常发 1 次、持续异常按 `REMINDER`（默认 6h）提醒、恢复发 1 次；正常流量不产生任何通知。
- 通知通道支持 webhook（POST JSON）与 SMTP 邮件（`implicit` / `starttls` / `none`），可同时启用；都不配置时只写进程日志。
- 告警原因按实际成因命名（错误率 / 推理缺失 / 耗时 / 链路失败），不再把所有非 200 一律报成「思考字段消失」；邮件正文带管理台入口与分类排查清单，能自证是网关问题还是上游把重复请求判为 illegal。
- 管理台概览新增「波动监测」条：状态 + 错误率 / 推理缺失 / 耗时 P50 / 样本数，未启用时不占位。
- `/health` 增加 `watch` 段（`enabled` / `ok` / `reasons` / `metrics`）。该段**不改变 HTTP 状态码**——进程存活与业务退化分开表达，避免负载均衡把网关整体摘除。
- 默认关闭，用 `CODEBUDDY_PROXY_WATCH=on` 开启；参数、载荷格式与排查建议见 `docs/operations/monitoring.md`。
- 管理台「账号池」工具栏新增**一键导入**按钮：点开弹窗、粘贴 JSON、点「导入」即完成，一次可写入多个账号。
- 自动识别三类来源，可混在同一份文本里：
  - CodeBuddy 客户端凭据 `[{"uid","nickname","domain","access_token","refresh_token","expires_at"}]`
  - 本程序的账号池文件 `{"version":1,"accounts":[…]}`（可用于整池迁移）
  - `{"account":{…},"auth":{…}}` 包装形态
- 站点按 `domain` / `realm` 自动推断（`*.codebuddy.cn` / `*.workbuddy.cn` → domestic，其余 → global），也可在界面上强制指定；`expires_at` 的秒与毫秒两种写法都会归一成毫秒。
- 去重按凭据哈希 与 `userId + site` 判定：同一账号重复导入是**更新**而不是新增，不会污染号池。
- 新增 `POST /direct-admin/api/codebuddy/accounts/import`，返回 `added / updated / failed` 与逐条明细，前端直接展示。
- 弹窗交互：打开即聚焦输入框、`Esc`/点遮罩/取消关闭、导入成功自动收起、失败留在弹窗内逐条显示原因；不引入任何前端依赖。
- 新增 `internal/accountimport` 包与 7 组解析用例、3 组接口用例。

- 新增账号固定出口绑定、代理候选清单、出口检测和均衡分配，支持 HTTP / HTTPS / SOCKS5 / SOCKS5h；无效代理拒绝使用，不回退直连。
- 修复流重试预算与交付状态：已发出的正文或工具增量不再重放，截断工具参数不伪装成成功完成。
- 修复监测基线污染、取消请求和关闭推理导致的误报；SMTP 投递支持超时与取消。
- 批量导入保留未提供的旧账户字段，逐条报告错误，正确统计新增与更新。
- 感谢 [@240xu](https://github.com/240xu) 提供 #48、#49、#50，感谢 [@kouekikin24](https://github.com/kouekikin24) 提供 #44。本版在原 PR 基础上适配整合并修复已确认问题。

---

## v0.6.3 · 2026-10-20 · 模型级限频与管理台整理

- 将上游 6004 / `rate-model` 限频按模型记录冷却，避免一个模型触发限频后误停同账号上的其他模型；同会话软钉遇到当前模型冷却时松钉并尝试其他账号，固定账号 Key 仍保持固定。
- 账号池状态新增当前区域「无整号阻塞」数量与每账号模型冷却时间。
- 管理台概览新增「需要关注」列表；签到和批量测试移到账号池页，账号次要操作收进「更多」，模型重新拉取按钮与模型目录同页。
- 修复管理台次要操作菜单被账号卡按钮样式覆盖、长上游错误文案撑宽概览的问题。
- 修正 HTTP API 文档中状态字段说明打断 Markdown 表格的问题。

---

## v0.6.2 · 2026-10-19 · 共享代理出口更新限流热修复

- 修复 v0.6.1 检查更新直接依赖匿名 GitHub API，导致共享代理出口额度耗尽后返回 HTTP 403、无法检查版本的问题。
- 版本发现优先通过本仓库官方 `releases/latest` 网页重定向确定正式 tag，再获取该版本的 `SHA256SUMS.txt` 和当前平台资产大小，不消耗 REST API 额度；网页路径失败时才尝试官方 API，两个路径分别限时。
- 保持官方固定来源、正式版与资产验证、SHA-256 和实际字节数校验、手动触发、取消与回滚机制，不内置 GitHub Token、不接入第三方镜像；限流提示补充共享出口原因及额度恢复时间。
- 新增“不访问被限流 API 仍完成检查和校验下载”、网页失败后 API 备用、非法重定向/预发布/缺失或重复校验值/异常大小拒绝及取消回归。
- v0.6.1 的旧更新器遇 API 限流时不会自动获得本次修复：请手动替换为 v0.6.2，或临时换出口/等待额度恢复后使用旧更新器升级。此修复不等于保证任意代理或网络都能访问 GitHub。

---

## v0.6.1 · 2026-10-19 · 手动自更新与输出 token 上限修复

### 管理台手动二进制自更新

- 管理台顶栏下方新增「检查更新 / 更新并重启 / 取消下载」。只有用户点击才访问 GitHub；页面加载与轮询不检查 Release，也不自动重启。
- 更新源固定为 `wnddd839/buddy-proxy` 的最新**正式** Release（拒绝 draft、prerelease 和未知版本），按当前 OS/架构选择精确资产；不接受客户端传入的 URL、路径、版本或命令。
- 下载到程序同目录的临时文件，用同版本 `SHA256SUMS.txt` 校验 SHA-256 与实际字节数；校验失败、超限或重定向到非 GitHub 主机时保留旧程序继续运行。
- Windows 上用「移开旧 exe → 放入新 exe」并在失败时恢复；遇到杀毒软件/同步盘短暂占用时做有限退避重试。
- 重启由同目录的短命助手完成：等旧进程排空退出后替换文件、启动新二进制，只有新进程确认本地监听成功才算就绪；启动失败自动回滚到备份并重启旧版本，失败原因通过环境变量交给重启后的进程显示在管理台。
- 长请求导致排空超时时取消本次更新，助手等待旧进程退出后重新启动原版本，不再因终止助手而留下服务无人监听；暂存文件会清理，失败原因会显示在管理台。
- 保留原启动参数、工作目录和环境变量；只替换可执行文件，不覆盖 `.env`、账号池或用量文件。
- 安装目录不可写时给出明确提示且不提权；Docker 部署继续更新镜像（`docker compose pull && docker compose up -d`）。
- 明确说明 `SHA256SUMS.txt` 只提供完整性校验，不等于独立发布者签名，无法防御官方 Release 账号本身被攻破。
- v0.6 及更早版本不含更新器，因此**首个带更新器的版本仍需手动升级一次**，之后才能在管理台一键更新。

### 输出 token 上限修复

- 修复 #45：客户端的 `max_tokens`、`max_completion_tokens` 及 Responses 的 `max_output_tokens` 归一后，同时向上游发送同值的 `max_tokens` 和 `max_completion_tokens`；前者是当前上游实际识别的字段。未指定正数上限时不新增字段，双字段同时指定时保持 `max_completion_tokens` 优先。
- 排障请求指纹增加 `max_tokens`，便于确认上游实际收到的输出限制。
- Chat 流式与非流式保留上游 `length`、`max_tokens` 和 `content_filter` 终止语义，不再一律回写 `stop`。Responses 在预算耗尽时返回 `status=incomplete`、`incomplete_details.reason=max_output_tokens`，流式使用 `response.incomplete` 事件。
- 感谢 [@kouekikin24](https://github.com/kouekikin24) 在 [#45](https://github.com/wnddd839/buddy-proxy/issues/45) 提供国内/国际同 payload 字段名对照及修复验证。
- 新增覆盖字段优先级、不设上限、Chat/Responses 双入口及流式/非流式终止状态的回归；没有调用真实上游，也不声称对多个内部模型调用实施累计输出预算。

---

## v0.6 · 2026-10-17 · 官方搜索与 Docker 发布

### 新增

- `POST /v1/search`：关键词搜索，转发官方 `/agenttool/v1/search`，支持 `max_results`、`allowed_domains`、`blocked_domains`、`freshness`。
- `POST /v1/webfetch`：网页正文抓取，转发官方 `/agenttool/v1/webfetch`（由上游取页并转 Markdown；代理只校验 `http/https`）。
- `POST /v1/agentic_search`：多步研究代理，转发官方 `/agenttool/v1/agentic_search`；`stream=false` 聚合 JSON，`stream=true` 透传 SSE 进度与最终 `synthesis`。
- Responses API 内置 `web_search` / `web_search_preview` 不再静默丢弃：代理桥接成 function 工具，用当前账号的官方搜索接口执行一轮搜索后回填结果并继续对话。
- 下游仅显式声明才联网：Chat 支持 `web_search_options:{}`（也接受内置搜索 tools 扩展）；Responses 使用内置 `web_search`。不声明、传 null 或 `tool_choice:"none"` 均不自动搜索；客户端 function 工具保持原有处理方式。新增客户端接入和中转透传说明。
- 新增非 root 多阶段 Dockerfile、持久化 Compose 与 GHCR release 工作流：tag 验证后发布 amd64/arm64/ARMv7 镜像，稳定版本更新 latest。
- 审查修复：搜索内部调用继承固定账号约束、Responses 汇总两轮模型用量并立即发 SSE 首帧、agentic 无 done 帧聚合与缺失字段处理、换号耗尽保留原始上游错误。

### 边界

- 三个接口全部使用账号池里的 CodeBuddy / WorkBuddy OAuth token，沿用上游官方搜索配额及计费规则，不接独立第三方搜索服务；尚未对账验证单次搜索积分扣费。
- 搜索请求与 images 一样不钉会话、不复用 `X-Conversation-ID`；固定账号 Key 仍禁止换号。
- 上游配额不足常见错误码 `15001`（`quota_web_search`），按普通上游错误返回。
- 内置 `web_search` 每次请求最多执行一轮，避免模型反复调用造成重复扣费。

### 仓库整理

- 本地设计稿、开发规范、工作计划及代理审查材料不再纳入版本控制，保留用户接入、API、运维与发行文档。现有 Git 历史不做重写。

---

## v0.5.6 · 2026-10-16 · 图片上下文、账号绑定、积分到期与 Linux ARM

### 修复与新增

- 修复 #36：Responses 的图片输入不再丢弃。工具返回的图片数组（包括 JSON 字符串形式）转换为结构化 `image_url`，保留文字和工具调用关联；图片在同组全部工具回执之后使用 user 消息携带，不再把 base64 当文本塞进上下文。普通 JSON 工具结果保持原样。
- 实现 #39：`CODEBUDDY_PROXY_API_KEYS` 支持 `cbp_xxx:account=<id>`。区域从账号推导，区域冲突返回 400，账号不存在或不可用返回 503。固定账号不清钉、不换号；允许同账号 OAuth 刷新。Chat、Responses、Images 入口一致生效，管理台可选择账号创建绑定。
- 实现 #38：账号余额增加积分到期明细，按到期时间排序，展示剩余/总量、已用、24h/3天/7天预警及快照时间。后端按北京时间解析无时区日期；不把套餐到期误作额度恢复时间，也不声称查询到完整过期历史。
- 实现 #37：新增 Linux arm64、ARMv7、ARMv6 构建与发布产物；提供 Windows PowerShell 打包脚本与 SHA-256 校验。
- 修复已有 Linux CI 的非确定性签到测试：用本地可控失败响应验证区域过滤，不再依赖 1 纳秒超时。

### 升级与边界

覆盖二进制后重启，无需迁移账号池。旧区域 Key 语法兼容。固定账号 Key 是独立的调度硬约束，不会因会话钉号失效而自动切换到其他账号。

图片转换不下载远程图片，也不在代理进程中全量解码图片；上游仍负责图片有效性、模型视觉能力及上下文限额。Linux ARM 已交叉构建，未代替具体路由器硬件验收；MIPS 设备不可使用 ARM 产物。

本版本独立实现上述 Issue，未合并 PR #40/#41/#42。感谢相关作者提供的问题定位和测试线索。

---

## v0.5.5.1 · 2026-10-05 · 目录补缺不再顶掉 console 的 credits

### 感谢

- [@240xu](https://github.com/240xu) 在 [#35](https://github.com/wnddd839/buddy-proxy/issues/35) 用 6 身份 × 6 端点 × 3 host 的探测矩阵证伪：console 目录漏了 `glm-5.0-turbo` / `minimax-m2.7` / `hunyuan-image-alpha-edit` 三个实测可请求的模型，并证明目录由 `X-IDE-*` 头驱动、与 host 无关。

### 解决了什么

v0.5.5 起的模型目录把「控制台目录」和「CLI 身份 `/v3/config`」拼在一起（`/v3/config` 里有 `glm-5.0-turbo` / `minimax-m2.7` / `hunyuan-image-alpha-edit` 等控制台没有的模型）。两批数据按 public id 合并时，用的是“后一批可覆盖前一批”的规则（`auto` 的行优先级高于 `default`）。

但当控制台目录把兜底模型记为 `default`、CLI 目录把它记为 `auto` 时，两者对外都是同一个 id `auto`，于是 CLI 那一行整行顶掉了控制台那一行。而 `credits` 只有控制台目录会给 —— 结果就是：

- `GET /v1/models` 里 `auto` 的 `credits` / `credit_multiplier` / `free` 字段空掉；
- `creditMultiplier` 变 nil，账号 Chat 测试按最低倍率选号时选不到它。

### 改了什么

- 新增 `mergeSupplementByPublicID`：补缺只加**新** id，已存在的 public id 一律保留 console 那一行，不做覆盖。控制台元数据（`credits` / `name`）始终优先。
- `docs/api/http.md` 补上“补缺只加新 id，不覆盖 console 已有行”。`hy4-preview-f` 改回描述事实（上游 Console 目录里就没有），不再读成本代理的过滤规则。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.5.5.1

---

## v0.5.5 · 2026-10-04 · 上游图片生成 / 编辑

### 解决了什么

1. 上游目录出现 `tags: ["text-to-image"]` 的出图模型（实测：控制台 `hunyuan-image-alpha`，`/v3/config` 的 `hunyuan-image-v3.0-art`）。打 chat 走不通，网关之前也没有 Images 端点。
2. 管理台账号 Chat 测试按目录最低倍率选模。出图模型若被选中，探测会打到错端点。

### 改了什么

- 新增 `POST /v1/images/generations` 与 `POST /v1/images/edits`（别名去 `/v1`），转上游 `/v2/images/*`。成功回 OpenAI Images 形状 `data[].url` + `usage`。上游只回一张 COS 链接，`n!=1` 与 `response_format=b64_json` 在入口 400。
- edits 必须带参考图：`image_url` 与 `http(s)` 走上游 `image_url`，裸 base64 / `data:` URL 走 `image_data`。generations 带图规范 400。
- 图片选号对齐 chat：鉴权失败 refresh 同号一次，429/502/503/504 换号；**不钉会话**。记账走 `BeginRequest` / `usagejournal`。
- 目录 `text-to-image` 模型标 `mode=image_generation`（`GET /v1/models` 与 LiteLLM `/v1/model/info`）。`LowestMultiplierID` 跳过它们。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。客户端走 OpenAI Images API，不要把出图模型打到 `/v1/chat/completions`。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.5.5

---

## v0.5.4 · 2026-09-23 · 国际站账号测试不再误报 11128 · 断电不再把账号文件写成全 0

### 感谢

- [@kouekikin24](https://github.com/kouekikin24) 在 [#31](https://github.com/wnddd839/buddy-proxy/pull/31) 指出管理台国际站「测试」对健康账号恒报 `11128 first message is not system prompt`。
- [@kouekikin24](https://github.com/kouekikin24) 在 [#32](https://github.com/wnddd839/buddy-proxy/pull/32) 用一次非正常关机证明：NTFS 上 temp+rename 未 fsync 时，账号池和用量文件会留下正确长度、内容全 0x00。

### 解决了什么

1. v0.5.2 的账号 Chat 测试只发一条 `user: ping`。国际站要求首条为 system，健康号会被判失败，同时段生产流量却正常。国内站不受影响。
2. 账号池、用量、`.env` 三处 `WriteFile(tmp)` → `Rename` 在 rename 前不刷盘。断电窗口内目录项和长度已提交、数据还在写缓存，恢复后文件全 0，看起来像「池里本来没号」。

### 改了什么

- `TestAccountChat` 先发一条非空 system，再发 `ping`。`EnsureUpstreamMessages` 因此补上 canonical system 槽，探测不再误踩 11128。仍钉死目标账号，不写 cooldown / 选号。
- 新增 `internal/atomicwrite.Write`：temp + write + chmod + Sync + close + rename。三处持久化都走它。失败清临时文件、保留原文件。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。已损坏的全 0 文件救不回来，需要从备份或重新登录恢复。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.5.4

---

## v0.5.3 · 2026-09-23 · flash 11148 合并分散 tool_calls · 顶栏不再逐字折行

### 感谢

- [@carter003](https://github.com/carter003) 在 [#30](https://github.com/wnddd839/buddy-proxy/issues/30) 用对照矩阵证伪：flash 系拒收连续分散的空 `assistant.tool_calls` + 后置集中 `tool` 结果（11148），合并成一条即过。
- [@kouekikin24](https://github.com/kouekikin24) 在 [#33](https://github.com/wnddd839/buddy-proxy/issues/33) 指出切号池后探测文案变长，顶栏每个标签内部逐字折行。

### 解决了什么

1. `deepseek-v4.1-flash` / `deepseek-v4-flash` 在「两条空 assistant 各带 1 个 tool_call + 后置集中 tool 结果」时稳定 11148；同请求换 hy4/auto/glm 则过。v0.5.1 的类型归一挡不住这个形状。
2. 切国内/国际号池后几秒，探测文案变长，顶栏 5 个标签各自内部折行，中文逐字断开。

### 改了什么

- `EnsureUpstreamMessages` 合并**连续的空正文** `assistant.tool_calls`（T2/T7 → T1）。已交错的 A/T（T4）和带正文的 assistant 不合并。孤儿 `tool`（T5）仍透传。
- 管理台顶栏 `.pill` / `.pillrow` 禁止内部折行、禁止被压窄；过宽时整条状态条换到品牌下一行。UI 修订号改为 `2026.09.23-status-pills`。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。管理台顶栏版本旁应看到 `ui 2026.09.23-status-pills`。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.5.3

---

## v0.5.2 · 2026-09-22 · 账号 Chat 测试

### 感谢

- [@kouekikin24](https://github.com/kouekikin24) 在 [#29](https://github.com/wnddd839/buddy-proxy/issues/29) 建议管理台对齐 New API 渠道测试：钉死账号发一条最小 chat，看可用性与延迟。

### 解决了什么

管理台账号池只能启用、禁用、查用量、刷新令牌、删除，没有办法单独验证某个账号能不能聊天。

### 改了什么

- 单账号 `POST /direct-admin/api/codebuddy/accounts/{id}/test`，批量 `POST /direct-admin/api/codebuddy/test`（与 checkin 同级，避免被 `accounts/{id}` 吞掉）。
- 钉死目标账号后直接 `Provider.Complete`，不走换号，不写 cooldown / 选号。默认模型取缓存目录最低倍率，可在 body 里覆盖 `model`。
- 批量串行，间隔 350ms；单账号 20s，批次上限 5 分钟。只读探测不会先刷新过期 token，401 时先点「刷新 Token」。
- 错误摘要按 rune 截断，中文不再在 UTF-8 边界被切成乱码。
- 管理台账号行「测试」、顶部「批量测试」和共享模型下拉。顶栏版本旁显示 UI 修订号 `2026.09.22-chat-test`。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.5.2

---

## v0.5.1 · 2026-09-21 · Responses 工具回传配对 11148

### 感谢

- [@carter003](https://github.com/carter003) 在 [#28](https://github.com/wnddd839/buddy-proxy/issues/28) 指出 Responses 回传工具结果时 `tool_calls` 的 Go 切片类型对不上过滤逻辑，上游打回 11148。

### 解决了什么

Codex 等客户端走 `POST /v1/responses`，第二轮把 `function_call` + `function_call_output` 再塞进 `input`。翻译层把 `tool_calls` 写成 `[]map[string]any`，上游过滤只认 `[]any`，assistant 被当空消息丢掉，只剩 `tool` 结果，上游回 `11148 tool calls and tool results do not match`。

### 改了什么

- `EnsureUpstreamMessages` 把 `tool_calls` 的 `[]map[string]any` 与 `[]any` 归一后再判断是否为空消息。Responses 第二轮的 `assistant.tool_calls` 不再被丢掉，工具结果能和调用配对。
- 日志指纹同样走归一函数。附 `ToMessages` → `EnsureUpstreamMessages` 回归测试。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。v0.5 的 Codex 配置不用改。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.5.1

---

## v0.5 · 2026-09-20 · Responses API · 同会话复用上游会话 ID

### 感谢

- [@carter003](https://github.com/carter003) 在 [#27](https://github.com/wnddd839/buddy-proxy/pull/27) 提出同会话复用上游 `X-Conversation-ID`，并用直连对照实验给出了缓存波动数据。

### 解决了什么

1. Codex CLI 等只认 OpenAI Responses API 的客户端无法直连：旧版 `POST /v1/responses` 鉴权后直接 400。
2. 同会话每次请求都换新的上游 `X-Conversation-ID`，prompt cache 命中不稳（PR #27 在 `hy4-preview` 上观察到波动）。

### 改了什么

- **Responses API**：实现 `POST /v1/responses`（别名 `/responses`）。入口把 `input` / `instructions` / 扁平 `tools` 译成 Chat Completions，打同一套号池与会话钉；非流式回完整 `response` 对象，流式回命名 SSE（`response.created` → `*.delta` → `response.completed`）。`background` 明确 400；内置工具与图像输入丢弃；无服务端 `store`。Codex 配置见 README。
- **同会话复用 `X-Conversation-ID`**：新增 `sessionpin.ConversationTable`（与账号钉同生命周期，45 分钟空闲过期；换号/站点/产品即轮换）。`request/message ID` 仍逐请求随机；无会话键的请求行为不变。
- **管理台刷新状态拉最新额度**：点「刷新状态」会 `GET /direct-admin/api/status?fresh=1`，对当前号池已启用账号并行打官网套餐接口并回写快照。15 秒自动轮询仍只读缓存，不打 billing。
- 管理台接入页增加 Responses URL 复制；架构/HTTP 文档同步。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。Codex CLI 把 `wire_api` 设为 `responses`，Base URL 填 `http://127.0.0.1:32126/v1`。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.5

---

## v0.4.9.6 · 2026-09-18 · 6004 解析生产文案尾巴

### 感谢

- [@kouekikin24](https://github.com/kouekikin24) 在 [#26](https://github.com/wnddd839/buddy-proxy/pull/26) 用生产实收报文证伪：v0.4.9.5 仍会把 `will reset at … UTC+8, alternatively…` 整段送进解析器，冷却静默回落 2 分钟。

### 解决了什么

v0.4.9.5 已按 `will reset at` 对齐 6004 冷却，也切掉了 ChatError 的 `[region=…]` 信封。真实上游正文在时间戳后紧跟英文逗号和 `alternatively…`，逗号不在旧截断集里，解析失败后又打回固定 2 分钟——#22 的客户循环还在。

### 改了什么

- 旧 `extractWillResetAt` 保持不变。解析失败时按时间戳形状兜底（`YYYY-MM-DD[ T]HH:MM:SS` + 可选 `UTC+8` / RFC3339 偏移）。
- 仍走 `ParseBillingTimeMillis`；`UTC+8` 剥掉后按 Asia/Shanghai。非 +8（`UTC-8` / `UTC+9`）不硬换算，回落 2 分钟。
- 48 小时上限、没有合法时间仍 2 分钟、6004 不进额度探测：都不动。看日志 `cooldown_source=error_text` 还是 `fixed_2m`。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.4.9.6

---

## v0.4.9.5 · 2026-09-18 · 钉号禁删自愈 · 6004 对齐 reset · Flush 合号 · 管理台按池

### 感谢

- [@kouekikin24](https://github.com/kouekikin24) 提出 [#23](https://github.com/wnddd839/buddy-proxy/issues/23)：禁号/删号后被钉会话硬失败 502；[#22](https://github.com/wnddd839/buddy-proxy/issues/22)：6004 冷却固定 2 分钟、不读上游恢复时间；[#25](https://github.com/wnddd839/buddy-proxy/issues/25)：外部加号被整表回写抹掉；[#24](https://github.com/wnddd839/buddy-proxy/issues/24)：管理台 02 页不按当前号池过滤、03 页看不见绑区 Key。

### 解决了什么

1. 长会话钉在某账号上时，管理台禁用或删除该号，同一会话会立刻 502，且绕过换号，直到 pin TTL。
2. 上游 6004（模型额度/频控）文案里带了 `will reset at`，号池却一律冷却 2 分钟，到期后又打到同一张还在封顶的号。
3. 运行中往 `proxy-accounts.json` 加号，下一次 Flush 会把内存两份整表写回去，金丝雀账号消失。
4. 管理台 02 页混着两个区域的号；03 页只展示主 Key，`CODEBUDDY_PROXY_API_KEYS` 绑区 Key 看不见也管不了。

### 改了什么

- **钉号自愈（[#23](https://github.com/wnddd839/buddy-proxy/issues/23)）**：禁用、删除、无凭据、site mismatch 都会 Forget 钉号并重选。池里还有别的号时，客户端拿到 200。空池仍报错，`cause=pool_state`（不是 `upstream_infra`）。
- **6004 冷却（[#22](https://github.com/wnddd839/buddy-proxy/issues/22)）**：解析错误文案里的 `will reset at`（无时区按 Asia/Shanghai，也认 RFC3339；生产 ChatError 的 `[region=…]` 信封也会先截掉）。写入 `cooldownUntil`，上限 48 小时。解析失败仍 2 分钟。看日志 `cooldown_source=error_text` 还是 `fixed_2m`。6004 没有进额度探测。
- **Flush 按 id 吸收磁盘新增（[#25](https://github.com/wnddd839/buddy-proxy/issues/25)）**：避免整表回写抹掉外部加号。同一 id 以内存热字段为准；Delete 仍直接写盘，不会把已删 id 救回来。双实例同时删/加仍可能打架。继续一进程一文件。
- **管理台（[#24](https://github.com/wnddd839/buddy-proxy/issues/24)）**：02 页只列出当前号池账号（另一区有号时空态提示去切区域，不说「请先 OAuth」）。03 页列出绑区 Key：预览、区域、复制、删除；可按 domestic/global 新建绑定 Key，写入 `CODEBUDDY_PROXY_API_KEYS` 并热更新。不删主 Key。

### 升级注意

覆盖旧二进制后重启。账号池不用迁移。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.4.9.5

---

## v0.4.9.4 · 2026-09-17 · API Key 绑区域 · 目录不再灌别名

### 感谢

- [@kouekikin24](https://github.com/kouekikin24) 提出 [#20](https://github.com/wnddd839/buddy-proxy/issues/20)：`cn:` / `global:` 别名把同一模型拆成 2–3 份，ZCode 下拉框从 22 项涨到 73 项。

### 解决了什么

v0.4.9.3 用模型名前缀表达区域，`GET /v1/models` 在两区都有号时额外返回 `cn:` / `global:` 副本。按模型名组织 UI 的客户端会把同一模型显示多次。多数客户端也没有自定义 `X-Site` 的入口。

### 改了什么

- **Key → 区域**：`CODEBUDDY_PROXY_API_KEYS=cbp_aaa:global,cbp_bbb:domestic`。一把 Key 绑定一个号池区域；换 Key 等于换区。未出现在这张表里的主 Key（`CODEBUDDY_PROXY_API_KEY`）行为不变。
- **干净目录**：`GET /v1/models` 只返回**当前请求区域**的无前缀模型 ID，不再注入 `cn:` / `global:` 别名。区域来源：`X-Site` > Key 绑定 > 进程默认 `CODEBUDDY_SITE`。
- **聊天选区**：`模型前缀 > X-Site > Key 绑定 > CODEBUDDY_SITE`。`cn:` / `global:` 前缀仍可打聊天，只是不再出现在模型列表里。
- 已配置 `CODEBUDDY_PROXY_API_KEYS` 时，启动不再额外生成一把主 Key。

### 升级注意

覆盖旧二进制后重启。若客户端曾把 `cn:deepseek-…` 写进模型列表，改回纯名字，并用两把 Key（或 `X-Site`）区分区域。单 Key 用户看到的目录会回到默认区域的一份干净列表。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.4.9.4

---

## v0.4.9.3 · 2026-09-16 · 按请求选区 · 上游就绪探测 · Markdown 标题

### 感谢

- [@kouekikin24](https://github.com/kouekikin24) 提出 [#17](https://github.com/wnddd839/buddy-proxy/issues/17)：一个进程同时服务国内 + 国际号池；[#18](https://github.com/wnddd839/buddy-proxy/issues/18)：`/health` 上游挂了仍绿灯。
- [@zeonseoi](https://github.com/zeonseoi) 提出 [#19](https://github.com/wnddd839/buddy-proxy/issues/19)：流式 Markdown 标题缺空格被当纯文本。

### 解决了什么

1. 同时持有国内号和国际号时，以前只能开两个进程、两份 `.env`。国际站 502 时国服其实是活的，单实例却用不上。
2. `/health` 只表示进程存活。上游 chat 后端 502/504 时监控仍绿灯。
3. GLM 等模型常输出 `##标题`（ATX 缺空格），再叠上 SSE 把 `\n` 和 `##` 拆成两片，客户端就把标题当纯文本。

### 改了什么

- **按请求选区**：`CODEBUDDY_SITE` 只是默认区域。模型前缀 `cn:` / `global:`（以及 `domestic:` / `intl:`）或请求头 `X-Site` 决定本轮号池；账号对象里本来就有 `site`。两区都有号时，`GET /v1/models` 额外返回带前缀别名。钉号 key 带 site，`cn:` 与 `global:` 并行互不抢 pin。
- **就绪探测**：`GET /readyz` 与 `GET /health?deep=1` 向 chat 端点发空 POST（无 token）：401 = 鉴权层可达，502/504 + HTML = 上游基础设施故障。结果按 `site|product` 缓存 20s，切 SITE / 产品立刻清空。`/readyz` 的 `ok` 是 anyOK；`upstream.probed` 在填完 Sites 后为 `true`。
- **错误归因**：上游 5xx 标 `cause: upstream_infra`；401 标 `account_blocked`；400 不再当成基础设施。有 `Retry-After` 时用 `errors.AsType` 从包装错误里取出并回写响应头。
- **Markdown ATX**：流式 `text_delta` 不再把单独的 `\n` Trim 掉；行首 `##`–`######` 后面若缺空格则补上。单个 `#`（`#include` / shebang / `#define`）不动。

### 升级注意

覆盖旧二进制后重启。账号池与 Key 不用改。不必再为两区域开第二个进程。监控请改看 `/readyz` 或 `/health?deep=1`，不要把 `/health` 当成上游可用性。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.4.9.3

---

## v0.4.9.2 · 2026-09-16 · 钉号切站自愈 · 流式 tool_calls index

### 感谢

- [@kouekikin24](https://github.com/kouekikin24) 提出 [#15](https://github.com/wnddd839/buddy-proxy/issues/15)：SITE 切换后旧会话钉号硬失败。
- [@kkl31415926](https://github.com/kkl31415926) 提出 [#16](https://github.com/wnddd839/buddy-proxy/issues/16)：流式 `tool_calls[].index` 缺失导致 Android Studio / OpenAI Java SDK 报错。

### 解决了什么

1. 长会话钉到某区域账号后，管理台切换 SITE，同一会话会立刻 `site mismatch`，且绕过换号自愈，直到 pin TTL。
2. 流式工具调用分片里 `index=0` 被 `omitempty` 丢掉，严格客户端解析失败；普通对话不受影响。

### 改了什么

- **钉号 × SITE**：`Select` 遇 `site mismatch` 时 Forget 钉号、清 AccountID 并重选当前区域账号。
- **流式 tool_calls**：拆出 `ToolCallDelta`，`index` 必填（含 `0`）；非流式 `message.tool_calls` 仍不含 index。
- **`stream_options.include_usage`**：缺省仍推送 usage 收尾 chunk；显式 `false` 时跳过。

### 升级注意

覆盖旧二进制后重启。账号池与 Key 不用改。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.4.9.2

---

## v0.4.9.1 · 2026-09-14 · 下游 system 折叠

### 感谢

- [@itaid](https://github.com/itaid) 提出 [#14](https://github.com/wnddd839/buddy-proxy/issues/14)：Claude Code 的 system 指纹触发上游 11128。
- [@zeonseoi](https://github.com/zeonseoi) 提出 [#13](https://github.com/wnddd839/buddy-proxy/issues/13)：Qoder CN 同类封装。

### 解决了什么

ZCode、Claude Code、Qoder 都是客户端把身份写进 `system`，上游当非法渠道打回 11128。以前按品牌逐句替换，每来一家改一次。

### 改了什么

- 客户端 `system` / `developer` 收成一条短 system，原文折进第一条 user；用户与工具结果原样透传。
- 不再为 ZCode / Claude Code 单独改字符串。Responses 协议仍未做。

### 升级注意

覆盖旧二进制后重启。客户端不用改配置。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.4.9.1

---

## v4.9 · 2026-09-14 · 控制台模型目录

### 感谢

- [@240xu](https://github.com/240xu) 提出 [#12](https://github.com/wnddd839/buddy-proxy/pull/12)：`GET /v1/models` 走 IDE 的 `/v3/config` 会列出点了就 11102 的模型，并漏掉 hy4-preview 等可对话模型。问题测对了；本版按仓库规范重写后收进发布（未直接合并该 PR）。
- [@zeonseoi](https://github.com/zeonseoi) 提出 [#13](https://github.com/wnddd839/buddy-proxy/issues/13)：Qoder CN 接入。本版管理台标明本代理是 Chat Completions 协议。

### 解决了什么

模型列表以前用 IDE 插件目录，和真正能打 `/v2/chat/completions` 的对不上：多出 codewise 一类、少了 hy4-preview / glm 等，也没有 `credits`。

### 改了什么

- **`GET /v1/models`**：优先拉 `/console/enterprises/personal/models`（CLI 头，国际站多 host 合并），CodeBuddy 产品仍用 IDE `/v3/config` 补 `reasoning`；失败回落 `/v3/config`。WorkBuddy 号不会把 token 打到 `copilot.tencent.com`。多 host 部分失败时，`Message` 带上非致命错误。
- 管理台接入页小字标明本代理是 **Chat Completions** 协议；`POST /v1/responses` 本版仍未实现，有鉴权的请求返回 400。

### 预告

**v5.0** 将支持 OpenAI Responses 协议：下游请求 `/v1/responses` 按 Responses 进出，请求 Chat 仍走 Chat；上游还是 CodeBuddy chat。本版先标明协议，不做适配。

### 升级注意

覆盖旧二进制后重启。账号池与 Key 不用改。客户端继续填 Chat Completions Base URL。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.9

---

## v4.8 · 2026-09-13 · API Key 固定路径 · 用量按账号/模型

### 感谢

- [@carter003](https://github.com/carter003) 提出 [#10](https://github.com/wnddd839/buddy-proxy/issues/10)：统计表要能看到账号，并按账号 / 模型筛选。
- [@carter003](https://github.com/carter003) 提出 [#11](https://github.com/wnddd839/buddy-proxy/issues/11)：hy3 缓存命中率几乎为 0，要分清是模型还是统计。

### 解决了什么

换文件夹启动、从压缩包双击、或进程里有空的 `CODEBUDDY_PROXY_API_KEY=` 时，每次都会生成新网关 Key，客户端仍拿旧 Key 就 401。用量页只有总命中率，hy3 和 DeepSeek 混在一起看不清。

### 改了什么

- **API Key 落盘**：无现成 `.env` 时写入 `~/.codebuddy/proxy.env`（与账号池同目录）。加载时空环境变量不再挡住文件里的 Key。当前目录已有 `.env` 时仍优先用它（开发方便）。
- **用量筛选**：Tab 05 可按账号、模型过滤明细与汇总；账号列优先显示用户名（有自定义标签则为 `标签 · 用户名`）。
- **按模型命中率**：同一时间窗按模型列出请求数 / Token / 缓存命中率，用来对比 hy3 与 DeepSeek。公式仍是「缓存 token ÷ prompt token」，代理不会替上游「补」不存在的 cache 字段。
- 不加 SQLite：明细仍约 400 条 JSON + 90 日按日汇总。

### 升级注意

覆盖旧二进制后重启。账号池与 `proxy-usage.json` 不用改。若客户端已配过 Key：把原来的 `CODEBUDDY_PROXY_API_KEY=cbp_...` 写进 `%USERPROFILE%\.codebuddy\proxy.env`（或启动目录已有的 `.env`），即可沿用旧 Key。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.8

---

## v4.7 · 2026-09-12 · 管理台用量明细与版本号

### 感谢

- 社区 [#9](https://github.com/wnddd839/buddy-proxy/issues/9)：管理台展示版本号、请求明细与 token / credit 统计。

### 改了什么

- **版本号**：顶栏与 `/health`、`/direct-admin/api/status` 展示构建版本（`make build VERSION=v4.7` 注入）。
- **Tab 05 · 用量与明细**：今日 / 7 日 / 30 日（历史不足 30 天时与 7 日同窗口）；表格含代理 request id、上游 `X-Conversation-Request-ID`、会话摘要、token / cache、上游 `usage.credit`、耗时与账号。
- **用量持久化**：`proxy-usage.json`（与账号池同目录，可 `CODEBUDDY_PROXY_USAGE_PATH`）；环形明细约 400 条 + 90 日按日汇总，重启保留。
- **Admin API**：`GET /direct-admin/api/usage`（分页、趋势 `series`、缓存命中率）。
- **上游追踪**：`RequestTrace` 从 protocol_direct 请求头回填；`ParseUsage` 解析单次 `credit`。

### 说明

- 客户端取消连接仍记为成功行（与原有 `stats` 一致），失败计数只含上游/网关错误。
- 本地 `go build` 未带 `VERSION=` 时显示 `dev`。
- **Breaking（仅 API）**：`GET /direct-admin/api/usage?range=process` 已移除；旧客户端若仍传 `process` 会按 `day` 处理（数据已落盘，不再提供「进程内全量」语义）。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.7

---

## v4.6 · 2026-09-12 · 同会话钉号，换号按额度拿最大

### 感谢

本版由社区 issue 推动。感谢：

- [@carter003](https://github.com/carter003) 提出 [#8](https://github.com/wnddd839/buddy-proxy/issues/8)：同一会话应钉在一个账号上，新会话再按剩余额度选号，才能吃到 prompt cache。
- [@tearslee](https://github.com/tearslee) 提出 [#7](https://github.com/wnddd839/buddy-proxy/issues/7)：经代理走 DSH/Codex 时缓存读取一直是 0。

### 解决了什么

多账号号池以前按轮询换号。同一段对话的工具轮、续写会打到不同账号，上游 prompt cache 对不齐，客户端看到的 `cache_read_input_tokens` 也经常是 0。WorkBuddy 真实命中写在 `prompt_tokens_details.cached_tokens` / `prompt_cache_hit_tokens` 上，顶层 `cache_read_input_tokens` 和 `cached_tokens` 即使命中也是 0。

### 改了什么

- **会话粘滞**：同一会话钉在第一次成功的账号；该号 429 / 额度耗尽时松钉再换。
- **新会话选号**：用缓存的剩余额度选最大者。缺失快照或超过 5 分钟的号才会并行探活（冷号池、中途新登录、只查过部分 Credits 都覆盖）；成功请求不再清掉这笔缓存。同会话续写不打 billing。
- **换号前探活**：对未冷却候选并行刷新额度（只打套餐接口，整批最多 2.5s，失败保留缓存），再拿剩余最大的号。
- **WorkBuddy usage**：按实测字段解析缓存命中，出站补齐 `prompt_tokens_details.cached_tokens`、`prompt_cache_hit_tokens`、`cache_read_input_tokens`。

### 升级注意

用新二进制覆盖后重启即可。配置与账号池格式不变。客户端无需改请求头；有 `X-Session-Id` / `prompt_cache_key` 时优先用，否则用 system + 首条 user 的哈希。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.6

---

## v4.5 · 2026-09-11 · 管理台可切换 CodeBuddy / WorkBuddy 上游

### 解决了什么

国际站聊天一直走 CodeBuddy CLI 头和 `www.codebuddy.ai`。WorkBuddy 没有 CLI 产品，真正的 IDE 指纹是 `User-Agent: VSCode/… WorkBuddy/…`，目录也不同（国际含 `hy4-preview` / `deepseek-v4.1-flash` / `gpt-6-astra`）。国内国际账号 token 共用，但之前没法在反代里一键切到 WorkBuddy。

### 改了什么

- 管理台号池旁增加 **CodeBuddy / WorkBuddy** 分段开关，交互与国内 / 国际号池相同。
- 进程级 `CODEBUDDY_PRODUCT`（默认 `codebuddy`），国内国际账号共用；切号池不会改产品。
- WorkBuddy：国际打 `www.workbuddy.ai`，国内打 `www.workbuddy.cn`，请求头为 VSCode + WorkBuddy UA。
- CodeBuddy：保持原来的 CLI 头与原域名。
- OAuth 仍走 CodeBuddy 门户，不用重新登录。
- Admin API：`POST /direct-admin/api/pool-product`，body `{"product":"workbuddy"}`。

### 升级注意

用新二进制覆盖后重启。默认仍是 CodeBuddy；要切 WorkBuddy 请打开管理台开关，或在 `.env` 里设 `CODEBUDDY_PRODUCT=workbuddy`。切完请刷新模型列表。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.5

---

## v4.4 · 2026-09-11 · 换号重试不再提前放弃剩余账号

### 感谢

本版修复由社区 issue 推动。感谢：

- [@carter003](https://github.com/carter003) 提出 [#6](https://github.com/wnddd839/buddy-proxy/issues/6)：换号重试把「累计次数」和「剩余账号数」直接比较，导致还有账号没试就提前终止。
- [@dyed-fanxing](https://github.com/dyed-fanxing) 提出 [#4](https://github.com/wnddd839/buddy-proxy/issues/4)：DeepSeek V4 Flash 在 ZCode 里 1M 上下文大约卡在 70%（已于 **v4.3** 修复）。

### 解决了什么

多账号号池里，第一个号返回 429 / 503 等可恢复错误后，可能直接报：

```text
CodeBuddy 请求重试深度超限（max=1）
```

下一个号根本没被请求。原始 429 / 503 也会被这条超限错误盖掉，排障更难。

### 根因

`RetryDepth` 是已经尝试过的次数，旧的 `completeRetryLimit(ExcludeIDs)` 却按**还没排除的剩余账号数**动态缩小。失败一次后两者反向变化，比较会提前成立。两个可用账号时：试完 A 再递归，限额变成 1，而深度已经是 1，B 就被跳过。

### 改了什么

- 已尝试账号只记在 `ExcludeIDs` 里，选号时跳过。
- `RetryDepth` 只跟固定上限 **16** 比较，防止无限递归。
- 号池试尽或撞到上限时，把最后一次真实上游错误返回给客户端，不再用「重试深度超限」覆盖 429 / 503。
- 补测试：A=429、B=成功 → 继续打 B 并成功；两个号都 429 → 返回原始 429。

### 升级注意

用新二进制覆盖旧文件后重启即可。配置与账号池格式不变。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.4

---

## v4.3 · 2026-09-10 · DeepSeek Flash 1M 上下文不再卡在 70%

### 解决了什么

ZCode 使用 DeepSeek V4 Flash（上游声明 1M 输入）时，上下文大约到 **70%** 就报超出长度；同样 1M 窗口的 GLM / HY4 正常。别的 CodeBuddy 反代能跑满 1M。这不是上游把窗口砍掉了，是我们发给客户端的**模型元数据**和请求体上限有问题。

### 根因

1. **思考关不掉，客户端预留约 30%。** 我们用 CLI 头拉 `/v3/config`。DeepSeek Flash（`deepseek-v4-flash` / `deepseek-v4.1-flash`）在 CLI 目录里是 `onlyReasoning: true` + `effort: high`，**没有** `canDisableThinking`。ZCode 把它当成思考模型且关不掉，按约 30% 预留思考预算：`1M × 0.7 ≈ 70%` 就报超窗。GLM / HY4 的 CLI 目录自带 `canDisableThinking: true`，所以不受影响。WorkBuddy / 不少其它反代用 VSCode 头，同一模型能拿到 `canDisableThinking` 和 `supportedEfforts`。
2. **JSON 体以前只读 8MiB。** 中文 + 工具定义的接近 1M 请求可能在代理侧被截断，表现成 Invalid JSON。其它 FastAPI 反代通常没有这么紧的上限。

v4.2 已经把 `max_output_tokens` / `limit.output` 透传出去（Flash 输出上限约 5 万），避免客户端把 1M 再按比例预留输出。但思考元数据缺失时，ZCode 仍会按「思考始终开启」预留 30%，所以 v4.2 之后这个问题还会在 Flash 上出现。

### 改了什么

- **补齐思考元数据：** 拉 CLI 模型列表后再用 VSCode 头打一次 IDE `/v3/config`，把 `canDisableThinking`、`supportedEfforts`、`defaultEffort` 合并进 CLI 目录（不覆盖 CLI 已有字段）。这些值会进入 `GET /v1/models` 的 `reasoning_config`、`variants.none`、`reasoning_options` 的 toggle，以及 `GET /v1/model/info` 的 `supports_none_reasoning_effort`。
- **CLI 独有的旧 Flash：** IDE 目录可能没有 `deepseek-v4-flash`。只要该模型已有 `reasoning` 对象但缺 `canDisableThinking`，代理会补 `true`（上游接受 `thinking: disabled`）。
- **请求体上限 8MiB → 64MiB。** `POST /v1/chat/completions` 超限返回 **413**，错误信息明确说明是 body 超过 64MB，而不再变成含糊的 Invalid JSON。

### 升级注意

1. 用新二进制覆盖旧文件后重启。配置与账号池格式不变。
2. 让 ZCode **重新拉模型列表**（管理台「刷新模型」，或 `GET /v1/models?fresh=1`）。代理列表默认缓存 60 秒，客户端也可能自己缓存。
3. 列表里应出现可关闭思考（`variants.none` / `reasoning_config.canDisableThinking`）。若 ZCode 仍把思考开在 high，窗口照样会被思考占用，这是正常的；只是不应再被错误地锁死在 70%。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.3

---

## v4.2 · 2026-09-10 · 透传上游上下文长度

### 模型列表

- `GET /v1/models` 透传上游 `maxInputTokens` / `maxAllowedSize` / `maxOutputTokens`，映射为 `context_length`、`max_input_tokens`、`max_output_tokens` 与 `limit.{context,output}`。
- `GET /v1/model/info` 同步带上 LiteLLM 的 `max_input_tokens`、`max_output_tokens`、`max_tokens`（输出上限）。
- 管理台模型 JSON 同样保留这三项原始字段，方便核对。

### Release 资产

- 不再发布冗余的 `codebuddy-proxy-windows-amd64.exe`：它与 `codebuddy-proxy-windows-x64.exe` 内容完全相同。Windows 64 位请下载 **`codebuddy-proxy-windows-x64.exe`**。
- 历史版本（≤ v4.1）仍保留该旧名，使用 v4.2 请改用它名字。

---

## v4.1 · 2026-09-10 · 管理台每日签到

### 管理台

- 首页增加「每日签到」：一键为**当前激活号池**里全部已启用账号领取每日积分。
- 国内站约 100 积分/天，连续第 7 天可达 1000；国际站若上游没有活动会提示并跳过。
- 单账号总计 20 秒，整批最多 5 分钟；超时还没签到的账号记为跳过，批次仍算失败。
- Admin API：`POST /direct-admin/api/codebuddy/checkin`（可传 `{"site":"domestic"}`，不传则跟随当前号池）。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.1

---

## v4.0 · 2026-09-09 · 号池配额冷却与 Go 1.26 现代化

### 号池 / 计费

- **配额感知选号**：缓存上游 billing 配额到账号；配额耗尽时在冷却窗口内跳过该账号，避免无效轮询。
- **配额错误探测**：上游返回配额类错误时主动拉取 billing usage，用 `resetAt` 对齐账号 `cooldownUntil`。
- **重试深度**：`completeRetryLimit` 随当前区域活跃账号数缩放（上限 16），多账号代理下减少过早放弃。
- **管理台**：账号卡片展示配额耗尽与恢复时间（`quotaExhausted` / `quotaResetAt`）。

### 工程

- Go 1.26 现代化：`new(expr)`、`sync.OnceValue`（billing 时区）、内建 `min`/`max`、`slices.Contains`、`t.Context()`、`QuotaState` 字段 `omitzero`。
- 删除未使用的 `gateway.Service.ApplyQuotaFromUsage` / `SyncAccountQuota`，server 层直接编排 `QuotaStateFromUsage` + `Pool.ApplyQuotaState`。
- 补 `QuotaState` JSON `omitzero` 表驱动测试，锁定 admin usage API 的 `quota` 字段序列化行为。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v4.0

---

## v0.3.10 · 2026-09-05 · 上游 11128 排障与小规模适配

### 根因

- ZCode agent 每次请求在 `system` 中注入 `System Context` 块（含 `Main branch (you will usually use this for PRs): <branch>`），腾讯上游 `copilot.tencent.com` 将该整串判为非官方 CLI 通道，返回 `400 + 11128 Illegal API invocation from an unapproved channel`。经二分验证：该三件套（`Main branch` + 括号注解 + 冒号）齐备即触发，缺任一件即放行；git 状态文本本身、`role=developer`、工具数、`thinking`、`max_completion_tokens` 均已证伪。

### 排障

- 上游非 2xx / 流中 `upstream_error` 时进程 WARN 日志 `codebuddy upstream failure` 输出脱敏请求指纹（role 序列 / 工具名 / thinking / reasoning / 单消息 200 字预览，不含 token 与完整 prompt），`docs/operations/runbook.md` 同步。
- `gateway.New` 向 provider 注入进程 logger，避免与 `slog.Default()` 错配。

### 适配

- `system` 消息去除 ` (you will usually use this for PRs)` 括号注解（保留分支名，`Main branch: <branch>`），用户原文与工具结果原样透传。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.10

---

## v0.3.9 · 2026-09-03 · 管理台章节切页

### 管理台

- **Editorial 四章节切页**：概览与监控 / 账号池与授权 / 客户端接入 / 模型与快照，避免单页堆叠。
- URL hash 联动：`#codebuddy` → 账号池与授权；`#client-config` → 客户端接入（OAuth 返回路径可用）。
- 概览说明与号池冷却语义对齐（429 → 2min，111xx → 5min，全冷却降级选最早恢复者）。
- DOM id / JS API / 后端协议仍零变更。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.9

---

## v0.3.8 · 2026-09-03 · Editorial 视觉改版

### 视觉与排版

- **Editorial 杂志设计系统落地**：管理台（`direct-admin`）、OAuth 回调落地页（`LaunchPage`）与 GitHub Pages 产品页全面采用暖奶油 `#F9F8F6` + 软黑 `#1C1C1C` + 单色透明度层级，移除全部过时彩色光晕、噪点层、Canvas 氛围层与 Web Font CDN 依赖。
- **Logo 单色化**：`docs/logo.svg` 重写为印刷风格纯单色线标（折线汇入、水平出线），与全站 Editorial 视觉语言一致。
- **设计规格**：`design/` 目录改为 Editorial 唯一源；旧深色仪器风 / 粒子环境层规格作废。
- **DOM 契约保持**：管理台 id / JS 行为 / 后端 API / 账号池协议零回归；仅展示层变更。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.8

---

## v0.3.7 · 2026-08-31 · 号池冷却与规范落地

### 号池冷却

- 上游失败写入账号 `cooldownUntil`（11140/11128/11101/11102 → 5min，429 → 2min，502/503/504 → 30s），冷却期内不参与轮询。
- **全冷却降级**：同区域全部账号冷却时，选 `cooldownUntil` 最小者继续服务（debug 日志 `pool select bypassed cooldown`），避免整体不可用。
- **11140** 不再触发换号重试（策略错误换号无意义）。

### OAuth / 账号

- **Upsert 去重**改为 `(userId + site)`：国内/国际 OAuth 可并存。若旧版已合并为单账号，升级后需对缺失区域 **重新 OAuth**（不会自动拆分）。

### 路由与文档

- 补注册 **`GET /model/info`**（与 `/v1/model/info` 等价，OpenCode discovery 配置可用 `/model/info`）。
- `docs/api/http.md` · runbook WARN 级别 · architecture 失败处理表同步。

### 工程规范

- `slices.Contains`、`new(loggedIn)`；`.githooks/pre-commit`（gofmt 检查 + 受影响包测试，不自动改暂存）。
- Pi：`.agents/pi-system-prompt-go.md` + skill `go-codebuddy-modern`。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.7

---

## v0.3.6 · 2026-08-31 · OpenCode / 号池 / 国际模型列表

### OpenCode 思考档位透传

- **根因**：OpenCode `@ai-sdk/openai-compatible` 需要 models.dev 形态字段（`reasoning: true` 布尔、`reasoning_options`、`variants`），此前 `/v1/models` 把上游 `reasoning` 对象直接透出，客户端无法识别思考档位 UI。
- **`GET /v1/models` 扩展**：支持思考的模型返回 `reasoning: true`、`reasoning_config`（上游元数据）、`reasoning_options`、`interleaved`、`variants`（按 `supportedEfforts` 生成，如 `glm-5.3-flash` 为 `low/high/max`）。
- **`GET /v1/model/info`**：LiteLLM 格式元数据，供 `opencode-models-discovery` 配置 `modelInfoFormat: "litellm"` 自动注入思考档位（provider 级一次配置，无需 per-model 手配）。
- **管理台**：不增加「复制 opencode.json」入口；透传 + discovery 插件即可。

### 号池 failover

- **429 / 502 / 503 / 504 / rate limit** 等可恢复上游故障：标记当前账号 `failedRequests` + `lastError`，自动换下一个号重试（最多 3 层，轮询选号 + `ExcludeIDs` 跳过已试账号）。
- **仍不换号**：`11128`（渠道限制）、`11101` / `11102`（请求/模型形态）、`401`/`403`（先 OAuth refresh 同一账号）。

### 国际站模型列表（hy4 缺失）

- **根因**：国际号池只打 `www.codebuddy.ai/v3/config`（约 35 个模型，含 Gemini/GPT，**无 hy4**）；`copilot.tencent.com/v3/config` 用同一国际 token 可读且含 `hy4-preview` 等。
- **修复**：国际站合并两个 `/v3/config` 源（去重合并）；国内站仍只走 `copilot.tencent.com`。聊天仍按账号区域走 `codebuddy.ai` / `copilot.tencent.com` 对应 chat 端点。

### 二进制启动体验

- 启动时输出简短中文提示，**引导打开管理台**完成 OAuth 与客户端接入配置。
- 默认日志级别 `warn`（排障设 `CODEBUDDY_PROXY_LOG_LEVEL=info|debug`）；**不再在日志中打印明文 API Key**。
- 号池切换日志降为 debug。

### 工具

- `go-codebuddy/scripts/probe-v3-models.js`：对比各上游 `/v3/config` 模型列表（排障用）。

### Release 资产命名

- **Windows 64 位请下载 `codebuddy-proxy-windows-x64.exe`**（与 `windows-amd64.exe` 相同，后者为兼容旧名）。
- 勿在 Windows PC 上下载 `darwin-arm64` / `darwin-amd64`（macOS 专用）。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.6

---

## v0.3.5 · 2026-08-31 · 思考档位透传

- **Chat 入站**：解析 `reasoning_effort` / `reasoningEffort` / `reasoning` / `thinking`，写入上游 body。
- **上游对齐**：实测仅 `reasoning.effort` 触发 `reasoning_content`；网关将 `reasoning_effort` 映射为 `reasoning: { effort }`（同时保留 `reasoning_effort` 兼容字段）。
- **模型列表**：`/v1/models` 透传 `supportsReasoning` / `onlyReasoning` / `reasoning`（含 `supportedEfforts`、`defaultEffort`）。
- **响应**：流式 delta 与 non-stream `message.reasoning_content` 回传思考内容；无思考时 `omitempty` 零回归。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.5

---

## v0.3.4 · 2026-08-30 · 出站 cache 字段别名补齐

- **问题**：管理台能看到 `totalCachedTokens`，但 CCSwitch 等下游缓存率仍极低。
- **核实**：流式收尾 `usage` chunk（空 choices）本身已在发送；CodeBuddy 上游多用 DeepSeek 风格 `prompt_cache_*` 字段。
- **修复**：`UsageFromProvider` 在命中时同时写出 `prompt_tokens_details.cached_tokens` + `prompt_cache_hit_tokens` + `cache_read_input_tokens`，并推导 `prompt_cache_miss_tokens`；`ParseUsage` 兼容 `cached_tokens` / `input_tokens_details`。
- **流式**：usage chunk 写出后显式 `Flush()`，降低下游提前断开丢统计的概率。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.4

---

## v0.3.3 · 2026-08-29 · 回滚出站混合序列化（热修复）

- **回滚**：删除 `MarshalStreamChunk` / `SSEMarshaler` 手写骨架路径，出站 `StreamChunk` 恢复 `json.Marshal`。
- **原因**：typed struct 的 `json.Marshal` 已是 **2 allocs / ~288B**；混合路径 **9 allocs / ~552B**，实测为负优化（上轮基线误用 `map[string]any`）。
- **保留**：v0.3.1 SSE 缓冲聚合、v0.3.0 上游 typed 解析、中文 token 估算等有效优化不受影响。

下载：https://github.com/wnddd839/buddy-proxy/releases/tag/v0.3.3

---
