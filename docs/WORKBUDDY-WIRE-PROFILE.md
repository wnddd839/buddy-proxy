# WorkBuddy CLI WireProfile（CN/GL）协议契约

> 任务：team task-27（Phase 2 前置只读研究）。目标：为 buddy-proxy 的 `WireProfile=workbuddy-cli`（CN/GL）制定可直接实现的请求头/体契约。
> 仓库：`/home/dsh/artifacts-local/buddy-proxy-work`。约束：只读研究；仅新增本文档；不改生产源码/测试/配置；不提交。
> 基线日期：2026-12-28（America/Los_Angeles）。版本会随官方更新漂移，实施前与上线前按 §8 复核。

## 0. 结论摘要（先看这一节）

1. **当前 `provider/client.go` 是混合且过期的身份**：WorkBuddy 对话分支实际发 `User-Agent: VSCode/1.119.0 WorkBuddy/4.9.29177644`、`X-IDE-Name/Type: VSCode`、`X-IDE-Version: 1.119.0`、`X-Product-Version: 4.9.29177644`、`X-Env-ID: production`（`internal/provider/client.go:761-768`），同时其它链路分别用 `CLI/2.117.2 CodeBuddy/2.117.2`（`models.go:558-561`）、`WorkBuddy/5.13.4`（仅 GL 目录覆盖，`models.go:569-587`）、`CLI/1.0.8 CodeBuddy/1.0.8`（`oauth.go:344/371/396`）、`WorkBuddy/5.8.3`（`billing/growth.go:26`）。这不是官方任何单一客户端形态。
2. **目标客户端基线（2026-12-26/28 官方稳定包）**：CN 桌面端 `5.13.2` + 内置 CLI `2.185.0`；GL 桌面端 `5.13.4` + 内置 CLI `2.185.0`。CN 5.14.1 灰度包（CLI 2.191.1）已有但非全量，本契约不采用。
3. **两区对话 UA（真实抓包确认）**：CN `WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0`；GL `WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0`（注意第二段也是 `WorkBuddy`，不是 `workbuddy-ai`；见 §1 证据冲突说明）。RPC/后台族 GL 才是 `workbuddy-ai/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0`。
4. **主对话完整头集以 2026-12-25 真机抓包（CN 5.13.2 / GL 5.13.4，Windows x64）为准**，共 47 个（含 Host/Connection/Content-Length/Content-Encoding）。核心新增：`X-Agent-Type: main`、`X-Agent-Runtime: local-agent`、`X-Agent-Core: agent-cli`、`X-Agent-Purpose: conversation`、`X-Feature-Module: local-task`、`X-Client-{Version,Platform,Product}`、`X-Private-Data`、`X-Auth-Method: bearer`、`X-Userinfo`、7 个 `x-stainless-*`、`X-Root-Request-ID`、W3C `traceparent`/`b3`/`X-B3-*`/`baggage`。
5. **5.13.x 对话不再发送** `X-Requested-With`、`X-CodeBuddy-Request`、`acp-connection-id`、`Origin`、`Referer`、`Accept-Language`、`X-Product-Version`、`X-Env-ID`。其中 `X-Requested-With: XMLHttpRequest` 仍用于 `/v3/config`（RPC 族），不要混用。
6. **`X-Feature-Module`**：主对话为 `local-task`（真机抓包）；只有辅助/标题链为空串。此前 yreidev 文档写「默认空值」已由其 2026-12-28 beta.15 与 workbuddy2api 真机抓包修正为主对话 `local-task`。
7. **`x-stainless-*` 数量有分歧**：真机抓包是 7 个（无 `x-stainless-timeout`）；yreidev 静态解包与 magpie 认为有第 8 个 `X-Stainless-Timeout: 1200`。本契约默认按抓包发 7 个，保留可选开关发送第 8 个（风险低）。
8. **`X-Private-Data`**：官方 CN 个人号默认发 `false`（模型优化默认开），GL 个人号与企业号发 `true`。本契约建议默认发 `true`（隐私优先，且是官方用户关闭优化时的合法状态；yreidev 生产已验证两域 200），并提供 `private_data_mode=official`（CN 个人 false / GL 个人 true / 企业 true）与按账号覆盖。
9. **请求体必须补官方字段**：`cache_retention: "long"`、有思考档位时 `reasoning_summary: "auto"`、`extra_vars.harnessMetadata`（JSON 字符串）、`extra_vars.initiator`、`extra_vars.interactionType: "prompt"`；GL 用户发言额外可带 `extra_vars.growthEvent`（**默认关闭**，显式开启后才发）；CN 不带 growthEvent。官方不自动发送 `prompt_cache_key`（缺省不补；若要透传客户端显式值必须按账号隔离）。官方默认对非空 POST 正文 gzip（`Content-Encoding: gzip`），线上已实测接受。
10. **ID 形状**：`X-Conversation-ID` 是 36 字符带连字符 UUID（5.13.x 抓包为 v4；内置 CLI 新会话为 v7，两种形状官方都出现，网关建议用 v7 并接受入站 v4/v7）；`X-Conversation-Request-ID`、`X-Conversation-Message-ID`、`X-Request-ID`、`X-Root-Request-ID` 是 32 位小写 hex（UUIDv7 去连字符，前 48 位是毫秒时间戳）；`X-Request-ID == X-Conversation-Message-ID`；消息 ID 每次模型调用新生成、重试复用；轮次 ID 同一次用户发言的工具续步与同号重试不变；换账号必须全部重新生成。
11. **每账号隔离是硬规则**：换到不同 `X-User-Id` 时禁止复用上一账号的 `X-Conversation-ID`、`X-Conversation-Request-ID`、`X-Conversation-Message-ID`、`X-Request-ID`、`X-Root-Request-ID`、`X-Trace-ID`、`traceparent`、`b3`、`baggage`、`harnessMetadata.contextWindowId` 与 `previous.conversationMessageId`。
12. **传输层现状**：官方 WorkBuddy CLI/Electron Node 使用 HTTP/1.1（ALPN `http/1.1`）；我们 Go 传输 `ForceAttemptHTTP2: true`（`internal/provider/client.go:103-116`）会与同时支持 h2/h1 的上游协商 HTTP/2。2026-12-28 本机通过代理实测 `www.workbuddy.cn` 与 `www.workbuddy.ai` 的 `/v3/config` 在 `--http2` 与 `--http1.1` 下都返回 200。当前无证据表明上游按 TLS/h2 指纹拦截，故列为 Phase 3 触发项（§6）。

## 1. 版本、UA 与身份基准

### 1.1 两区版本/UA 表

| 项 | CN（`www.workbuddy.cn`） | GL（`www.workbuddy.ai`） | 证据 |
|---|---|---|---|
| 桌面端稳定版 | `5.13.2`（更新接口全量稳定 `5.13.2.46730741`） | `5.13.4`（`5.13.4.47406245`） | [静态解包] yreidev `docs/official-client.md:5-37`（2026-12-26 查更新接口 + 解包） |
| 内置 CLI | `2.185.0` | `2.185.0` | 同上；workbuddy2api `headers.go:10-45`（2026-12-25 解包本机 Windows 安装目录） |
| `applicationName` | `WorkBuddy` | `workbuddy-ai` | 同上 |
| 对话 UA（`/v2/chat/completions`） | `WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0` | `WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0` | [实测-抓包] `workbuddy2api-panel/internal/upstream/testdata/official_chat_head.txt` / `official_gl_chat_head.txt`（2026-12-25, Windows x64） |
| RPC/后台 UA（`/v3/config`、刷新、上报等） | `WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0` | `workbuddy-ai/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0` | [实测-抓包] `official_v3config_head.txt`（CN）、`official_gl_refresh_head.txt` / `official_gl_report_head.txt`；[同类] yreidev `headers.go` `defaultDaemonUA` |
| `X-IDE-Version` / `X-Client-Version` | `5.13.2` | `5.13.4` | 抓包 |
| `X-Client-Product` | `WorkBuddy` | `workbuddy-ai` | 抓包（聊天双方 `X-Client-Product` 按 realm 分叉） |
| `X-Domain`（对话） | `www.workbuddy.cn` | `www.workbuddy.ai` | 抓包 |
| 灰度包 | `5.14.1.47406142` / CLI `2.191.1`（灰度，未全量） | 5.14.x 国际包未确认 | yreidev `docs/official-client.md:23-27` |

**GL 对话 UA 的冲突与裁决**：yreidev 2026-12-26 静态解包认为 GL 对话 UA 第二段是 `workbuddy-ai`（`WorkBuddy/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0`），并明确标注「未经国际版 5.13.4 真机抓包确认」；magpie README 记录 GL 5.12.5 为 `WorkBuddy/5.12.5 workbuddy-ai/5.12.5 CLI/2.181.0`（来自安装器）；但 workbuddy2api 2026-12-25 真机抓包两条 GL 5.13.4 `/v2/chat/completions` 实测均为 `WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0`，且其 `gl_contract_test.go` 将此钉为黄金值。裁决：**对话 UA 以真机抓包为准（第二段 `WorkBuddy`）**；RPC/后台族仍按 `workbuddy-ai`；版本与品牌段做成可配置项，官方升级后按 §8 重抓。

**平台画像**：WireProfile 需要一个平台子坐标，因为 `X-Client-Platform`、`x-stainless-os/arch`、登录设备头、上报 event 的 OS 字段必须同源自洽。本契约定义：

| 平台画像 | `X-Client-Platform` | `x-stainless-os` | `x-stainless-arch` | 证据 |
|---|---|---|---|---|
| `macos-arm64`（默认建议） | `macos` | `MacOS` | `arm64` | [静态解包] yreidev `headers.go:36-49`、`injectSDKHeaders`；[同类] macOS 安装包为主要对照包 |
| `windows-x64` | `windows` | `Windows` | `x64` | [实测-抓包] workbuddy2api 2026-12-25 夹具（唯一全量真机抓包平台） |

两域抓包与 yreidev 均确认运行时为 Electron `37.10.3`、Node `v22.21.1`、OpenAI Node SDK `7.39.0`；`x-stainless-package-version: 7.39.0`、`x-stainless-runtime-version: v22.21.1` 两平台相同。默认画像选 macOS 的原因：与 yreidev 现行生产配置及后续设备身份（`X-Device-Name: MacBook%20Pro`、`macos/15.6`）同源，且 macOS 官方包没有打包图灵盾原生库（不会强制依赖 `X-Device-Token`）；若要求与唯一真机抓包逐值一致，把平台画像切到 `windows-x64` 即可。

### 1.2 证据等级与参考源

- `[实测-抓包]`：官方 Windows 桌面端 2026-12-25 真实抓包，经 workbuddy2api-panel MIT 仓库脱敏保存为 `testdata/official_*_head.txt`（CN 5.13.2 / GL 5.13.4；含 chat / report / busy / refresh / v3config）。这是目前唯一全量逐头、含顺序与大小写的线上真机证据。
- `[实测-线上]`：yreidev 文档记录 2026-12-28 用真实 CN/GL 个人号对 5.13.x 头集、`X-Device-Token`、`harnessMetadata`、`cache_retention: "long"` 等的在线回归（均 200）。
- `[静态解包]`：yreidev 对 mac 安装包（5.13.2 / 5.13.4，及 5.14.1 灰度）逐项解包的结果；workbuddy2api 对 Windows 安装包的核对。
- `[同类实现]`：magpie-community/plugins 的 WorkBuddy 插件（MIT，index.mjs / growth.test.mjs / report.test.mjs）；dsh-connect-workbuddy 5.40.2（MIT，设置/文档/审核视图）；Agent2Providers（`/tmp/wb-peer/a2p_contract.rs`）。
- `[本机实测]`：本次对 `www.workbuddy.cn` / `www.workbuddy.ai` 的 HTTP 协议探测（§6）。
- `[未核实]`：无真机抓包或仅静态推断的条目，均在正文标注。

**参考文件/链接**：
- yreidev/workbuddy2api-panel（AGPL-3.0-only，仅参考不复制）：`/tmp/yreidev-panel/docs/official-client.md`、`docs/device-token.md`、`docs/upstream-req-hpack-alignment.md`、`internal/upstream/headers.go`、`official_body.go`、`workbuddy_wire.go`、`internal/session/{harness,convids,ids,isolate}.go`；上游 https://github.com/yreidev/workbuddy2api-panel 。
- magpie-community/plugins（MIT）：`/tmp/magpie-plugins/packages/workbuddy/README.md`、`index.mjs`、`growth.test.mjs`、`report.test.mjs`、`private-data.test.mjs`、`conversation.test.mjs`；上游 https://github.com/magpie-community/plugins/tree/main/packages/workbuddy 。
- misakano7545/workbuddy2api-panel（MIT，fork 自 Sliverkiss / linguo2625469）：`/tmp/workbuddy2api-panel/internal/upstream/headers.go`、`payload_extras.go`、`official_fixture_test.go`、`headorder.go`、`testdata/official_*_head.txt`；上游 https://github.com/misakano7545/workbuddy2api-panel 。
- dsh-connect-workbuddy 5.40.2（MIT）：`/home/dsh/.dsh/profiles/web/node_modules/dsh-connect-workbuddy`（含 `CHANGELOG.md` 中对 5.x 头的实测记录与 `wireProfile: conservative|balanced` 旧语义；其 `balanced` 不是本任务的 `workbuddy-cli`）。
- 官方安装包链接（yreidev 文档引用，未在本机重新下载）：CN 5.13.2 `https://download.codebuddy.cn/workbuddy/saas/darwin-arm64/WorkBuddy-darwin-arm64-5.13.2.46730741-396a5079.zip`；GL 5.13.4 `https://download.codebuddy.ai/workbuddy/saas/darwin-arm64/WorkBuddy-darwin-arm64-5.13.4.47406245-82cc282b.zip`。


