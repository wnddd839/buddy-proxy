import type {
  AccountProfile,
  AccountSummary,
  AccountUsageItem,
  CreditsInfo,
  ProfileIdentity,
} from '@/types/api';
import {
  computeAccountStates,
  computeCreditLevel,
  computeExpirySummary,
  type AccountStateItem,
  type Tone,
} from '@/lib/domain';
import { truncateText } from '@/lib/format';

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
  unknown: '未知',
};

export const WECOM_STATUS_LABELS: Record<string, string> = {
  bound: '已绑定',
  linked: '已绑定',
  unbound: '未绑定',
  unlinked: '未绑定',
  not_bound: '未绑定',
  none: '未绑定',
  none_bound: '未绑定',
  ok: '已绑定',
  active: '已绑定',
  enabled: '已启用',
  disabled: '已停用',
  pending: '待绑定',
  auth: '已授权',
  unknown: '未知',
  non_wecom: '非企业微信',
  wecom: '企业微信',
  '1': '已绑定',
  '0': '未绑定',
};

export const DEPLOY_STATUS_LABELS: Record<string, string> = {
  deployed: '已部署',
  running: '运行中',
  normal: '正常',
  ok: '正常',
  异常: '异常',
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
  unknown: '未知',
};

export const PROFILE_PRIVACY_NOTE =
  '资料仅从 WorkBuddy API 拉取，脱敏展示；不展示凭据/完整手机号、邮箱或 UIN。';

export const ENTERPRISE_CREDITS_NOTE =
  '企业账号，个人积分/签到不适用（成长任务亦不适用）；仅展示企业积分（以 WorkBuddy 官方为准）';

export const ENTERPRISE_BALANCE_LABEL = '企业积分未加载/不适用';
export const ENTERPRISE_BALANCE_TITLE =
  '企业账号：个人积分/签到不适用；企业积分尚未加载或当前不适用，点击「查询企业积分」获取（不会显示消费者积分或 0）';

export const ENTERPRISE_CREDITS_FALLBACK = ENTERPRISE_BALANCE_LABEL;

export const ENTERPRISE_CREDITS_TITLE =
  '查询/刷新企业积分（企业账号不使用消费者积分；查询失败会显示错误，不会显示 0）';

