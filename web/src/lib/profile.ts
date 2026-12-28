import type {
  AccountProfile,
  AccountSummary,
  AccountUsageItem,
  ProfileIdentity,
} from '@/types/api';
import {
  computeAccountStates,
  computeCreditLevel,
  computeExpirySummary,
  type AccountStateItem,
  type Tone,
} from '@/lib/domain';
import { safeHttpUrl } from '@/lib/format';

export const ACCOUNT_TYPE_LABELS: Record<string, string> = {
  personal: '个人版',
  ultimate: '旗舰版',
  exclusive: '尊享版',
  enterprise: '企业版',
};

export const IDENTITY_TYPE_LABELS: Record<string, string> = {
  personal: '个人',
  ultimate: '旗舰版',
  exclusive: '尊享版',
  enterprise: '企业',
};

export const LOGIN_METHOD_LABELS: Record<string, string> = {
  wechat: '微信',
  wx: '微信',
  wechat_scan: '微信扫码',
  qrcode: '扫码登录',
  qr: '扫码登录',
  phone: '手机号',
  mobile: '手机号',
  sms: '短信验证码',
  email: '邮箱',
  mail: '邮箱',
  qq: 'QQ',
  account: '账号密码',
  password: '账号密码',
  pwd: '账号密码',
  sso: 'SSO',
  idp: 'IDP',
  oneid: 'OneID',
  wecom: '企业微信',
  token: 'Token',
  oauth: 'OAuth',
  github: 'GitHub',
  google: 'Google',
  apple: 'Apple',
};

export const WECOM_STATUS_LABELS: Record<string, string> = {
  bound: '已绑定',
  unbound: '未绑定',
  not_bound: '未绑定',
  none: '未绑定',
  none_bound: '未绑定',
  ok: '已绑定',
  active: '已绑定',
  enabled: '已启用',
  disabled: '已停用',
  pending: '待绑定',
  auth: '已授权',
};

export const DEPLOY_STATUS_LABELS: Record<string, string> = {
  deployed: '已部署',
  running: '运行中',
  active: '已启用',
  enabled: '已启用',
  not_deployed: '未部署',
  undeployed: '未部署',
  pending: '待部署',
  deploying: '部署中',
  failed: '部署失败',
  stopped: '已停止',
  disabled: '已停用',
  inactive: '未启用',
};

export const PROFILE_PRIVACY_NOTE =
  '资料仅从 WorkBuddy API 拉取，脱敏展示；不展示凭据/完整手机号、邮箱或 UIN。';

export const ENTERPRISE_CREDITS_NOTE =
  '企业账号，个人积分/签到不适用（以 WorkBuddy 官方为准）';

export const ENTERPRISE_BALANCE_LABEL = '企业账号 / 不适用';
export const ENTERPRISE_BALANCE_TITLE =
  '企业账号，个人积分/余额不适用（以 WorkBuddy 官方为准）';

const PROFILE_STRING_KEYS = [
  'uid',
  'nickname',
  'preferredName',
  'avatarUrl',
  'phoneMasked',
  'emailMasked',
  'type',
  'accountType',
  'enterpriseName',
  'enterpriseId',
  'departmentFullName',
  'deployStatus',
  'loginMethod',
  'wecomStatus',
  'ssoDomain',
  'idp',
] as const;

const PROFILE_BOOLEAN_KEYS = [
  'isEnterprise',
  'isCreator',
  'isAdmin',
  'pluginEnabled',
  'areaInfoComplete',
  'isCurrentOneIdEnterprise',
  'isCurrentOneIdPersonal',
  'logOutEnable',
  'isFirstLogin',
  'hasWechat',
  'hasMP',
  'hasOneID',
  'hasSSO',
  'hasIDP',
] as const;

const PROFILE_KNOWN_KEYS = new Set<string>([
  ...PROFILE_STRING_KEYS,
  ...PROFILE_BOOLEAN_KEYS,
  'fetchedAt',
  'identities',
]);

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value);
}

/** 只接受字符串/数字等标量；对象（可能含未知敏感字段）仅取常见显示名，绝不整对象外泄。 */
function asText(value: unknown): string | undefined {
  if (typeof value === 'string') {
    const s = value.trim();
    return s || undefined;
  }
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  if (isPlainObject(value)) {
    for (const key of ['fullName', 'name', 'label'] as const) {
      const nested = value[key];
      if (typeof nested === 'string' && nested.trim()) return nested.trim();
    }
  }
  return undefined;
}