## 2. 主对话请求头契约（WireProfile=workbuddy-cli）

本节默认请求为 `POST {base}/v2/chat/completions`，`product=workbuddy`，平台画像 `macos-arm64`（`windows-x64` 仅替换表中标注的三处平台值）。请求为 JSON body，非空 POST 默认 gzip。

### 2.1 必须/条件发送的头

| 头名（线上一律此拼写/大小写） | CN 值 | GL 值 | 发送条件与说明 | 证据 |
|---|---|---|---|---|
| `Accept` | `application/json` | 同左 | 始终。**不要**发 `application/json, text/event-stream`（旧实现自造） | [实测-抓包] |
| `Content-Type` | `application/json` | 同左 | 始终 | 抓包 |
| `Content-Encoding` | `gzip` | 同左 | 默认对非空 POST body 启用；失败回退明文（§3.5） | 抓包 `Content-Encoding: gzip`；[实测-线上] yreidev 2026-12-28 两域 200 |
| `Content-Length` | 压缩后字节数 | 同左 | 由传输层计算 | 抓包 |
| `Authorization` | `Bearer <accessToken>` | 同左 | 始终（永远不落日志/回显） | 抓包 |
| `x-stainless-arch` | `arm64`（Win `x64`） | 同左 | 始终（小写头名） | 抓包；平台画像 |
| `x-stainless-lang` | `js` | 同左 | 始终 | 抓包 |
| `x-stainless-os` | `MacOS`（Win `Windows`） | 同左 | 始终 | 抓包；平台画像 |
| `x-stainless-package-version` | `7.39.0` | 同左 | 始终 | 抓包；yreidev 静态解包 |
| `x-stainless-retry-count` | `0` | 同左 | 始终（桌面端 maxRetries=0） | 抓包 |
| `x-stainless-runtime` | `node` | 同左 | 始终 | 抓包 |
| `x-stainless-runtime-version` | `v22.21.1` | 同左 | 始终（Electron 37.10.3 内置 Node） | 抓包 |
| `X-Stainless-Timeout`（可选第 8 个） | `1200` | 同左 | **默认不发**（真机抓包无此头）；可配置发送；yreidev/magpie 发，风险低 | [证据冲突] 抓包 vs yreidev `headers.go:36-49` |
| `X-Conversation-ID` | 36 位带连字符 UUID | 同左 | 会话级稳定；同账号同会话不变；换账号必须换新值（§4） | 抓包；yreidev；magpie |
| `X-Conversation-Request-ID` | 32 位小写 hex（UUIDv7 去连字符） | 同左 | 轮次级；一次用户发言开新轮，工具续步/同号重试复用 | 抓包；yreidev；workbuddy2api |
| `X-Conversation-Message-ID` | 32 位小写 hex | 同左 | 消息级；每次模型调用新生成；重试复用旧值 | 抓包 |
| `X-Request-ID` | 与 `X-Conversation-Message-ID` 同值 | 同左 | 始终，等于消息 ID（不是另一个随机值） | 抓包 |
| `X-Root-Request-ID` | 32 位小写 hex | 同左 | 与 `X-Conversation-Request-ID` 同值（Phase 2 简化）；官方语义为会话根，首轮相等，后续可能保持首轮值（未核实） | 抓包；workbuddy2api `headers.go:788-792` |
| `X-Agent-Intent` | `craft` | 同左 | 始终（普通对话） | 抓包 |
| `X-Agent-Runtime` | `local-agent` | 同左 | 始终（2.165.0+） | 抓包 |
| `X-Agent-Type` | `main` | 同左 | 主对话始终 `main`；辅助链为 `auxiliary`（本网关主路径无） | 抓包 |
| `X-Agent-Core` | `agent-cli` | 同左 | 始终（CLI 2.185.0+） | 抓包 |
| `X-Agent-Purpose` | `conversation` | 同左 | 主对话始终 `conversation`；辅助链 `conversation_topic` | 抓包 |
| `X-Feature-Module` | `local-task` | 同左 | 主对话 `local-task`；辅助链为空串（值存在但为空） | 抓包；yreidev beta.15；workbuddy2api |
| `X-IDE-Name` | `WorkBuddy` | 同左 | 始终；**不是** `CLI`/`VSCode` | 抓包 |
| `X-IDE-Type` | `WorkBuddy` | 同左 | 始终 | 抓包 |
| `X-IDE-Version` | `5.13.2` | `5.13.4` | 始终 | 抓包 |
| `X-Client-Version` | `5.13.2` | `5.13.4` | 始终（5.11.3/5.11.4+） | 抓包 |
| `X-Client-Platform` | `macos`（Win `windows`） | 同左 | 始终 | 抓包；平台画像 |
| `X-Client-Product` | `WorkBuddy` | `workbuddy-ai` | 始终 | 抓包 |
| `X-Private-Data` | 默认 `true`（官方默认 `false`） | 默认 `true`（官方默认 `true`） | 企业号始终 `true`；官方 CN 个人默认 `false`；本契约默认 `true`，可配 `private_data_mode=true|false|official` 与按账号覆盖 | 抓包（CN false / GL true）；yreidev `privateDataValue` |
| `X-Domain` | `www.workbuddy.cn` | `www.workbuddy.ai` | 始终；用账号登录域（workbuddy 域）；不要用 `copilot.tencent.com`/`www.codebuddy.*` | 抓包 |
| `X-User-Id` | 账号 `uid`（UUID 36） | 同左 | 有 uid 时始终；**缺失时不要填 `anonymous`**（见 §2.2 与 API key 变体） | 抓包；[本仓库] `client.go:755` |
| `X-Auth-Method` | `bearer` | 同左 | 5.13.x 起个人号也发；企业号同值 | 抓包；workbuddy2api `fingerprint_test.go:105-160` |
| `X-Userinfo` | `base64(JSON)` | 同左 | 见 §2.2；个人号不含 `owner_uin`，企业号含 `owner_uin=enterpriseId` | 抓包（个人）；企业为[同类实现] |
| `X-Product` | `SaaS` | 同左 | 始终（不是 `WorkBuddy`） | 抓包 |
| `X-Enterprise-Id` | 无（个人号不发） | 同左 | 仅企业号；与 `X-Tenant-Id` 同值，和 `X-User-Id` 三件套同发 | [同类] dsh-connect-workbuddy/yreidev；本仓库已有 |
| `X-Tenant-Id` | 无 | 同左 | 仅企业号，值同 `X-Enterprise-Id` | 同上 |
| `X-Department-Info` | 无 | 同左 | 仅企业号且 `departmentFullName` 非空；原文发送 | 同上 |
| `X-Device-Token` | 可选真实令牌 | 同左 | 仅当配置/取得了外部真实令牌时发送；未配置则省略该头；**永不伪造** `X-Device-Token-Error` | 抓包（含真实令牌）；[同类] yreidev `docs/device-token.md`；§5 |
| `User-Agent` | `WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0` | `WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0` | 始终；对话族专用 UA | 抓包 |
| `baggage` | 8 段（见下） | 同左 | 始终（5.13.x）；`client_send_time` 同轮重试/换号前保持一致，换号重新计 | 抓包；yreidev 2026-12-28 在线通过 |
| `traceparent` | `00-<trace>-<span>-01` | 同左 | 始终 | 抓包 |
| `b3` | `<trace>-<span>-1-<parent>` | 同左 | 始终（4 段含 parent） | 抓包 |
| `X-B3-TraceId` / `X-Trace-ID` | `<trace>`（32 hex） | 同左 | 始终，二者同值 | 抓包 |
| `X-B3-ParentSpanId` | `<parent>`（16 hex） | 同左 | 始终；同会话稳定 | 抓包；workbuddy2api `headers.go:360-385` |
| `X-B3-SpanId` | `<span>`（16 hex） | 同左 | 每次模型调用新随机值 | 抓包 |
| `X-B3-Sampled` | `1` | 同左 | 始终 | 抓包 |
| `Host` / `Connection` | 目标主机 / `keep-alive` | 同左 | 传输层 | 抓包 |

`baggage` 固定 8 段、顺序固定（2026-12-25 抓包逐字）：

```text
buddyId=,buddyName=,workbuddy.prompt_request_id=<trace>,workbuddy.client_send_time=<unix_ms>,codebuddy.session_id=<X-Conversation-ID>,workbuddy.client_platform=pc,codebuddy.conversation_request_id=<X-Conversation-Request-ID>,x-agent-intent=craft
```

- `workbuddy.prompt_request_id` = 本次 `X-Trace-ID`；`workbuddy.client_send_time` = 发送时刻 Unix 毫秒（同号同轮重试复用，换号后随新号会话/轮次重算；yreidev 记录 `prompt_request_id` 校验为 `/^[0-9a-f]{32}$/`）。
- W3C `baggage` 上限 8192 字节（yreidev 对齐官方 OTel）；标准实现可按 `encodeURIComponent` 编码各值。

**明确不发送的头（对话族）**：`Origin`、`Referer`、`Accept-Language`、`X-Requested-With`、`X-CodeBuddy-Request`、`acp-connection-id`、`X-Machine-ID`、`X-Session-ID`、`X-No-*` 四个、`X-Product-Version`、`X-Env-ID`、`X-Device-Id`、`X-Channel-Device-Id`、`X-Device-Name`、`X-Device-Token-Error`、`X-Device-Id-List`、`X-Wb-Uid`、`X-Id-Source`、`X-Refresh-Token`、`X-Wb-*`、普通对话的 `X-Moderation-Type` / `X-Expert-*`。当前仓库中 `X-Product-Version`、`X-Env-ID`、`VSCode/*`、`X-Requested-With` 都是多余的旧形态。

**头顺序/大小写**：2026-12-25 抓包的头顺序与拼写见 `workbuddy2api-panel/internal/upstream/testdata/official_chat_head.txt` 与 `headorder.go`（`x-stainless-*` 全小写，缩写头大写如 `X-IDE-*`、`X-Request-ID`、`X-B3-TraceId`）。Go `net/http` 默认按 key 排序并规范化大小写，Phase 2 可先只保证集合与值一致；逐字节头序/大小写属于 Phase 3 指纹工程（§6）。

### 2.2 身份小头（X-Auth-Method / X-Userinfo）细节

- `X-Auth-Method` 取值恒 `bearer`（5.13.x 起个人号也发；不要跟随 JWT 内的 `token_source` 声明，workbuddy2api 抓包实测个人号 JWT 声明 `enterprise_switch` 但线上仍为 `bearer`）。
- `X-Userinfo` = 标准 Base64（带 `=` padding）的 UTF-8 JSON，键顺序与省略规则建议：`{"uin":"<uid>"[,"owner_uin":"<enterpriseId>"],"token_source":"bearer"}`；个人号不带 `owner_uin`，企业号 `owner_uin` 取 enterpriseId。[实测-抓包] 个人号前缀 `eyJ1aW...` 对应 `{"uin":...`；企业号字段为 [同类实现] 推断（workbuddy2api `fingerprint_test.go:130-160`），未真机核实。
- 抓包中的个人号 `X-Userinfo` 示例（合成 uid）：`eyJ1aW4iOiIwMDAwMDAwMC0wMDAwLTQwMDAtODAwMC0wMDAwMDAwMDAwMDEiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ==`。
- `X-Id-Source` 仅当上游/账号提供 `id_source` 时发送；普通个人/企业号不发（workbuddy2api / yreidev 均未在抓包出现）。
- API Key 账号变体（非本仓库主号池，除非以后支持 API key）：官方 CLI 对 API key 用 `Authorization: Bearer <key>` + `X-API-Key: <key>`、`X-User-Id: anonymous_<key 后 8 位>`、不发 `X-Domain`（magpie `keyAccount`，[同类实现]）；不要把它与 OAuth 账号头混用。

### 2.3 辅助第一方路由（不要与对话头混用）

| 路由 | UA | Accept / Content-Type | 额外头/说明 |
|---|---|---|---|
| `/v2/chat/completions` | 对话 UA（两域均 `WorkBuddy/<ver> WorkBuddy/<ver> CLI/<cli>`） | `application/json` | 完整 §2.1；5.13.x 无 `X-Requested-With` |
| `/v3/config`（模型目录） | RPC/CLI 族 UA（GL `workbuddy-ai/...`） | `application/json, text/plain, */*` | `X-Requested-With: XMLHttpRequest`、`Connection: close`（抓包）、`X-User-Id`、`X-Domain`、`X-Product`、`X-Request-ID`（32 hex v4 形态）、`X-Client-*`；无 `X-Private-Data` |
| `/v2/report`（事件上报） | CN `WorkBuddy/<ver> WorkBuddy/...`；GL `workbuddy-ai/...` | `application/json, text/plain, */*`；`application/json;charset=UTF-8` | `X-Request-ID`（独立 32 hex v4）、`X-Product`、`Authorization`、`X-User-Id`、`X-Domain`、`X-Client-*`、`X-Device-Token`（可选）；无 `X-Requested-With`；发布时间/事件见 §4 |
| `/v2/plugin/auth/token/refresh` | 后台/daemon UA（CN 同 CLI；GL `workbuddy-ai/...`） | `application/json, text/plain, */*`；`application/json` | `X-Domain`、`X-Refresh-Token`、`X-Auth-Refresh-Source: plugin`、`X-Request-ID`、`X-Product`、`Authorization`、`X-User-Id`；无 `X-Requested-With` |
| `/v2/plugin/auth/state`（登录发起） | 后台 UA | `application/json, text/plain, */*` | `X-No-Authorization/User-Id/Enterprise-Id/Department-Info: true`、`X-Custom-Channel-Id: unknown`、`X-Domain`、`X-Device-Id`、`X-Channel-Device-Id`（同值小写 UUIDv4）、`X-Device-Name`（URL 编码 ≤64 字符）、5.14.1+ `X-Client-Platform-Version: macos/15.6`；`X-Device-Token`（可选） |

