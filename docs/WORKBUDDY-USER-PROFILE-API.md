# WorkBuddy 用户画像 API 契约（buddy-proxy direct-admin）

- 状态：只读研究与契约文档（2026-12-28）；**不改生产源码**，不提交、不部署。
- 范围：buddy-proxy `direct-admin` 的 WorkBuddy 账号资料画像（账号资料/身份列表/企业账号/脱敏）。数据源只用 WorkBuddy 账号自身 API，不涉及阅读器/fanqie。
- 证据来源：
  - 本地参考实现：`/tmp/workbuddy2api-panel`（misakano7545 版，`internal/upstream/profile.go`、`profile_test.go`、`panel.go`、README issue #94）、`/tmp/yreidev-panel`（`internal/upstream/refresh_identity.go`、`login.go`、`headers.go`、`web.go`、`profile.go` 及测试）、`/tmp/workbuddy2api`（`internal/upstream/client.go`、`internal/auth/auth.go`、`cmd/login/main.go`）、`/tmp/magpie-plugins/packages/workbuddy/index.mjs`、`/tmp/wb-peer/a2p_refresh.rs`、`a2p_accounts.rs`、`a2p_contract.rs`、`brim_usage.cs`、已安装插件 `dsh-connect-workbuddy@5.40.2`（`lib/index.js`、`lib/host-heartbeat-8vqpsbRv.js`、`CHANGELOG.md` issue #267/#268/#269/#124、`docs/PRIVACY.md`）；以及官方开放平台文档 `https://open.workbuddy.cn/docs/openapi`（2026-12-28 抓取）。
  - 实测端点来自本任务上游已给出的实测记录（CN `/v2/plugin/account`、`/v2/plugin/accounts`、`/console/account`；GL `/v2/plugin/accounts`），本文不重新用真实账号打上游、不输出任何真实 token/手机号/邮箱/uin。
- 阅读约定：**“键缺失/为 null/为空串/仅空白”在本契约里默认都算“上游没给”**，除非某节明确说明“nullable 字段的缺失与空串在官方 refresh identity diff 中不同”。

## 0. 结论摘要（TL;DR）

1. **主端点用 `GET /v2/plugin/accounts`**：
   - CN：`https://www.codebuddy.cn/v2/plugin/accounts`（也可用 `/v2/plugin/account`，返回单个对象）；
   - GL：`https://www.codebuddy.ai/v2/plugin/accounts`（返回 `data.accounts[]`）；
   - 账号的登录域/令牌签发域必须与请求 host 一致（国际版 `workbuddy.ai` 与 `codebuddy.ai` 两把钥匙不互通；见 §2）。
2. **请求头分两族，不能混用**：
   - **插件/桌面请求框架头族**（`/v2/plugin/accounts`、`/v2/plugin/account`、刷新后身份核对）：`Authorization: Bearer <accessToken>`、`Accept: application/json, text/plain, */*`、`X-Requested-With: XMLHttpRequest`、`X-Request-ID`、`X-Product: SaaS`、`X-User-Id`、`X-Domain`、`User-Agent`；企业号再加 `X-Enterprise-Id` + `X-Tenant-Id`（同值），有部门全名时加 `X-Department-Info`。个人号**不发**企业头；企业头三件套（`X-User-Id` + `X-Enterprise-Id` + `X-Tenant-Id`）要么一起发，要么都不发。
   - **官网 Web 头族**（仅作为 `/console/account` 降级）：`Authorization: Bearer` + `x-client-platform: web` + `Origin: https://www.workbuddy.cn` + `Referer: https://www.workbuddy.cn/profile/account-settings` + `User-Agent`（旧 panel profile.go）；或 Web Cookie + `x-client-platform: web` + `Referer` + 浏览器 UA（yreidev `webJSON`，GET 不带 Origin）。两族不要互相补头。
3. **旧 `/v2/plugin/login/account` 已不可靠**：issue #267/#268/#269 记录它对任意凭据回 `12151:not choose login account` + 空 `data`；只能作为“仍服务该端点的 host”的兜底，且必须要求返回非空 `uid`。**绝不能用它做资料刷新。**
4. **隐私硬约束**：原始 `phoneNumber`、`email`、`uin`、`wechatOpenId`、`mpOpenId`、`oneidAccountId`、`uniqueUserId`、access/refresh token **不返回、不落日志、不落盘原文**；对外只允许掩码或布尔/枚举。`uin` 在 CN 就是手机号，dsh-connect-workbuddy 明确“`uin` 不得下发给浏览器/接口（仅内部 id 用）”。`avatarUrl` 默认只给 `hasAvatar`，或经允许名单/去 query 后才可展示。
5. **显示名**：`preferredName = displayName(桌面本地) → enterpriseUserName(桌面本地) → nickname(资料接口)`；不得用手机号/邮箱/uin/`preferred_username` 作为显示名；企业凭证的 `nickname` 是登录别名，不能天然当姓名（issue #124）。
6. **身份匹配**：`uid` 严格一致；`enterpriseId`/`type` 仅在两边都有值时要求一致，空值按“未知”处理、不覆盖本地；多身份按官方 `mergeCurrentAccountDetails` / BrimDeck 优先级在 `uid` 相同的行里选；**有歧义不自动切换**。
7. **刷新语义**：refresh token 一次性轮换，**先持久化新令牌，再只读拉资料做身份核对**；核对失败或身份漂移不得丢掉已轮换的新令牌，也不得用空值覆盖旧身份；漂移要标记/告警（或隔离），由用户重新登录/显式选择身份。
8. **企业账号**：无消费者签到（上游 `10001`）；积分必须走 `POST /billing/meter/get-enterprise-user-usage`（无 `/v2` 前缀；`limitNum - credit`，`limitNum == -1` 表示不限）；个人积分端点对企业号会回 **HTTP 200 + 空 `Accounts`**，不能当 0；模型目录/对话/企业用量需带 `X-Enterprise-Id` + `X-Tenant-Id`（+ 有部门时的 `X-Department-Info`）。
9. **官方 OpenAPI 个人资料 API（open.workbuddy.cn/docs/openapi）不适用**：它是第三方应用 OAuth 2.1（`client_id`/`client_secret`、`redirect_uri`、scope）的 `Authorization: Bearer <openapi access_token>`，只返回 nickname/avatar 并提供手机号匹配校验，拿不到 uid/uin/企业身份/多身份列表，也不是我们账号的 plugin token。

## 1. 同类项目做法对照

说明：表中“账号头”= `Authorization`、`X-User-Id`、`X-Domain`；“框架头”= `Accept`、`X-Requested-With`、`X-Request-ID`、`X-Product: SaaS`、`User-Agent`。`/v2/plugin/*` 请求按桌面官方实现**不发** `Origin`/`Referer`/`Accept-Language`（`Accept-Language` 仅积分包查询等个别接口另加）。

