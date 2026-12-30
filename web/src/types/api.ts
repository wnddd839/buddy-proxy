export type Site = 'domestic' | 'global';
export type Product = 'codebuddy' | 'workbuddy';
export type SystemPromptMode = 'auto' | 'keep' | 'fold' | 'strip';
export type CheckinMode = 'human' | 'allDay' | 'window' | 'fixed';
export type RouteMode = 'always' | 'onExhausted';

export interface CreditPackage {
  packageName?: string;
  remaining?: number | null;
  total?: number | null;
  used?: number | null;
  expiresAt?: number;
  /** 企业积分套餐可能标记不限量（后端 limit = -1）。 */
  unlimited?: boolean;
}

export interface CreditsInfo {
  unlimited?: boolean;
  remaining?: number | null;
  total?: number | null;
  used?: number | null;
  display?: string;
  label?: string;
  packages?: CreditPackage[];
  /** 企业积分资源标记（企业账号不再走消费者资源）。 */
  enterprise?: boolean;
}

export interface AccountUsageItem {
  accountId: string;
  ok?: boolean;
  error?: string;
  credits?: CreditsInfo;
  /** 本次 usage 来自企业积分接口。 */
  enterprise?: boolean;
  officialUsageUrl?: string;
  notify?: { level?: 'good' | 'warn' | 'bad'; message?: string };
  quota?: { checkedAt?: number };
}

/** 余额/积分查询回调结果：失败时不抛错，由调用方按企业/个人展示对应文案。 */
export interface AccountUsageFetchResult {
  ok: boolean;
  error?: string;
  /** 同一账号有更新的请求在途/已完成，本次响应已被丢弃（调用方应静默忽略）。 */
  superseded?: boolean;
}

export interface AccountSummary {
  id: string;
  label?: string;
  site?: string;
  enabled: boolean;
  hasCredentials: boolean;
  loggedIn?: boolean;
  tokenExpired?: boolean;
  userId?: string;
  profileFetchedAt?: number;
  accountType?: string;
  /** 兼容旧字段/画像类型；企业判定见 isEnterpriseAccount。 */
  type?: string;
  /** 内嵌画像标记（部分旧状态/补丁会带 profile 对象；企业判定兼容）。 */
  profile?: { isEnterprise?: boolean; accountType?: string; type?: string } | null;
  enterpriseName?: string;
  /** 仅表示上游存在头像；图片不再由前端外部加载，统一首字母回退。 */
  hasAvatar?: boolean;
  nickname?: string;
  isEnterprise?: boolean;
  userName?: string;
  userNickname?: string;
  authType?: string;
  proxy?: string;
  proxyId?: string;
  successRequests?: number;
  failedRequests?: number;
  lastError?: string;
  quotaExhausted?: boolean;
  quotaResetAt?: number;
  quotaRemaining?: number | null;
  quotaUnlimited?: boolean;
  quotaCheckedAt?: number;
  cooldownUntil?: number;
  cooldownSource?: string;
  modelCooldowns?: Record<string, number>;
  checkinToday?: 'done' | 'already' | 'failed' | 'none' | string;
  checkinCount48h?: number;
  checkinNextAt?: number;
  checkinLastError?: string;
  /** 身份漂移：自动选号已跳过该账号，等待重新登录/刷新资料核对。 */
  identityDrift?: boolean;
  /** 仅字段名（技术标识），绝不携带原始值。 */
  identityDriftFields?: string[];
  identityVerifiedAt?: number;
  /** 服务端账号摘要更新时间（毫秒），用于与画像刷新补丁做新鲜度对账。 */
  updatedAt?: number;
}

export interface AccountsPayload {
  accounts?: AccountSummary[];
  primary?: AccountSummary | null;
  loggedIn?: boolean;
  enabledCount?: number;
  activeEnabledCount?: number;
  activeAvailableCount?: number;
  domesticCount?: number;
  globalCount?: number;
  activeSite?: string;
}

export interface ConcurrencyAccountView {
  accountId: string;
  label?: string;
  inFlight: number;
  rpm1: number;
  rpm5: number;
  rpm60: number;
  peakInFlight: number;
  rateLimits60: number;
  avgLatencyMs?: number;
}

export interface ConcurrencyPayload {
  generatedAt?: number;
  globalInFlight?: number;
  accounts?: ConcurrencyAccountView[] | number;
  rateLimits?: unknown[] | number;
}