const PROFILE_STRING_KEYS = [
  'uid',
  'nickname',
  'preferredName',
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
  'hasAvatar',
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
  const nickname = asText(raw.nickname);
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
  if (nickname) out.nickname = nickname;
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

function cleanKey(raw: unknown): string {
  return enumScalarText(raw)
    .trim()
    .toLowerCase()
    .replace(/[\s-]+/g, '_');
}

/** 枚举入参只接受标量；对象/数组/函数等绝不能 String 成 "[object Object]" 展示。 */
function enumScalarText(raw: unknown): string {
  if (raw == null) return '';
  if (typeof raw === 'string') return raw.trim();
  if (typeof raw === 'number') return Number.isFinite(raw) ? String(raw) : '';
  if (typeof raw === 'boolean') return String(raw);
  return '';
}

/** 仅读取对象自有键，避免 __proto__ / constructor / toString 等原型键被当成枚举标签。 */
function ownLabel(labels: Record<string, string>, key: string): string | undefined {
  return Object.prototype.hasOwnProperty.call(labels, key) ? labels[key] : undefined;
}

/** 账号类型中文映射；未知类型原样显示，空值显示「未知」。 */
export function accountTypeLabel(raw?: string | null): string {
  const text = enumScalarText(raw);
  if (!text) return '未知';
  return ownLabel(ACCOUNT_TYPE_LABELS, text.toLowerCase()) || text;
}

export interface EnterpriseAccountLike {
  isEnterprise?: boolean;
  accountType?: string;
  type?: string;
  /** 账号摘要内嵌的画像标记（部分旧状态/补丁会带 profile 对象）。 */
  profile?: EnterpriseAccountLike | null;
}

export function profileAccountTypeKey(
  profile?: Pick<AccountProfile, 'accountType' | 'type'> | EnterpriseAccountLike | null,
): string {
  // accountType 只接受字符串；空白串、数值 0、布尔 false、对象/数组等都必须回退到 type。
  const primary =
    typeof profile?.accountType === 'string' ? profile.accountType.trim() : '';
  if (primary) return primary;
  return typeof profile?.type === 'string' ? profile.type.trim() : '';
}

export interface EnterpriseUsageLike {
  enterprise?: boolean;
  credits?: { enterprise?: boolean } | null;
}

export function isEnterpriseUsageMarker(usage?: EnterpriseUsageLike | null): boolean {
  return usage?.enterprise === true || usage?.credits?.enterprise === true;
}

/**
 * 企业账号判定：优先 usage 企业标记 / isEnterprise；字段缺失时回退账号类型与内嵌 profile 标记，
 * 避免账号尚未拉 profile、但 usage 来自企业积分接口时被误当个人账号统计消费者积分。
 * 同时适用于 AccountProfile、AccountSummary 及测试中的最小字段对象。
 */
export function isEnterpriseAccount(
  account?: EnterpriseAccountLike | null,
  usage?: EnterpriseUsageLike | null,
): boolean {
  if (isEnterpriseUsageMarker(usage)) return true;
  if (!account) return false;
  if (account.isEnterprise === true) return true;
  if (account.isEnterprise === false) return false;
  const nested = account.profile;
  if (nested) {
    if (nested.isEnterprise === true) return true;
    if (nested.isEnterprise === false) return false;
    if (profileAccountTypeKey(nested).toLowerCase() === 'enterprise') return true;
  }
  return profileAccountTypeKey(account).toLowerCase() === 'enterprise';
}

/**
 * 画像场景的企业判定：账号摘要的显式 isEnterprise 优先，其次画像的显式 isEnterprise，
 * 最后才按账号类型回退 enterprise。旧缓存画像的 false 绝不能把账号显式 true 降级为个人。
 */
export function isEnterpriseProfileAccount(
  account?: EnterpriseAccountLike | null,
  profile?: EnterpriseAccountLike | null,
  usage?: EnterpriseUsageLike | null,
): boolean {
  if (isEnterpriseUsageMarker(usage)) return true;
  if (account?.isEnterprise === true) return true;
  if (account?.isEnterprise === false) return false;
  if (profile?.isEnterprise === true) return true;
  if (profile?.isEnterprise === false) return false;
  const accountType = profileAccountTypeKey(account).toLowerCase();
  if (accountType) return accountType === 'enterprise';
  return profileAccountTypeKey(profile).toLowerCase() === 'enterprise';
}

export function accountTypeTone(raw?: string | null): Tone {
  const key = enumScalarText(raw).toLowerCase();
  if (key === 'enterprise') return 'ok';
  if (key === 'ultimate') return 'info';
  if (key === 'exclusive') return 'warn';
  if (key === 'personal') return 'neutral';
  return 'neutral';
}

/** 身份类型中文映射；未知类型原样显示。 */
export function identityTypeLabel(raw?: string | null): string {
  const text = enumScalarText(raw);
  if (!text) return '未知';
  return ownLabel(IDENTITY_TYPE_LABELS, text.toLowerCase()) || text;
}

function mapEnumLabel(raw: unknown, labels: Record<string, string>, emptyLabel = '未知'): string {
  const text = enumScalarText(raw);
  if (!text) return emptyLabel;
  return ownLabel(labels, cleanKey(text)) || text;
}

function mapLoginToken(token: string): string {
  const text = token.trim();
  if (!text) return '';
  return ownLabel(LOGIN_METHOD_LABELS, cleanKey(text)) || text;
}

/** 登录方式映射；支持数组或逗号/斜杠分隔的多个值，未知值保留原文。 */
export function loginMethodLabel(raw: unknown): string {
  if (Array.isArray(raw)) {
    const parts = raw.map((item) => mapLoginToken(enumScalarText(item))).filter(Boolean);
    return parts.length ? parts.join('、') : '未知';
  }
  const text = enumScalarText(raw);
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
  // 仅两侧都明确为 false 才判定「非 OneID」；单侧 false 另一侧缺失仍是未知。
  if (enterprise === false && personal === false) return '非 OneID';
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
  const preferred = typeof profile?.preferredName === 'string' ? profile.preferredName.trim() : '';
  if (preferred) return preferred;
  const nickname = typeof profile?.nickname === 'string' ? profile.nickname.trim() : '';
  if (nickname) return nickname;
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

/** 头像不再外部加载（原 URL 去 query 后实测 403）；是否上游有头像仅作信息展示。 */
export function profileHasAvatar(profile?: AccountProfile | null, account?: AccountSummary | null): boolean {
  return profile?.hasAvatar === true || account?.hasAvatar === true;
}

const IDENTITY_DRIFT_FIELD_RE = /^[A-Za-z][A-Za-z0-9_]{0,63}$/;

/** 身份漂移字段白名单：仅允许已知技术标识，拒绝任意字符串/原值。 */
export const IDENTITY_DRIFT_FIELD_WHITELIST = new Set<string>([
  'uid',
  'type',
  'enterpriseId',
  'departmentFullName',
  'idp',
  'identity',
]);

/**
 * 身份漂移字段白名单清洗：只保留技术字段名（如 uid/type/enterpriseId），
 * 拒绝任何非标识符、超长字符串或疑似敏感原值，避免把上游原值透传到界面。
 */
export function sanitizeIdentityDriftFields(raw: unknown): string[] {
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  const seen = new Set<string>();
  for (const item of raw) {
    if (typeof item !== 'string') continue;
    const name = item.trim();
    if (
      !name ||
      !IDENTITY_DRIFT_FIELD_RE.test(name) ||
      !IDENTITY_DRIFT_FIELD_WHITELIST.has(name) ||
      seen.has(name)
    ) {
      continue;
    }
    seen.add(name);
    out.push(name);
    if (out.length >= 12) break;
  }
  return out;
}

export function hasIdentityDrift(
  account?: Pick<AccountSummary, 'identityDrift' | 'identityDriftFields'> | null,
): boolean {
  if (!account) return false;
  if (account.identityDrift === true) return true;
  return sanitizeIdentityDriftFields(account.identityDriftFields).length > 0;
}

/** 漂移字段安全展示文本（仅技术标识，不展示原值）。 */
export function identityDriftFieldText(account?: Pick<AccountSummary, 'identityDriftFields'> | null): string {
  const fields = sanitizeIdentityDriftFields(account?.identityDriftFields);
  return fields.length ? fields.join('、') : '未知字段';
}

export function identityDriftTitle(
  account?: Pick<AccountSummary, 'identityDriftFields'> | null,
): string {
  return `身份漂移：${identityDriftFieldText(account)}（请重新登录或刷新资料核对，字段名仅为技术标识）`;
}

export function identityDriftAriaLabel(
  name: string,
  account?: Pick<AccountSummary, 'identityDriftFields'> | null,
): string {
  return `身份漂移 ${truncateText(name, 40)}：${identityDriftFieldText(account)}`;
}

const PROFILE_DATE_ONLY_RE = /^(\d{4})-(\d{2})-(\d{2})$/;

/**
 * 资料时间：兼容毫秒/秒时间戳、纯日期 YYYY-MM-DD 与 ISO 字符串；无效返回「—」。
 * - 纯日期按本地日历日构造（不按 UTC 解析，避免负时区倒推一天）；
 * - 数字串仅 >= 1e9 才当 Unix 秒，8 位紧凑数字串（如 20261229）不再误当秒/毫秒。
 */
export function formatProfileTime(raw: unknown): string {
  if (raw == null || raw === '') return '—';
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    if (raw <= 0) return '—';
    let ms: number;
    if (raw >= 1e11) ms = raw;
    else if (raw >= 1e9) ms = raw * 1000;
    else return '—';
    const d = new Date(ms);
    return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString();
  }
  if (typeof raw === 'string') {
    const s = raw.trim();
    if (!s) return '—';
    if (/^[+-]?\d+$/.test(s)) {
      const n = Number(s);
      if (!Number.isFinite(n) || n <= 0) return '—';
      if (n >= 1e9) return formatProfileTime(n);
      return '—';
    }
    const dateOnly = PROFILE_DATE_ONLY_RE.exec(s);
    if (dateOnly) {
      const y = Number(dateOnly[1]);
      const mo = Number(dateOnly[2]);
      const day = Number(dateOnly[3]);
      if (mo < 1 || mo > 12 || day < 1 || day > 31) return '—';
      const d = new Date(y, mo - 1, day);
      if (d.getFullYear() !== y || d.getMonth() !== mo - 1 || d.getDate() !== day) return '—';
      return d.toLocaleString();
    }
    const d = new Date(s);
    return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString();
  }
  return '—';
}

export interface ProfileIdentityRow {
  key: string;
  typeKey: string;
  typeLabel: string;
  nickname: string;
  enterpriseName: string;
  enterpriseId: string;
  department: string;
  current: boolean;
  lastLoginText: string;
  firstLogin: boolean;
}

export function formatLastLoginValue(raw: unknown): string {
  if (raw === true) return '是';
  if (raw === false) return '否';
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    if (raw <= 0) return '否';
    if (raw < 1e9) return '是';
    return formatProfileTime(raw);
  }
  if (typeof raw === 'string') {
    const s = raw.trim();
    if (!s) return '—';
    const lower = s.toLowerCase();
    if (lower === 'true') return '是';
    if (lower === 'false') return '否';
    if (/^[+-]?\d+$/.test(s)) {
      const n = Number(s);
      if (n <= 0) return '否';
      if (n < 1e9) return '是';
      return formatProfileTime(n);
    }
    return formatProfileTime(s);
  }
  return formatProfileTime(raw);
}