| 项目 | 端点与用途 | 关键请求头 | 字段读取 | 隐私边界 | 身份匹配 / 刷新语义 |
| --- | --- | --- | --- | --- | --- |
| **workbuddy2api-panel**（旧版 profile.go，issue #94） | `GET {webBase}/console/account`（CN `https://www.workbuddy.cn`；GL 按 domain 走 `codebuddy.ai/workbuddy.ai`）；手动全量余额刷新时同步昵称 | `Authorization: Bearer`、`Accept`、`x-client-platform: web`、`Origin: https://www.workbuddy.cn`、`Referer: https://www.workbuddy.cn/profile/account-settings`、`User-Agent` | 只解析 `uid` + `nickname`；兼容 `{code,data:{...}}` 信封与顶层平铺 `{uid,nickname}`；**不解析** `phoneNumber` 等 | 响应含 `phoneNumber`，在解析层丢弃；不落日志/不透传；昵称同步只由手动刷新触发，后台定时器不调；空昵称按失败；uid 不一致报错防串号 | 仅昵称同步：`SetNickname` 写回 auth 文件；不处理多身份/企业 |
| **yreidev/workbuddy2api-panel**（新版，`refresh_identity.go` 等） | 登录：CN `GET /v2/plugin/account`，GL `GET /v2/plugin/login/account?state=`；刷新后核对：CN `GET /v2/plugin/account`，GL `GET /v2/plugin/accounts`；昵称：`GET {webBase}/console/account` 经 `webJSON`（Cookie 登录态，非 Bearer） | 框架头 + 账号头：`Authorization`、`X-User-Id`、`X-Domain`、企业号 `X-Enterprise-Id` + `X-Tenant-Id`、有部门全名 `X-Department-Info`；刷新后取账号用 `refreshUserAgent`，CN `X-Domain` 用令牌 domain（缺省 `www.workbuddy.cn`），GL 固定 `www.workbuddy.ai`；Web `/console/account`：Cookie + `X-Client-Platform: web` + `Referer` + 浏览器 UA，GET 不带 Origin | 登录读取 `uid,nickname,enterpriseId,departmentFullName,type,oneidAccountId,idp`；刷新读取 `uid,type,enterpriseId,nickname,departmentFullName,oneidAccountId,idp,lastLogin`；profile.go 只解析 `uid,nickname` | `/console/account` 只取 nickname/uid，丢手机号；不落日志；Web 企业头只带 `X-Enterprise-Id`（不带 `X-Tenant-Id`）；token 永不外显 | 官方 `isPersonalEdition`（enterpriseId 空且 type 非 ultimate/exclusive）；`matchRefreshedAccount`：uid 相同→(type+enterpriseId 精确 1 个)→(有 enterpriseId 时 enterpriseId 匹配 1 个)→(无 enterpriseId 时 lastLogin 真且个人版判定相同 1 个)→否则保留本地；`mergeRefreshedAccount`：hit 有键才盖、type 保留本地、idp 本地有而合并为空时保留本地、昵称只认非空；`refreshIdentityDiff` 比对 `type,oneidAccountId,departmentFullName,idp,tokenType,domain`（**nil 键与空串不同**）；**先落盘新令牌**，再只读取账号，差异/失败只记 WARN、保留新令牌 |
| **workbuddy2api 原版** | 无资料刷新端点；登录 poll `GET /v2/plugin/login/account?state=` 取 `uid,nickname`；`RefreshToken` 只打 `/v2/plugin/auth/token/refresh` | 刷新：框架头 + `X-Domain` + `X-Refresh-Token` + `X-Auth-Refresh-Source: plugin`；login/account：Bearer + `X-Domain` + 部分 `X-No-*` | 只存 `uid,enterpriseId,nickname`（嵌套/扁平 auth 文件） | 不读手机/邮箱；不校验刷新后身份 | 刷新只更新 token/domain，无身份核对；登录靠 login/account |
| **dsh-connect-workbuddy 5.40.2** | OAuth 登录资料：先 `GET {base}/v2/plugin/account`，失败/无 uid 再回退 `/v2/plugin/login/account`；CN base `https://www.codebuddy.cn`，GL 按凭据域（默认 `www.workbuddy.ai`，`workbuddy.ai` 与 `codebuddy.ai` 令牌不互通） | `Authorization: Bearer`、`Accept: application/json`、`X-Domain: <token.domain>`（缺失 X-Domain 时 DSH 自己的框架头另补，账号接口最小头见 collectAccount）；jwt 仅作最后兜底 | 资料字段 `uid/Uid/userId/UserID`、`nickname/NickName/ScreenName`、`uin/Uin`、`enterpriseId/EnterpriseId`、`domain`；JWT 兜底 `sub,nickname,uin,preferred_username`；**不读 `phoneNumber`** | 隐私契约：`uin`（CN 即手机号）**不得下发给浏览器/接口**，只作内部稳定 id 种子；`toWebAccount` 不再转发 uin；手机号故意不读；工作簿/卡片只允许昵称、到期、积分等；`PRIVACY.md` 禁止真实手机号/邮箱/uin/token/昵称进仓库；报告账号展示用 `preferredAccountName`，uin 仅最后兜底 | 新端点返回非空 uid 才接受，12151 空 data 不算身份；身份全空拒绝保存（防所有号哈希到同一 vault id，#267/#268/#269）；`preferredAccountName = displayName → enterpriseUserName → nickname`（空白跳过，#124）；企业号 `type: ultimate` 走企业用量，消费者签到直接跳过（#124）；`mergeCredentialDisplayNames` 跨副本保留 displayName/enterpriseUserName |
| **Agent2Providers**（`/tmp/wb-peer/a2p_*.rs`） | 导入/公开视图；续期后：CN `GET /v2/plugin/account`（data 单对象），GL `GET /v2/plugin/accounts`（`data.accounts[]`） | `a2p_contract::framework_headers`：`Accept`、`X-Requested-With`、`X-Request-ID`、`X-Product: SaaS`、UA（daemon 用 edition UA，否则 chat_ua）+ `auth::build_auth_headers`（Bearer、X-User-Id、X-Domain 等） | 身份行读取 `uid,type,enterpriseId,nickname,enterpriseName,oneidAccountId,departmentFullName,idp,lastLogin`；公开视图只含 uid/name/nickname/type/enterpriseId/enterpriseName/tokenTail/hasRefreshToken/edition/endpoint/expires 等 | 公开视图不回 token 原文（只 tokenTail）、不回手机/邮箱/openId；导入 secret 保留 oneidAccountId 等（**与本文推荐“oneid 不落原文”不同**，不要照抄这一点）；JWT 仅用于解码 sub 校验 | 令牌必须变化且非空；JWT `sub`（若有）必须等于本地 uid；rows 过滤 uid 相同；旧 enterprise 空→优先个人行；非空→精确 enterpriseId，否则只接受空 enterpriseId 行；旧 type 非空→精确 type，否则只接受空 type 行；最终必须恰好 1 行，否则 `409 refresh_identity_mismatch`；合并只取**非空**字段（type,oneidAccountId,departmentFullName,idp,nickname,enterpriseName + domain/tokenType）；合并后校验旧的非空字段未变；空值不判变、不覆盖旧值 |
| **BrimDeck**（`brim_usage.cs`） | 登录/资料：`GET /v2/plugin/accounts`（各 edition origin：WorkBuddy/WorkBuddy AI/CodeBuddy/CodeBuddy CN）；企业用量另调 | `Authorized`：`Authorization: Bearer`、`X-User-Id`（非空才发）、`X-Domain`（非空才发）、`Accept-Language: zh/en`、`Accept: application/json`、`User-Agent: BrimDeck/1.0`；企业用量加 `X-Enterprise-Id` + `X-Tenant-Id` | `uid`、`enterpriseId`（number 或 string；`"personal"`→空串）、`enterpriseName` 或 `enterprise.name`、`isCurrentOneIdEnterprise`、`isCurrentOneIdPersonal`、`lastLogin`、`type`；不解析手机/邮箱/openId/头像 | 只存 uid/enterpriseId/name；不输出个人敏感字段；User-Agent 明确 BrimDeck/1.0 | 跳过 uid 空/含控制字符、enterpriseId 含控制字符的行；**enterpriseId 空但 (isCurrentOneIdEnterprise 或 type ∈ ultimate/exclusive/enterprise) 的行跳过**（无企业 id 不能调企业用量）；身份优先级 current（isCurrentOneIdEnterprise 或 isCurrentOneIdPersonal）→ lastLogin → 其他；按 `(Uid, EnterpriseId)` 去重；企业积分 `POST /billing/meter/get-enterprise-user-usage`（先试 `/v2` + 该路径，404/405 回退无 `/v2`），`limitNum == -1` 表示不限，`credit` 是已用；企业续期只在首个身份/有 refreshToken 时执行 |
| **magpie workbuddy 插件** | 登录 poll `/v2/plugin/login/account?state=`；企业身份补全/导入时 `GET /v2/plugin/accounts` | accounts 列表只发 `Authorization: Bearer` + `X-Domain`；登录 poll 额外 `X-No-User-Id/X-No-Enterprise-Id`；聊天/积分另有完整头 | 登录 `who` 含 `uid,nickname,phoneNumber,enterpriseId,type,enterpriseName`；`plain()` 保留 `nickname,phoneNumber,uid`；`enterpriseOf` 读 `accounts[]` 的 `uid,enterpriseId,enterpriseName,type,lastLogin` | **隐私弱点，不要照抄**：用 `phoneNumber` 作显示名兜底，`plain()` 保留 phoneNumber；`private-data.test.mjs` 只针对 `X-Private-Data` 头，不是 PII 脱敏测试 | `enterpriseOf`：`/login/account` 有 enterpriseId/enterpriseName 直接用；否则（企业/非 personal）从 accounts[] 按 uid 过滤有 enterpriseId 的行，再按 type 相同/唯一 lastLogin/唯一行挑；`sameAccount`：uid 相同且 enterpriseId 相同才算同一账号，缺一端返回 undefined；同一人的个人与企业号共享 uid 与 nickname，所以显示名需加企业后缀区分 |
| **buddy-proxy 现状** | 无任何 `/v2/plugin/account(s)` 调用；登录资料来自 JWT claims/登录回包；`/console/account` 未接入 | provider 请求已用 `X-Product: SaaS` 等；oauth 刷新头见 `oauth.go`；admin 账号摘要已脱敏 proxy/token preview | `accounts.Account` 有 `EnterpriseID/TenantID/DepartmentFullName`、`AuthStatus.UserID/UserName/UserNickname`；无头像/多身份/企业标识列表 | **现状风险**：`oauth.AccountFromTokenData` 用 JWT `email` → `preferred_username` → `sub` 依次作 `userID`，`userName`/`label` 也可能落 email；`accountimport.toAccount` 同样用 JWT email/preferred_username/sub 覆盖 uid | 刷新 `MergeRefreshedToken` 只更新 token 字段并保留 `EnterpriseID/TenantID/DepartmentFullName`，**不验证刷新后身份**；无多身份结构；账号 ID 为本地 `Account.ID` |

### 1.1 对照后的关键校验结论

- **端点分歧**：只有 Agent2Providers 与 yreidev 在**刷新后**做身份核对；Agent2Providers 选 CN `/v2/plugin/account` + GL `/v2/plugin/accounts`，yreidev 相同；BrimDeck 只用 `/v2/plugin/accounts`（两种站点），magpie 只在企业身份补全时读 `/accounts`；dsh-connect-workbuddy 在 OAuth 登录时先读 `/v2/plugin/account`（CN/GL 同一路径都试），再回退旧 `/login/account`。
- **刷新后身份核对的两派语义**：
  - **严格派（Agent2Providers）**：身份不一致/无法确认即 `409 refresh_identity_mismatch`，不替换本地身份；空值不判变、不覆盖旧值。
  - **宽松派（yreidev 官方对齐）**：旧 refreshToken 是一次性轮换，**新令牌先落盘**；取账号失败或身份字段 diff 只记 WARN，保留新令牌；身份字段不更新，等待后续重登/人工处理。
  - **推荐给 buddy-proxy**：采用“yreidev 的令牌优先持久化 + Agent2Providers 的空值安全合并 + 显式漂移标记”。理由：buddy-proxy 目前刷新失败会丢新 RT；上游对 RT 一次性轮换，丢弃已轮换 RT 会导致账号彻底失效。**绝不**因资料接口暂时失败而阻止令牌落盘，也**绝不**静默改写 uid/enterprise/type。
- **单对象 vs 列表**：CN `/v2/plugin/account` 返回**单个 data 对象**；CN、GL 的 `/v2/plugin/accounts` 都返回 `data.accounts[]`。推荐统一走 `/accounts` 拿多身份；CN 需要“当前登录身份”时可用 `/account` 交叉验证（同字段）。
- **旧端点不可当刷新来源**：`/v2/plugin/login/account` 的 12151 空 data 会制造“空身份 → 所有账号哈希到同一 id”的事故（dsh-connect-workbuddy #267/#268/#269）；任何调用都必须 `uid` 非空才接受。
- **隐私不是软要求**：同批参考里 magpie 把 `phoneNumber` 当 name 持久化、yreidev/Agent2Providers 存 `oneidAccountId` 原文，这些与 buddy-proxy 本任务要求冲突，**不采用**。