export interface WatchPayload {
  enabled?: boolean;
  ok?: boolean;
  reason?: string;
  metrics?: {
    errorRate?: number | null;
    reasoningAsked?: number;
    reasoningMissed?: number;
    reasoningMissRate?: number;
    latencyP50?: number;
    samples?: number;
  };
}

export interface StatusPayload {
  ok: boolean;
  version?: string;
  build?: { version?: string };
  transport?: string;
  poolSite?: string;
  poolProduct?: string;
  product?: string;
  note?: string;
  creditsRefreshed?: boolean;
  config?: {
    site?: string;
    poolSite?: string;
    product?: string;
    poolProduct?: string;
  };
  upstream?: {
    probed?: boolean;
    ok?: boolean;
    message?: string;
  };
  stats?: {
    successRequests?: number;
    failedRequests?: number;
    totalTokens?: number;
    totalCachedTokens?: number;
  };
  accounts?: AccountsPayload;
  accountUsages?: AccountUsageItem[];
  watch?: WatchPayload;
  concurrency?: ConcurrencyPayload;
}

export interface UpdateState {
  phase?: 'idle' | 'checking' | 'downloading' | 'restarting' | 'error' | string;
  current?: string;
  latest?: string;
  available?: boolean;
  message?: string;
}

export interface BoundApiKey {
  key?: string;
  preview?: string;
  site?: string;
  accountId?: string;
}

export interface AdminPasswordStatus {
  ok?: boolean;
  enabled: boolean;
  envFile?: string;
  note?: string;
}

export interface ClientConfigPayload {
  ok?: boolean;
  baseUrl?: string;
  apiBase?: string;
  chatCompletionsUrl?: string;
  responsesUrl?: string;
  recommendedModel?: string;
  apiKey?: string;
  apiKeyPreview?: string;
  apiKeyConfigured?: boolean;
  apiKeys?: BoundApiKey[];
  note?: string;
}

export interface CheckinRule {
  accountId: string;
  enabled: boolean;
  mode: CheckinMode | string;
  start: string;
  end: string;
  offset: number;
}

export interface CheckinConfigPayload {
  ok?: boolean;
  auto: boolean;
  rules: CheckinRule[];
  allowDirectFallback: boolean;
  checkinRetryMin: number;
  checkinRetryMax: number;
  growthRedeem?: boolean;
  growthActivity?: boolean;
  path?: string;
}

export interface CheckinLogEntry {
  ranAt?: number;
  at?: number;
  accountId?: string;
  ok?: boolean;
  already?: boolean;
  degraded?: boolean;
  credits?: number;
  egress?: string;
  message?: string;
}

export interface PoolCheckinResult {
  ok?: boolean;
  note?: string;
  summary?: {
    checkedIn?: number;
    alreadyDone?: number;
    skipped?: number;
    unsupported?: number;
    failed?: number;
  };
  results?: Array<{
    accountId?: string;
    label?: string;
    ok?: boolean;
    supported?: boolean;
    alreadyCheckedIn?: boolean;
    rewardCredits?: number;
    message?: string;
  }>;
}

export interface PoolChatTestResult {
  ok?: boolean;
  model?: string;
  note?: string;
  summary?: {
    passed?: number;
    failed?: number;
    skipped?: number;
  };
  results?: Array<{
    accountId?: string;
    label?: string;
    ok?: boolean;
    latencyMs?: number;
    model?: string;
    message?: string;
  }>;
}

export interface ProxyCandidate {
  id: string;
  url: string;
  label?: string;
  addedAt?: number;
}

export interface ProxiesPayload {
  ok?: boolean;
  candidates: ProxyCandidate[];
  used: Array<{ id: string; proxy: string; count: number }>;
  direct: number;
  total: number;
}

export interface ProxyCheckResult {
  ok: boolean;
  proxy?: string;
  ip?: string;
  elapsedMs?: number;
  error?: string;
  direct?: { ok?: boolean; ip?: string; elapsedMs?: number };
}

export interface ModelSitePricing {
  credits?: string;
  creditMultiplier?: number | null;
  free?: boolean;
}

export interface ModelItem {
  id?: string;
  modelId?: string;
  upstreamId?: string;
  name?: string;
  displayName?: string;
  model?: string;
  credits?: string;
  free?: boolean;
  creditMultiplier?: number | null;
  description?: string;
  tags?: string[];
  sites?: Site[];
  sitePricing?: Partial<Record<Site, ModelSitePricing>>;
}

export interface ModelRouteRule {
  fromSite: Site;
  match: string;
  site: Site;
  target: string;
  mode: RouteMode;
  note: string;
}