export function asProfileBoolean(value: unknown): boolean | undefined {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'number') {
    if (value === 1) return true;
    if (value === 0) return false;
    return undefined;
  }
  if (typeof value === 'string') {
    const s = value.trim().toLowerCase();
    if (s === 'true' || s === '1' || s === 'yes' || s === 'on') return true;
    if (s === 'false' || s === '0' || s === 'no' || s === 'off') return false;
  }
  return undefined;
}

function normalizeIdentity(raw: unknown): ProfileIdentity | null {
  if (!isPlainObject(raw)) return null;
  const out: ProfileIdentity = {};
  const enterpriseId = asText(raw.enterpriseId);
  const enterpriseName = asText(raw.enterpriseName);
  const type = asText(raw.type);
  const department = asText(raw.department);
  const departmentFullName = asText(raw.departmentFullName);
  const current = asProfileBoolean(raw.current);
  const lastLogin =
    typeof raw.lastLogin === 'number' && Number.isFinite(raw.lastLogin)
      ? raw.lastLogin
      : typeof raw.lastLogin === 'string' && raw.lastLogin.trim()
        ? raw.lastLogin.trim()
        : undefined;
  if (enterpriseId) out.enterpriseId = enterpriseId;
  if (enterpriseName) out.enterpriseName = enterpriseName;
  if (type) out.type = type;
  if (current !== undefined) out.current = current;
  if (lastLogin !== undefined) out.lastLogin = lastLogin;
  if (department) out.department = department;
  if (departmentFullName) out.departmentFullName = departmentFullName;
  return out;
}

/**
 * 从任意响应/对象中提取白名单安全字段：
 * 丢弃原始手机、邮箱、wechat、oneid、uin/uinMasked、token 等敏感键。
 */
export function normalizeAccountProfile(raw: unknown): AccountProfile | null {
  if (!isPlainObject(raw)) return null;
  const out: AccountProfile = {};
  let recognized = false;

  for (const key of PROFILE_STRING_KEYS) {
    if (Object.prototype.hasOwnProperty.call(raw, key)) {
      const v = asText(raw[key]);
      if (v !== undefined) {
        (out as Record<string, unknown>)[key] = v;
        recognized = true;
      }
    }
  }
  for (const key of PROFILE_BOOLEAN_KEYS) {
    if (Object.prototype.hasOwnProperty.call(raw, key)) {
      const v = asProfileBoolean(raw[key]);
      if (v !== undefined) {
        (out as Record<string, unknown>)[key] = v;
        recognized = true;
      }
    }
  }
  if (Object.prototype.hasOwnProperty.call(raw, 'fetchedAt')) {
    const ft = raw.fetchedAt;
    if (typeof ft === 'number' && Number.isFinite(ft)) {
      out.fetchedAt = ft;
      recognized = true;
    } else if (typeof ft === 'string' && ft.trim()) {
      out.fetchedAt = ft.trim();
      recognized = true;
    }
  }
  if (Array.isArray(raw.identities)) {
    const rows = raw.identities
      .map(normalizeIdentity)
      .filter((row): row is ProfileIdentity => row !== null);
    if (rows.length) {
      out.identities = rows;
      recognized = true;
    }
  }
  return recognized ? out : null;
}

/** 解析 GET 缓存 / POST 刷新响应：支持 {profile}、{data:{profile}} 与直接 Profile 对象。 */
export function parseProfileResponse(data: unknown): AccountProfile | null {
  if (!isPlainObject(data)) return null;
  if (Object.prototype.hasOwnProperty.call(data, 'profile')) {
    return normalizeAccountProfile(data.profile);
  }
  if (isPlainObject(data.data) && Object.prototype.hasOwnProperty.call(data.data, 'profile')) {
    return normalizeAccountProfile(data.data.profile);
  }
  return normalizeAccountProfile(data);
}

export function hasProfileFields(profile: AccountProfile | null | undefined): boolean {
  if (!profile) return false;
  return Object.keys(profile).some((key) => PROFILE_KNOWN_KEYS.has(key));
}