## 2. CN / GL 差异

| 维度 | CN（国内版） | GL（国际版） |
| --- | --- | --- |
| 插件 API host（实测） | `https://www.codebuddy.cn` | `https://www.codebuddy.ai` |
| 官网/登录 host | `https://www.workbuddy.cn`（web 控制台/账号资料；登录域与插件域可不同但同一套账号体系） | `https://www.workbuddy.ai`（桌面默认登录 base）；`workbuddy.ai` 与 `codebuddy.ai` **各自签发令牌、互不通用**（dsh-connect-workbuddy 注释；BrimDeck 把 WorkBuddy AI 映射到 workbuddy.ai、CodeBuddy 映射到 codebuddy.ai） |
| 资料主端点 | `GET /v2/plugin/accounts`（`data.accounts[]`）或 `GET /v2/plugin/account`（`data` 单对象）均实测 200 | `GET /v2/plugin/accounts`（`data.accounts[]`）实测 200；`/v2/plugin/account` 未作为 GL 核对端点使用 |
| 旧登录资料端点 | `/v2/plugin/login/account?state=`（旧；12151 风险） | 同；yreidev 登录仍走它，dsh-connect-workbuddy 已改为先 `/v2/plugin/account` 后兜底 |
| 实测字段 | `uid,nickname,avatarUrl,uin,type,lastLogin,isCreator,isAdmin,pluginEnabled,deployStatus,accountType,sso{domain,domainModifiedTimes},idp,areaInfoComplete,oneidAccountId,uniqueUserId,isCurrentOneIdEnterprise,isCurrentOneIdPersonal,isFirstLogin,loginMethod,wecomStatus,phoneNumber,wechatOpenId,mpOpenId,logOutEnable`；参考实现还读 `enterpriseId,enterpriseName,departmentFullName`（可能为空/缺失） | `uid,nickname,uin,type,...`，**有 `email`**；**无 `avatarUrl` / `phoneNumber` / `loginMethod`**；参考实现（BrimDeck/magpie/A2P）依赖 `enterpriseId,enterpriseName,isCurrentOneIdEnterprise,isCurrentOneIdPersonal,lastLogin,type`；`departmentFullName/idp/oneidAccountId` 可能缺失/null |
| 账号类型 | 观测到 `personal` / `ultimate` / `exclusive` / `enterprise` 等；个人版判定见 §4.2 | 同；`enterpriseId` 可能是 number、string、`"personal"` 或缺失/null；`enterpriseName` 可能在 `enterprise.name` |
| 企业头 | 桌面/框架请求：`X-Enterprise-Id` + `X-Tenant-Id`（同值），有部门全名加 `X-Department-Info`；Web 控制台只带 `X-Enterprise-Id` | 同左（BrimDeck 企业用量加两个头；插件 catalog 读三件套） |
| 企业用量 | `POST /billing/meter/get-enterprise-user-usage`（无 `/v2` 前缀）；个人端点对企业号返回空 `Accounts` | 同左；BrimDeck 先试 `/v2/billing/meter/get-enterprise-user-usage`，404/405 再回退无 `/v2`；dsh-connect-workbuddy 直接无 `/v2` |
| 签到 | 有消费者签到；但企业网关对成员一律 `10001`（企业号无消费者签到） | 无成长/签到体系（dsh-connect-workbuddy 注释）；企业号同样不走消费者签到 |
| Web 控制台资料 | `GET https://www.workbuddy.cn/console/account`：旧 panel 用 Bearer + `x-client-platform: web` + Origin/Referer；yreidev 用 Cookie + web 头（GET 无 Origin）；响应可能含 `phoneNumber`，只取 nickname/uid | yreidev 注释：国际版账号资料 web 页也 200（Cookie 形态）；但**不作为资料主路径**，字段与语义未在本文契约中依赖 |
| 隐私重点 | `phoneNumber`、`wechatOpenId`、`mpOpenId`、`oneidAccountId`、`uniqueUserId`、`avatarUrl`、`uin`（=手机号）、`sso.domain` | `email`、`uin`、`oneidAccountId`、`uniqueUserId`；无手机号但有邮箱；无头像 URL |

### 2.1 域与令牌的绑定（容易踩）

- 国际版有两套品牌域：`www.workbuddy.ai`（WorkBuddy AI / 桌面默认）与 `www.codebuddy.ai`（CodeBuddy / 官方国际站）。dsh-connect-workbuddy 明确指出：**“workbuddy.ai 与 codebuddy.ai 两把钥匙各自签发，混用会被网关拒绝”**；BrimDeck 为每个 edition 维护独立 origin 与 session key。
- 因此资料请求的 origin **必须按账号自己的登录域/令牌签发域选择**，不能简单按实时站点配置选全局 host；也不要在 401 时直接换另一个品牌域重试（可能把 token 发错受众）。
- CN 的插件 API 与官网 host 不同（`codebuddy.cn` vs `workbuddy.cn`），但同一账号体系；`X-Domain` 填账号 `Domain`（实测/参考里 CN 常见 `www.workbuddy.cn` 或登录 domain，GL 常见 `www.workbuddy.ai`）。**buddy-proxy 代码口径**：`account.Domain` 优先；缺失时回退请求 endpoint 的主机名；再缺失回退站点默认（CN `www.codebuddy.cn` / GL `www.codebuddy.ai`）。
- 本文实测的 CN `https://www.codebuddy.cn/v2/plugin/account(s)` 与 GL `https://www.codebuddy.ai/v2/plugin/accounts` 可作为**默认 host**；若账号的 `BaseURL`/`Domain` 明确指向 `workbuddy.ai` 或 `workbuddy.cn`，优先使用该 host，按账号绑定而不是全局猜。

## 3. 推荐端点 + 头 + 降级

### 3.1 端点与降级顺序

| 优先级 | CN | GL | 用途 / 说明 |
| --- | --- | --- | --- |
| 主 | `GET {cnBase}/v2/plugin/accounts` | `GET {glBase}/v2/plugin/accounts` | 多身份完整资料；返回 `data.accounts[]`。CN 实测 200，GL 实测 200。 |
| 备1 | `GET {cnBase}/v2/plugin/account` | 不假设存在（GL 未实测该单对象路径） | 返回 `data` 单对象；同一字段；仅用于 CN 当前身份兜底或交叉核对。 |
| 备2 | `GET https://www.workbuddy.cn/console/account` | 不推荐（未在本文契约中验证字段） | **只取 `uid` + `nickname`**；响应可能含 `phoneNumber` 等，解析层丢弃；不是完整画像来源。 |
| 最后 | 本地缓存 / 登录 JWT | 同左 | 仅作显示兜底：JWT `sub` 只可作 uid 种子，不作为鉴权/身份变更依据；**不得**把 JWT `email/preferred_username/nickname/uin` 写入画像字段或显示名。 |

- **禁止**用 `/v2/plugin/login/account` 做资料刷新/身份核对；若某 host 确实只服务它，需 `data` 含非空 `uid` 才接受，且该请求需要登录 `state`，不适合定时/刷新场景。
- `{cnBase}` 默认 `https://www.codebuddy.cn`；`{glBase}` 默认 `https://www.codebuddy.ai`；账号 `BaseURL`/`Domain` 明确的 `workbuddy.ai`/`workbuddy.cn` 按其自身 host 发送（令牌签发域不可跨品牌混用）。
- 降级只在 **404/405/501** 或 **结构不含 `accounts`/`data`** 时发生；**401/403 不降级换域**，按令牌失效处理；429/5xx/超时按瞬时错误处理（保留旧画像、标记 stale）。
- `/console/account` 降级要求：`uid` 存在且与本地 uid 一致（不一致报错防串号）；`nickname` 非空才更新；业务错误 `code != 0` 当失败；响应可能有两种形态（`{code:0,data:{...}}` 信封、顶层平铺 `{uid,nickname}`），需都能解。

### 3.2 请求头清单

**A. 插件/桌面请求框架头族（推荐主用）**

| 头 | 值 | 适用 |
| --- | --- | --- |
| `Authorization` | `Bearer <accessToken>` | 始终（token 不落日志） |
| `Accept` | `application/json, text/plain, */*` | 始终 |
| `X-Requested-With` | `XMLHttpRequest` | 始终 |
| `X-Request-ID` | 每请求新随机 UUIDv4 去连字符 / 32 位 hex（旧的 `X-Request-ID` / `X-Request-Id` 大小写按 HTTP 语义等价） | 始终 |
| `X-Product` | `SaaS` | 始终（桌面 product.json deploymentType） |
| `User-Agent` | 该站点/版本的官方或已配置客户端 UA（沿用 buddy-proxy 现有 provider UA；CN 与 GL/CodeBuddy/WorkBuddy 版本可不同） | 始终；不要凭空改浏览器 UA |
| `X-User-Id` | 本地已知的账号 `uid`（与 Bearer 对应） | 有 uid 时；**企业头三件套的闸门** |
| `X-Domain` | 裸 host（无 scheme）；优先级：`account.Domain` > 请求 endpoint 主机名 > 站点默认 CN `www.codebuddy.cn` / GL `www.codebuddy.ai` | 始终 |
| `X-Enterprise-Id` | 规范化后的 `enterpriseId` | 仅企业号；与 `X-Tenant-Id` 同值 |
| `X-Tenant-Id` | 同 `X-Enterprise-Id` | 仅企业号；与 `X-Enterprise-Id` 同时发 |
| `X-Department-Info` | `departmentFullName` 原文 | 仅企业号且部门全名非空；空/缺失不发 |

- **企业头三件套规则**（dsh-connect-workbuddy）：`X-User-Id` + `X-Enterprise-Id` + `X-Tenant-Id` 同发同不发；仅有 `X-Enterprise-Id` 而无 `X-User-Id` 会导致上游按个人/错误 roster 返回（实测 `/v3/config` 空 roster）；`X-Department-Info` 独立，有部门全名才加。
- 个人号（`isPersonalEdition` 为真）发送企业头会改变上游答案/可能报错，必须省略。
- 这一族**不要**补 `Origin`/`Referer`/`Accept-Language`/`X-Client-Platform`（官方桌面请求框架不发；混入可能改变网关指纹）。