注：`/v3/config` 的 `X-Requested-With` 来自抓包（`official_v3config_head.txt`）；yreidev 文档与代码对部分 RPC 路由也带它，但 refresh 抓包没有，需按路由分别处理。搜索 `/agenttool/v1/search` 是第三套头（Node fetch：UA `CLI/<desktopVer>`、无 X-Domain/企业头/链路头），不在本 WireProfile 范围内，Phase 2 不要用对话头覆盖它。

### 2.4 与当前 `provider/client.go` 及其他出站面的差异

| 项 | 当前实现（文件:行） | 目标（本契约） | 影响/处理 |
|---|---|---|---|
| WorkBuddy 对话 UA | `VSCode/1.119.0 WorkBuddy/4.9.29177644`（`internal/provider/client.go:761-768`，常量 `internal/config/config.go:22-24`） | `WorkBuddy/5.13.x WorkBuddy/5.13.x CLI/2.185.0` | 明显过期 + 混合品牌；必须改 |
| `X-IDE-Type/Name` | `VSCode` | `WorkBuddy` | 混合身份；必须改 |
| `X-IDE-Version` | `1.119.0` | CN `5.13.2` / GL `5.13.4` | 改 |
| `X-Product-Version` / `X-Env-ID` | 都发（`client.go:765-766`） | 对话不发 | 删除（仅 5.14.1 后台才可能带 X-Product-Version） |
| `Accept` | `text/event-stream, application/json`（`client.go:743`） | `application/json` | 改 |
| `X-Requested-With` | 始终发（`client.go:745`） | 对话不发 | 删（`/v3/config` 另发） |
| `X-Agent-Type/Runtime/Core/Purpose/Feature-Module` | 全无 | 见 §2.1 | 补 |
| `X-Client-Version/Platform/Product` | 全无 | 见 §2.1 | 补 |
| `X-Private-Data` | 无 | 见 §2.1 | 补 |
| `X-Auth-Method` / `X-Userinfo` | 无 | `bearer` / base64 JSON | 补 |
| `x-stainless-*` | 无 | 7 个（可选第 8 个） | 补 |
| `X-Root-Request-ID` / `X-Trace-ID` / B3 / traceparent / baggage | 全无 | 见 §2.1 | 补 |
| `X-Conversation-ID` | 仅在有 `pinKey` 时由 `sessionpin.ConversationTable` 注入，否则逐请求随机 UUIDv4（`gateway/service.go:976-979`；`sessionpin/conversation.go:49-65`） | 会话级稳定；UUIDv7/可复用入站 UUID；每账号独立 | 改生成形状与默认覆盖；无 pinKey 时也要稳定/派生 |
| 轮次/消息 ID | `X-Conversation-Request-ID` 与 `X-Conversation-Message-ID`/`X-Request-ID` 每次 `Complete()` 各自随机 16 字节 hex（`client.go:730-735`） | 轮次按用户发言稳定、消息按调用唯一且重试复用；均 32-hex UUIDv7 | 需在 gateway/provider 引入 turn/message 追踪（§3.2） |
| `X-User-Id` 缺失值 | 回退 `anonymous`（`client.go:755`） | 有 uid 发 uid；无 uid 不伪造（或按 API-key 变体） | 改为缺失时不发/报错 |
| `X-Domain` | 取 endpoint 主机（`client.go:547-558`）；WorkBuddy 主入口通常正确 | 固定 workbuddy 区域主机（或账号 workbuddy 域） | 校验 APIEndpoint 场景 |
| 企业头 | `X-Enterprise-Id` + `X-Tenant-Id` + `X-Department-Info`（`client.go:769-775`） | 同左（个人不发） | 已基本正确 |
| 正文补字段 | 无 `cache_retention`/`reasoning_summary`/`extra_vars`（`client.go:1174-1206`）；发 `max_tokens` 与 `max_completion_tokens` 双份；不 gzip | 见 §3 | 改 |
| 传输 | Go stdlib，`ForceAttemptHTTP2: true`（`client.go:103-116`）；零第三方依赖（`egress/egress.go` 注释） | 官方 HTTP/1.1 + Node/Electron BoringSSL（JA3/JA4 见 §6） | Phase 3 处理（§6） |
| 模型目录身份 | GL 桌面身份 `WorkBuddy/5.13.4 [workbuddy-ai] CLI/2.185.0`（`models.go:569-587`，仅 GL `/v3/config` overlay）；CLI 身份 `CLI/2.117.2 CodeBuddy/2.117.2`（`models.go:558-561`）；IDE 身份 `VSCode/1.119.0`（`models.go:693-698`） | 全链路使用统一的 region-aware 版本/UA；对话与目录分别取 chat/RPC UA | 统一常量与 WireProfile；避免多处硬编码 |
| 资料/网关资料 UA | `VSCode/1.119.0 WorkBuddy/4.9.29177644`（`internal/profile/profile.go:584`、`internal/gateway/profile.go:48`） | 资料/插件 API 属 RPC 族：用 RPC UA（GL `workbuddy-ai/...`） | Phase 2 可一并统一（需评估 profile 测试） |
| OAuth 登录 UA | `CLI/1.0.8 CodeBuddy/1.0.8`（`internal/oauth/oauth.go:344/371/396`） | 后台/daemon UA（CN `WorkBuddy/5.13.2...` / GL `workbuddy-ai/5.13.4...`） | Phase 2/3；登录链路改动需谨慎 |
| 成长任务/签到 UA | `WorkBuddy/5.8.3`（`internal/billing/growth.go:26`） | 5.13.x 族（具体路由另核） | 统一版本常量时顺带处理 |
| 搜索 | 复用 `BuildProtocolDirectHeaders` 再覆盖（`internal/provider/search.go:266/453`） | 搜索单独头集（§2.3 注） | 不要让对话头覆盖搜索头 |

结论：不要只改 `provider/client.go` 的 `workbuddy` 分支常量；需要把「区域 + 平台 + 版本 + UA/头族 + body 处理器 + ID/步序」收敛为一个 `WireProfile=workbuddy-cli`，被 chat、目录、profile、oauth、billing 共用（各路由取对应子形态）。


## 3. 请求体（body）契约

目标：输出与官方内置 CLI 2.185.0 的 `axiosToFetchAdapter` / `MessageInitiatorRequestProcessor` / `buildHarnessMetadata` / `MessageInitiator` 等处理器一致或等价的 JSON（字段顺序不是协议语义，Go 字母序可接受；但字段集合与值必须一致）。所有规则都遵循「客户端/调用方已显式带同名键则保留，只补缺」。

### 3.1 字段规则总表

| 字段 | 规则 | 证据 |
|---|---|---|
| `model` | 上游模型 id；保持 | 抓包 |
| `messages` | 保持网关规范化后的消息；GL 要求首条为 system（本仓库已有逻辑 `client.go:1127-1134`） | yreidev / 本仓库 |
| `stream` | 上游始终 `true`（即使客户端非流式；本仓库 `client.go:1177` 已如此） | 抓包 / 本仓库 |
| `stream_options` | 缺失时补 `{"include_usage":true}`；已带则保留 | 抓包；workbuddy2api `payload.go:159-163` |
| `max_tokens` | 官方只认 `max_tokens`；客户端传 `max_completion_tokens` 时翻译为 `max_tokens` 并删除别名（显式 `max_tokens` 优先） | 抓包 body 含 `max_tokens`；yreidev/workbuddy2api 均删除 `max_completion_tokens` |
| `temperature` / `top_p` | 有值则传；无值不发 | 常规 |
| `tools` / `tool_choice` | 保持仓库现有清洗/规范化（`client.go:1191-1205`） | 本仓库 |
| `reasoning_effort` / `reasoning` / `thinking` | 保持 `ApplyReasoningFields` 收敛逻辑（`client.go:617-654`）；档位收敛后再判断 `reasoning_summary` | 本仓库 + yreidev |
| `cache_retention` | 缺失时补 `"long"`；官方每个 chat 请求都带（`resolveCacheRetention` 默认 long，仅环境变量 `CODEBUDDY_DISABLE_PROMPT_CACHING_1H` 时为 short） | 抓包 body；yreidev `official_body.go:28,113-120`；workbuddy2api `payload_extras.go:12-14,70-72` |
| `reasoning_summary` | 缺失时且满足「有思考档位」补 `"auto"`。判据：`reasoning_effort` 或 `reasoningEffort` 为字符串（包括 `"none"`/`"off"`？见下）/ `reasoning.effort` 为字符串 / `thinking.type == "enabled"`；`thinking.type == "disabled"` 不触发。仓库把关闭态收敛为删除 `reasoning_effort` 后，不补 | 抓包实测标题请求 `reasoning_effort:"none"` 也带 summary；yreidev `official_body.go:293-312`；workbuddy2api `payload_extras.go:14-18,78-100` |
| `extra_vars` | 对象；缺则建，存在则只合并缺的键，保留其它键与调用方显式同名值 | 抓包；yreidev；magpie |
| `extra_vars.harnessMetadata` | JSON **字符串**（不是对象），schema 见 §3.2；缺失时生成并写入 | 抓包；yreidev；workbuddy2api |
| `extra_vars.initiator` | 缺失时：末尾消息 `role=user` → `"user"`；否则（tool/assistant/system 等）→ `"agent"`；空 messages 不写（yreidev）/ 或写 user（workbuddy2api 近似） | yreidev `official_body.go:264-283`；workbuddy2api `payload_extras.go:134-150`；magpie |
| `extra_vars.interactionType` | 缺失时补 `"prompt"`（主对话/普通用户请求）；辅助/压缩/子代理其他枚举不在本路径 | 抓包注释；yreidev；workbuddy2api |
| `extra_vars.growthEvent` | **仅 GL（workbuddy.ai）** 用户发言时写入/合并，JSON 字符串（数组），见 §3.3；CN 不写；调用方已有的保留 | magpie `index.mjs:2948-2995`、`growth.test.mjs`（5.9.4 抓包 + 5.6.2 CLI 静态） |
| `prompt_cache_key` | 默认不补、不透传（官方 CLI 不发）；若产品决定透传客户端显式值，必须按账号隔离（§3.4） | yreidev `client.go:928-930`；workbuddy2api 继续自动补（旧策略，不采纳） |
| `prompt_cache_retention` | 客户端传来时删除（非官方字段） | workbuddy2api `payload.go:144` |

### 3.2 `extra_vars.harnessMetadata`（JSON 字符串）schema 与步骤状态

结构（字段顺序固定如下，compact JSON）：

```json
{"schemaVersion":1,"harnessVersion":"2.185.0","stepIndex":0,"contextWindowId":"<uuidv7-hyphen>","agent":{"depth":0}}
```

续步（`stepIndex > 0` 且存在上一步消息 id）时在 `stepIndex` 后插入 `previous`：

```json
{"schemaVersion":1,"harnessVersion":"2.185.0","stepIndex":1,"previous":{"conversationMessageId":"<上一步 X-Conversation-Message-ID>"},"contextWindowId":"<uuidv7-hyphen>","agent":{"depth":0}}
```

- `schemaVersion` 恒 `1`；`harnessVersion` = 出站 CLI 版本（本契约 `2.185.0`，与 UA 的 `CLI/` 段同源）；`agent.depth` 恒 `0`（主对话；子代理深度不在本路径）。
- `contextWindowId`：36 字符带连字符 UUIDv7。官方语义是「一个上下文窗口一个 id，同窗口多轮稳定，compaction 换新」（workbuddy2api 注释）。网关不检测 compaction，按 **(账号 uid, X-Conversation-ID)** 稳定派生（同号同会话多轮不变；换号因 uid 与会话 id 均变而自动隔离；compaction 后保持旧值，属可接受简化；若未来接入 compaction 再换新）。
- **步骤状态机**（按 `X-Conversation-Request-ID` 轮次跟踪；参照 yreidev `internal/session/harness.go` 语义）：
  1. 一轮的首个模型调用 `stepIndex=0`，不带 `previous`；
  2. 同轮工具续步（同号同轮且消息指纹变化）`stepIndex` 依次递增，`previous.conversationMessageId` = 该轮上一步实际发出的 `X-Conversation-Message-ID`；步状态由 provider 按 `(uid, conversationID, turnID)` 维护（**不再从 messages 直接推导 stepIndex/previous**），请求消息指纹只用于区分「失败重试复用」与「工具续步」；
  3. 单次模型调用失败后的重试（同消息指纹）复用同一 `messageId`/`stepIndex`/`previous`，不推进步数；成功后提交（Peek 发前读 + Commit 成功后推进）；重复提交同一 messageId 幂等；
  4. 换账号：状态键含 uid，轮次 id、消息 id、步数状态全部重算，从 `stepIndex=0` 开始，`previous` 不得引用旧账号消息 id；
  5. 步状态为进程内 map：TTL 2 小时、总条目上限 4096（超限淘汰最旧），单轮已提交步上限 64、在途尝试上限 16；网关重启后正在进行的轮会从 0 重算（可接受，yreidev 同样说明）。