function identityRowFrom(
  identity: ProfileIdentity,
  index: number,
  firstLogin: boolean,
): ProfileIdentityRow {
  const typeKey = String(identity.type || '').trim();
  const typeLabel = identityTypeLabel(typeKey);
  const nickname = String(identity.nickname || '').trim();
  const enterpriseName = String(identity.enterpriseName || '').trim();
  const enterpriseId = String(identity.enterpriseId || '').trim();
  const department = String(identity.departmentFullName || identity.department || '').trim();
  const current = identity.current === true;
  const isPersonal = typeKey.toLowerCase() === 'personal';
  // 个人身份行优先展示昵称（回退企业名/类型），企业身份行优先企业名（回退昵称/类型）。
  const displayName = isPersonal
    ? nickname || enterpriseName || typeLabel
    : enterpriseName || nickname || typeLabel;
  return {
    key: `${index}:${typeKey}:${enterpriseId || enterpriseName || 'identity'}`,
    typeKey,
    typeLabel,
    nickname,
    enterpriseName: displayName,
    enterpriseId,
    department,
    current,
    lastLoginText:
      identity.lastLogin != null && identity.lastLogin !== ''
        ? formatLastLoginValue(identity.lastLogin)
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
        nickname: profile.nickname || profile.preferredName,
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

/** 判断 usage 是否来自企业积分接口（不能把消费者积分当企业积分展示）。 */
export function isEnterpriseUsage(usage?: {
  enterprise?: boolean;
  credits?: CreditsInfo | null;
} | null): boolean {
  if (!usage) return false;
  return usage.enterprise === true || usage.credits?.enterprise === true;
}

/** 企业账号资源加载态：只接受 enterprise usage；错误优先于未加载。 */
export function enterpriseUsageStatus(usage?: {
  enterprise?: boolean;
  credits?: CreditsInfo | null;
  error?: string;
} | null): 'error' | 'loaded' | 'empty' {
  if (!usage) return 'empty';
  if (usage.error) return 'error';
  if (isEnterpriseUsage(usage) && usage.credits) return 'loaded';
  return 'empty';
}

/**
 * 从 profile/refresh 响应中提取更新后的账号摘要（支持 {account}、{accounts} 与 data 信封）。
 * 只接受与请求 accountId 匹配的账号，并清洗漂移字段名；找不到返回 null。
 */
export function extractAccountFromProfileResponse(
  data: unknown,
  accountId?: string,
): AccountSummary | null {
  const pick = (candidate: unknown): AccountSummary | null => {
    if (!isPlainObject(candidate)) return null;
    const id = typeof candidate.id === 'string' ? candidate.id.trim() : '';
    if (!id) return null;
    if (accountId && id !== accountId) return null;
    const out = { ...(candidate as unknown as AccountSummary) };
    if (Array.isArray((candidate as Record<string, unknown>).identityDriftFields)) {
      out.identityDriftFields = sanitizeIdentityDriftFields(
        (candidate as Record<string, unknown>).identityDriftFields,
      );
    }
    if (typeof out.identityDrift !== 'boolean') {
      out.identityDrift = sanitizeIdentityDriftFields(out.identityDriftFields).length > 0;
    }
    return out;
  };
  if (!isPlainObject(data)) return null;
  const containers: unknown[] = [data];
  if (isPlainObject(data.data)) containers.push(data.data);
  for (const box of containers) {
    const obj = box as Record<string, unknown>;
    const direct = pick(obj.account);
    if (direct) return direct;
    if (Array.isArray(obj.accounts)) {
      for (const item of obj.accounts) {
        const found = pick(item);
        if (found) return found;
      }
    }
  }
  return null;
}

/**
 * 合并资料刷新返回的账号摘要：
 * - updated.identityDrift === false 时强制清空 identityDriftFields（即使响应省略该键），避免旧字段残留；
 * - updated 缺失（响应未携带 account）时按「刷新成功且身份一致」清除漂移并保留其余本地字段；
 * - 漂移仍存在时保留/清洗响应字段，响应缺字段时回退本地字段。
 */
export function mergeAccountProfileUpdate(
  current: AccountSummary | null | undefined,
  updated: AccountSummary | null | undefined,
  now = Date.now(),
): AccountSummary | null {
  if (!updated) {
    if (!current) return null;
    return {
      ...current,
      identityDrift: false,
      identityDriftFields: [],
      identityVerifiedAt: now,
    };
  }
  const sameAccount = !!current && current.id === updated.id;
  const next: AccountSummary = sameAccount
    ? { ...current, ...updated }
    : { ...updated };
  const updatedFields = Array.isArray(updated.identityDriftFields)
    ? sanitizeIdentityDriftFields(updated.identityDriftFields)
    : null;
  const currentFields = sameAccount
    ? sanitizeIdentityDriftFields(current?.identityDriftFields)
    : [];
  let fields: string[] = [];
  let drift: boolean;
  if (updated.identityDrift === false) {
    // 强制清空：旧 summary 里的 identityDriftFields 不得残留。
    drift = false;
    fields = [];
  } else if (updated.identityDrift === true) {
    drift = true;
    fields = updatedFields && updatedFields.length ? updatedFields : currentFields;
  } else {
    fields = updatedFields ?? currentFields;
    drift = fields.length > 0;
  }
  next.identityDrift = drift;
  next.identityDriftFields = fields;
  if (!drift) {
    if (typeof updated.identityVerifiedAt !== 'number') {
      next.identityVerifiedAt = now;
    }
  }
  return next;
}

/**
 * 用 profile 响应补齐 account 摘要缺失的企业判定字段：后端 account 摘要通常已带
 * accountType/isEnterprise，但旧版本/极简响应可能省略；缺失时从同一响应的 profile 推导。
 */
export function mergeProfileDerivedEnterpriseFields(
  account: AccountSummary,
  profile?: AccountProfile | null,
): AccountSummary {
  if (!profile) return account;
  const next: AccountSummary = { ...account };
  if (typeof next.accountType !== 'string' || !next.accountType.trim()) {
    if (typeof profile.accountType === 'string' && profile.accountType.trim()) {
      next.accountType = profile.accountType;
    }
  }
  if (typeof next.type !== 'string' || !next.type.trim()) {
    if (typeof profile.type === 'string' && profile.type.trim()) {
      next.type = profile.type;
    }
  }
  if (typeof next.isEnterprise !== 'boolean') {
    if (typeof profile.isEnterprise === 'boolean') {
      next.isEnterprise = profile.isEnterprise;
    } else if (profileAccountTypeKey(profile).toLowerCase() === 'enterprise') {
      next.isEnterprise = true;
    }
  }
  if (typeof next.enterpriseName !== 'string' && typeof profile.enterpriseName === 'string') {
    next.enterpriseName = profile.enterpriseName;
  }
  return next;
}

export const PROFILE_REFRESH_STALE_NOTICE = '已有更新缓存，本次刷新已跳过';

/** 刷新响应标记 stale:true 或 updated:false 时，表示后端保留了更新的缓存，本次刷新未写入。 */
export function isProfileRefreshStale(data: unknown): boolean {
  if (!isPlainObject(data)) return false;
  if (data.stale === true || data.updated === false) return true;
  return isPlainObject(data.data) && (data.data.stale === true || data.data.updated === false);
}

export interface AccountProfilePatch extends Partial<AccountSummary> {
  /** 画像刷新/漂移更新返回的账号快照时间（毫秒）。 */
  updatedAt?: number;
}

function finiteTimestamp(raw: unknown): number | null {
  const n =
    typeof raw === 'number'
      ? raw
      : typeof raw === 'string' && raw.trim()
        ? Number(raw)
        : Number.NaN;
  return Number.isFinite(n) && n > 0 ? n : null;
}

/**
 * 画像刷新补丁是否仍可覆盖服务端账号摘要：
 * - patch.updatedAt 必须明确不旧于 account.updatedAt（服务端更新则忽略，缺 patch 时间戳也不应用）；
 * - 服务端 identityDrift===true 时，只有时间戳明确更新的补丁才允许清除漂移，旧 patch 的 false 不得覆盖；
 * - 两侧都没有时间戳时只应用非「清漂移」补丁，确保漂移不会被无时间证据的旧补丁抹掉。
 */
export function shouldApplyAccountProfilePatch(
  account: AccountSummary | null | undefined,
  patch: AccountProfilePatch | null | undefined,
): boolean {
  if (!account || !patch) return false;
  const serverAt = finiteTimestamp(account.updatedAt);
  const patchAt = finiteTimestamp(patch.updatedAt);
  if (serverAt != null) {
    if (patchAt == null) return false;
    if (serverAt > patchAt) return false;
  }
  const clearsDrift =
    patch.identityDrift === false ||
    (Array.isArray(patch.identityDriftFields) && patch.identityDriftFields.length === 0);
  if (hasIdentityDrift(account) && clearsDrift) {
    if (!(patchAt != null && serverAt != null && patchAt >= serverAt)) return false;
  }
  return true;
}

/** 将画像刷新补丁应用于服务端账号摘要；过期/无时间证据的清漂移补丁直接忽略。 */
export function applyAccountProfilePatch(
  account: AccountSummary,
  patch: AccountProfilePatch | null | undefined,
): AccountSummary {
  if (!patch || !shouldApplyAccountProfilePatch(account, patch)) return account;
  const next: AccountSummary = { ...account, ...patch };
  if (patch.identityDrift === false) {
    next.identityDriftFields = [];
  } else if (Array.isArray(patch.identityDriftFields)) {
    next.identityDriftFields = sanitizeIdentityDriftFields(patch.identityDriftFields);
  }
  const patchAt = finiteTimestamp(patch.updatedAt);
  if (patchAt != null) next.updatedAt = patchAt;
  return next;
}

/**
 * 服务端账号快照时间已追平/超过补丁时间：补丁内容已经包含在服务端快照中，应从状态中清理，
 * 避免补丁永久滞留。账号不存在时由调用方另行清理。
 */
export function isAccountProfilePatchSupersededByServer(
  account: AccountSummary | null | undefined,
  patch: AccountProfilePatch | null | undefined,
): boolean {
  if (!account || !patch) return false;
  const serverAt = finiteTimestamp(account.updatedAt);
  const patchAt = finiteTimestamp(patch.updatedAt);
  return serverAt != null && patchAt != null && serverAt >= patchAt;
}

/**
 * 资料刷新失败且 code === 'identity_mismatch' 时本地落盘漂移状态：
 * 优先用后端错误 payload 中的 account（新行为），旧响应没有 account 时合成 identityDrift 更新。
 */
export function identityMismatchAccountUpdate(
  current: AccountSummary | null | undefined,
  errorData: unknown,
  accountId?: string,
  now = Date.now(),
): AccountSummary | null {
  const targetId = String(accountId || current?.id || '').trim();
  if (!targetId && !isPlainObject(errorData)) return null;
  const fromPayload = extractAccountFromProfileResponse(errorData, targetId || undefined);
  const base = current && (!targetId || current.id === targetId) ? current : null;
  const id = (fromPayload && fromPayload.id) || targetId || (base && base.id) || '';
  if (!id) return null;
  const fallbackAccount: AccountSummary = base || {
    id,
    enabled: false,
    hasCredentials: false,
  };
  const accountFields = sanitizeIdentityDriftFields(fromPayload?.identityDriftFields);
  const payloadFields = isPlainObject(errorData)
    ? sanitizeIdentityDriftFields(errorData.fields)
    : [];
  const dataFields = isPlainObject(errorData) && isPlainObject(errorData.data)
    ? sanitizeIdentityDriftFields(errorData.data.fields)
    : [];
  // 账号摘要里的字段优先；其次错误顶层 fields；再其次 data.fields；全部为空才用 identity 占位。
  const fields = accountFields.length
    ? accountFields
    : payloadFields.length
      ? payloadFields
      : dataFields;
  return mergeAccountProfileUpdate(
    base,
    {
      ...fallbackAccount,
      ...(fromPayload || {}),
      id,
      identityDrift: true,
      identityDriftFields: fields.length ? fields : ['identity'],
    },
    now,
  );
}

export interface ResolvedCreditAmounts {
  unlimited: boolean;
  remaining: number | null;
  total: number | null;
}

function finiteCreditNumber(raw: unknown): number | null {
  // 只接受数字或非空数字字符串：'' / [] / false / 对象绝不能 Number() 成 0。
  if (typeof raw === 'number') return Number.isFinite(raw) ? raw : null;
  if (typeof raw === 'string') {
    const s = raw.trim();
    if (!s) return null;
    const n = Number(s);
    return Number.isFinite(n) ? n : null;
  }
  return null;
}

/**
 * 解析积分摘要：顶层字段缺失时回退到套餐包数值；
 * unlimited 兼容顶层标记、任意套餐标记与 total === -1（后端不限量语义，不限量包不必是首项）；
 * 负数剩余/总量不参与汇总（total === -1 仅作为不限量哨兵保留），空值不回退为 0。
 */
export function resolveCreditAmounts(credits?: CreditsInfo | null): ResolvedCreditAmounts {
  if (!credits) return { unlimited: false, remaining: null, total: null };
  // 后端/旧缓存可能混入 null、字符串、数字等非对象元素；过滤后再访问 packageName/数值。
  const packages = (Array.isArray(credits.packages) ? credits.packages : []).filter((p) =>
    isPlainObject(p),
  );
  const pkg = packages.find((p) => p.packageName === '企业积分') || packages[0];
  const anyUnlimited = packages.some(
    (p) => p?.unlimited === true || finiteCreditNumber(p?.total) === -1,
  );
  const unlimited =
    credits.unlimited === true ||
    pkg?.unlimited === true ||
    anyUnlimited ||
    finiteCreditNumber(credits.total) === -1;
  const topRemaining = finiteCreditNumber(credits.remaining);
  const pkgRemaining = finiteCreditNumber(pkg?.remaining);
  const rawRemaining = topRemaining ?? pkgRemaining;
  const remaining = rawRemaining != null && rawRemaining >= 0 ? rawRemaining : null;
  const topTotal = finiteCreditNumber(credits.total);
  const pkgTotal = finiteCreditNumber(pkg?.total);
  const rawTotal = topTotal ?? pkgTotal;
  const total = rawTotal != null && (rawTotal >= 0 || rawTotal === -1) ? rawTotal : null;
  return { unlimited, remaining, total };
}

/**
 * 账号展示态：企业账号忽略消费者配额相关状态（缓存 quotaRemaining=0 / quotaExhausted / quota 冷却），
 * 避免管理台把企业账号误标为「配额耗尽」或计入问题账号；个人账号保持原逻辑。
 */
export function accountDisplayStates(
  account: AccountSummary,
  now = Date.now(),
  usage?: AccountUsageItem | null,
): AccountStateItem[] {
  const states = computeAccountStates(account, now);
  if (!isEnterpriseAccount(account, usage)) return states;
  return states.filter(
    (state) => !/^(配额耗尽|配额可能已耗尽|额度冷却)/.test(state.text),
  );
}

/** 企业账号不参与消费者积分健康判定（避免 credits=0 被判 bad）。 */
export function consumerCreditLevel(
  account: AccountSummary,
  usage?: AccountUsageItem | null,
): 'good' | 'warn' | 'bad' {
  if (isEnterpriseAccount(account, usage)) return 'good';
  return usage?.credits ? computeCreditLevel(usage) : 'good';
}

export interface ConsumerCreditDisplay {
  applicable: boolean;
  kind:
    | 'enterprise'
    | 'enterprise-loaded'
    | 'enterprise-error'
    | 'error'
    | 'loaded'
    | 'cached'
    | 'unloaded';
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
 * 企业账号只展示企业积分（usage.enterprise / credits.enterprise），不展示消费者积分；
 * 未加载显示「企业积分未加载/不适用」，查询失败显示错误，绝不显示缓存 quotaRemaining=0。
 */
export function accountConsumerCreditDisplay(
  account: AccountSummary,
  usage?: AccountUsageItem | null,
): ConsumerCreditDisplay {
  if (isEnterpriseAccount(account, usage)) {
    if (usage?.error) {
      return {
        applicable: true,
        kind: 'enterprise-error',
        unlimited: false,
        remaining: null,
        total: null,
        tableRemaining: '查询失败',
        tableTotal: '',
        cardValue: '查询失败',
      };
    }
    if (isEnterpriseUsage(usage) && usage?.credits) {
      const credits = usage.credits;
      const resolved = resolveCreditAmounts(credits);
      const unlimited = resolved.unlimited;
      const remaining = resolved.remaining;
      const total = resolved.total;
      return {
        applicable: true,
        kind: 'enterprise-loaded',
        unlimited,
        remaining,
        total,
        tableRemaining: unlimited
          ? '不限量'
          : remaining != null
            ? String(remaining)
            : '—',
        tableTotal: unlimited || total == null ? '' : ` / ${total}`,
        cardValue: unlimited ? '不限量' : `${remaining ?? '-'} / ${total ?? '-'}`,
      };
    }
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
    const resolved = resolveCreditAmounts(credits);
    const unlimited = resolved.unlimited;
    const remaining = resolved.remaining;
    const total = resolved.total;
    return {
      applicable: true,
      kind: 'loaded',
      unlimited,
      remaining,
      total,
      tableRemaining: unlimited
        ? '不限量'
        : remaining != null
          ? String(remaining)
          : account.quotaRemaining != null
            ? String(account.quotaRemaining)
            : '—',
      tableTotal: unlimited || total == null ? '' : ` / ${total}`,
      cardValue: unlimited
        ? '不限量'
        : `${remaining ?? '-'} / ${total ?? '-'}`,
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

/** 号池积分头部无快照时的统一口径：仅企业号显示「不适用」，其余显示「—」。 */
export function poolCreditsFallbackLabel(
  counts: Pick<PoolAccountCounts, 'personalEnabled' | 'enterprise'>,
): '不适用' | '—' {
  return counts.personalEnabled === 0 && counts.enterprise > 0 ? '不适用' : '—';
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
    const usage = usageByAccount[a.id];
    const isEnterprise = isEnterpriseAccount(a, usage);
    if (isEnterprise) enterprise++;
    if (!a.enabled) {
      disabled++;
      continue;
    }
    if (!isEnterprise) personalEnabled++;
    const states = accountDisplayStates(a, now, usage);
    const logged = !!a.loggedIn && a.hasCredentials;
    const creditLvl = consumerCreditLevel(a, usage);
    if (
      !logged ||
      a.tokenExpired ||
      states.length > 0 ||
      a.lastError ||
      creditLvl !== 'good' ||
      hasIdentityDrift(a)
    ) {
      issue++;
    } else {
      ok++;
    }
    if (isEnterprise) continue;
    if (usage?.credits) {
      withSnapshot++;
      const resolved = resolveCreditAmounts(usage.credits);
      if (resolved.unlimited) {
        unlimited = true;
      } else {
        if (resolved.remaining != null) remaining += resolved.remaining;
        if (resolved.total != null) total += resolved.total;
      }
      expiring7d += computeExpirySummary(usage, now).expiringAmount7d;
    } else if (a.quotaRemaining != null) {
      const cached = Number(a.quotaRemaining);
      if (Number.isFinite(cached)) {
        withSnapshot++;
        remaining += cached;
      }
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
  const creditScore = (a: T): number | null => {
    const u = usageByAccount[a.id];
    if (isEnterpriseAccount(a, u)) return null;
    const resolved = resolveCreditAmounts(u?.credits);
    if (resolved.unlimited || a.quotaUnlimited) return Number.MAX_SAFE_INTEGER;
    if (resolved.remaining != null) return resolved.remaining;
    if (a.quotaRemaining != null) {
      const cached = Number(a.quotaRemaining);
      if (Number.isFinite(cached)) return cached;
    }
    return null;
  };
  return accounts.slice().sort((x, y) => {
    const xe = isEnterpriseAccount(x, usageByAccount[x.id]);
    const ye = isEnterpriseAccount(y, usageByAccount[y.id]);
    if (xe !== ye) return xe ? 1 : -1;
    if (xe && ye) return 0;
    const dx = creditScore(x);
    const dy = creditScore(y);
    // 未知额度（null）始终排在已知之后，升序/降序一致。
    if (dx == null && dy == null) return 0;
    if (dx == null) return 1;
    if (dy == null) return -1;
    return sortBy === 'credits-desc' ? dy - dx : dx - dy;
  });
}