**B. 官网 Web 头族（仅 `/console/account` 降级）**

两套已见实现，选一种并保持完整，不要拼接：

| 形态 | 头 | 备注 |
| --- | --- | --- |
| Bearer + web（旧 workbuddy2api-panel） | `Authorization: Bearer`、`Accept: application/json, text/plain, */*`、`x-client-platform: web`、`Origin: https://www.workbuddy.cn`、`Referer: https://www.workbuddy.cn/profile/account-settings`、`User-Agent` | 实测 2026-10-01 无需 Web Cookie；不含 `X-Product`/`X-User-Id`/`X-Domain`/`X-Requested-With` |
| Cookie + web（yreidev `webJSON`） | 登录态 Cookie（从 Web 会话取得，**不落 token 日志**）、`Accept`、`x-client-platform: web`、`Referer: https://www.workbuddy.cn/profile/account-settings`、浏览器 UA、`Sec-CH-UA*`/`Accept-Language`/`Sec-Fetch-*`；GET **不带 Origin**；企业号只加 `X-Enterprise-Id` | 不发送 `Authorization`/`X-User-Id`/`X-Domain`/`X-Tenant-Id`/`X-Product`/`X-Request-ID`/`X-Requested-With`；需维护 Cookie 会话，复杂度高 |

- `POST` 时才带 `Origin`；`GET` 浏览器同源请求不带 `Origin`（yreidev web 实测）；旧 panel profile.go 的 GET 带 Origin 也实测可用，属于旧 CLI 头形态；两者不要混。

### 3.3 超时、重试与刷新流程

- 资料 GET：超时 4s（A2P 续期核对 4s；yreidev CN 取账号 4s；登录取账号 4s），可配置上限不超过 8s；单次刷新核对遇 429/5xx/网络/超时**最多重试 1 次只读 GET**（yreidev 只重试 GET 一次，绝不重放 POST refresh）。
- 不再高频轮询：画像仅在登录成功、手动刷新资料、令牌续期后核对、显式切换身份时拉取；缓存成功结果并带 `fetchedAt`；后台余额定时器**不**触发资料接口（workbuddy2api-panel 的隐私/触达原则）。
- **刷新令牌流程（推荐）**：
  1. `POST /v2/plugin/auth/token/refresh`（body `{}`，`X-Refresh-Token`、`X-Auth-Refresh-Source: plugin`、`X-Domain`）。旧 RT 一次性轮换，**响应一到立即原子落盘新 accessToken + refreshToken（及过期时间）**；不要等资料核对结果。
  2. 用新 token 发 `GET /v2/plugin/account(s)` 核对身份（主端点见 §3.1）。
  3. 核对成功：按 §4 规则选身份、合并字段；仅更新非空/可信字段；写回画像缓存。
  4. 核对失败/超时/空列表：令牌保留；画像保留旧值并标 `stale=true` / `identityVerified=false`；告警但不由本步骤丢 token。
  5. 身份漂移（uid/type/enterprise 冲突、nullable 身份字段变化）：令牌保留；**不覆盖本地身份/不自动切换**；标记 `identityDrift`（字段名不含原值/敏感值）并停止该账号自动路由/提示重新登录，交由用户显式处理。
- **不要**在刷新失败时把账号直接删除或把 token 清空；若 `Refresh` 返回 401/403/12153（会话死）才标记 `needsReauth`。

## 4. 归一化 Profile JSON 与多身份结构

### 4.1 字段隐私级别

| 级别 | 字段 | 处理 |
| --- | --- | --- |
| S0 密钥 | `accessToken`, `refreshToken`, `bearer`, `X-Refresh-Token`, `device_token`, Cookie | 永不进入 Profile API/日志/缓存；只允许布尔 `hasToken`/`hasRefreshToken` 或现有摘要中的已掩码预览 |
| S1 直接 PII/稳定标识 | `phoneNumber`, `email`, `uin`, `wechatOpenId`, `mpOpenId`, `oneidAccountId`, `uniqueUserId` | 原始值不返回、不落日志、不落盘原文；仅输出掩码或布尔（见 §5）；`oneidAccountId` 如确需用于 diff，使用本地 keyed HMAC 或仅在内存中比较，不持久化原文 |
| S2 组织身份 | `uid`（内部键，可返回给 admin 但避免进日志）、`enterpriseId`, `enterpriseName`, `departmentFullName`, `idp`, `sso.domain` | 只给已鉴权的 admin；`enterpriseId` 用于选择身份/企业头；`departmentFullName` 用于 `X-Department-Info`；不进错误文本/日志；`sso.domainModifiedTimes` 不采集 |
| S3 展示/状态 | `nickname`, `preferredName`, `avatar`（仅 presence/安全 URL）, `type`, `accountType`, `isCreator`, `isAdmin`, `pluginEnabled`, `deployStatus`, `areaInfoComplete`, `isFirstLogin`, `loginMethod`（枚举）, `wecomStatus`（枚举）, `logOutEnable`, `isCurrentOneIdEnterprise`, `isCurrentOneIdPersonal`, `lastLogin` | 可给 admin 展示；nickname 仍不进日志；布尔/枚举归一化 |

### 4.2 规范化规则

- 字符串字段：`trim`；去控制字符；长度上限（uid/enterpriseId 建议 ≤ 256，nickname ≤ 100 存储/显示截断，token ≤ 32768 仅内部校验）。
- `uid`：非空，允许字符集 `[A-Za-z0-9_-]`（workbuddy2api-panel 的 `validUID`，ideally UUID）；用于文件名/路径前必须校验，禁止路径穿越；含控制字符的行整行丢弃（BrimDeck）。
- `enterpriseId`：可为 JSON number 或 string；number 用原始十进制文本（不要经 float 丢精度）→ string；`"personal"`（trim、忽略大小写）→ `""`；缺失/null/空串 → `""`（未知）；含控制字符的行丢弃。
- `enterpriseName`：取 `enterpriseName`，缺失时取 `enterprise.name`（BrimDeck/magpie）；trim。
- `type`：trim + lower；缺失/null → `unknown`（但保留“键缺失”标记用于 §4.4 对比）；观测值 `personal`/`ultimate`/`exclusive`/`enterprise`。
- `isPersonalEdition(enterpriseId, type)`（官方口径）：`trim(enterpriseId) == ""` 且 `lower(type)` 不属于 `{ultimate, exclusive}`。
- `isEnterprise`（展示/选路用）：`enterpriseId != ""`，或 `type` 属于 `{ultimate, exclusive, enterprise}`，或 `isCurrentOneIdEnterprise == true`。
- **BrimDeck 特判**：`enterpriseId == ""` 且（`isCurrentOneIdEnterprise == true` 或 `type ∈ {ultimate, exclusive, enterprise}`）的行无法带企业头调用企业用量；标记 `enterpriseIdMissing=true`，不作为可用的企业身份（不要发送空企业头）。
- `lastLogin`：归一为布尔（BrimDeck/magpie 视 truthy；yreidev `jsonTruthy` 把缺失/null/false/0/空串当假）；若上游给字符串/数字，按“非空且非 0”为真；不要把时间戳原文当布尔返回。
- `isCurrentOneIdEnterprise` / `isCurrentOneIdPersonal`：仅严格 JSON `true` 为真。
- `accountType` 与 `type`：保留两者；`accountType` 若缺失用 `type` 兜底（需标注来源）。
- `loginMethod`：归一化为枚举 `phone | wechat | qq | email | unknown`（映射不了的值 → `other`/`unknown`，不返原文）；`wecomStatus` 归一化为 `linked | unlinked | unknown`。
- `avatarUrl`：默认不返回；仅返回 `avatar: { hasAvatar: bool, url?: string }`。若产品确需展示：仅允许 `https://`、拒绝 URL 中 userinfo/query/fragment（或直接丢弃 query）、host 走允许名单、不跟随重定向、服务端不代抓（避免 SSRF/追踪）；头像 URL 不进日志。

### 4.3 推荐 Profile JSON（admin 响应）

```json
{
  "schemaVersion": 1,
  "accountId": "acct_demo_cn_0001",
  "site": "domestic",
  "uid": "u-demo-cn-0001",
  "isEnterprise": false,
  "type": "personal",
  "accountType": "personal",
  "preferredName": "示例用户",
  "preferredNameSource": "nickname",
  "nickname": "示例用户",
  "displayName": null,
  "enterpriseUserName": null,
  "avatar": { "hasAvatar": true, "url": null },
  "status": {
    "pluginEnabled": true,
    "logOutEnable": false,
    "deployStatus": "normal",
    "isCreator": false,
    "isAdmin": false,
    "isFirstLogin": false,
    "areaInfoComplete": true
  },
  "loginMethod": "phone",
  "wecomStatus": "unlinked",
  "contact": {
    "phone": { "present": true, "masked": "100****0000" },
    "email": { "present": false, "masked": null }
  },
  "links": {
    "wechat": true,
    "mp": false,
    "oneid": true,
    "uniqueUserId": true
  },
  "enterprise": {
    "present": false,
    "enterpriseId": null,
    "enterpriseName": null,
    "departmentFullName": null,
    "idp": null,
    "ssoDomain": null
  },
  "identities": [
    {
      "identityKey": "0fc852267916ce61",
      "uid": "u-demo-cn-0001",
      "isEnterprise": false,
      "type": "personal",
      "enterpriseId": null,
      "enterpriseName": null,
      "isCurrentOneIdEnterprise": false,
      "isCurrentOneIdPersonal": true,
      "lastLogin": true,
      "selected": true
    }
  ],
  "currentIdentityKey": "0fc852267916ce61",
  "fetchedAt": 1799999999000,
  "source": "accounts",
  "stale": false,
  "identityVerified": true,
  "identityDrift": []
}
```

多身份（同 uid 的个人号 + 企业号）示例：