export interface TitleRoute {
  enabled?: boolean;
  domestic?: string;
  global?: string;
}

export interface ModelRoutesPayload {
  ok?: boolean;
  rules?: ModelRouteRule[];
  catalog?: { domestic?: string[]; global?: string[] };
  titleRoute?: TitleRoute;
  freeModels?: Record<string, string[]>;
}

export interface SystemPromptEvent {
  at: number;
  requestId?: string;
  accountId?: string;
  site?: string;
  model?: string;
  mode?: string;
  form?: string;
  degraded?: boolean;
  recovered?: boolean;
  fingerprint?: string;
  systemLen?: number;
  clientHint?: string;
  sessionSource?: string;
  stripped?: boolean;
  strippedBytes?: number;
  status?: number;
  errorCode?: string;
  durationMs?: number;
}

export interface SystemPromptStats {
  total?: number;
  keep?: number;
  fold?: number;
  /** 首试前剥离（或剥离后直传）发生的事件数。后端一直返回，旧面板有展示。 */
  stripped?: number;
  degraded?: number;
  blocked?: number;
  failed?: number;
  recovered?: number | null;
}

export interface SystemPromptOverview {
  ok?: boolean;
  /** 未知（尚未加载 / 加载失败）时为 null，不要默认成 auto。 */
  mode?: SystemPromptMode | null;
  /**
   * 实时生效的剥离开关。面板用它给「system 预览」的勾选框做默认显示，
   * 试算请求不指定时后端也会按这三个值执行。
   */
  strip?: boolean;
  stripAssistant?: boolean;
  echoUser?: boolean;
  stats: SystemPromptStats;
  statsScope?: string;
  recent: SystemPromptEvent[];
  dates: string[];
}

export interface SystemPromptHistoryResponse {
  ok?: boolean;
  date?: string;
  total?: number;
  hasMore?: boolean;
  events: SystemPromptEvent[];
}

/** 一次剥离的实测结果（对应后端 provider.StripReport）。 */
export interface SystemDryRunStripReport {
  Stripped: boolean;
  Bytes: number;
  SystemBytes: number;
  AssistantBytes: number;
}

/**
 * POST /direct-admin/api/system-dryrun 的 200 响应。
 * 失败时后端回 {"ok":false,"error":"..."}（400），由 apiRequest 转成 Error 抛出。
 */
export interface SystemDryRunResponse {
  ok?: boolean;
  /** 本次试算实际生效的站点（可能来自跟随当前，也可能是显式指定）。 */
  site?: 'domestic' | 'global' | string;
  mode?: string;
  modeLabel?: string;
  keepSystem?: boolean;
  stripEnabled?: boolean;
  echoEnabled?: boolean;
  outbound?: Array<Record<string, unknown>>;
  stripReport?: SystemDryRunStripReport | null;
  inMessages?: number;
  outMessages?: number;
  inSystemLen?: number;
  outSystemLen?: number;
  notes?: string[] | null;
  warnings?: string[] | null;
}

/** 试算请求体：mode 为空表示跟随当前生效档位；strip / echo 不传即跟随配置。 */
export interface SystemDryRunRequest {
  system?: string;
  messages?: Array<{ role: string; content: string }>;
  mode?: string;
  strip?: boolean;
  echo?: boolean;
  /**
   * 试算站点。**不传** = 跟随当前号池站点（服务端读实时配置）；
   * 传值只接受 'domestic' / 'global'，其它值服务端回 400。
   */
  site?: 'domestic' | 'global' | string;
}

export interface UsageEntry {
  at: number;
  proxyRequestId?: string;
  upstreamConversationRequestId?: string;
  sessionKey?: string;
  sessionLabel?: string;
  model?: string;
  /** 实际发给上游的模型名（被模型路由 / 标题改写改过时才有值） */
  routedModel?: string;
  /** 上游 SSE 帧里回显的 model 字段（空 = 未观测或旧数据） */
  upstreamModel?: string;
  /** 上游回显与请求不一致且不是 auto 一族（后端 internal/gateway/modelMismatch 判定） */
  modelMismatch?: boolean;
  ok: boolean;
  error?: string;
  accountId?: string;
  accountLabel?: string;
  promptTokens?: number;
  completionTokens?: number;
  cachedTokens?: number;
  reasoningTokens?: number;
  reasoningEffort?: string;
  /** 按尝试顺序记录发给上游的 reasoning_effort，空串表示该次未发字段。 */
  upstreamReasoningEfforts?: string[];
  credit?: number | null;
  durationMs?: number;
  systemForm?: string;
  systemFp?: string;
  systemDegraded?: boolean;
  /** 分词器指纹：入站内容的字符成分（未观测时为 0 / 缺省） */
  tokChars?: number;
  tokCJK?: number;
  tokDigits?: number;
  tokASCII?: number;
  /** 分桶：cjk / digits / ascii / tiny / none */
  tokBucket?: string;
  /** prompt_tokens ÷ 入站字符数（保留 4 位小数；0 = 未观测） */
  tokRatio?: number;
}