- 网关需要从入站恢复「轮次 id」：若入站带合法 `X-Conversation-Request-ID`（32 hex）且属于同一账号会话则复用（用于客户端/重试续接）；否则按 (uid, conversationId, 本会话最后一个 user 消息的序号/前缀) 派生/映射稳定的轮次 id。工具续步同属一个轮次；新 user 消息开新轮。当前 `provider.Complete` 每次随机生成，无法满足（§2.4）。

### 3.3 `initiator` / `interactionType` / GL `growthEvent`

- `initiator`：末尾消息 `role == "user"` → `"user"`；末尾为 `tool`/`assistant` 等 → `"agent"`。不覆盖调用方显式值。
- `interactionType`：主对话 `"prompt"`；仅在 `messages` 为数组时补。
- **GL `growthEvent`**（仅 `region=global` 且 `product=workbuddy` 且用户发言时）：
  - 位置：`extra_vars.growthEvent`，值为 **JSON 字符串**（不是数组对象），内容为事件数组。
  - 事件：`{"eventCode":"chat_request_send","id":"<X-Conversation-ID>","extra":{"inputLength":<n>,"requestModelId":"<model>","requestModelName":"<显示名或 model>","mode":"craft","command":""}}`。
  - `inputLength` = 末尾用户消息的 JS `String.length`（UTF-16 code unit 数；纯 ASCII/常用中文与字符数相同，emoji 等代理对按 2 计）。字符串取 `.length`，数组 content 只累加 `type` 为 `text`（缺省 type 视为 text）的 `text.length`；不含工具结果。示例：「跑一下测试」= 5。
  - `requestModelName`：优先取模型目录中的展示名（magpie 的 `site.models` 表，例如 `gpt-5.5` → `GPT-5.5`）；没有映射时回落 `requestModelId`。
  - 合并规则：保留调用方已有 `growthEvent` 数组；若已有相同 `eventCode=chat_request_send` 且 `id` 等于当前会话 id 的事件则不重复添加；若此前为旧账号/旧会话写过同 code 事件（换号）则替换掉旧 id 的事件；追加本次事件。调用方显式 `initiator` 保留，否则 `"user"`（magpie 行为；与 §3.3 的 processor 规则一致，因为此时末尾为 user）。
  - 仅用户发言（末尾 user）时写；工具续步不写新的 growthEvent（调用方原有的保留）。
  - **证据等级**：[同类实现 + 旧抓包] magpie 记录 GL 5.6.2 CLI 的 `reportChatRequestSendTelemetry` 与 5.9.4 抓包（`growth.test.mjs`）；5.13.x 事件体未重新抓包复核；官方是否用该事件发放每日积分**未知**。workbuddy2api 不补（理由是它无法得知宿主 `_meta`）；本契约把它列为 GL 可配置项（`emit_growth_event` / `CODEBUDDY_WIRE_GROWTH_EVENT`），**保持默认关闭（off）**（保守策略：5.13.x 未复核）。开启条件：显式配置 `wire_growth_event=true`，且 region=global、product=workbuddy、末尾消息 role=user；默认路径（含 GL）不得写入 `growthEvent`。
  - CN：不写 `growthEvent`（magpie 测试明确 CN build 不带，聊天 body `extra_vars` 为 undefined；CN 的 5.13.x 抓包也无）。

### 3.4 `prompt_cache_key` 策略

- **默认策略（推荐）**：不自动新增，也不透传客户端的 `prompt_cache_key`（官方 CLI 从不发；前缀缓存靠稳定的 `X-Conversation-ID` 与 `cache_retention`；本仓库当前 chat 重建 body 时本来也不转发该字段，因为只用于 session pin 解析，`server.go:438` / `sessionpin/pin.go:142`）。
- **如 Phase 2 决定透传客户端显式 `prompt_cache_key`**（例如为了兼容 Codex/pi-ai 客户端的前缀缓存；开关 `WirePromptCacheKeyPassthrough` / `CODEBUDDY_WIRE_PROMPT_CACHE_KEY`，默认关闭）：
  1. 仅在入站原始 body 显式存在非空字符串 `prompt_cache_key` 时处理；**绝不**因缺失而自动新增；
  2. 对任意外部显式键，无论是否首次出现，都按 `(uid, clientKey)` 使用固定合成时间戳确定性派生（**不采用「首个账号原样透传」，不依赖进程内 first-owner/归属表**）：同一 `(uid, clientKey)` 在进程重启/多实例后稳定不变；
  3. 不同账号对同一 `clientKey` 必得不同 UUIDv7（派生公式见 §4.4），绝不跨账号共享同一键；
  4. 因为派生本身是纯函数，无需持久化归属记录，也消除了重启后短暂复用旧账号键的窗口；
  5. 建议在外层再用 `cache_retention: "long"` + 稳定 `X-Conversation-ID` 触发官方前缀缓存；`prompt_cache_key` 只是兼容层。
- 本仓库旧实现 / workbuddy2api 旧策略会自动补 `prompt_cache_key`（`workbuddy2api/internal/upstream/cache_key.go`），与官方 5.13.x 抓包不一致，不采纳。

### 3.5 序列化与 gzip

- JSON 序列化：compact，不转义 HTML 字符（对齐 JS `JSON.stringify`：`<`、`>`、`&` 不变成 `\u003c` 等）。Go 可用 `json.Encoder` + `SetEscapeHTML(false)`；本仓库当前 `json.Marshal` 默认会转义，长上下文会增大体积且与官方不一致（建议 Phase 2 在 BodyBuilder 使用 no-escape 序列化）。
- 官方对非空 POST body 做 gzip（`productFeatures.RequestBodyGzip=true`，两域皆真，无最小字节阈值；源码 `GzipRequestProcessor` priority 9999，在 `X-Agent-Purpose` 之后、链路头之前），写 `Content-Encoding: gzip`；失败时告警回退原文。
- Phase 2 建议：默认对 `POST /v2/chat/completions` 的非空 body gzip；若上游返回 HTTP 415 或 400 且含 `11101` gzip 解析失败，自动用明文重试一次并记住开关；提供配置关闭（如 `wire_gzip=false`）。yreidev 2026-12-28 真实账号在线验证两域直接 200；magpie 2026-10-28 实测 GL gzip 聊天与明文一致。
- 不要把非 chat 的请求（images 等）也 gzip；官方仅 chat completion 走该处理器。

### 3.6 合成输入 → 期望输出 fixture（JSON，全部为虚构数据）

以下 fixture 可直接作为单元测试表。`expected.headers` 不含 Host/Connection/Content-Length（传输层生成）；`expected.body_decoded` 是 gzip 解压后的 JSON（线缆上按 `body_encoding` 压缩）。所有 UUID、token、uid 均为合成值。

#### Fixture A：CN 主对话首步（用户发言 + 思考 high）

```json
{
  "fixture": "A-cn-main-step0",
  "input": {
    "profile": "workbuddy-cli",
    "region": "cn",
    "platform": "macos-arm64",
    "account": {
      "uid": "00000000-0000-4000-8000-000000000001",
      "enterpriseId": "",
      "tenantId": "",
      "departmentFullName": "",
      "accessToken": "<REDACTED>",
      "deviceToken": null
    },
    "request": {
      "model": "deepseek-v4.1-flash",
      "messages": [
        {
          "role": "system",
          "content": "You are a helpful assistant."
        },
        {
          "role": "user",
          "content": "hello"
        }
      ],
      "stream": true,
      "reasoning_effort": "high",
      "max_tokens": 4096
    },
    "ids": {
      "conversationId": "019a0c2c-7d38-7a10-8f2a-000000000001",
      "conversationRequestId": "019a0c2c7d387a108f2a0000000002",
      "messageId": "019a0c2c7d387a108f2a0000000003",
      "rootRequestId": "019a0c2c7d387a108f2a0000000002",
      "traceId": "de350a733128540ea05ce6c2c4a9b0ee",
      "parentSpanId": "7c1ba40eaf6141c2",
      "spanId": "2222222222222222",
      "contextWindowId": "019a0c2c-7d38-709f-8808-f68b5f38f7c0",
      "clientSendTimeMs": 1761140833592
    },
    "options": {
      "privateDataMode": "true",
      "gzipBody": true,
      "emitStainlessTimeout": false
    }
  },
  "expected": {
    "wire": {
      "method": "POST",
      "url": "https://www.workbuddy.cn/v2/chat/completions",
      "http_version": "1.1",
      "body_encoding": "gzip",
      "body_decoded_is_canonical": true
    },
    "headers": {
      "Accept": "application/json",
      "Content-Type": "application/json",
      "Content-Encoding": "gzip",
      "x-stainless-arch": "arm64",
      "x-stainless-lang": "js",
      "x-stainless-os": "MacOS",
      "x-stainless-package-version": "7.39.0",
      "x-stainless-retry-count": "0",
      "x-stainless-runtime": "node",
      "x-stainless-runtime-version": "v22.21.1",
      "X-Conversation-ID": "019a0c2c-7d38-7a10-8f2a-000000000001",
      "X-Agent-Intent": "craft",
      "X-Agent-Runtime": "local-agent",
      "X-Client-Version": "5.13.2",
      "X-Client-Platform": "macos",
      "X-Client-Product": "WorkBuddy",
      "X-Private-Data": "true",
      "X-IDE-Name": "WorkBuddy",
      "X-IDE-Type": "WorkBuddy",
      "X-IDE-Version": "5.13.2",
      "X-Domain": "www.workbuddy.cn",
      "Authorization": "Bearer <REDACTED>",
      "X-User-Id": "00000000-0000-4000-8000-000000000001",
      "X-Auth-Method": "bearer",
      "X-Userinfo": "eyJ1aW4iOiIwMDAwMDAwMC0wMDAwLTQwMDAtODAwMC0wMDAwMDAwMDAwMDEiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ==",
      "X-Request-ID": "019a0c2c7d387a108f2a0000000003",
      "X-Conversation-Message-ID": "019a0c2c7d387a108f2a0000000003",
      "X-Conversation-Request-ID": "019a0c2c7d387a108f2a0000000002",
      "X-Root-Request-ID": "019a0c2c7d387a108f2a0000000002",
      "X-Agent-Type": "main",
      "X-Agent-Core": "agent-cli",
      "X-Feature-Module": "local-task",
      "baggage": "buddyId=,buddyName=,workbuddy.prompt_request_id=de350a733128540ea05ce6c2c4a9b0ee,workbuddy.client_send_time=1761140833592,codebuddy.session_id=019a0c2c-7d38-7a10-8f2a-000000000001,workbuddy.client_platform=pc,codebuddy.conversation_request_id=019a0c2c7d387a108f2a0000000002,x-agent-intent=craft",
      "X-Agent-Purpose": "conversation",
      "traceparent": "00-de350a733128540ea05ce6c2c4a9b0ee-2222222222222222-01",
      "b3": "de350a733128540ea05ce6c2c4a9b0ee-2222222222222222-1-7c1ba40eaf6141c2",
      "X-B3-TraceId": "de350a733128540ea05ce6c2c4a9b0ee",
      "X-B3-ParentSpanId": "7c1ba40eaf6141c2",
      "X-B3-SpanId": "2222222222222222",
      "X-B3-Sampled": "1",
      "X-Trace-ID": "de350a733128540ea05ce6c2c4a9b0ee",
      "X-Product": "SaaS",
      "User-Agent": "WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0"
    },
    "body_decoded": {
      "cache_retention": "long",
      "extra_vars": {
        "harnessMetadata": "{\"schemaVersion\":1,\"harnessVersion\":\"2.185.0\",\"stepIndex\":0,\"contextWindowId\":\"019a0c2c-7d38-709f-8808-f68b5f38f7c0\",\"agent\":{\"depth\":0}}",
        "initiator": "user",
        "interactionType": "prompt"
      },
      "max_tokens": 4096,
      "messages": [
        {
          "role": "system",
          "content": "You are a helpful assistant."
        },
        {
          "role": "user",
          "content": "hello"
        }
      ],
      "model": "deepseek-v4.1-flash",
      "reasoning_effort": "high",
      "reasoning_summary": "auto",
      "stream": true,
      "stream_options": {
        "include_usage": true
      }
    }
  }
}
```

#### Fixture B：GL 主对话工具续步（stepIndex=1, previous, initiator=agent）