```json
{
  "uid": "u-demo-cn-0001",
  "isEnterprise": false,
  "preferredName": "示例用户",
  "identities": [
    { "identityKey": "0fc852267916ce61", "uid": "u-demo-cn-0001", "isEnterprise": false, "type": "personal", "enterpriseId": null, "enterpriseName": null, "isCurrentOneIdEnterprise": false, "isCurrentOneIdPersonal": true, "lastLogin": true, "selected": true },
    { "identityKey": "feba7cfd93182b02", "uid": "u-demo-cn-0001", "isEnterprise": true, "type": "ultimate", "enterpriseId": "ent-demo-0001", "enterpriseName": "示例企业", "isCurrentOneIdEnterprise": false, "isCurrentOneIdPersonal": false, "lastLogin": false, "selected": false, "enterprise": { "enterpriseId": "ent-demo-0001", "enterpriseName": "示例企业", "departmentFullName": null, "idp": null } }
  ],
  "currentIdentityKey": "0fc852267916ce61"
}
```

- `identityKey` 定义（本地稳定、不透明）：`sha256("wb-identity-v1\n" + site + "\n" + uid + "\n" + enterpriseIdNorm + "\n" + typeLower).hex.slice(0,16)`；示例值已按此算法计算（`domestic`/`u-demo-cn-0001`/personal = `0fc852267916ce61`；同一 uid + `ent-demo-0001` + ultimate = `feba7cfd93182b02`；GL 示例见 §7）。
- `preferredName` 优先级：`displayName`（桌面本地 auth 文档 account.displayName）→ `enterpriseUserName`（桌面本地）→ `nickname`（资料接口）；空白串跳过；都没有时显示 `账号 <uid前8位>` 或“未命名账号”，**不得回退手机号/邮箱/uin/`preferred_username`**。
- `displayName`/`enterpriseUserName` 不是资料接口字段；由 buddy-proxy 在导入/打开桌面凭据时保存，并由 `mergeCredentialDisplayNames` 式合并保留（缺失不覆盖旧值）；企业凭证 nickname 常是登录别名（dsh-connect-workbuddy #124）。
- `identities[]` 每条只保留身份/组织字段与安全展示字段；个人敏感字段只在 profile 顶层聚合一次（掩码/布尔），不要在每个 identity 内重复原始 PII。
- `selected/currentIdentityKey` 以**本地已绑定的 (uid, enterpriseId, type)** 为准；`isCurrentOneId*` 仅作上游参考/候选，不自动改本地绑定。

### 4.4 身份匹配 / 刷新核对规则（可直接实现）

**A. 官方 `mergeCurrentAccountDetails` / `normalizeAndAssertRefreshedAuthority`（yreidev 对齐）**

给定本地旧身份 `old = {uid, type, enterpriseId, oneidAccountId?, departmentFullName?, idp?, tokenType?, domain?}` 与新令牌下的行集合 `accounts[]`：

1. 取 `uid == old.uid` 的行；为空 → 没有匹配（保留本地，不更新身份）。
2. `same`：`(old.type 缺失 或 acc.type.trim.lower == old.type)` 且 `acc.enterpriseId == old.enterpriseId`；若恰好 1 行 → 选中。
3. `byEnt`：`old.enterpriseId != ""` 且 `acc.enterpriseId == old.enterpriseId`；若恰好 1 行 → 选中。
4. `byLast`：`old.enterpriseId == ""` 且 `lastLogin` 为真 且 `isPersonalEdition(acc) == isPersonalEdition(old)`；若恰好 1 行 → 选中。
5. 都不成立 → 匹配为空，保留本地（不覆盖）。
6. 合并（hit 有该键才写）：`nickname` 只认非空；`departmentFullName`/`oneidAccountId`/`idp` 用指针区分“键缺失”与“键存在且为空串”；`type` 保留本地，仅本地缺失时取 hit；若本地 `idp` 非空而合并后为空，沿用本地；`enterpriseId` 本地有则保留、不会被资料覆盖。
7. 身份 diff（仅当本地 `type` 非缺失时）：比较刷新前 vs 合并后（加上令牌响应的 `tokenType`、`domain`，本地 domain 为空按缺失）的 `type, oneidAccountId, departmentFullName, idp, tokenType, domain`；**`nil/缺失` 与 `""` 算不同值**；任何差异 → 漂移（官方视为身份变化）。

**B. Agent2Providers 宽容变体（空值不判变、不覆盖旧值）**

1. `uid` 必须一致；候选行取 uid 相同。
2. 旧 `enterpriseId` 为空 → 优先保留 `acc.enterpriseId` 为空的行；旧非空 → 先找 `acc.enterpriseId == old.enterpriseId`，找不到则保留 `acc.enterpriseId` 为空的行（若最终为空 → 企业不一致报错）。
3. 旧 `type` 非空 → 先找完全相同的行，找不到则保留 `type` 为空的行；否则账号类型冲突。
4. 过滤后必须**恰好 1 行**，否则 `409 refresh_identity_mismatch`。
5. 仅合并“存在且非空”的字段：`type, oneidAccountId, departmentFullName, idp, nickname, enterpriseName` + 令牌的 `domain, tokenType`；空/null/空白不覆盖旧值。
6. 合并后校验旧的**非空**字段 `type, oneidAccountId, departmentFullName, idp, domain, tokenType` 没有变化；变化 → 冲突，不替换本地身份。

**C. 给 buddy-proxy 的落地建议（推荐）**

- 主匹配用 A 的 1–5（官方行为，含 lastLogin + 个人版判定），因为 A 覆盖企业/个人同 uid 且不靠昵称。
- 合并用 B 的“非空才写 + 旧非空不得变”，即：**空/缺失/显式空串一律不覆盖本地旧值**（本地有值而上游显式空串 → 不写、记 `identityDriftReason=fieldCleared` 告警，不静默清除）。
- 选中的行与本地旧身份冲突（uid 不同 / 非空 enterpriseId 不同 / 非空 type 不同）→ `identityDrift`，保留新 token，保留本地绑定，停止自动切号并提示重登；不采用“重试/切到新 uid”之类自动修复。
- 若无法唯一匹配（0 行或多行歧义）→ 不更新身份；`identityVerified=false`；保留旧画像；记录不含敏感字段的告警。
- `oneidAccountId`/`uniqueUserId` 原文只允许在本次请求内存中参与比较；持久化/日志改用布尔或 keyed HMAC（本文不强制 hash 算法，但禁止原文落盘与返回）。

### 4.5 多身份选择与 `isEnterprise`（展示/选路）

1. 先按本地绑定 `(enterpriseId, type)` 精确匹配的行（同 uid）→ 唯一则选中；
2. 否则看 `isCurrentOneIdEnterprise || isCurrentOneIdPersonal` 为真的行 → 唯一则选中；多行时用 `lastLogin` 优先，仍不唯一→歧义；
3. 否则 `lastLogin` 为真且 `isPersonalEdition` 与本地一致的行 → 唯一则选中；
4. 否则若只有 1 行 → 选中；否则歧义（不自动切，返回 `selection: "ambiguous"`，让用户显式选择）。
5. 不同身份用 `(uid, enterpriseId)` 作去重键（BrimDeck）；同一人个人/企业号同 uid 但 enterpriseId 不同，必须并存（magpie `sameAccount` 同理）；显示名相同/相似不能作为合并依据。
6. `isEnterprise` 只决定“是否展示企业标记/是否需要企业头/是否走企业用量”；不决定本地账号归属。绑定切换只由显式 UI 操作/重新登录完成，不由资料刷新自动完成。

## 5. 安全与脱敏清单

| 字段/对象 | 原始值敏感度 | 落盘 | Admin API 返回 | 日志/错误消息 | 允许的对外形式 |
| --- | --- | --- | --- | --- | --- |
| `accessToken` / `refreshToken` / `bearer` / `X-Refresh-Token` / `device_token` / Web Cookie | 最高（可直接接管账号） | 仅凭据存储（现有 auth 存储），不进画像缓存 | **永不返回** | 永不记录，包括 Authorization/X-Request-ID 相邻头；错误消息不得包含上游 raw body | 仅 `hasToken`/`hasRefreshToken` 或现有摘要的 `MaskSecret` 掩码预览（如已有）；画像接口不返回 |
| `phoneNumber` | 高（完整 PII） | **不落原文** | **不返回原文**；仅 `present` + `masked` 或 `hasPhone` | 不记录 | 掩码：保留前 3 后 4，中间 `****`（如 `100****0000`）；长度不足 7 → `***`；或只给布尔 |
| `email` | 高 | **不落原文** | 仅 `present` + `masked` 或 `hasEmail` | 不记录 | 掩码：本地部分首字符 + `***@` + 域名（`demo.user@example.com` → `d***@example.com`）；域名若属敏感组织可整段 `***`；或只给布尔 |
| `uin`（CN 即手机号） | 高（dsh-connect-workbuddy 明确禁止下发） | **不落原文**；仅内部 id 可在内存/现有稳定哈希使用（不把 uin 写进显示/接口/日志） | **不返回**；最多 `hasUin`，不建议返回掩码数字 | 不记录；不用于昵称/描述/报错 | 仅 `hasUin: bool`（如确需掩码：`***` + 末 2 位）；绝不作为显示名或浏览器字段 |
| `wechatOpenId` / `mpOpenId` | 高（可关联微信账号） | **不落原文** | 仅 `links.wechat` / `links.mp` 布尔 | 不记录 | 布尔 `true/false` |
| `oneidAccountId` / `uniqueUserId` | 高（跨系统稳定标识） | **不落原文**；若身份 diff 必须，存 keyed HMAC 或只存 presence，内存中比较 | 仅 `links.oneid` / `links.uniqueUserId` 布尔（不返回原始/前缀） | 不记录 | 布尔；如需 diff 仅本地 hash |
| `avatarUrl` | 中（可能含追踪参数/标识） | 不落原文（可存 `hasAvatar`） | 默认仅 `avatar.hasAvatar`；URL 默认 `null` | 不记录 | 仅 `https`、去 query/fragment、host 允许名单；不服务端代抓；或只给布尔 |
| `sso.domain` / `domainModifiedTimes` | 中（组织信息） | 可只存 domain；不存修改时间 | 可仅 admin 展示 `ssoDomain`；`domainModifiedTimes` 不采集 | 不记录 | 只在已鉴权 admin 的 enterprise 块返回 |
| `enterpriseId` / `enterpriseName` / `departmentFullName` / `idp` | 中（组织身份；部门全名可识别个人） | 仅内部身份/请求头需要时存（enterpriseId/department/idp）；不进日志 | admin 已鉴权接口可返回（用于展示/编辑身份），但不要返回原始 PII；`departmentFullName` 仅需要时返回；公共/导出界面可隐藏 | 仅记录字段名/是否存在，不记录值 | 内部使用；如展示可保留原文给 admin，但错误/日志必须省略 |
| `nickname` | 中（可能含真实姓名） | 可存（显示用） | admin 可展示；`preferredName` 按优先级 | **不记录 raw 日志**；只记录 accountId/uid8 或脱敏标签 | 展示字段；导出/截图遵守 PRIVACY 规则 |
| `uid` | 中（内部稳定账号键） | 存 | admin 可返回（页面需要）；公共接口不返回 | 可用短 uid/hash 作日志标签，避免完整 uid 进外部错误 | 内部键；文件名/路径必须校验字符集 |
| `type` / `accountType` / `isAdmin` / `isCreator` / `pluginEnabled` / `deployStatus` / `isCurrentOneId*` / `lastLogin` / `loginMethod` / `wecomStatus` / `areaInfoComplete` / `isFirstLogin` / `logOutEnable` | 低-中 | 可存归一化值 | 可返回布尔/枚举 | 可记录枚举/布尔 | 归一化枚举/布尔，不返原始未知长字符串 |