export interface UsageChartPoint {
  at: number;
  label: string;
  totalTokens: number;
  cacheHitRate: number;
}

export interface UsageModelStat {
  model: string;
  requests: number;
  promptTokens: number;
  totalTokens: number;
  cachedTokens: number;
  cacheHitRate: number;
}

export interface UsageViewPayload {
  ok?: boolean;
  summary: {
    requests?: number;
    failed?: number;
    totalTokens?: number;
    cacheHitRate?: number;
    credits?: number;
    creditRows?: number;
  };
  series: UsageChartPoint[];
  byModel: UsageModelStat[];
  accounts: string[];
  models: string[];
  requests: UsageEntry[];
  requestsTotal: number;
  limit: number;
  offset: number;
}

export interface OAuthResponse {
  ok?: boolean;
  session?: { status?: string; label?: string; site?: string; error?: string; url?: string; launchUrl?: string };
  login?: { status?: string; message?: string; url?: string; launchUrl?: string };
}

export interface ImportAccountsResult {
  ok?: boolean;
  added?: number;
  updated?: number;
  failed?: number;
  results?: Array<{
    index?: number;
    id?: string;
    label?: string;
    site?: string;
    status?: 'added' | 'updated' | 'failed' | string;
    error?: string;
  }>;
}

/** WorkBuddy 用户画像中的单条身份（仅安全字段，敏感值由后端脱敏）。 */
export interface ProfileIdentity {
  /** 身份行昵称（安全显示名，后端仅回传显示名）；个人身份行优先展示。 */
  nickname?: string;
  enterpriseId?: string;
  enterpriseName?: string;
  type?: string;
  current?: boolean;
  lastLogin?: number | string | null;
  department?: string;
  departmentFullName?: string;
}

/**
 * GET /direct-admin/api/codebuddy/accounts/{id}/profile 与
 * POST .../profile/refresh 返回的安全用户画像。
 * 后端已完成脱敏；前端只展示 *Masked 字段，不展示原始手机、邮箱、UIN 或凭据。
 */
export interface AccountProfile {
  uid?: string;
  nickname?: string;
  preferredName?: string;
  preferredNameSource?: string;
  /** 上游头像存在性标记；前端不加载外部图片，统一首字母回退。 */
  hasAvatar?: boolean;
  phoneMasked?: string;
  emailMasked?: string;
  type?: string;
  accountType?: string;
  /** 企业账号标记：无消费者签到/个人积分，资源摘要需明确说明不适用。 */
  isEnterprise?: boolean;
  enterpriseName?: string;
  enterpriseId?: string;
  departmentFullName?: string;
  isCreator?: boolean;
  isAdmin?: boolean;
  pluginEnabled?: boolean;
  deployStatus?: string;
  areaInfoComplete?: boolean;
  isCurrentOneIdEnterprise?: boolean;
  isCurrentOneIdPersonal?: boolean;
  loginMethod?: string;
  wecomStatus?: string;
  logOutEnable?: boolean;
  isFirstLogin?: boolean;
  hasWechat?: boolean;
  hasMP?: boolean;
  hasOneID?: boolean;
  hasSSO?: boolean;
  hasIDP?: boolean;
  ssoDomain?: string;
  idp?: string;
  fetchedAt?: number | string | null;
  identities?: ProfileIdentity[];
}

export interface AccountProfileResponse {
  ok?: boolean;
  profile?: AccountProfile | null;
  cached?: boolean;
  /** 后端已有更新的缓存，本次刷新被跳过（与 updated:false 同时出现）。 */
  stale?: boolean;
  /** false 表示本次刷新未写入缓存。 */
  updated?: boolean;
  warning?: string;
  /** identity_mismatch 等错误响应里的漂移字段名（仅技术标识）。 */
  fields?: string[];
  fetchedAt?: number | string | null;
  error?: string;
  /** 刷新成功时返回更新后的账号摘要（身份漂移已清除/更新）。 */
  account?: AccountSummary | null;
  accounts?: AccountSummary[];
}