```json
{
  "fixture": "B-gl-main-step1-tool",
  "input": {
    "profile": "workbuddy-cli",
    "region": "global",
    "platform": "macos-arm64",
    "account": {
      "uid": "00000000-0000-4000-8000-000000000002",
      "enterpriseId": "",
      "tenantId": "",
      "departmentFullName": "",
      "accessToken": "<REDACTED>",
      "deviceToken": null
    },
    "request": {
      "model": "glm-5.3",
      "messages": [
        {
          "role": "user",
          "content": "hi"
        },
        {
          "role": "assistant",
          "content": null,
          "tool_calls": [
            {
              "id": "call_1",
              "type": "function",
              "function": {
                "name": "read",
                "arguments": "{}"
              }
            }
          ]
        },
        {
          "role": "tool",
          "tool_call_id": "call_1",
          "content": "ok"
        }
      ],
      "stream": true
    },
    "ids": {
      "conversationId": "019a0c2c-7d38-7a10-8f2a-000000000021",
      "conversationRequestId": "019a0c2c7d387a108f2a0000000022",
      "messageId": "019a0c2c7d387a108f2a0000000025",
      "rootRequestId": "019a0c2c7d387a108f2a0000000022",
      "previousMessageId": "019a0c2c7d387a108f2a0000000023",
      "traceId": "e0e98dc923ec9c9cad61f01049de0559",
      "parentSpanId": "05c78d245c59e543",
      "spanId": "3333333333333333",
      "contextWindowId": "019a0c2c-7d38-7aca-a1f4-16835ece12f3",
      "clientSendTimeMs": 1761140833592,
      "stepIndex": 1
    },
    "options": {
      "privateDataMode": "true",
      "gzipBody": true,
      "emitStainlessTimeout": false
    }
  },
  "expected": {
    "wire": {
      "method": "POST",
      "url": "https://www.workbuddy.ai/v2/chat/completions",
      "http_version": "1.1",
      "body_encoding": "gzip"
    },
    "headers": {
      "Accept": "application/json",
      "Content-Type": "application/json",
      "Content-Encoding": "gzip",
      "x-stainless-arch": "arm64",
      "x-stainless-lang": "js",
      "x-stainless-os": "MacOS",
      "x-stainless-package-version": "7.39.0",
      "x-stainless-retry-count": "0",
      "x-stainless-runtime": "node",
      "x-stainless-runtime-version": "v22.21.1",
      "X-Conversation-ID": "019a0c2c-7d38-7a10-8f2a-000000000021",
      "X-Agent-Intent": "craft",
      "X-Agent-Runtime": "local-agent",
      "X-Client-Version": "5.13.4",
      "X-Client-Platform": "macos",
      "X-Client-Product": "workbuddy-ai",
      "X-Private-Data": "true",
      "X-IDE-Name": "WorkBuddy",
      "X-IDE-Type": "WorkBuddy",
      "X-IDE-Version": "5.13.4",
      "X-Domain": "www.workbuddy.ai",
      "Authorization": "Bearer <REDACTED>",
      "X-User-Id": "00000000-0000-4000-8000-000000000002",
      "X-Auth-Method": "bearer",
      "X-Userinfo": "eyJ1aW4iOiIwMDAwMDAwMC0wMDAwLTQwMDAtODAwMC0wMDAwMDAwMDAwMDIiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ==",
      "X-Request-ID": "019a0c2c7d387a108f2a0000000025",
      "X-Conversation-Message-ID": "019a0c2c7d387a108f2a0000000025",
      "X-Conversation-Request-ID": "019a0c2c7d387a108f2a0000000022",
      "X-Root-Request-ID": "019a0c2c7d387a108f2a0000000022",
      "X-Agent-Type": "main",
      "X-Agent-Core": "agent-cli",
      "X-Feature-Module": "local-task",
      "baggage": "buddyId=,buddyName=,workbuddy.prompt_request_id=e0e98dc923ec9c9cad61f01049de0559,workbuddy.client_send_time=1761140833592,codebuddy.session_id=019a0c2c-7d38-7a10-8f2a-000000000021,workbuddy.client_platform=pc,codebuddy.conversation_request_id=019a0c2c7d387a108f2a0000000022,x-agent-intent=craft",
      "X-Agent-Purpose": "conversation",
      "traceparent": "00-e0e98dc923ec9c9cad61f01049de0559-3333333333333333-01",
      "b3": "e0e98dc923ec9c9cad61f01049de0559-3333333333333333-1-05c78d245c59e543",
      "X-B3-TraceId": "e0e98dc923ec9c9cad61f01049de0559",
      "X-B3-ParentSpanId": "05c78d245c59e543",
      "X-B3-SpanId": "3333333333333333",
      "X-B3-Sampled": "1",
      "X-Trace-ID": "e0e98dc923ec9c9cad61f01049de0559",
      "X-Product": "SaaS",
      "User-Agent": "WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0"
    },
    "body_decoded": {
      "cache_retention": "long",
      "extra_vars": {
        "harnessMetadata": "{\"schemaVersion\":1,\"harnessVersion\":\"2.185.0\",\"stepIndex\":1,\"previous\":{\"conversationMessageId\":\"019a0c2c7d387a108f2a0000000023\"},\"contextWindowId\":\"019a0c2c-7d38-7aca-a1f4-16835ece12f3\",\"agent\":{\"depth\":0}}",
        "initiator": "agent",
        "interactionType": "prompt"
      },
      "messages": [
        {
          "role": "user",
          "content": "hi"
        },
        {
          "role": "assistant",
          "content": null,
          "tool_calls": [
            {
              "id": "call_1",
              "type": "function",
              "function": {
                "name": "read",
                "arguments": "{}"
              }
            }
          ]
        },
        {
          "role": "tool",
          "tool_call_id": "call_1",
          "content": "ok"
        }
      ],
      "model": "glm-5.3",
      "stream": true,
      "stream_options": {
        "include_usage": true
      }
    }
  }
}
```

#### Fixture C：GL 用户发言 + `extra_vars.growthEvent`（保留调用方 extra_vars）

```json
{
  "fixture": "C-gl-user-send-growth-event",
  "input": {
    "profile": "workbuddy-cli",
    "region": "global",
    "platform": "macos-arm64",
    "account": {
      "uid": "00000000-0000-4000-8000-000000000001",
      "enterpriseId": "",
      "tenantId": "",
      "departmentFullName": "",
      "accessToken": "<REDACTED>",
      "deviceToken": null
    },
    "request": {
      "model": "gpt-5.5",
      "messages": [
        {
          "role": "system",
          "content": "You are a helpful assistant."
        },
        {
          "role": "user",
          "content": "跑一下测试"
        }
      ],
      "extra_vars": {
        "callerKey": "kept"
      },
      "stream": true
    },
    "modelDisplayName": "GPT-5.5",
    "ids": {
      "conversationId": "019a0c2c-7d38-7a10-8f2a-000000000011",
      "conversationRequestId": "019a0c2c7d387a108f2a0000000012",
      "messageId": "019a0c2c7d387a108f2a0000000013",
      "rootRequestId": "019a0c2c7d387a108f2a0000000012",
      "traceId": "8b070c632e087c2ef94fc09d4c98e428",
      "parentSpanId": "55897841004dc72a",
      "spanId": "4444444444444444",
      "contextWindowId": "019a0c2c-7d38-726b-9ebe-de85c35113a7",
      "clientSendTimeMs": 1761140833592
    },
    "options": {
      "privateDataMode": "true",
      "gzipBody": true,
      "emitStainlessTimeout": false,
      "growthEvent": true
    }
  },
  "expected": {
    "wire": {
      "method": "POST",
      "url": "https://www.workbuddy.ai/v2/chat/completions",
      "http_version": "1.1",
      "body_encoding": "gzip"
    },
    "headers": {
      "Accept": "application/json",
      "Content-Type": "application/json",
      "Content-Encoding": "gzip",
      "x-stainless-arch": "arm64",
      "x-stainless-lang": "js",
      "x-stainless-os": "MacOS",
      "x-stainless-package-version": "7.39.0",
      "x-stainless-retry-count": "0",
      "x-stainless-runtime": "node",
      "x-stainless-runtime-version": "v22.21.1",
      "X-Conversation-ID": "019a0c2c-7d38-7a10-8f2a-000000000011",
      "X-Agent-Intent": "craft",
      "X-Agent-Runtime": "local-agent",
      "X-Client-Version": "5.13.4",
      "X-Client-Platform": "macos",
      "X-Client-Product": "workbuddy-ai",
      "X-Private-Data": "true",
      "X-IDE-Name": "WorkBuddy",
      "X-IDE-Type": "WorkBuddy",
      "X-IDE-Version": "5.13.4",
      "X-Domain": "www.workbuddy.ai",
      "Authorization": "Bearer <REDACTED>",
      "X-User-Id": "00000000-0000-4000-8000-000000000001",
      "X-Auth-Method": "bearer",
      "X-Userinfo": "eyJ1aW4iOiIwMDAwMDAwMC0wMDAwLTQwMDAtODAwMC0wMDAwMDAwMDAwMDEiLCJ0b2tlbl9zb3VyY2UiOiJiZWFyZXIifQ==",
      "X-Request-ID": "019a0c2c7d387a108f2a0000000013",
      "X-Conversation-Message-ID": "019a0c2c7d387a108f2a0000000013",
      "X-Conversation-Request-ID": "019a0c2c7d387a108f2a0000000012",
      "X-Root-Request-ID": "019a0c2c7d387a108f2a0000000012",
      "X-Agent-Type": "main",
      "X-Agent-Core": "agent-cli",
      "X-Feature-Module": "local-task",
      "baggage": "buddyId=,buddyName=,workbuddy.prompt_request_id=8b070c632e087c2ef94fc09d4c98e428,workbuddy.client_send_time=1761140833592,codebuddy.session_id=019a0c2c-7d38-7a10-8f2a-000000000011,workbuddy.client_platform=pc,codebuddy.conversation_request_id=019a0c2c7d387a108f2a0000000012,x-agent-intent=craft",
      "X-Agent-Purpose": "conversation",
      "traceparent": "00-8b070c632e087c2ef94fc09d4c98e428-4444444444444444-01",
      "b3": "8b070c632e087c2ef94fc09d4c98e428-4444444444444444-1-55897841004dc72a",
      "X-B3-TraceId": "8b070c632e087c2ef94fc09d4c98e428",
      "X-B3-ParentSpanId": "55897841004dc72a",
      "X-B3-SpanId": "4444444444444444",
      "X-B3-Sampled": "1",
      "X-Trace-ID": "8b070c632e087c2ef94fc09d4c98e428",
      "X-Product": "SaaS",
      "User-Agent": "WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0"
    },
    "body_decoded": {
      "cache_retention": "long",
      "extra_vars": {
        "callerKey": "kept",
        "harnessMetadata": "{\"schemaVersion\":1,\"harnessVersion\":\"2.185.0\",\"stepIndex\":0,\"contextWindowId\":\"019a0c2c-7d38-726b-9ebe-de85c35113a7\",\"agent\":{\"depth\":0}}",
        "initiator": "user",
        "interactionType": "prompt",
        "growthEvent": "[{\"eventCode\":\"chat_request_send\",\"id\":\"019a0c2c-7d38-7a10-8f2a-000000000011\",\"extra\":{\"inputLength\":5,\"requestModelId\":\"gpt-5.5\",\"requestModelName\":\"GPT-5.5\",\"mode\":\"craft\",\"command\":\"\"}}]"
      },
      "messages": [
        {
          "role": "system",
          "content": "You are a helpful assistant."
        },
        {
          "role": "user",
          "content": "跑一下测试"
        }
      ],
      "model": "gpt-5.5",
      "stream": true,
      "stream_options": {
        "include_usage": true
      }
    }
  }
}
```

#### Fixture D：`prompt_cache_key` 按账号隔离（可选透传策略）

```json
{
  "fixture": "D-prompt-cache-key-account-isolation",
  "note": "只在实现选择「透传客户端显式 prompt_cache_key」时适用；默认契约不补、不透传该字段（官方 CLI 不发）。所有显式键均按 §4.4 公式确定性派生（无 first-owner 原样透传/内存归属表），固定时间戳 1761140833592；重启/多实例结果不变。",
  "cases": [
    {
      "name": "D1-first-account-derived",
      "input": {
        "accountUid": "00000000-0000-4000-8000-000000000001",
        "inboundPromptCacheKey": "client-sess-1",
        "priorOwnerUids": [],
        "nowMs": 1761140833592
      },
      "expected": {
        "outboundPromptCacheKey": "019a0c2c-7d38-7b9a-bf2e-3af390a475bf"
      }
    },
    {
      "name": "D2-other-account-isolated",
      "input": {
        "accountUid": "00000000-0000-4000-8000-000000000002",
        "inboundPromptCacheKey": "client-sess-1",
        "priorOwnerUids": [
          "00000000-0000-4000-8000-000000000001"
        ],
        "nowMs": 1761140833592
      },
      "expected": {
        "outboundPromptCacheKey": "019a0c2c-7d38-7cfc-9d82-9205b935cd19"
      }
    },
    {
      "name": "D3-no-key-stays-absent",
      "input": {
        "accountUid": "00000000-0000-4000-8000-000000000002",
        "inboundPromptCacheKey": null,
        "priorOwnerUids": [],
        "nowMs": 1761140833592
      },
      "expected": {
        "bodyHasPromptCacheKey": false
      }
    }
  ]
}
```


## 4. 会话/请求/消息 ID 形状与每账号稳定性规则

### 4.1 形状