### 5.1 通用脱敏实现要求

- **解析即丢弃**：上游 JSON 仅在一次性结构体/临时 map 中解析所需字段；未列入白名单的字段立即丢弃，不写入 `map[string]any` 透传、不 `fmt` 整个响应、不写 debug dump。
- **错误脱敏**：上游错误正文可能回显令牌/PII/trace；统一映射为稳定错误码 + 简短自有文案；最多保留 HTTP 状态与业务 code（数字），不拼 raw body/raw URL query；`WWW-Authenticate` 仅保留 scheme/error 枚举，不含 token。
- **日志字段白名单**：`accountId`、`site`、`uid`（可截断/哈希）、`outcome`、`errorCode`、`durationMs`；禁止 `nickname`、手机/邮箱/uin/openId/oneid/uniqueUserId、`enterpriseName`、部门全名、完整 URL query、请求头。
- **响应缓存**：Profile 接口已鉴权（沿用 direct-admin 鉴权/CSRF/安全头）；`Cache-Control: no-store`；不写静态页面；不返回上游原始响应。
- **fixture/文档**：只用明显假值（见 §7）；禁止真实 token/手机号/邮箱/uin/昵称/路径用户名；不要用可逆马赛克，截图用不透明遮盖或裁切（dsh-connect-workbuddy PRIVACY）。
- **现有 JWT 风险（只记录，不在本任务改码）**：`internal/oauth/oauth.go::AccountFromTokenData` 与 `internal/accountimport/import.go::toAccount` 会把 JWT `email` / `preferred_username` 放进 `userID`/`userName`/`nickname`，并把 `preferred_username` 当昵称兜底；后续实现画像时应把 JWT email/preferred_username 从展示/身份字段剔除（只允许非 PII 的 `sub` 作最后兜底），否则资料接口脱敏了、登录路径仍会泄露邮箱/手机号。

## 6. 错误 / 空值 / 切换 / 企业账号 / OpenAPI 边界

### 6.1 错误处理矩阵

| 上游结果 | 归类 | 画像处理 | 令牌/身份处理 |
| --- | --- | --- | --- |
| HTTP 401，或业务码表示未授权（如 1002） | 令牌失效 | 保留旧画像，`stale=true`，`identityVerified=false` | 尝试 refresh；refresh 失败/12153 → `needsReauth`；**不清空旧画像/身份** |
| HTTP 403 | 禁止/风控 | 保留旧画像，记录错误码 | 不自动重试刷号；标记错误；人工排查 |
| HTTP 429 | 限流 | 保留旧画像，指数退避，不继续打 | 不判身份变化 |
| HTTP 5xx / 超时 / 网络错误 | 瞬时 | 保留旧画像；只读 GET 最多重试 1 次 | 令牌不因核对失败被丢弃；已轮换 RT 必须保留；下次再核对 |
| 200 + 业务 code != 0 | 业务错误 | 按 code 分类；不解析/不透传 raw body；保留旧画像 | 12151（旧 login/account）= 空资料，换端点或等重试；12153 = 会话死，`needsReauth` |
| 200 + code=0 + `data` 为 null/空对象，或 `accounts: []` | 空资料 | 保留旧画像；标记 `profileEmpty`；不把空名字当改名；不把空值覆盖旧昵称/身份 | 若在登录场景且无 uid → **拒绝保存该登录**（#267/#268/#269 事故），不得用空 uid 哈希成同一账号 |
| JSON 解析失败 / 非对象 / `data` 类型不对 | 解析错误 | 保留旧画像；错误码 `profile_parse_error` | 不更新身份；令牌保持已落盘状态 |
| 行缺 `uid` / uid 含控制字符 / uid 非允许字符 | 无效行 | 跳过该行；若没有有效行则失败 | 不得用 nickname/uin/email 顶替 uid；不得路径穿越 |
| 返回 uid 与本地 uid 不一致 | 串号/换号 | 拒绝更新画像；`identityMismatch` | **绝不自动切号**；保留本地绑定；提示重新登录/新建账号 |
| 多行相同 uid 无法唯一匹配 | 身份歧义 | 不选/不覆盖；`selection: "ambiguous"`；展示 identities 让用户选 | 不自动切换；显式选择后才改绑定 |
| 字段缺失 / null / 空串 / 空白 | 未知 | 不覆盖本地旧值；nullable 字段区分“键缺失”和“显式空串”用于 diff 告警（见 §4.4） | 只有非空且与旧值不同的非空值才算变化；旧非空→上游显式空串按漂移告警，不静默清除 |
| 昵称为空/缺失 | 未知 | 保留旧昵称；不要用 uid/手机号/邮箱顶替 | 不改变身份；`nickname` 只认非空 |

### 6.2 账号切换 / 同 uid 多身份

- **账号切换 ≠ 身份切换**：上游返回不同 uid → 直接判定串号，不自动把凭据绑到新 uid；需用户重新登录并走新增/替换流程。
- **同一 uid 的个人号 / 企业号**：共享 uid、nickname、uin（magpie 注释），但 enterpriseId/type 不同；`(uid, enterpriseId)` 是唯一身份键，不能用 uid 单独判等；BrimDeck 按此去重。
- **不自动从个人切企业或反向**：旧 enterpriseId 为空时匹配优先个人行；旧企业非空时优先同 enterpriseId；只有用户显式选择或重新登录才换绑定。
- **不把 `isCurrentOneId*` 当绑定变更命令**：它只是上游“当前登录身份”的提示，用于候选排序/展示；本地绑定以已存 identity 为准。
- **同昵称不同 uid** 视为不同账号；不能用昵称做 key（workbuddy2api-panel 以 uid 为 key；magpie 同账号需 uid+enterpriseId）。

### 6.3 企业账号边界

- **无消费者签到**：企业号对消费者签到接口一律 `10001`；定时签到应直接跳过企业身份（dsh-connect-workbuddy #124 测试），不要浪费请求/记失败。
- **企业积分**：必须走 `POST /billing/meter/get-enterprise-user-usage`（无 `/v2` 前缀；BrimDeck 先试 `/v2` + 路径，404/405 回退无 `/v2`）；需要 `X-Enterprise-Id` + `X-Tenant-Id`（+ 部门）；响应常见 `{credit, limitNum, cycleResetTime}`（可被 `Data` 包裹）；`credit` **已用**，余额 `limitNum - credit`（不小于 0），`limitNum == -1` = 不限量；`data` 缺数字/解析失败要报错，**不能显示 0**。
- **个人积分端点对企业号**：HTTP 200 + 空 `Accounts` 列表 —— 形状合法但内容为假，不能当“余额 0”或“无套餐”；按企业身份改走企业端点。
- **模型目录/对话/企业用量请求头**：`X-User-Id` + `X-Enterprise-Id` + `X-Tenant-Id` 必须同发；有部门全名加 `X-Department-Info`；`X-Domain` 按登录域；缺 `X-User-Id` 而只发企业头会导致上游按错误 roster 返回（空模型列表）。
- **企业身份行缺 enterpriseId**：即使 `type=ultimate/exclusive/enterprise` 或 `isCurrentOneIdEnterprise=true`，没有 enterpriseId 就不能带企业头/调企业用量；BrimDeck 直接跳过；本契约标记 `enterpriseIdMissing` 并排除出可执行企业身份，不发送空头。
- **Web 控制台企业头**：网页只带 `X-Enterprise-Id`，不带 `X-Tenant-Id`/`X-User-Id`/`X-Domain`/`X-Product`（yreidev web.go）；仅用于 `/console/account` 降级的 Cookie 形态。
- **签到/成长**：企业号跳过；GL 无成长/签到体系（dsh-connect-workbuddy 注释）。

### 6.4 官方 OpenAPI 个人资料 API 为何不适用