function cleanKey(raw: unknown): string {
  return String(raw ?? '')
    .trim()
    .toLowerCase()
    .replace(/[\s-]+/g, '_');
}

/** 账号类型中文映射；未知类型原样显示，空值显示「未知」。 */
export function accountTypeLabel(raw?: string | null): string {
  const text = String(raw ?? '').trim();
  if (!text) return '未知';
  return ACCOUNT_TYPE_LABELS[text.toLowerCase()] || text;
}

export interface EnterpriseAccountLike {
  isEnterprise?: boolean;
  accountType?: string;
  type?: string;
}

export function profileAccountTypeKey(
  profile?: Pick<AccountProfile, 'accountType' | 'type'> | EnterpriseAccountLike | null,
): string {
  return String(profile?.accountType || profile?.type || '').trim();
}

/**
 * 企业账号判定：优先 isEnterprise；字段缺失时回退账号类型 enterprise，避免误把企业账号当个人账号展示积分。
 * 同时适用于 AccountProfile、AccountSummary 及测试中的最小字段对象。
 */
export function isEnterpriseAccount(account?: EnterpriseAccountLike | null): boolean {
  if (!account) return false;
  if (account.isEnterprise === true) return true;
  if (account.isEnterprise === false) return false;
  return profileAccountTypeKey(account).toLowerCase() === 'enterprise';
}

export function accountTypeTone(raw?: string | null): Tone {
  const key = String(raw ?? '').trim().toLowerCase();
  if (key === 'enterprise') return 'ok';
  if (key === 'ultimate') return 'info';
  if (key === 'exclusive') return 'warn';
  if (key === 'personal') return 'neutral';
  return 'neutral';
}

/** 身份类型中文映射；未知类型原样显示。 */
export function identityTypeLabel(raw?: string | null): string {
  const text = String(raw ?? '').trim();
  if (!text) return '未知';
  return IDENTITY_TYPE_LABELS[text.toLowerCase()] || text;
}

function mapEnumLabel(raw: unknown, labels: Record<string, string>, emptyLabel = '未知'): string {
  const text = String(raw ?? '').trim();
  if (!text) return emptyLabel;
  return labels[cleanKey(text)] || text;
}

function mapLoginToken(token: string): string {
  const text = token.trim();
  if (!text) return '';
  return LOGIN_METHOD_LABELS[cleanKey(text)] || text;
}

/** 登录方式映射；支持数组或逗号/斜杠分隔的多个值，未知值保留原文。 */
export function loginMethodLabel(raw: unknown): string {
  if (Array.isArray(raw)) {
    const parts = raw.map((item) => mapLoginToken(String(item ?? ''))).filter(Boolean);
    return parts.length ? parts.join('、') : '未知';
  }
  const text = String(raw ?? '').trim();
  if (!text) return '未知';
  const parts = text
    .split(/[,，、|/;；]+/)
    .map((part) => mapLoginToken(part))
    .filter(Boolean);
  if (!parts.length) return '未知';
  return parts.join('、');
}

export function wecomStatusLabel(raw: unknown): string {
  return mapEnumLabel(raw, WECOM_STATUS_LABELS);
}

export function deployStatusLabel(raw: unknown): string {
  return mapEnumLabel(raw, DEPLOY_STATUS_LABELS);
}

export function booleanText(value: boolean | undefined | null): string {
  if (value === true) return '是';
  if (value === false) return '否';
  return '未知';
}

/** OneID 当前身份：明确 true/false 才下结论，缺失显示未知。 */
export function currentOneIdLabel(profile?: AccountProfile | null): string {
  const enterprise = profile?.isCurrentOneIdEnterprise;
  const personal = profile?.isCurrentOneIdPersonal;
  if (enterprise === true && personal === true) return '企业 + 个人 OneID';
  if (enterprise === true) return '企业 OneID';
  if (personal === true) return '个人 OneID';
  if (enterprise === false || personal === false) return '非 OneID';
  return '未知';
}

/** 脱敏值展示：仅接收 *Masked 字段的值，空值明确标注未提供。 */
export function maskedText(value: unknown): string {
  const text = typeof value === 'string' ? value.trim() : '';
  return text || '未提供';
}