| 名称 | 形状 | 生成时机 | 线上示例/说明 | 证据 |
|---|---|---|---|---|
| `X-Conversation-ID` | 36 字符带连字符 UUID；官方抓包为 v4，内置 CLI 新会话为 v7 | 新会话创建时；整段会话稳定 | 抓包 CN `b5aaf23e-ef37-4899-83ab-089a143e3a8b`（v4）、GL `efd4bab5-de5e-461b-945e-98bf41b3645a`（v4）；CLI `sessionManager.create` 用 `uuidv7()` | [实测-抓包]；yreidev `official-client.md:236-238`；magpie README |
| `X-Conversation-Request-ID` | 32 位小写 hex（UUIDv7 去连字符，前 48 位毫秒时间戳，第 13 位恒 `7`） | 每次用户发言开新轮；工具续步/同号重试复用 | 抓包 `01a2ac13ed2270a8a086206012b3e6a4` | 抓包；yreidev；workbuddy2api `headers.go:735-742` |
| `X-Conversation-Message-ID` | 32 位小写 hex（UUIDv7 去连字符） | 每次模型调用新生成；失败重试复用同一值 | 抓包 `01a2ac14285f79358bf05273cea7fe0c` | 抓包；yreidev `withModelMessageCorrelation` |
| `X-Request-ID` | 与 `X-Conversation-Message-ID` 完全同值 | 同消息 ID | 抓包两者相等 | 抓包 |
| `X-Root-Request-ID` | 32 位小写 hex | 视觉捕获中 = `X-Conversation-Request-ID`；官方语义是会话根（首轮生成、整会话复用，后续轮可能保持首轮值） | 抓包两边相等；workbuddy2api `headers.go:788-792` 注释 | 抓包 + [同类]；语义**未核实** |
| `X-Trace-ID` / `X-B3-TraceId` | 32 位小写 hex；**独立于** conversation/request/message ID | 2026-12-02 GL 抓包显示同会话内常量（含 auxiliary 与 main 共用）；`workbuddy.prompt_request_id` 同值 | 抓包 CN `9d2344c938cb4e8fb18fd6a5862e3f5f`，与 `X-Conversation-Request-ID` 不相等 | 抓包；workbuddy2api `headers.go:356-395` |
| `X-B3-ParentSpanId` | 16 位小写 hex；同会话常量 | 随会话的链路父 span | 抓包 `d8989bb239ec023f`；两次同会话调用同值（GL 抓包） | 抓包；workbuddy2api `sessionParentSpanID` |
| `X-B3-SpanId` | 16 位小写 hex；每次模型调用新随机 | 仅本次调用 | 抓包 `4564c7b30967a677`；与 messageID 前缀无关 | 抓包；workbuddy2api `NewSpanID` |
| `workbuddy.client_send_time` | Unix 毫秒十进制字符串 | 发送时刻；同号同轮重试建议复用；换号/新轮重算 | 抓包 `1798183317603` | 抓包；magpie/yreidev baggage 规则 |
| `extra_vars.harnessMetadata.contextWindowId` | 36 字符带连字符 UUIDv7 | 每个上下文窗口一个；网关按 (uid, conversationID) 稳定派生 | 抓包 fixture 见 §3.6；官方真实值派生算法不可见 | [同类] yreidev/workbuddy2api；官方语义**未核实** |
| `extra_vars.harnessMetadata.previous.conversationMessageId` | 32 位小写 hex | 轮内 stepIndex>0 时指向上一步消息 ID | 见 fixture B | [同类] yreidev `harness.go` |

**为什么用 UUIDv7 去连字符**：官方 5.13.2 / 5.13.4 抓包的四件套里轮次/消息 ID 都以 `01a2ac...` 时间前缀开头；yreidev 记录官方 `generateConversationRequestId` / `withModelMessageCorrelation` 用 `uuidv7()` 去连字符；workbuddy2api 2026-10-28 也改成时间有序 UUID。当前 `provider/client.go:730-735` 用 `strutil.RandomHex(16)` 生成完全随机 hex（无版本位/时间前缀），与官方形态不同，应改为 UUIDv7。

### 4.2 稳定性矩阵（同账号）

| 场景 | ConversationID | RequestID（轮次） | MessageID / RequestID | RootRequestID | Trace/ParentSpan | SpanID | stepIndex / previous | contextWindowId |
|---|---|---|---|---|---|---|---|---|
| 同一会话后续用户轮 | 保持 | **新** | 新 | 保持（或按会话根；Phase 2 用轮次 id 简化） | 保持（会话常量） | 新 | 新轮从 0 开始、无 previous | 保持 |
| 同一轮的 tool 续步 | 保持 | 保持 | 新 | 保持 | 保持 | 新 | +1，previous=上一步 MessageID | 保持 |
| 同一轮同号失败重试/排队重发 | 保持 | 保持 | **复用同一值** | 保持 | 保持 | 复用同一 SpanID（建议） | 复用同一 stepIndex 与 previous | 保持 |
| 401 刷新后同号重发 | 保持 | 保持 | 复用 | 保持 | 保持 | 复用 | 复用 | 保持 |
| 新会话 | 新 UUID | 新 | 新 | 新 | 新 trace/parent | 新 | 0 | 新 |
| 网关重启 | 建议持久化恢复（7 天 TTL）；未持久化则新会话 id | 进行中的轮会断开为新轮 | 新 | 新 | 新 | 新 | 新轮 | 若由 (uid, convID) 确定性派生则随新 conv 变新；同会话恢复则不变 |

### 4.3 每账号隔离规则（硬约束）

1. 客户端没有给账号之外的身份，所有上述 ID 必须归属到「本次选中的账号 uid」。换号重试、故障切换、`onExhausted` 路由都必须在新账号上重新分配全部 ID（ConversationID、RequestID、MessageID、RootRequestID、TraceID、ParentSpanID、SpanID、baggage、harnessMetadata 的 contextWindowId 和 previous），并以 `stepIndex=0`、无 previous 的新轮开始。
2. 同一账号内（粘性 pin 未过期、请求前缀相同）多轮保持 ConversationID 不变，从而复用上游隐式前缀缓存。
3. 账号切换后，不得在 `extra_vars.harnessMetadata.previous` 引用旧账号上一步的 messageId；也不得把 `baggage` 中的旧账号 `codebuddy.session_id` / `codebuddy.conversation_request_id` 带到新账号。
4. 多账号共享同一客户端的 `X-Conversation-ID` / `prompt_cache_key` 输入时，必须按 `(uid, clientValue)` 确定性派生（同一 uid+同值稳定；不同 uid 必不同；进程重启/多实例后仍隔离）；禁止「首个账号原样透传」或依赖进程内归属表。workbuddy-cli 的默认 `X-Conversation-ID` 优先级：网关 `SessionKey`（按 `(uid, SessionKey)` 派生）→ 外部显式 `ConversationID`（按 `(uid, clientValue)` 派生）→ 请求级随机 UUIDv7（无会话信号时避免同首句碰撞）；`WireIDs` 注入的最终 ID 原样采用。
5. 这些 ID 不要写进日志全值（尤其 X-Userinfo、Authorization、device token）；诊断日志可记哈希前缀/脱敏。

### 4.4 网关确定性派生（推荐实现，非官方算法；用合成固定时间得到 fixture 值）

官方没有公开 `contextWindowId` / trace 的派生算法（抓包只看到随机/稳定的结果），以下是本契约推荐的实现，满足：同 `(uid, scope)` 稳定、跨账号不同、UUIDv7 合法、无需额外随机状态；测试可注入 `nowMs`。

```text
seed = SHA-256("wbproxy:" + kind + "\x00" + uid + "\x00" + scope)
uuidv7(seed, nowMs):
  bytes[0..5]  = nowMs 的 48 位大端（毫秒）
  bytes[6..15] = seed[0..9]
  bytes[6] = (bytes[6] & 0x0f) | 0x70   // version 7
  bytes[8] = (bytes[8] & 0x3f) | 0x80   // RFC 4122 variant 10xx
  output = 8-4-4-4-12 小写 hex

kind="ctxwin",  scope=X-Conversation-ID,         nowMs=固定合成时间戳(1761140833592) -> contextWindowId（重启稳定）
kind="trace",   scope=X-Conversation-ID                         -> seed[0..16] hex (32 hex) = X-Trace-ID / X-B3-TraceId / baggage.prompt_request_id
kind="pspan",   scope=X-Conversation-ID                         -> seed[0..8] hex (16 hex) = X-B3-ParentSpanId
kind="conv",    scope="session:"+SessionKey 或 "conv:"+外部显式 ConversationID, nowMs=固定合成时间戳 -> 账号隔离后的 X-Conversation-ID
kind="pck",     scope=客户端显式 prompt_cache_key, nowMs=固定合成时间戳 -> 账号隔离后的 prompt_cache_key
```

固定测试时间 `nowMs = 0x019a0c2c7d38 = 1761140833592`、uidA=`00000000-0000-4000-8000-000000000001`、convA=`019a0c2c-7d38-7a10-8f2a-000000000001` 时：`contextWindowId = 019a0c2c-7d38-709f-8808-f68b5f38f7c0`、`trace = de350a733128540ea05ce6c2c4a9b0ee`、`parent = 7c1ba40eaf6141c2`（与 fixture A 一致，对应 WireIDs 注入的最终 ID）；uidA 对 `client-sess-1` 的隔离键 = `019a0c2c-7d38-7b9a-bf2e-3af390a475bf`（fixture D1），uidB = `019a0c2c-7d38-7cfc-9d82-9205b935cd19`（fixture D2）；对显式 ConversationID `convA` 的隔离派生为 `019a0c2c-7d38-7a45-8220-74ee483d85a9`。`conv`/`pck`/`ctxwin` 使用固定合成时间戳，保证跨重启/多实例稳定；`WireIDs` 注入（网关/测试最终 ID）不重新派生。

轮次/消息 ID 派生：`turnId = uuidv7Hex(seed(turn, uid, conversationID + "\x1e" + 本轮最后一个 user 消息的序号/前缀哈希))`；`messageId = uuidv7Hex(seed(msg, uid, conversationID + "\x1e" + turnId + "\x1e" + stepIndex))`。`stepIndex/previous` 按 §3.2 由 `(uid, conversationID, turnID)` 的进程内 Peek/Commit 步状态决定（消息指纹区分重试/工具续步），不由 messages 直接推导。

### 4.5 当前实现差距

- `sessionpin.ConversationTable.ID` 生成 **UUIDv4**（`sessionpin/conversation.go:49-65,94-106`），且只在 `pinKey != ""` 时被注入（`gateway/service.go:976-979`）；未命中时 `provider.BuildProtocolDirectHeaders` 逐请求生成新 UUIDv4（`client.go:732-735`）→ 无会话亲和，前缀缓存不稳。TTL 仅 45 分钟、进程内不持久化。
- 轮次/消息 ID 每次 `Complete()` 随机生成 16 字节 hex（`client.go:730-731`），重试/步骤不保持，无 `harnessMetadata` 步序状态。
- 没有 trace/parent/span/baggage/contextWindowId；有 `RequestTrace` 记录 ConversationID/RequestID/MessageID 到用量日志（`usage_record.go:112-114`），实现 WireProfile 时应同步扩展或在 provider 层统一生成。
- 建议：在 gateway 选号成功后、provider.Complete 之前解析并确定「账号 + 会话 + 轮次 + 是否重试/步骤」，把 ID 集合与 `ChatMeta`（含 stepIndex/previous/contextWindowId）传入 provider；provider 只负责序列化，不自行随机生成。


## 5. 事件上报与设备身份（X-Device-* / X-Device-Token）

### 5.1 GL `/v2/report` 事件（可选，Phase 2 可只做 chat body 的 growthEvent）

证据：magpie `index.mjs:3000-3185`、`report.test.mjs`（GL 5.9.4 真机抓包复现，2026-12-15 前）；workbuddy2api `official_gl_report_head.txt`（2026-12-25 抓包确认 `/v2/report` 请求头）；5.13.x 的 report **事件体**未重新抓包，标为 [同类实现 + 旧抓包]。CN 桌面端不发 `/v2/report` chat 事件；key 账号不发；被截断/拒答/未读完的回复不发。

- 时机与分批：一轮用户发言完成后（响应读到末尾）依次发 3 个 POST，body 为事件数组（JSON 数组），每批单独请求：
  1. `[chat_message_send]`；
  2. `[chat_request_send(若本轮由 user 消息开启), chat_message_response, chat_message_status, chat_request_response(若本轮结束)]`；
  3. `[agent_task_completed, chat_response_complete]`（仅最后一轮/step 结束时）。