- 端点：`GET https://www.workbuddy.cn/openapi/v2/user/profile`，返回 `{nickname, avatar}`；`POST /openapi/v2/user/phoneverification`（scope `user.contact.readable`）只返回手机号是否匹配，不返回真实号/脱敏号。
- 认证：第三方应用 OAuth 2.1（开放平台注册应用 → `client_id`/`client_secret` → `/openapi/v2/authorize` → 回调 code → `POST /openapi/v2/token` 换 `access_token`/`open_id`/`scope`/`expires_in`）；权限为 `user.profile.readable`、`user.task.readable` 等应用授权 scope。
- **不适用原因**：我们的凭据是 WorkBuddy 账号的 plugin session token（由 `/v2/plugin/auth/token` 签发，带 `X-Product`/`X-User-Id`/`X-Domain` 等桌面框架头），不是开放平台第三方应用的 OAuth 访问令牌；没有 `client_id/client_secret` 与 `open_id` 授权链；OpenAPI 只给 nickname/avatar（+手机号匹配布尔），**拿不到 uid/uin/email/enterpriseId/多身份/企业用量**，无法用于身份核对、企业选路或我们定义的画像。
- 仅当未来 buddy-proxy 需要“让用户通过开放平台第三方应用授权”时才有意义；那属于另一条产品集成链路，不是 direct-admin 账号资料源。

## 7. 脱敏 Fixture 样例（全部为合成假值）

> 以下值均为手工构造的占位假值；`10000000000`/`100000000001` 是明显非真实号码/UIN 占位；邮箱用 `example.com`；token 字段不出现。禁止把真实抓包粘贴进 fixture。

### 7.1 CN `GET /v2/plugin/accounts` 原始响应（合成）

```json
{
  "code": 0,
  "msg": "OK",
  "data": {
    "accounts": [
      {
        "uid": "u-demo-cn-0001",
        "nickname": "示例用户",
        "avatarUrl": "https://example.com/avatar-demo.png",
        "uin": "100000000001",
        "type": "personal",
        "lastLogin": true,
        "isCreator": false,
        "isAdmin": false,
        "pluginEnabled": true,
        "deployStatus": "normal",
        "accountType": "personal",
        "sso": { "domain": "example.com", "domainModifiedTimes": 0 },
        "idp": "",
        "areaInfoComplete": true,
        "oneidAccountId": "oneid_demo_0001",
        "uniqueUserId": "uniq_demo_0001",
        "isCurrentOneIdEnterprise": false,
        "isCurrentOneIdPersonal": true,
        "isFirstLogin": false,
        "loginMethod": "phone",
        "wecomStatus": "unlinked",
        "phoneNumber": "10000000000",
        "wechatOpenId": "wx_demo_openid_0001",
        "mpOpenId": "mp_demo_openid_0001",
        "logOutEnable": false
      },
      {
        "uid": "u-demo-cn-0001",
        "nickname": "示例用户",
        "avatarUrl": "https://example.com/avatar-demo.png",
        "uin": "100000000001",
        "type": "ultimate",
        "enterpriseId": "ent-demo-0001",
        "enterpriseName": "示例企业",
        "departmentFullName": "示例部门/研发",
        "lastLogin": false,
        "isCurrentOneIdEnterprise": false,
        "isCurrentOneIdPersonal": false,
        "oneidAccountId": "oneid_demo_0001",
        "idp": "",
        "loginMethod": "phone",
        "phoneNumber": "10000000000",
        "logOutEnable": false
      }
    ]
  }
}
```

### 7.2 CN `GET /v2/plugin/account` 单对象（合成）

```json
{ "code": 0, "msg": "OK", "data": { "uid": "u-demo-cn-0001", "nickname": "示例用户", "type": "personal", "enterpriseId": "", "phoneNumber": "10000000000", "uin": "100000000001", "isCurrentOneIdPersonal": true, "lastLogin": true } }
```

### 7.3 GL `GET /v2/plugin/accounts` 原始响应（合成）

```json
{
  "code": 0,
  "msg": "OK",
  "data": {
    "accounts": [
      {
        "uid": "u-demo-gl-0001",
        "nickname": "Demo User",
        "uin": "100000000002",
        "type": "personal",
        "email": "demo.user@example.com",
        "lastLogin": true,
        "isCurrentOneIdEnterprise": false,
        "isCurrentOneIdPersonal": true,
        "enterpriseId": "personal",
        "enterpriseName": ""
      },
      {
        "uid": "u-demo-gl-0001",
        "nickname": "Demo User",
        "uin": "100000000002",
        "type": "exclusive",
        "email": "demo.user@example.com",
        "enterpriseId": 900000000001,
        "enterprise": { "name": "Demo Org" },
        "departmentFullName": "Demo Dept",
        "lastLogin": false,
        "isCurrentOneIdEnterprise": true,
        "isCurrentOneIdPersonal": false
      }
    ]
  }
}
```

- GL 行没有 `avatarUrl`/`phoneNumber`/`loginMethod`；`email` 存在但只能掩码/布尔；`enterpriseId` 可能是数字，必须用原始十进制转字符串；`"personal"` → 空串。该响应归一化后：personal 行 `isEnterprise=false`，enterprise 行 `isEnterprise=true`、`enterpriseId="900000000001"`、`enterpriseName="Demo Org"`。

### 7.4 `/console/account` 降级响应（只取 uid/nickname；合成）

```json
{ "code": 0, "msg": "OK", "data": { "uid": "u-demo-cn-0001", "nickname": "新昵称", "phoneNumber": "10000000000", "email": "demo.user@example.com" } }
```

```json
{ "uid": "u-demo-cn-0001", "nickname": "平铺昵称", "phoneNumber": "10000000000" }
```

- 期望：只得到 `(uid, nickname)`；`phoneNumber`/`email` 在解析层被丢弃，任何返回/日志都不出现。uid 不一致/昵称为空/业务 code != 0 均按错误。

### 7.5 归一化 Profile 输出（CN 多身份；合成）

```json
{
  "schemaVersion": 1,
  "accountId": "acct_demo_cn_0001",
  "site": "domestic",
  "uid": "u-demo-cn-0001",
  "isEnterprise": false,
  "type": "personal",
  "accountType": "personal",
  "preferredName": "示例用户",
  "preferredNameSource": "nickname",
  "nickname": "示例用户",
  "displayName": null,
  "enterpriseUserName": null,
  "avatar": { "hasAvatar": true, "url": null },
  "status": { "pluginEnabled": true, "logOutEnable": false, "deployStatus": "normal", "isCreator": false, "isAdmin": false, "isFirstLogin": false, "areaInfoComplete": true },
  "loginMethod": "phone",
  "wecomStatus": "unlinked",
  "contact": { "phone": { "present": true, "masked": "100****0000" }, "email": { "present": false, "masked": null } },
  "links": { "wechat": true, "mp": false, "oneid": true, "uniqueUserId": true },
  "enterprise": { "present": false, "enterpriseId": null, "enterpriseName": null, "departmentFullName": null, "idp": null, "ssoDomain": "example.com" },
  "identities": [
    { "identityKey": "0fc852267916ce61", "uid": "u-demo-cn-0001", "isEnterprise": false, "type": "personal", "enterpriseId": null, "enterpriseName": null, "isCurrentOneIdEnterprise": false, "isCurrentOneIdPersonal": true, "lastLogin": true, "selected": true },
    { "identityKey": "feba7cfd93182b02", "uid": "u-demo-cn-0001", "isEnterprise": true, "type": "ultimate", "enterpriseId": "ent-demo-0001", "enterpriseName": "示例企业", "isCurrentOneIdEnterprise": false, "isCurrentOneIdPersonal": false, "lastLogin": false, "selected": false, "enterprise": { "enterpriseId": "ent-demo-0001", "enterpriseName": "示例企业", "departmentFullName": "示例部门/研发", "idp": null } }
  ],
  "currentIdentityKey": "0fc852267916ce61",
  "fetchedAt": 1799999999000,
  "source": "accounts",
  "stale": false,
  "identityVerified": true,
  "identityDrift": []
}
```

（GL 对应 identityKey：personal `16f53354bc2ffc0c`，enterprise `ent-demo-0002` + exclusive = `6b426299d8033858`；GL 输出 `avatar.hasAvatar=false`、`contact.email={present:true,masked:"d***@example.com"}`、`contact.phone={present:false,masked:null}`、`loginMethod=null`、`wecomStatus="unknown"`。）

### 7.6 刷新身份核对测试向量（合成）

| 场景 | 旧本地身份 | 上游行（同/异 uid） | 期望 |
| --- | --- | --- | --- |
| 正常个人号 | uid=u1, ent="", type=personal | 1 行 u1, ent="", type=personal, nickname=新名 | 选中；只更新 nickname；身份 diff 空 |
| 正常企业号 | uid=u1, ent=e1, type=ultimate | 行 u1, ent=e1, type=ultimate | 选中；更新昵称/部门/oneid（按非空）；身份一致 |
| uid 不同 | uid=u1 | 行 u2 | 0 行匹配 → 不更新；`identityDrift=uid_mismatch`；不切号 |
| 企业换绑 | uid=u1, ent=e1 | 行 u1, ent=e2, type=ultimate（无 e1） | 不选；`identityDrift=enterprise_mismatch`；本地保留 e1 |
| 企业字段缺失 | uid=u1, ent=e1 | 行 u1, ent="", type="" | A2P 宽容：空值不判变不覆盖；建议保留旧值并标 unknown |
| type 变化 | uid=u1, ent="", type=personal | 行 u1, ent="", type=ultimate | 非空 type 不匹配；不覆盖；告警 `type_mismatch` |
| 个人/企业同 uid | uid=u1, ent="" | 行 u1 个人 + u1 企业 e1 | 旧 ent 空 → 优先个人行；只选个人；企业行仅展示 |
| 企业号缺 enterpriseId | uid=u1, ent="" | 行 u1, type=ultimate, isCurrentOneIdEnterprise=true, ent="" | BrimDeck 跳过；不选为可用企业身份；报 `enterprise_id_missing` |
| multi 歧义 | uid=u1, ent="" | 两行 u1 都 personal 且 lastLogin 真 | 不能唯一匹配 → 不更新；`identityAmbiguous` |
| nullable 字段显式清空 | uid=u1, ent=e1, oneid=X | 行命中但 `oneidAccountId:""` | 官方 diff 认为变化；建议不静默清空：保留旧值并标 `fieldCleared` |
| nullable 字段缺失 | uid=u1, ent=e1, oneid=X | 行命中但无 `oneidAccountId` 键 | 键缺失 → 保留旧值；diff 不算变化（与显式空串不同） |
| JWT sub 不一致 | uid=u1 | 新 token JWT sub=u2 | 拒绝替换/告警（A2P 规则）；新 token 已落盘则保留但标风险，不更新身份 |