/**
 * 显示名优先级：账号备注 account.label → profile.nickname → profile.preferredName → 账号昵称。
 * preferredName 仅作兼容兜底（后端自定义显示名→企业名→nickname）。
 */
export function profileDisplayName(
  profile?: AccountProfile | null,
  accountLabel?: string | null,
  accountNickname?: string | null,
): string {
  const label = String(accountLabel ?? '').trim();
  if (label) return label;
  const nickname = typeof profile?.nickname === 'string' ? profile.nickname.trim() : '';
  if (nickname) return nickname;
  const preferred = typeof profile?.preferredName === 'string' ? profile.preferredName.trim() : '';
  if (preferred) return preferred;
  const fb = String(accountNickname ?? '').trim();
  return fb || '未命名用户';
}

/** 头像回退用的首字母：兼容中文/emoji，空名回退「?」。 */
export function profileAvatarInitial(name?: string | null): string {
  const text = String(name ?? '').trim();
  if (!text) return '?';
  const chars = Array.from(text);
  return (chars[0] || '?').toUpperCase();
}

export function resolveProfileAvatarUrl(profile?: AccountProfile | null): string {
  return safeHttpUrl(profile?.avatarUrl, '');
}

/** 资料时间：兼容毫秒/秒时间戳与 ISO 字符串；无效返回「—」。 */
export function formatProfileTime(raw: unknown): string {
  if (raw == null || raw === '') return '—';
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    const ms = raw > 0 && raw < 1e11 ? raw * 1000 : raw;
    const d = new Date(ms);
    return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString();
  }
  if (typeof raw === 'string') {
    const s = raw.trim();
    if (!s) return '—';
    if (/^\d+$/.test(s)) return formatProfileTime(Number(s));
    const d = new Date(s);
    return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString();
  }
  return '—';
}

export interface ProfileIdentityRow {
  key: string;
  typeKey: string;
  typeLabel: string;
  enterpriseName: string;
  enterpriseId: string;
  department: string;
  current: boolean;
  lastLoginText: string;
  firstLogin: boolean;
}

function identityRowFrom(
  identity: ProfileIdentity,
  index: number,
  firstLogin: boolean,
): ProfileIdentityRow {
  const typeKey = String(identity.type || '').trim();
  const typeLabel = identityTypeLabel(typeKey);
  const enterpriseName = String(identity.enterpriseName || '').trim();
  const enterpriseId = String(identity.enterpriseId || '').trim();
  const department = String(identity.departmentFullName || identity.department || '').trim();
  const current = identity.current === true;
  return {
    key: `${index}:${typeKey}:${enterpriseId || enterpriseName || 'identity'}`,
    typeKey,
    typeLabel,
    enterpriseName: enterpriseName || typeLabel,
    enterpriseId,
    department,
    current,
    lastLoginText:
      identity.lastLogin != null && identity.lastLogin !== ''
        ? formatProfileTime(identity.lastLogin)
        : '—',
    firstLogin: current && firstLogin,
  };
}

/**
 * 多身份列表：优先使用后端 identities，缺失时按企业名称 / OneID / 账号类型合成当前身份，
 * 仅使用安全字段。
 */
export function buildProfileIdentities(profile?: AccountProfile | null): ProfileIdentityRow[] {
  if (!profile) return [];
  const rawRows = Array.isArray(profile.identities) ? profile.identities : [];
  if (rawRows.length) {
    return rawRows.map((row, index) => identityRowFrom(row, index, profile.isFirstLogin === true));
  }
  const enterpriseName = String(profile.enterpriseName || '').trim();
  const enterpriseId = String(profile.enterpriseId || '').trim();
  const department = String(profile.departmentFullName || '').trim();
  const hasEnterprise = !!(enterpriseName || enterpriseId || department);
  const typeRaw = profileAccountTypeKey(profile);
  const hasOneId =
    profile.isCurrentOneIdEnterprise !== undefined || profile.isCurrentOneIdPersonal !== undefined;
  if (!hasEnterprise && !typeRaw && !hasOneId) return [];
  const derivedType =
    profile.isCurrentOneIdEnterprise === true
      ? 'enterprise'
      : profile.isCurrentOneIdPersonal === true
        ? 'personal'
        : hasEnterprise
          ? 'enterprise'
          : typeRaw || 'personal';
  return [
    identityRowFrom(
      {
        type: derivedType,
        enterpriseName,
        enterpriseId,
        departmentFullName: department,
        current: true,
      },
      0,
      profile.isFirstLogin === true,
    ),
  ];
}