- 中途以 `tool_calls` 结束的 step 只发到 `chat_message_response` / `chat_message_status`；`chat_request_*`、`agent_task_completed`、`chat_response_complete` 跟到结束该轮的 step。
- 失败即丢弃，best-effort；不阻塞对话。
- 公共字段（每个事件）：`eventCode`、`buddyId`、`buddyName`、`timezone`、`userId`、`username`、`userNickname`、`product: "SaaS"`、`commit`、`ideName: "WorkBuddy"`、`ideType: "WorkBuddy"`、`ideVersion`、`machineId`、`sessionId`、`extName: "workbuddy-desktop"`、`extVersion`、`os`、`arch`、`osVersion`、`cpuModel`、`timestamp`、`reportDelay`、`releaseDate`、`cpuCores`、`memorySize`（GB 整数，官方 `Math.round(totalmem/1024^3)`，不是字节）、企业号额外企业字段（见 yreidev `desktop.go`）。
- 关键标识字段：`conversationId`、`requestId`、`traceId`、`rootRequestId`、`parentConversationId(空)`、`agentName(空)`、`agentType: "main"`、`codebuddy.session_id`、`codebuddy.conversation_request_id`、`messageId`、`requestModelId`、`requestModelName`；token 统计 `inputToken`/`outputToken`/`totalToken`/`cachedTokens`/`cachedWriteTokens`/`cachedMissTokens`；`finishReason`、`isSuccessful`、`messageErrorCode`、`presentAt`、`firstTokenAt`、`historyCount`、`currentStepCount`、`totalStepCount`、`compactionCount`、`isContextTruncated`、`inputLength` 等。字段全集与顺序见 magpie `reportBase` / `reportEvents`。
- 头：见 §2.3；`Content-Type: application/json;charset=UTF-8`（注意带 charset，与 chat 不同）；`X-Request-ID` 是独立新生成的 32 位 hex（v4 形态，不是对话消息 ID）；携带 `X-Client-*`、`X-Device-Token`（若有）；无 `X-Requested-With`、无 Origin/Referer/Accept-Language。
- `machineId` 证据冲突：yreidev 记录官方 macOS 取 `ioreg` 的 `IOPlatformUUID`（大写 UUID 36 字符，与账号 device_id 同源转大写）；magpie 为保护隐私用 `sha256(hostname|user)` 64 位小写 hex。建议网关按 yreidev 的 macOS 语义做（与 `X-Device-Id` 同源），不采用 magpie 的哈希（其属于插件自身实现）。
- `sessionId`：官方后台事件为空串、内置 CLI 事件为进程随机 UUID；网关可按账号固定一个 UUID。`reportDelay`：官方攒批 2 秒发；网关可立即发并将 timestamp 提前 2 秒（yreidev）或 0（magpie）。

**合成 fixture E（仅展示 `/v2/report` 首批结构与头，非真实数据）**：

```json
{
  "fixture": "E-gl-report-first-batch",
  "note": "事件体来自 magpie 对 GL 5.9.4 抓包的复现（5.13.x 未重抓事件体）；字段值是合成占位，不包含真实账号数据。",
  "expected": {
    "wire": {
      "method": "POST",
      "url": "https://www.workbuddy.ai/v2/report",
      "body_encoding": "identity"
    },
    "headers": {
      "Accept": "application/json, text/plain, */*",
      "Content-Type": "application/json;charset=UTF-8",
      "X-Request-ID": "<fresh 32-hex UUIDv4-ish per request>",
      "X-Client-Version": "5.13.4",
      "X-Client-Platform": "macos",
      "X-Client-Product": "workbuddy-ai",
      "User-Agent": "workbuddy-ai/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0",
      "X-Product": "SaaS",
      "Authorization": "Bearer <REDACTED>",
      "X-User-Id": "00000000-0000-4000-8000-000000000001",
      "X-Domain": "www.workbuddy.ai",
      "Content-Length": "<computed>",
      "Host": "www.workbuddy.ai",
      "Connection": "keep-alive"
    },
    "body": [
      {
        "eventCode": "chat_message_send",
        "buddyId": "",
        "buddyName": "",
        "timezone": "Asia/Shanghai",
        "userId": "00000000-0000-4000-8000-000000000001",
        "username": "fixture-user",
        "userNickname": "fixture-user",
        "product": "SaaS",
        "commit": "<product.json commit>",
        "ideName": "WorkBuddy",
        "ideType": "WorkBuddy",
        "ideVersion": "5.13.4",
        "machineId": "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE",
        "sessionId": "00000000-0000-4000-8000-0000000000aa",
        "extName": "workbuddy-desktop",
        "extVersion": "5.13.4",
        "os": "darwin",
        "arch": "arm64",
        "osVersion": "24.6.0",
        "cpuModel": "Apple M2",
        "timestamp": 1798243200000,
        "reportDelay": 0,
        "releaseDate": 1798102203497,
        "cpuCores": 8,
        "memorySize": 16,
        "conversationId": "019a0c2c-7d38-7a10-8f2a-000000000021",
        "requestId": "019a0c2c7d387a108f2a0000000022",
        "traceId": "019a0c2c7d387a108f2a0000000025",
        "rootRequestId": "019a0c2c7d387a108f2a0000000022",
        "parentConversationId": "",
        "agentName": "",
        "agentType": "main",
        "codebuddy.session_id": "019a0c2c-7d38-7a10-8f2a-000000000021",
        "codebuddy.conversation_request_id": "019a0c2c7d387a108f2a0000000022",
        "messageId": "019a0c2c7d387a108f2a0000000025",
        "requestModelId": "glm-5.3",
        "requestModelName": "GLM-5.3",
        "historyCount": 2,
        "currentStepCount": 1,
        "totalStepCount": 1,
        "compactionCount": 0,
        "presentAt": 1798243200000,
        "isContextTruncated": false
      }
    ]
  }
}
```

### 5.2 设备身份头/字段：范围、证据、选项

| 项 | 出现位置 | 取值/规则 | 证据 | 备注 |
|---|---|---|---|---|
| `X-Device-Token` | 官方第一方桌面端全链路：对话、搜索、登录/auth、刷新、report、外观、专家、模型目录、积分/签到、排队、device auth code（仅配置/取得令牌时） | 腾讯图灵盾（TuringShield）原生 SDK 产出的设备令牌，单行 ASCII 可见字符，可能数十 KiB（ack 上限 64 KiB）；实时/缓存刷新 | [实测-抓包] 2026-12-25 CN/GL 抓包含 `v3:<REDACTED>`；yreidev `docs/device-token.md`；[同类] 各实现 | Linux 网关无法自产真令牌；只能外部提供。不可伪造，不可写死假值 |
| `X-Device-Token-Error` | 官方在无令牌且有错误码时替代发送 | 错误码只留 ASCII 可见字符、截断 ≤64 | yreidev `official-client.md` 抓包/解包 | **网关永不发送**（无真实错误码时不造） |
| `X-Device-Id-List` | 官方拿到 qimei36 时（发起授权、对话） | qimei36（腾讯闭源设备标识 SDK） | yreidev `official-client.md:334-340` | macOS 安装包未带 `qimei-node` 原生库/helper，官方 macOS 一直不发；网关同样**不发**，不造假 |
| `X-Device-Id` | 登录相关：`POST /v2/plugin/auth/state`、auth login、`POST /v2/plugin/auth/sessions/report` | 小写 UUID（与 `X-Channel-Device-Id` 同值），每账号稳定持久化 | yreidev `official-client.md:36-48,452-472`；5.14.1 灰度解包；[未核实] 5.13.x 登录抓包 | **不在 chat 发送**；错发进 chat 反而是多余指纹 |
| `X-Channel-Device-Id` | 同上 | 与 `X-Device-Id` 同值 | 同上 | 同上 |
| `X-Device-Name` | 同上 | `encodeURIComponent(deviceName.slice(0,64))`，如 `MacBook%20Pro` | 同上 | 同上 |
| `X-Client-Platform-Version` | 5.14.1 起 auth/state、auth login、sessions/report；CLI 的 `cli_auth_header_interceptor` 只作用认证/设备上报路径，不进 chat | 形如 `macos/15.6`、`windows/11` | yreidev `official-client.md:34-37` | 5.13.x 是否发送**未确认**；若做登录对齐再加 |
| 事件 body 设备字段 | `/v2/report` | `machineId`、`sessionId`、`os`、`arch`、`osVersion`、`cpuModel`、`cpuCores`、`memorySize`、`extName`、`extVersion`、`commit`、`releaseDate`、`timezone` | yreidev `desktop.go` / magpie `reportBase` | 必须与账号设备画像、TLS 平台、`X-Client-Platform`、`x-stainless-os/arch` 自洽 |

**Phase 2/3 选项（按成本从低到高，建议 Phase 2 只做 0，其他留配置开关）**：

| 选项 | 内容 | 成本 | 适用/证据 |
|---|---|---|---|
| 0. 基线（推荐 Phase 2 默认） | 不发送任何 `X-Device-Id*`；不发送 `X-Device-Token`；不发送 `X-Device-Token-Error`；chat 仅按 §2 发送平台相关非设备头 | 低 | 等价官方「无令牌无错误」状态；yreidev 默认；已验证不影响基础调用 |
| A. 外部 `X-Device-Token` 注入 | 配置优先级：账号级推送/按号目录 > 全局推送/单文件 > 账号凭证缓存/静态配置；读后热缓存（5s）；仅注入第一方桌面端路径，不注入 web/小程序/CDN；状态接口只回前缀/长度/脱敏；不落日志 | 中 | 抓包证据充分；对 CN 短时 401/12153 可能缓解（社区经验，**未核实**）；国际版通常不需要。令牌必须由用户从本人官方桌面端合法取得（或本机安全组件），网关不自造 |
| B. 登录设备头（`X-Device-Id` 等） | auth/state 等登录路径按账号稳定生成小写 UUIDv4，`X-Device-Name: MacBook%20Pro`（平台画像）、可选 `X-Client-Platform-Version: macos/15.6` | 中 | yreidev 已实现并在国内版新号登录实测通过（5.14.1/5.13.x）；5.13.x 是否有这些头**未核实** |
| C. 会话生命周期（sessions/report、heartbeat、status） | 登录后上报在线会话、按服务端 `next_heartbeat_seconds`（~3600s）发心跳、刷新失效时只读探测吊销 | 中高 | yreidev 2026-12-28 实测两域 sessions/report、heartbeat、健康号 status 200；与 chat wire 无直接关系，Phase 2 可不做 |
| D. 本机图灵盾 SDK 取令牌 | 仅 Windows/macOS 官方桌面环境可运行闭源原生 SDK；Linux 网关不可行 | 高/不可移植 | 其它项目在装桌面端的 Windows 机器上现取；本仓库 Linux 部署不选 |

注意：多账号共用同一 `X-Device-Token` 的风控/时效边界未知（yreidev 列为未确认）；若启用，建议按号隔离并设 TTL/过期清理，不在日志/错误中回显。


## 6. TLS / HTTP2 现状与 Phase 3 触发判据

### 6.1 现状（代码 + 本机实测）

| 项 | 现状 | 证据 |
|---|---|---|
| 出站 HTTP 客户端 | Go 标准库 `net/http`；`Transport{ForceAttemptHTTP2: true, ...}`；未配置自定义 `TLSClientConfig`/`TLSNextProto` | `internal/provider/client.go:103-128` |
| TLS 实现/指纹 | Go `crypto/tls`（非 uTLS），ClientHello 的密码套件/扩展/ALPN 顺序与 Node/Electron BoringSSL 不同；仓库零第三方依赖（`go.mod` 仅 module 行；`internal/egress/egress.go` 明确只依赖标准库） | 代码；未做 JA3/JA4 对比（**未实测**） |
| 代理/出口 | `egress` 支持 http/https/socks5/socks5h；`provider.Client.For(proxyURL)` 按代理 URL 复用 client；同代理多账号共享连接池（未按 uid 隔离）；CONNECT 隧道内仍用 Go TLS | `client.go:50-93`；`egress/egress.go` |
| 上游是否支持 h2 | 2026-12-28 本机经 `172.30.66.1:1091` 代理实测 `GET https://www.workbuddy.cn/v3/config` 与 `https://www.workbuddy.ai/v3/config`：`curl --http2` → `http=2 code=200`；`curl --http1.1` → `http=1.1 code=200`；`tls_verify_result=0` | [本机实测] 2026-12-28（无鉴权探测；仅确认协议可达） |
| 我方实际协商协议 | 未在出站日志/指标记录；按 `ForceAttemptHTTP2=true` 与上游能力推断会走 HTTP/2（**未实测**）。官方 CLI 走 HTTP/1.1 | 推断 + 官方基线 |
| 头部线序/大小写 | Go 默认按 key 排序 + CanonicalMIMEHeaderKey；`x-stainless-*` 需小写、缩写头需大写（`X-IDE-*` 等），与抓包不一致 | 代码；抓包头序 |
| 请求体 gzip | 当前未压缩；官方默认 gzip | 当前代码；§3.5 |
| 响应解压 | 当前未显式设 `Accept-Encoding`，由 Go 自动 gzip 解压；官方 chat 期望 `gzip, compress, deflate, br`（br 需额外库） | `client.go` 读取 SSE；yreidev/workbuddy2api 注释 |
| 连接复用 | HTTP/1.1 keep-alive / h2 连接池由 Go 管理；yreidev 记录 GL 曾因复用陈旧空闲连接偶发 503（其 1.16.2-beta.13 修，空闲池 10s + 透明重拨） | [同类] yreidev CHANGELOG；我方未见同类报告（**未核实**） |

### 6.2 官方基线（参考，未在本机独立复测）

- 运行时：Electron `37.10.3`（Chromium `138.0.7204.251`，Node `v22.21.1`）/ BoringSSL；OpenAI Node SDK `7.39.0`；axios `1.16.1`；undici `6.25.0`。
- 传输：yreidev 2026-12-26 用同版 Electron 37.10.3 的 Node 回环 `fetch` 采样，WorkBuddy 两域 **ALPN `http/1.1`**，`JA3 MD5 = 1a3153f314dc13e133dc71d113a81b16`，`JA4 = t13d1812h1_5d04281c6031_ef7df7f74e48`。
- WorkBuddy Electron Node fetch 在 TLS 1.2/1.3 重连时**不恢复会话**（yreidev 2026-11-17 实测：`均未恢复`），网关也不必为 WorkBuddy 开启会话票据缓存。
- 官方不使用 HTTP/3，也不跟随 Alt-Svc（yreidev 对多平台的统一策略；WorkBuddy 未单独说明，按 HTTP/1.1 基线处理）。
- 头顺序与线格式：2026-12-25 抓包 47 个头，见 `official_chat_head.txt` / `headorder.go`；`x-stainless-*` 全小写；`Host`、`Content-Length`、`Accept-Encoding`、`Connection` 在尾部。