### 7.7 错误/空值测试向量（合成）

| 上游响应 | 期望错误码/状态 | 画像 | 身份/令牌 |
| --- | --- | --- | --- |
| `{"code":12151,"msg":"12151:not choose login account","data":{}}` | `legacy_account_not_ready` | 不当作有效资料；尝试 `/account` 或保留旧 | 不判会话死；不更新身份 |
| `{"code":12153,"msg":"session dead"}` | `session_dead` | 保留旧画像 | `needsReauth`；不重试 POST refresh |
| HTTP 401 `{"code":1002,"msg":"unauthorized"}` | `unauthorized` | 保留旧画像 | 触发 refresh（不降级域） |
| HTTP 200 `{"code":0,"data":null}` / `{"accounts":[]}` | `profile_empty` | 保留旧画像；`stale=true` | 不覆盖；登录场景拒绝无 uid |
| HTTP 500 / 延迟超时 | `upstream_unavailable` | 保留旧画像，GET 最多重试 1 次 | 不丢新 token；下轮再核对 |
| 非 JSON / 数组 / data 类型错 | `profile_parse_error` | 保留旧画像 | 不改身份；令牌保留已落盘状态 |
| `{"code":0,"data":{"uid":"u1","nickname":"  ","phoneNumber":"10000000000"}}` | `nickname_empty` | 保留旧昵称；丢弃手机号 | 不改身份 |

## 8. 参考文件索引（只读）

- workbuddy2api-panel：`/tmp/workbuddy2api-panel/internal/upstream/profile.go`、`profile_test.go`、`internal/panel/panel.go`（`syncNicknames`）、`internal/pool/cooldown.go`（`SetNickname`）、`README.md`（issue #94 / 头形态说明）
- yreidev-panel：`/tmp/yreidev-panel/internal/upstream/refresh_identity.go`、`client.go`（`refreshAccountCheck`）、`login.go`、`headers.go`、`web.go`、`profile.go`、`refresh_check_test.go`、`department_test.go`、`global_models_routes_test.go`
- workbuddy2api 原版：`/tmp/workbuddy2api/internal/upstream/client.go`（`RefreshToken`）、`internal/auth/auth.go`、`cmd/login/main.go`、`internal/upstream/headers.go`
- Agent2Providers（wb-peer）：`/tmp/wb-peer/a2p_refresh.rs`、`a2p_accounts.rs`、`a2p_contract.rs`
- BrimDeck：`/tmp/wb-peer/brim_usage.cs`
- magpie：`/tmp/magpie-plugins/packages/workbuddy/index.mjs`、`private-data.test.mjs`
- dsh-connect-workbuddy 5.40.2：`/home/dsh/.dsh/profiles/web/node_modules/dsh-connect-workbuddy/lib/index.js`（`collectAccount`、`toWebAccount`、`describeAccount`、HTTP 头）、`lib/host-heartbeat-8vqpsbRv.js`（`preferredAccountName`、`catalogIdentityHeaders`、`chatHeaders`、`refreshHeaders`）、`CHANGELOG.md`（5.24.11–5.24.13 #267–#269、#124）、`docs/PRIVACY.md`
- 官方 OpenAPI：`https://open.workbuddy.cn/docs/openapi`（认证授权/个人资料/手机号校验）。

## 9. 实现现状（2026-12-29，用户画像 Round 1 后）

> 第 1–7 节是调研与目标契约，实际 HTTP/JSON 以本节为准，避免文档与实现继续漂移。

### 9.1 端点与响应

- `GET /direct-admin/api/codebuddy/accounts/{id}/profile`：只读安全缓存，不请求上游；无缓存返回 `profile:null`；响应 `{ok:true, accountId, profile}`。
- `POST /direct-admin/api/codebuddy/accounts/{id}/profile/refresh`：抓取并合并；成功返回 `{ok:true, accountId, profile, account, accounts}`；抓取失败保留旧缓存并用 `warning` 标注。上游较旧快照不会覆盖本地（`stale:true, updated:false`）。
- 身份冲突返回 409：`{ok:false, code:"identity_mismatch", error, accountId, fields:[...], account, profile}`；`fields` 只含技术字段名，不含原值；账号同时记录 `identityGuard` 漂移且暂停自动选号，不覆盖本地画像。
- `POST .../profile/backfill-profiles` 返回 `{ok, attempted, updated, failed, skipped, unprocessed?, canceled?, timed_out?, code?}`；默认并发 2（可选 `concurrency` 1–4），单账号超时 6s，整体上限 2min；取消/超时时 `ok:false` + `code=backfill_canceled|backfill_timeout`，未开始候选计入 `unprocessed`；在途时返回 409 `backfill_in_progress`；`POST .../sanitize-identities` 默认 dry-run，`{confirm:true}` 才落盘，返回 `{ok, dryRun, scanned, updated, skipped, changes}`。
- 超时：默认 9s（可被调用方 context 缩短）；响应体上限 1MB、最多解析 256 行身份；≥32KB 响应先用流式 token 扫描 `data.accounts[]`/root accounts 行数，超 256 在完整解码前拒绝（兼容根数组/单对象/data null/CN fallback）；任何可重试 HTTP 错误尊重 `Retry-After`（>1s 直接返回不重试，<=1s 等待后重试），5xx/网络错误重试前退避 100ms + 抖动（0–100ms）；4xx/5xx 在读取 body 前先分类返回；CN 主端点 `/v2/plugin/accounts`，404/405/501/空 accounts 回退 `/v2/plugin/account`；不跟随 HTTP 重定向；非 loopback 拒绝明文 http；账号有绑定代理时优先账号代理。
- 并发保护：同一账号手工刷新在途时再次请求返回 409 `code=refresh_in_progress`；全局 backfill 在途时再次触发返回 409 `code=backfill_in_progress`。

### 9.2 Profile JSON（扁平契约）

- 顶层：`fetchedAt`（毫秒）+ `Identity` 字段 + `preferredName, preferredNameSource`（响应层计算，不落盘）+ `identities[]`；`accounts` 不输出（兼容镜像仅在内存）。
- `Identity`：`uid, nickname, displayName, enterpriseUserName, type, accountType, enterpriseId, enterpriseName, departmentFullName, idp, ssoDomain, deployStatus, loginMethod, wecomStatus, lastLogin, phoneMasked, emailMasked, isCreator, isAdmin, pluginEnabled, areaInfoComplete, isCurrentOneIdEnterprise, isCurrentOneIdPersonal, isFirstLogin, logOutEnable, hasAvatar, hasWechat, hasMP, hasOneID, hasSSO, hasIDP, isEnterprise, current`。
- 显示名：本地导入的 `displayName/enterpriseUserName` 保存在账号字段（去空白、≤100 字符、PII 丢弃、刷新不覆盖）；响应层 `preferredName` 优先级：`account.displayName → account.enterpriseUserName → profile.displayName → profile.enterpriseUserName → nickname`，并返回 `preferredNameSource`；`preferredName` 仅响应层计算，不写入账号/画像持久化。
- 脱敏/丢弃：`phoneNumber/email` 只存掩码；`uin/uniqueUserId/oneidAccountId/wechatOpenId/mpOpenId/avatarUrl/token` 不落盘不返回；`hasAvatar` 仅布尔；PII 形状或含控制/格式字符的 `nickname/displayName/enterpriseUserName` 被丢弃；`identities` 按身份键去重，最多 64 行。
- 归一化：`type/accountType` 小写；`loginMethod ∈ phone|wechat|qq|email|unknown`；`wecomStatus ∈ linked|unlinked|unknown`（`non_wecom → unlinked`）；`lastLogin` 保留上游原值字符串（前端将布尔/短数字标记显示为是/否，时间戳按时间展示）；未知枚举值前端原样显示。
- 合并：显式空串清除 `idp/ssoDomain/hasAvatar/hasWechat/hasMP/hasOneID/hasSSO/hasIDP`；键缺失/null 视为未知保留旧值；非空 `uid/type/enterpriseId/departmentFullName/idp` 冲突按身份漂移处理。
- 同 UID 多行无法唯一匹配时不猜测 `current`，保留本地身份；不自动切换绑定。

### 9.3 隐私与出站头

- `Summary`：`label/userName/userNickname/userId/nickname` 均做 PII 掩码；`isEnterprise` 始终显式输出布尔值；摘要只来自缓存/安全解析结果。
- 出站 `X-User-Id`：Profile 抓取、chat/models（gateway）、账单个人 notify、企业用量、签到、成长统一使用 `accounts.AccountHeaderUserID`（Profile.UID 优先；legacy 仅非 PII 值可回退；绝不发送 email/phone/nickname/account.ID）。`AccountEffectiveUserID` 仅用于摘要脱敏与 legacy 兼容展示。
- 错误/日志：只输出稳定错误码/HTTP 状态/业务数字码；不拼上游原 body/error_description/token/PII；签到日志落盘前额外脱敏 email/手机；签到结果 label 掩码；导入的显式 PII label 即掩码。

### 9.4 已知未实现/后续项

- 第 4.3 节建议的嵌套 `schemaVersion/site/contact/links/avatar/status/stale/identityVerified/identityDrift[]` 结构尚未采用；当前为扁平兼容结构（前端已按扁平契约白名单）。
- `profile_empty` 已独立区分（空 data / accounts[] / 无可用身份 → 502 code=`profile_empty`，保留旧画像）；`/console/account` 备2 降级链未启用。
- 前端 DOM/真实浏览器自动化测试（jsdom/RTL）仍缺，现有测试以外层纯函数 + SSR/源码契约断言为主。
- backfill 已支持有界并发（1–4，默认 2）/单账号 6s/整体 2min（取消/超时显式计数）、可重试状态 Retry-After/退避抖动、Flush 磁盘 mtime/size/内容哈希三重校验后跳过 readDisk；backfill 异步进度接口、Profile 独立持久化、登录/刷新身份核对异步化属后续性能轮次。