/** 资源加载态判定：未加载/失败/已加载。 */
export function profileUsageStatus(usage?: {
  credits?: unknown;
  error?: string;
  ok?: boolean;
} | null): 'error' | 'loaded' | 'empty' {
  if (!usage) return 'empty';
  if (usage.error) return 'error';
  if (usage.credits) return 'loaded';
  return 'empty';
}
/**
 * 账号展示态：企业账号忽略消费者配额相关状态（缓存 quotaRemaining=0 / quotaExhausted / quota 冷却），
 * 避免管理台把企业账号误标为「配额耗尽」或计入问题账号；个人账号保持原逻辑。
 */
export function accountDisplayStates(
  account: AccountSummary,
  now = Date.now(),
): AccountStateItem[] {
  const states = computeAccountStates(account, now);
  if (!isEnterpriseAccount(account)) return states;
  return states.filter(
    (state) => !/^(配额耗尽|配额可能已耗尽|额度冷却)/.test(state.text),
  );
}

/** 企业账号不参与消费者积分健康判定（避免 credits=0 被判 bad）。 */
export function consumerCreditLevel(
  account: AccountSummary,
  usage?: AccountUsageItem | null,
): 'good' | 'warn' | 'bad' {
  if (isEnterpriseAccount(account)) return 'good';
  return usage?.credits ? computeCreditLevel(usage) : 'good';
}

export interface ConsumerCreditDisplay {
  applicable: boolean;
  kind: 'enterprise' | 'error' | 'loaded' | 'cached' | 'unloaded';
  unlimited: boolean;
  remaining: number | null;
  total: number | null;
  /** 紧凑表「Credits 余额」列主文案。 */
  tableRemaining: string;
  /** 紧凑表「 / 总量」后缀。 */
  tableTotal: string;
  /** 卡片额度区主文案（错误/企业由状态单独渲染时也可以直接使用）。 */
  cardValue: string;
}

/**
 * 单账号消费者余额展示模型（表格与卡片共用）：
 * 企业账号统一返回「企业账号 / 不适用」，即使后端缓存了 quotaRemaining=0 或 credits=0 也不显示 0。
 */
export function accountConsumerCreditDisplay(
  account: AccountSummary,
  usage?: AccountUsageItem | null,
): ConsumerCreditDisplay {
  if (isEnterpriseAccount(account)) {
    return {
      applicable: false,
      kind: 'enterprise',
      unlimited: false,
      remaining: null,
      total: null,
      tableRemaining: ENTERPRISE_BALANCE_LABEL,
      tableTotal: '',
      cardValue: ENTERPRISE_BALANCE_LABEL,
    };
  }
  const credits = usage?.credits;
  if (credits) {
    const unlimited = credits.unlimited === true;
    const remainingNum = credits.remaining != null ? Number(credits.remaining) : null;
    const totalNum = credits.total != null ? Number(credits.total) : null;
    const remaining = remainingNum != null && Number.isFinite(remainingNum) ? remainingNum : null;
    const total = totalNum != null && Number.isFinite(totalNum) ? totalNum : null;
    return {
      applicable: true,
      kind: 'loaded',
      unlimited,
      remaining,
      total,
      tableRemaining: unlimited
        ? '不限量'
        : credits.remaining != null
          ? String(credits.remaining)
          : account.quotaRemaining != null
            ? String(account.quotaRemaining)
            : '—',
      tableTotal: unlimited || credits.total == null ? '' : ` / ${credits.total}`,
      cardValue: unlimited
        ? '不限量'
        : `${credits.remaining ?? '-'} / ${credits.total ?? '-'}`,
    };
  }
  if (usage?.error) {
    return {
      applicable: true,
      kind: 'error',
      unlimited: false,
      remaining: null,
      total: null,
      tableRemaining:
        account.quotaRemaining != null ? String(account.quotaRemaining) : '—',
      tableTotal: '',
      cardValue: '查询失败',
    };
  }
  if (account.quotaRemaining != null) {
    return {
      applicable: true,
      kind: 'cached',
      unlimited: false,
      remaining: null,
      total: null,
      tableRemaining: String(account.quotaRemaining),
      tableTotal: '',
      cardValue: `${account.quotaRemaining}（缓存）`,
    };
  }
  return {
    applicable: true,
    kind: 'unloaded',
    unlimited: false,
    remaining: null,
    total: null,
    tableRemaining: '—',
    tableTotal: '',
    cardValue: '尚未查询',
  };
}