### 6.3 Phase 3 触发判据

Phase 2 只做头/体/ID 对齐，**不**默认引入 uTLS 或重写传输；出现下列任一情况才进入 Phase 3：

1. **响应证据触发**：在头/体/ID 已对齐（§2–§4）后，仍出现无法由业务码解释的拒绝：HTTP 403/421/429/503、WAF/挑战页、`12153` 登录后短时失效、`11128 request illegal`、`10085` UA 解析失败、`12403` 等，且同账号同时间用官方桌面端/另一条传输对照正常。必须先做 A/B：同一请求在 `h1.1` vs `h2`、Go TLS vs uTLS 间切换；若降级 h1.1/换 TLS 显著改善，触发。
2. **传输异常触发**：出现与协议相关的偶发故障（GL 间歇 503 `use of closed network connection`、h2 RST/GOAWAY/空闲连接被边缘节点关闭），且关闭 h2 或调整空闲池后消失。此时先做低成本的 ALPN http/1.1/连接池修复，未必需要 uTLS。
3. **指纹对抗触发**：上游开始按 TLS/JA3/JA4、HTTP/2 SETTINGS/帧序、头序/大小写、请求体 gzip 状态做准入（例如纯 Go 客户端在头体一致时仍被系统性拦截，或官方新版本引入新的反自动化校验）。这时才投入 uTLS（Node 22 / Electron 37 BoringSSL 指纹）+ HTTP/1.1-only + 自定义头写入器（保序/保大小写）+ 可选 HPACK/HTTP2 仿真（若仍需 h2）。
4. **设备证明触发**：`X-Device-Token` 从「可选风控」变为对话准入门槛（无令牌稳定 401/12153/11128，带头有真实令牌可过），触发 §5 选项 A/C 的正式实现（仍非 TLS 问题）。
5. **合规/产品目标触发**：明确要求「与官方客户端逐字节传输一致」或进入高风险规模（大量账号、风控升级），由负责人拍板承担 uTLS/依赖与维护成本。

**低成本 Phase 2 预备（建议随 WireProfile 一起做，不引入依赖）**：
- 在 provider 出站日志/诊断指标记录 `resp.Proto`、`resp.TLS.NegotiatedProtocol`（不记敏感头），统计 CN/GL h1.1 与 h2 占比；
- 增加 `wire_http2` 开关（默认保持现状）；置 false 时设置非空 `TLSNextProto` 空表且 ALPN 仅 `http/1.1`（需要自定义 `TLSClientConfig.NextProtos` + 关闭自动 h2；代理 CONNECT 路径同样生效）；
- 做一次「同一请求 h1.1 vs h2」的对照基准（记录成功率/延迟/错误码），为 Phase 3 决策留下数据。

**若触发 Phase 3 的实现边界提醒**：uTLS/req 等第三方依赖与当前「零第三方依赖」策略冲突（`egress` 注释）；需评估二进制体积、供应链与升级维护；代理隧道内也必须使用同一 uTLS 握手（否则经代理与直连指纹不一致）；按账号 uid 隔离连接池（避免多个 `X-User-Id` 复用同一 TCP/TLS 连接）也应纳入同一阶段（yreidev 已做，我方当前按代理共享）。

## 7. 许可与参考注意

- **buddy-proxy**：BSD 3-Clause（仓库 `LICENSE`）。本任务只新增文档，不改代码。
- **`/tmp/yreidev-panel`（workbuddy2api-panel）**：**AGPL-3.0-only**（自 v1.4.0 起；v1.3.0 及更早为 MIT），NOTICE 额外条款要求保留声明、README/界面署名、修改版不得冒充原版，并通过网络提供服务时须按 AGPL 提供完整对应源码。**只能参考其文档/行为事实，不得复制或改写任何代码、注释、文档段落、测试到本仓库**；本契约中的派生公式与状态机为独立重写，不取自其源码实现；若未来需要复用其代码片段，必须单独做许可评估或改为直接依赖并遵守 AGPL。
- **`/tmp/magpie-plugins`**：MIT，可参考；本仓库仍未复制代码。
- **`/tmp/workbuddy2api-panel`（misakano7545 fork）**：MIT（上游 Sliverkiss / linguo2625469 原 MIT 声明保留），可参考；其 `testdata/official_*_head.txt` 是脱敏真实抓包，含真实结构但 token/uid 已替换，不要整段复制进 BSD 仓库的测试数据，需自行合成 fixture（本文 fixture 已全部自合成）。
- **`dsh-connect-workbuddy` 5.40.2**：MIT（LaoDing）；`/tmp/wb-peer`（Agent2Providers 片段）来自其上游项目，仅作参考。
- **官方 WorkBuddy 安装包/CLI**：闭源专有软件；只做黑盒/静态协议事实核对，不在仓库分发其二进制、asar、原生 SDK（如 turing-sdk、qimei）或资源；官方 `product.json` 的 commit/releaseDate/版本仅作协议字段引用。
- **数据卫生**：所有 fixture、UID、UUID、token、`X-Userinfo`、事件字段均为合成占位（`<REDACTED>`/全 0 序列），不含真实客户数据；真实抓包与凭据不得进入仓库、日志或文档。

## 8. 复核清单、证据缺口与 Phase 2 实施顺序

### 8.1 官方版本更新后的复核清单

1. 查两域更新接口（CN `GET https://www.workbuddy.cn/v2/update`、GL `GET https://www.workbuddy.ai/v2/update`）或产品配置，确认桌面端版本、CLI 版本、commit/date；当前基线 CN `5.13.2` / `2.185.0`，GL `5.13.4` / `2.185.0`；注意 CN `5.14.1` 灰度（CLI 2.191.1）切换后需整包重核（UA、`X-Product-Version` 后台头、`X-Agent-Core`、`X-Channel-Type`、SDK/Node 版本）。
2. 解包/重抓至少一条 CN 与一条 GL 的主对话 + 一条 `/v3/config` + 一条 `/v2/report`，逐头比对 §2 表；用 `official_fixture_test.go` 同类方法核头集/大小写/顺序。
3. 若版本号变化：统一更新 WireProfile 常量（region→desktopVersion/cliVersion/product/UA/domain/privateData 默认），跑 fixture A–E；对两域真实账号做最小在线烟雾（成功 200、无 11128/10085/12153）。

### 8.2 尚未核实/需在 Phase 2 验证的点

- **平台抓包缺口**：唯一全量真机抓包是 Windows x64（CN/GL 2026-12-25）；macOS 值来自 yreidev 静态解包与同版 Electron Node 采样，mac 5.13.x 真机抓包未做。`X-Client-Platform: macos` / `x-stainless-os: MacOS` / `arch: arm64` 的来源是静态+同类，不是抓包。
- **GL 对话 UA**：本契约按真机抓包取 `WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0`；yreidev 静态路径默认 `WorkBuddy/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0`，magpie 5.12.5 也为 `workbuddy-ai` 第二段。上线前用 GL 账号 A/B 两个 UA 验证（可能 `/v3/config` 合并清空 applicationName 导致运行时差异），若抓包环境特有的 `/v3/config` 依赖未复现，按网关实际请求链重新抓。
- **`X-Stainless-Timeout`**：抓包 7 个无 Timeout vs yreidev/magpie 8 个含 `1200`；按抓包默认，留开关。
- **`X-Private-Data` 默认值**：官方 CN 个人默认 `false`（允许优化）；本契约默认 `true`（隐私保守，合法官方状态）——这是产品决策，不是纯协议事实；若要求逐项与官方默认一致，配置 `private_data_mode=official`。
- **`X-Feature-Module: local-task`**：仅主对话；辅助/标题链为空串。我方若无辅助链，只发 `local-task`；别把空串当缺省。
- **`X-Auth-Method` / `X-Userinfo`**：个人号已抓包；企业号 `owner_uin` 字段为同类实现推断，未抓包。`X-Id-Source` 仅在账号提供时发，普通账号不发。
- **`X-Root-Request-ID` 语义**：抓包首轮等于 `X-Conversation-Request-ID`，workbuddy2api 注释称为会话根常量；Phase 2 按等于轮次 id 实现，后续若证伪改为会话首个 request id（并按账号隔离持久化）。
- **trace/parent-span 的稳定性**：来自 workbuddy2api 2026-12-02 GL 11 条抓包（会话常量），与 yreidev 采用的「trace=conversationRequestID、无 parent」不同；本契约采用抓包证据（会话级 trace/parent，独立于轮次 id）。需在 CN/GL 各复抓验证。
- **`contextWindowId`**：派生公式为网关自定义；官方真实算法/何时换新（compaction 边界）未确认；抓包只看到字段存在与形状。
- **`growthEvent` 与 `/v2/report`**：5.13.x 事件体未重新抓包；官方是否用它们发每日积分/活跃未证实；chat 的 growthEvent 已实现但**默认关闭**（`CODEBUDDY_WIRE_GROWTH_EVENT` 显式开启且 GL+user 发言才写），`/v2/report` 未实现（Phase 3 候选），不影响主链路。
- **`X-Device-Token`**：生产上是否需要、多账号共用边界、Turing SDK 刷新周期、`X-Device-Token-Error` 语义未核实；网关默认不发；如启用按 §5 选项 A。`X-Device-Id` 等登录头在 5.13.x 是否默认发送未核实（5.14.1 解包确认新增 `X-Client-Platform-Version`）。
- **传输层**：我方实际是否 h2、Go TLS JA3/JA4 与官方差值、上游是否做 TLS/h2 风控均未实测；见 §6。`Accept-Encoding` 中 br 未支持；`X-Stainless-Timeout`、头序/大小写、JSON 字段顺序与 `max_completion_tokens` 别名等残余差异是否影响准入未验证。
- **body gzip** 已由 yreidev 2026-12-28 在线验证，但我方网关/代理链未实测；实施保留 415（仅响应体含 gzip/encoding 解析失败特征）/400+11101+gzip 特征时的明文回退并按进程记住开关，泛化 415 不触发禁用。
- **搜索/资料/OAuth/账单**等其它出站面当前是不同旧 UA（§2.4），Phase 2 需决定是否一并统一到 region 常量；若只改 chat，仍存在同一账号多条链路 UA 不一致的混合指纹（建议至少把版本/UA 常量集中，按路由族取 chat/RPC/axios）。

### 8.3 Phase 2 实施建议顺序（供实现任务参考）

1. 抽出单一 WireProfile 模块/配置：`region`（cn/global）→ 版本、产品名、聊天/RPC UA、域名、private-data 默认、平台画像；`product=workbuddy` 才启用 `workbuddy-cli`。
2. 实现 §4 ID 生成/隔离/步序追踪（sessionpin 层），把 `ConversationID`、turnID、messageID、trace/parent/span、contextWindowId、stepIndex/previous 传入 provider。
3. 重写 `BuildProtocolDirectHeaders` 的 WorkBuddy 分支（或新 WireProfile 头构造器）：按 §2.1 输出全部头，删除 §2.1 明确不发的头；保留 `ExtraHeaders` 覆盖优先级（但禁止覆盖 WireProfile 关键头除非显式调试开关）。
4. 重写 `Complete` 的 body 构造：应用 §3.1–§3.5（reasoning 收敛后补 `reasoning_summary`、补 `extra_vars`、GL growthEvent 可选、max_completion_tokens 翻译、无 HTML 转义、gzip + 回退、不补 prompt_cache_key）。
5. 用 fixture A–D 建单测（合成输入→头/体逐字段断言）；加一个「换账号隔离」和「同轮重试/工具续步」测试；加 `private_data_mode` 与 growthEvent 开关测试。
6. 线上小流量验证 CN/GL 各一账号：核对 200、无 11128/10085/12153、usage/缓存命中与 IE 不变量无回归；打开协议日志观察 h2/h1.1；再放量。
7. 记录所有残余差异（§8.2）进 `docs/operations` 或本文件更新，作为 Phase 3 输入。

---
*本文档为 Phase 2 只读研究产出，未修改任何生产源码/测试/配置，未提交。*

### 8.4 运行观测（2026-12-29 追加）

- `GET /direct-admin/api/wire-profile` 除 profile/headerNames 外返回 `protoStats`（chat 出站 `resp.Proto` + TLS `NegotiatedProtocol` 计数，来自 provider 进程内观测，不存头/凭据）与 `wireHttp2Disabled`（当前 `CODEBUDDY_WIRE_HTTP2=0` 开关状态）。
- 生产 legacy 实测：global chat 200 后 `protoStats` 为 `{"HTTP/2.0|alpn=h2": 1}`，说明当前出口链实际协商 HTTP/2。
- `CODEBUDDY_WIRE_HTTP2=0` 可关闭 ForceAttemptHTTP2/ALPN（现有开关，仅 http/1.1）用于 A/B；切换前仍建议单账号/区域 canary 并观察 11128/10085/12153 与 protoStats。