export interface PoolAccountCounts {
  all: number;
  ok: number;
  issue: number;
  disabled: number;
  enabled: number;
  remaining: number;
  total: number;
  unlimited: boolean;
  withSnapshot: number;
  expiring7d: number;
  /** 站点内企业账号数量（含禁用），顶部汇总用于标注已排除。 */
  enterprise: number;
  /** 启用中的个人账号数量；仅企业账号时顶部汇总可显示「不适用」。 */
  personalEnabled: number;
}

/**
 * 号池顶部汇总：与 PoolPage 计数口径一致，但企业账号不计入消费者 credits/quota 汇总，
 * 也不会因消费者 credits=0 被判为问题账号。
 */
export function summarizePoolAccountCounts(
  accounts: AccountSummary[],
  usageByAccount: Record<string, AccountUsageItem>,
  now = Date.now(),
): PoolAccountCounts {
  let ok = 0;
  let issue = 0;
  let disabled = 0;
  let remaining = 0;
  let total = 0;
  let unlimited = false;
  let withSnapshot = 0;
  let expiring7d = 0;
  let enterprise = 0;
  let personalEnabled = 0;

  for (const a of accounts) {
    const isEnterprise = isEnterpriseAccount(a);
    if (isEnterprise) enterprise++;
    if (!a.enabled) {
      disabled++;
      continue;
    }
    if (!isEnterprise) personalEnabled++;
    const states = accountDisplayStates(a, now);
    const logged = !!a.loggedIn && a.hasCredentials;
    const usage = usageByAccount[a.id];
    const creditLvl = consumerCreditLevel(a, usage);
    if (!logged || a.tokenExpired || states.length > 0 || a.lastError || creditLvl !== 'good') {
      issue++;
    } else {
      ok++;
    }
    if (isEnterprise) continue;
    if (usage?.credits) {
      withSnapshot++;
      if (usage.credits.unlimited) {
        unlimited = true;
      } else {
        if (usage.credits.remaining != null) remaining += Number(usage.credits.remaining);
        if (usage.credits.total != null) total += Number(usage.credits.total);
      }
      expiring7d += computeExpirySummary(usage, now).expiringAmount7d;
    } else if (a.quotaRemaining != null) {
      withSnapshot++;
      remaining += Number(a.quotaRemaining);
    }
  }
  return {
    all: accounts.length,
    ok,
    issue,
    disabled,
    enabled: ok + issue,
    remaining,
    total,
    unlimited,
    withSnapshot,
    expiring7d,
    enterprise,
    personalEnabled,
  };
}

/** 剩余积分排序：企业账号始终排在个人账号之后，不参与消费者积分排序。 */
export function sortAccountsByConsumerCredits<T extends AccountSummary>(
  accounts: T[],
  usageByAccount: Record<string, AccountUsageItem>,
  sortBy: 'credits-desc' | 'credits-asc',
): T[] {
  const creditScore = (a: T) => {
    if (isEnterpriseAccount(a)) return -1;
    const u = usageByAccount[a.id];
    if (u?.credits?.unlimited || a.quotaUnlimited) return Number.MAX_SAFE_INTEGER;
    if (u?.credits?.remaining != null) return Number(u.credits.remaining);
    if (a.quotaRemaining != null) return Number(a.quotaRemaining);
    return -1;
  };
  return accounts.slice().sort((x, y) => {
    const xe = isEnterpriseAccount(x);
    const ye = isEnterpriseAccount(y);
    if (xe !== ye) return xe ? 1 : -1;
    if (xe && ye) return 0;
    const dx = creditScore(x);
    const dy = creditScore(y);
    return sortBy === 'credits-desc' ? dy - dx : dx - dy;
  });
}
