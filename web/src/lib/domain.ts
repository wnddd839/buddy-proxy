import type {
  AccountSummary,
  AccountUsageItem,
  CheckinMode,
  CheckinRule,
  ConcurrencyAccountView,
  ConcurrencyPayload,
  CreditsInfo,
  ModelItem,
  ModelRouteRule,
  ModelSitePricing,
  RouteMode,
  Site,
  SystemPromptEvent,
  UsageEntry,
} from '@/types/api';
import {
  bareModelId,
  beijingMinuteOfDay,
  formatCompactNumber,
  formatNextCheckin,
  formatResetAt,
  normalizeSite,
  siteLabel,
} from './format';

export type Tone = 'ok' | 'warn' | 'err' | 'info' | 'neutral';

export interface ConcurrencySummary {
  globalInFlight: number;
  peakInFlight: number;
  rateLimits: number;
  byAccount: Record<string, ConcurrencyAccountView>;
  /**
   * false = 从未成功取到并发快照。此时四个数字都是 0，但那是「不知道」而不是
   * 「没有请求」—— 调用方必须显示 '—'，不能把 0 当成事实。
   */
  known: boolean;
  /**
   * false = 只有 /status 的数字汇总（没有逐账号数组），或从未加载成功。
   * 逐账号卡片/表格必须据此显示「并发未知」，不能把缺失的账号渲染成 0 在途。
   */
  accountsKnown: boolean;
}

/**
 * 兼容两种响应形态：
 * 1) /api/status 中的数字汇总（accounts/rateLimits 为数字）
 * 2) /api/concurrency 中的逐账号快照（accounts 为数组）
 */
export function summarizeConcurrency(c?: ConcurrencyPayload | null): ConcurrencySummary {
  if (!c) {
    return {
      globalInFlight: 0,
      peakInFlight: 0,
      rateLimits: 0,
      byAccount: {},
      known: false,
      accountsKnown: false,
    };
  }
  const accountsKnown = Array.isArray(c.accounts);
  const views = accountsKnown ? (c.accounts as ConcurrencyAccountView[]) : [];
  const nonNegativeInt = (raw: unknown): number => {
    const n =
      typeof raw === 'number'
        ? raw
        : typeof raw === 'string' && raw.trim() !== ''
          ? Number(raw)
          : NaN;
    return Number.isFinite(n) && n > 0 ? Math.trunc(n) : 0;
  };
  const globalInFlight = nonNegativeInt(c.globalInFlight);
  let peakInFlight = 0;
  let rateLimits = 0;
  // 空原型避免 accountId 为 __proto__/constructor 时污染原型或静默丢失。
  const byAccount: Record<string, ConcurrencyAccountView> = Object.create(null);

  for (const a of views) {
    if (!a) continue;
    const inFlight = nonNegativeInt(a.inFlight);
    const peak = nonNegativeInt(a.peakInFlight);
    const limited = nonNegativeInt(a.rateLimits60);
    byAccount[a.accountId] = { ...a, inFlight, peakInFlight: peak, rateLimits60: limited };
    if (peak > peakInFlight) peakInFlight = peak;
    rateLimits += limited;
  }
  if (!Array.isArray(c.accounts)) {
    rateLimits = nonNegativeInt(c.rateLimits);
  }

  return { globalInFlight, peakInFlight, rateLimits, byAccount, known: true, accountsKnown };
}

/** 解析 /concurrency 响应；缺失并发字段时必须返回 null，不能当成全 0 快照。 */
export function extractConcurrencyPayload(raw: unknown): ConcurrencyPayload | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const obj = raw as Record<string, unknown>;
  const candidate = 'concurrency' in obj ? obj.concurrency : obj;
  if (!candidate || typeof candidate !== 'object' || Array.isArray(candidate)) return null;
  const c = candidate as Record<string, unknown>;
  const hasAccountsArray = Array.isArray(c.accounts);
  const hasAccountsNumber = typeof c.accounts === 'number';
  const hasGlobal = typeof c.globalInFlight === 'number';
  if (!hasAccountsArray && !hasAccountsNumber && !hasGlobal) return null;
  return c as unknown as ConcurrencyPayload;
}

export interface AccountConcurrencyDisplay {
  known: boolean;
  inFlight: number | null;
  rpm1: number | null;
  peakInFlight: number | null;
}

/**
 * 单账号并发展示值：逐账号快照不可用（缺失/加载失败）时返回 null，
 * 调用方渲染「未知/—」；只有确认加载过快照，缺失账号才视为真实的 0。
 */
export function accountConcurrencyDisplay(
  cc: ConcurrencyAccountView | undefined,
  accountsKnown: boolean,
): AccountConcurrencyDisplay {
  if (!accountsKnown) {
    return { known: false, inFlight: null, rpm1: null, peakInFlight: null };
  }
  return {
    known: true,
    inFlight: cc ? cc.inFlight || 0 : 0,
    rpm1: cc ? cc.rpm1 || 0 : 0,
    peakInFlight: cc ? cc.peakInFlight || 0 : 0,
  };
}

export type ModelCatalogState = 'loading' | 'error' | 'empty' | 'ready';

/** 区分模型编目的加载中 / 失败 / 成功但为空 / 有数据（含旧数据+刷新失败）。 */
export function resolveModelCatalogState(input: {
  modelsCount: number;
  modelsError: string;
  modelsLoading: boolean;
  hasLoadedOnce: boolean;
}): ModelCatalogState {
  const count = Math.max(0, Number(input.modelsCount) || 0);
  if (input.modelsLoading && count === 0) return 'loading';
  if (input.modelsError) return count > 0 ? 'ready' : 'error';
  if (!input.hasLoadedOnce) return 'loading';
  if (count === 0) return 'empty';
  return 'ready';
}

/** 解析 quota-floor 响应：缺失/非法值抛错，绝不默认成 0（0 表示「未启用」）。 */
export function parseQuotaFloorResponse(data: unknown): number {
  if (!data || typeof data !== 'object' || Array.isArray(data)) {
    throw new Error('积分下限接口返回格式异常');
  }
  const raw = (data as { quotaFloor?: unknown }).quotaFloor;
  if (raw == null || raw === '') {
    throw new Error('积分下限接口响应缺少 quotaFloor 字段');
  }
  const n = Number(raw);
  if (!Number.isFinite(n) || n < 0) {
    throw new Error(`积分下限值非法：${String(raw)}`);
  }
  return n;
}

/** 解析输入框里的积分下限；空串/非数字/负数返回 null（不能把空串 Number('')=0 当成关闭）。 */
export function parseQuotaFloorInput(raw: string): number | null {
  const text = String(raw ?? '').trim();
  if (text === '') return null;
  const n = Number(text);
  if (!Number.isFinite(n) || n < 0) return null;
  return n;
}

export interface ExpiryPackageRow {
  packageName: string;
  expiresAt: number;
  statusLabel: string;
  tone: Tone;
  remainingText: string;
  totalText: string;
  usedText: string;
}

export interface ExpirySummary {
  totalPackages: number;
  remainingTotal: number;
  expiringCount7d: number;
  expiringAmount7d: number;
  checkedAt: number | null;
  rows: ExpiryPackageRow[];
}

function formatPackageNumber(value?: number | null): string {
  if (value == null) return '未知';
  const n = Number(value);
  if (!Number.isFinite(n)) return '未知';
  if (n === -1) return '不限量';
  if (Math.abs(n) >= 1e12) return formatCompactNumber(n);
  return String(n);
}

/** 计算单个账号的积分包到期明细（不修改入参原数组） */
export function computeExpirySummary(
  usage?: AccountUsageItem | null,
  now = Date.now(),
): ExpirySummary {
  const rawPackages = usage?.credits?.packages;
  const packages = (Array.isArray(rawPackages) ? rawPackages.slice() : []).sort((a, b) => {
    const ax = Number.isFinite(Number(a?.expiresAt)) && Number(a?.expiresAt) > 0 ? Number(a.expiresAt) : Infinity;
    const bx = Number.isFinite(Number(b?.expiresAt)) && Number(b?.expiresAt) > 0 ? Number(b.expiresAt) : Infinity;
    return ax - bx;
  });

  let expiringCount7d = 0;
  let expiringAmount7d = 0;
  let remainingTotal = 0;
  const day = 86_400_000;

  const rows: ExpiryPackageRow[] = packages.map((p) => {
    // 极端 expiresAt（NaN/Infinity/非数字）按「到期未知」处理，不能显示成有效或 Infinity。
    const rawExpiry = Number(p.expiresAt);
    const expiry = Number.isFinite(rawExpiry) && rawExpiry > 0 ? rawExpiry : 0;
    const left = Number(p.remaining);
    if (Number.isFinite(left) && left > 0) remainingTotal += left;
    const delta = expiry - now;

    let statusLabel = '到期未知';
    let tone: Tone = 'neutral';
    if (expiry && delta <= 0) {
      statusLabel = '已过期';
      tone = 'err';
    } else if (expiry && delta <= day) {
      statusLabel = '24h 内';
      tone = 'err';
    } else if (expiry && delta <= 3 * day) {
      statusLabel = '3 天内';
      tone = 'warn';
    } else if (expiry && delta <= 7 * day) {
      statusLabel = '7 天内';
      tone = 'warn';
    } else if (expiry) {
      statusLabel = '有效';
      tone = 'ok';
    }

    if (expiry && delta > 0 && delta <= 7 * day && Number.isFinite(left) && left > 0) {
      expiringCount7d++;
      expiringAmount7d += left;
    }

    return {
      packageName: p.packageName || '未命名套餐',
      expiresAt: expiry,
      statusLabel,
      tone,
      remainingText: formatPackageNumber(p.remaining),
      totalText: formatPackageNumber(p.total),
      usedText: formatPackageNumber(p.used),
    };
  });

  return {
    totalPackages: packages.length,
    remainingTotal,
    expiringCount7d,
    expiringAmount7d,
    checkedAt:
      usage?.quota?.checkedAt != null && Number.isFinite(Number(usage.quota.checkedAt))
        ? Number(usage.quota.checkedAt)
        : null,
    rows,
  };
}

export interface AccountStateItem {
  tone: Tone;
  text: string;
}

export function computeAccountStates(a: AccountSummary, now = Date.now()): AccountStateItem[] {
  const out: AccountStateItem[] = [];
  if (a.quotaExhausted && a.quotaResetAt) {
    out.push({ tone: 'err', text: `配额耗尽 · ${formatResetAt(a.quotaResetAt)} 恢复` });
  } else if (a.cooldownUntil && a.cooldownUntil > now) {
    const quotaCool = a.cooldownSource === 'quota';
    out.push({
      tone: 'warn',
      text: `${quotaCool ? '额度冷却' : '冷却中'} · ${formatResetAt(a.cooldownUntil)}${quotaCool ? ' 重探' : ' 恢复'}`,
    });
  } else if (a.quotaRemaining != null && Number(a.quotaRemaining) <= 0) {
    out.push({ tone: 'warn', text: '配额可能已耗尽' });
  }
  Object.entries(a.modelCooldowns || {}).forEach(([model, until]) => {
    if (until > now) {
      out.push({
        tone: 'warn',
        text: `模型冷却 · ${model} · ${formatResetAt(until)} 恢复`,
      });
    }
  });
  return out;
}

export function finiteCreditNumber(raw: unknown): number | null {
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

export interface ResolvedCreditAmounts {
  unlimited: boolean;
  remaining: number | null;
  total: number | null;
}

function isPlainCreditPackage(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * 解析积分摘要：顶层字段缺失时回退到套餐包数值；
 * unlimited 兼容顶层标记、任意套餐标记与 total === -1；
 * 负数剩余/总量不参与汇总（total === -1 仅作为不限量哨兵保留），空值不回退为 0。
 */
export function resolveCreditAmounts(credits?: CreditsInfo | null): ResolvedCreditAmounts {
  if (!credits) return { unlimited: false, remaining: null, total: null };
  const packages = (Array.isArray(credits.packages) ? credits.packages : []).filter(isPlainCreditPackage);
  const pkg = packages.find((p) => p.packageName === '企业积分') || packages[0];
  const anyUnlimited = packages.some(
    (p) => p.unlimited === true || finiteCreditNumber(p.total) === -1,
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

export function computeCreditLevel(usage?: AccountUsageItem | null): 'good' | 'warn' | 'bad' {
  const c = usage?.credits;
  let level: 'good' | 'warn' | 'bad' = 'good';
  const snapshot = c ? resolveCreditAmounts(c) : null;
  // 未知/负余额、未知/非正总量或任一不限量标记不触发低余额告警。
  if (snapshot && !snapshot.unlimited && snapshot.total != null && snapshot.total > 0 && snapshot.remaining != null) {
    const ratio = snapshot.remaining / snapshot.total;
    if (ratio <= 0.05 || snapshot.remaining <= 0) level = 'bad';
    else if (ratio <= 0.2) level = 'warn';
  }
  if (usage?.notify?.level === 'bad') level = 'bad';
  else if (usage?.notify?.level === 'warn' && level === 'good') level = 'warn';
  return level;
}

export interface ModelAvailability {
  ok: number;
  cool: number;
  blocked: number;
  tone: Tone;
  text: string;
  title: string;
}

export function computeModelAvailability(
  modelId: string,
  sites: Site[] | undefined,
  accounts: AccountSummary[],
  quotaFloorSaved: number,
  now = Date.now(),
  freeSites?: Site[],
): ModelAvailability {
  let ok = 0;
  let cool = 0;
  let blocked = 0;

  for (const a of accounts) {
    if (!a.enabled || !a.hasCredentials) continue;
    const accountSite = normalizeSite(a.site);
    if (sites && sites.length && !sites.includes(accountSite)) continue;
    const freeModel = !!freeSites && freeSites.includes(accountSite);
    const until = (a.modelCooldowns || {})[modelId] || 0;
    // 免费模型豁免 quota 来源冷却与额度耗尽阻塞；普通/模型级上游冷却仍生效。
    const quotaCooldown = freeModel && a.cooldownSource === 'quota';
    const accountCool = (a.cooldownUntil || 0) > now && !quotaCooldown;
    if (until > now || accountCool) {
      cool++;
      continue;
    }
    const fresh = (a.quotaCheckedAt || 0) > 0 && now - (a.quotaCheckedAt || 0) <= 6 * 3_600_000;
    const quotaBlocked =
      !freeModel &&
      !a.quotaUnlimited &&
      a.quotaRemaining != null &&
      Number(a.quotaRemaining) <= 0 &&
      (a.quotaResetAt || 0) > now &&
      (!a.quotaCheckedAt || fresh);
    const belowFloor =
      !freeModel &&
      !a.quotaUnlimited &&
      a.quotaRemaining != null &&
      fresh &&
      quotaFloorSaved > 0 &&
      Number(a.quotaRemaining) < quotaFloorSaved;
    if (quotaBlocked || belowFloor) blocked++;
    else ok++;
  }

  if (!ok && !cool && !blocked) {
    return {
      ok: 0,
      cool: 0,
      blocked: 0,
      tone: 'neutral',
      text: '无号可用',
      title: '当前号池没有启用账号',
    };
  }

  const tone: Tone = ok === 0 ? 'err' : cool > 0 ? 'warn' : 'ok';
  const text =
    `可用 ${ok}` +
    (cool ? ` · 冷却 ${cool}` : '') +
    (blocked ? ` · 额度不足 ${blocked}` : '');
  const title =
    `当前快照：可用 ${ok} 个号` +
    (cool ? `，${cool} 个号仍在冷却（账号级或该模型级）` : '') +
    (blocked ? `，${blocked} 个号额度耗尽或低于积分下限` : '') +
    '；不保证实时可用或支持该模型';

  return { ok, cool, blocked, tone, text, title };
}

function extractModelPricing(m: ModelItem): ModelSitePricing {
  const pricing: ModelSitePricing = {};
  if (typeof m.credits === 'string') pricing.credits = m.credits;
  if (m.creditMultiplier !== undefined) pricing.creditMultiplier = m.creditMultiplier;
  if (m.free !== undefined) pricing.free = m.free;
  return pricing;
}

/**
 * 合并国内 + 国际两站模型编目，保留两站元信息并标注 sites 数组。
 * 每个站点的 credits / creditMultiplier / free 分别存入 sitePricing[site]，
 * 两站同 ID 但定价不同时不会互相覆盖；顶层旧字段仅作兼容保留。
 */
export function mergeModelLists(
  domesticData: unknown,
  globalData: unknown,
): ModelItem[] {
  const map = new Map<string, ModelItem>();

  const extract = (data: unknown): Array<ModelItem | string> => {
    if (Array.isArray(data)) return data as Array<ModelItem | string>;
    const obj = data as { models?: unknown; data?: unknown } | null;
    if (obj && Array.isArray(obj.models)) return obj.models as Array<ModelItem | string>;
    if (obj && Array.isArray(obj.data)) return obj.data as Array<ModelItem | string>;
    return [];
  };

  const push = (data: unknown, site: Site) => {
    for (const m of extract(data)) {
      const raw =
        typeof m === 'string'
          ? m
          : m.id || m.modelId || m.upstreamId || m.name || m.model || '';
      if (!raw) continue;
      const key = bareModelId(raw);
      const existing = map.get(key);
      const obj = typeof m === 'string' ? {} : m;
      const pricing = extractModelPricing(obj);
      if (!existing) {
        map.set(key, {
          ...obj,
          modelId: key,
          sites: [site],
          sitePricing: { ...(obj.sitePricing || {}), [site]: pricing },
        });
      } else {
        if (!existing.sites) existing.sites = [];
        if (!existing.sites.includes(site)) existing.sites.push(site);
        existing.sitePricing = {
          ...(existing.sitePricing || {}),
          [site]: pricing,
        };
        if (typeof m !== 'string') {
          if (!existing.credits && m.credits) existing.credits = m.credits;
          if (existing.creditMultiplier == null && m.creditMultiplier != null) {
            existing.creditMultiplier = m.creditMultiplier;
          }
          if (existing.free === undefined && m.free !== undefined) existing.free = m.free;
          if (!existing.description && m.description) existing.description = m.description;
        }
      }
    }
  };

  push(domesticData, 'domestic');
  push(globalData, 'global');

  return Array.from(map.values()).sort((x, y) =>
    (x.modelId || '').localeCompare(y.modelId || ''),
  );
}

/** 单站编目标注站点与站点定价，已有其它站点定价不覆盖。 */
export function annotateModelList(list: ModelItem[], site: Site): ModelItem[] {
  const s = normalizeSite(site);
  return (Array.isArray(list) ? list : []).map((m) => {
    if (!m) return m;
    const pricing = extractModelPricing(m);
    const sites = Array.isArray(m.sites) ? Array.from(new Set([...m.sites, s])) : [s];
    return {
      ...m,
      sites,
      sitePricing: { ...(m.sitePricing || {}), [s]: pricing },
    };
  });
}

type SitePriceState =
  | { kind: 'free' }
  | { kind: 'paid'; multiplier: number }
  | { kind: 'unknown' };

function validMultiplier(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : null;
}

/** 只消费后端结构化的 free / creditMultiplier，绝不解析 credits 文本。 */
function classifySitePrice(pricing?: ModelSitePricing | null): SitePriceState {
  if (!pricing) return { kind: 'unknown' };
  if (pricing.free === true) return { kind: 'free' };
  if (pricing.free === false) {
    const mult = validMultiplier(pricing.creditMultiplier);
    // free=false 与 multiplier=0 是矛盾数据：按未知处理，避免显示没有意义的 "0x"。
    return mult == null || mult === 0 ? { kind: 'unknown' } : { kind: 'paid', multiplier: mult };
  }
  const mult = validMultiplier(pricing.creditMultiplier);
  if (mult === 0) return { kind: 'free' };
  if (mult != null) return { kind: 'paid', multiplier: mult };
  return { kind: 'unknown' };
}

function knownSites(m: ModelItem, fallbackSite?: Site): Site[] {
  const out: Site[] = [];
  const declared = Array.isArray(m.sites) ? m.sites : [];
  const pricingKeys = m.sitePricing ? (Object.keys(m.sitePricing) as Site[]) : [];
  for (const s of ['domestic', 'global'] as Site[]) {
    if (declared.includes(s) || pricingKeys.includes(s)) out.push(s);
  }
  if (!out.length && fallbackSite) out.push(normalizeSite(fallbackSite));
  return out;
}

function hasSitePricing(m: ModelItem): boolean {
  return !!m.sitePricing && Object.keys(m.sitePricing).length > 0;
}

function pricingForSite(m: ModelItem, site: Site): ModelSitePricing | undefined {
  if (hasSitePricing(m)) {
    if (!Object.prototype.hasOwnProperty.call(m.sitePricing, site)) return undefined;
    return m.sitePricing?.[site] ?? {};
  }
  // 兼容旧数据：没有 sitePricing 时把顶层字段视为该模型（当前站点）的定价。
  return extractModelPricing(m);
}

/** 返回该模型定价为免费的站点列表（domestic 在前、global 在后）。 */
export function modelFreeSites(m?: ModelItem | null, fallbackSite?: Site): Site[] {
  if (!m) return [];
  return knownSites(m, fallbackSite).filter(
    (site) => classifySitePrice(pricingForSite(m, site)).kind === 'free',
  );
}

/** 至少一个站点免费即为免费；只在模型没有站点元数据时直接读顶层字段。 */
export function isModelFree(m?: ModelItem | null, fallbackSite?: Site): boolean {
  if (!m) return false;
  const sites = knownSites(m, fallbackSite);
  if (sites.length) {
    return sites.some((site) => classifySitePrice(pricingForSite(m, site)).kind === 'free');
  }
  return classifySitePrice(extractModelPricing(m)).kind === 'free';
}

/**
 * 价格徽标文案：单站免费=「免费」、单站付费=「0.11x」、两站都免费=「免费」、
 * 混合或两站付费=按站「国内 0.11x」「国际 免费」；未知不给徽标。
 */
export function modelPriceBadges(m?: ModelItem | null, fallbackSite?: Site): string[] {
  if (!m) return [];
  const sites = knownSites(m, fallbackSite);
  if (!sites.length) {
    const state = classifySitePrice(extractModelPricing(m));
    if (state.kind === 'free') return ['免费'];
    if (state.kind === 'paid') return [`${state.multiplier}x`];
    return [];
  }

  const known = sites
    .map((site) => ({ site, state: classifySitePrice(pricingForSite(m, site)) }))
    .filter((item): item is { site: Site; state: Exclude<SitePriceState, { kind: 'unknown' }> } =>
      item.state.kind !== 'unknown',
    );
  if (!known.length) return [];
  if (known.length === 1) {
    const only = known[0].state;
    return [only.kind === 'free' ? '免费' : `${only.multiplier}x`];
  }
  if (known.every((item) => item.state.kind === 'free')) return ['免费'];
  return known.map(({ site, state }) =>
    state.kind === 'free' ? `${siteLabel(site)} 免费` : `${siteLabel(site)} ${state.multiplier}x`,
  );
}

/**
 * System Prompt 事件结果语义判定：
 * 严格先判定 11128 / status===0 / status>=400 / errorCode，
 * 只有 recovered===true && (mode==='auto' || mode==='strip') && 2xx 才显示「降级成功」。
 */
export function spResultInfo(e: SystemPromptEvent): {
  label: string;
  tone: Tone;
  title?: string;
} {
  if (e.errorCode === '11128') {
    return { label: '被拦截 · 11128', tone: 'err', title: '已自动折叠重放' };
  }
  if (e.status === 0) {
    return {
      label: '传输失败',
      tone: 'neutral',
      title: '传输层失败：建连或首内容前断流',
    };
  }
  if ((e.status ?? 0) >= 400) {
    return { label: `失败 · ${e.status}`, tone: 'err' };
  }
  if (e.errorCode) {
    return { label: e.errorCode, tone: 'neutral' };
  }
  if (
    e.recovered === true &&
    (e.mode === 'auto' || e.mode === 'strip') &&
    (e.status ?? 0) >= 200 &&
    (e.status ?? 0) < 400
  ) {
    return {
      label: '降级成功',
      tone: 'warn',
      title: '11128 被拦截后自动折叠重试成功',
    };
  }
  return { label: 'OK', tone: 'ok' };
}

export function spFormInfo(e: SystemPromptEvent): {
  label: string;
  tone: Tone;
  isReplay: boolean;
  isBlocked: boolean;
} {
  let label = e.form || '—';
  let tone: Tone = e.form === 'keep' ? 'ok' : 'neutral';
  if (e.recovered === true) {
    label = 'fold(降级重放)';
    tone = 'warn';
  } else if (e.degraded === true && e.stripped === true) {
    label = 'keep(已剥离·被拦截)';
    tone = 'err';
  } else if (e.degraded === true) {
    label = 'keep(被拦截)';
    tone = 'err';
  } else if (e.stripped === true) {
    label = 'keep(已剥离)';
    tone = 'info';
  }
  return {
    label,
    tone,
    isReplay: e.recovered === true,
    isBlocked: e.degraded === true,
  };
}

/**
 * 后端 eventDate 使用 time.Local；无事件文件时的本地日期兜底不得使用 toISOString()（UTC）。
 */
export function resolveLocalDateList(dates: string[], currentDate = '', now = new Date()): string[] {
  const list = dates.slice();
  if (currentDate && !list.includes(currentDate)) list.push(currentDate);
  if (!list.length) {
    const mm = String(now.getMonth() + 1).padStart(2, '0');
    const dd = String(now.getDate()).padStart(2, '0');
    list.push(`${now.getFullYear()}${mm}${dd}`);
  }
  list.sort();
  return list;
}

export function inferCheckinMode(r?: Partial<CheckinRule>): CheckinMode {
  if (r?.mode === 'human' || r?.mode === 'allDay' || r?.mode === 'window' || r?.mode === 'fixed') {
    return r.mode;
  }
  if (!r?.start && !r?.end) return 'allDay';
  if (!r?.end || r.end === r.start) return 'fixed';
  return 'window';
}

export function validateCheckinRules(rules: CheckinRule[]): string | null {
  const timeRe = /^(?:[01][0-9]|2[0-3]):[0-5][0-9]$/;
  for (const r of rules) {
    const mode = inferCheckinMode(r);
    if ((mode === 'fixed' || mode === 'window') && !timeRe.test(r.start)) {
      return '请填写有效的开始时间（HH:MM）';
    }
    if (mode === 'window' && (!timeRe.test(r.end) || r.end <= r.start)) {
      return '结束时间必须晚于开始时间，不支持跨零点';
    }
    if (r.offset < -120 || r.offset > 120) {
      return '微调范围为 -120 至 120 分钟';
    }
  }
  return null;
}

export function normalizeRouteMode(mode?: string): RouteMode {
  return String(mode || '').toLowerCase() === 'onexhausted' ? 'onExhausted' : 'always';
}

export function routeRuleKey(r: Pick<ModelRouteRule, 'fromSite' | 'match'>): string {
  return `${normalizeSite(r.fromSite)}|${String(r.match || '').toLowerCase().trim()}`;
}

export function validateModelRoutes(rules: ModelRouteRule[]): string | null {
  for (let i = 0; i < rules.length; i++) {
    const r = rules[i];
    const where = `第 ${i + 1} 条：`;
    if (!r.match.trim()) return `${where}源模型不能为空`;
    if (!r.target.trim()) return `${where}目标模型不能为空`;
    if (normalizeSite(r.fromSite) === normalizeSite(r.site) && r.match.trim() === r.target.trim()) {
      return `${where}源和目标完全一样，这条规则没有意义`;
    }
  }
  return null;
}

export function usageRowTotalTokens(row: UsageEntry): number {
  // usagejournal.Entry 没有 totalTokens 字段（只有 Summary / ModelStat /
  // ChartPoint 有），读它只会得到 undefined —— 那是死分支，不是兜底。
  const p = row.promptTokens || 0;
  const c = row.completionTokens || 0;
  return p + c;
}

export function usageRowHitRate(row: UsageEntry): number {
  const p = row.promptTokens || 0;
  if (p <= 0) return -1;
  return ((row.cachedTokens || 0) / p) * 100;
}

/**
 * 剥掉客户端显式指定的站点前缀（cn: / global:），与后端 stripModelSitePrefix 逐字同义：
 * 大小写敏感，且前缀后必须还有内容（"cn:" 本身不剥）。
 */
export function stripModelSitePrefix(model?: string): string {
  const m = String(model || '').trim();
  for (const p of ['cn:', 'global:']) {
    if (m.length > p.length && m.slice(0, p.length) === p) return m.slice(p.length);
  }
  return m;
}

/**
 * 与后端 internal/gateway/usage_record.go 的 isAutoFamily 同判据：
 * auto / auto-*（先剥站点前缀、去空白）。写成 `startsWith('auto')` 会把
 * autopilot 之类也当成 auto —— 那些请求的真实替换就会被静默漏计。
 */
export function isAutoFamilyModel(model?: string): boolean {
  const m = stripModelSitePrefix(model).toLowerCase();
  return m === 'auto' || m.startsWith('auto-');
}

/**
 * 与后端 modelMismatch 的归一化同判据：小写 + 去掉 - _ . 空格 / :。
 * `hy4flash-free` 与 `hy4-flash-free` 视为同一模型，但 deepseek 与 glm 不会混。
 * 少删 `/` 或 `:` 会把 `deepseek/v3` 与 `deepseekv3` 误判成替换（假警报）。
 */
export function normalizeModelName(model?: string): string {
  return stripModelSitePrefix(model)
    .toLowerCase()
    .replace(/[-_. /:]/g, '');
}

export function parseHHMMToMinutes(hhmm?: string): number | null {
  if (!hhmm || typeof hhmm !== 'string') return null;
  const m = /^([01]\d|2[0-3]):([0-5]\d)$/.exec(hhmm.trim());
  if (!m) return null;
  return Number(m[1]) * 60 + Number(m[2]);
}

export interface CheckinTimelinePoint {
  id: string;
  label: string;
  minute: number;
  hhmm: string;
  status: 'done' | 'failed' | 'pending';
  detail: string;
}

export interface CheckinTimelineGroup {
  minute: number;
  hhmm: string;
  status: CheckinTimelinePoint['status'];
  points: CheckinTimelinePoint[];
}

/** 时间轴圆点的键盘导航：左右循环、Home/End，其余按键交回浏览器；空列表返回 null。 */
export function nextTimelineIndex(currentIndex: number, total: number, key: string): number | null {
  if (total <= 0) return null;
  if (key === 'Home') return 0;
  if (key === 'End') return total - 1;
  if (key !== 'ArrowLeft' && key !== 'ArrowRight') return null;
  const start = Number.isFinite(currentIndex) ? Math.trunc(currentIndex) : 0;
  const clamped = ((start % total) + total) % total;
  return key === 'ArrowRight' ? (clamped + 1) % total : (clamped - 1 + total) % total;
}

/** 同一分钟的时刻点聚合成一个标记，避免重叠圆点互相遮挡/只能 hover 到顶层。 */
export function groupCheckinTimelinePoints(points: CheckinTimelinePoint[]): CheckinTimelineGroup[] {
  const map = new Map<number, CheckinTimelinePoint[]>();
  for (const pt of points || []) {
    const list = map.get(pt.minute);
    if (list) list.push(pt);
    else map.set(pt.minute, [pt]);
  }
  return [...map.entries()]
    .sort((a, b) => a[0] - b[0])
    .map(([minute, group]) => ({
      minute,
      hhmm: group[0].hhmm,
      status: group.some((p) => p.status === 'failed')
        ? 'failed'
        : group.every((p) => p.status === 'done')
          ? 'done'
          : 'pending',
      points: group,
    }));
}

/**
 * 24 小时错峰分布点。所有时刻统一按北京时间（UTC+8）解析与展示：
 * 后端 checkinNextAt 是毫秒时间戳，若用浏览器本地 getHours() 会在非 UTC+8
 * 时区把点画错位置，且与标题「北京时间」矛盾。
 */
export function buildCheckinTimelinePoints(
  accounts: AccountSummary[],
  rules: CheckinRule[],
  nowMs = Date.now(),
): CheckinTimelinePoint[] {
  const ruleById = new Map<string, CheckinRule>();
  for (const r of rules || []) ruleById.set(r.accountId, r);

  const points: CheckinTimelinePoint[] = [];
  for (const a of accounts || []) {
    if (!a.enabled) continue;
    const r = ruleById.get(a.id);
    const st = a.checkinToday || 'none';
    const status: CheckinTimelinePoint['status'] =
      st === 'done' || st === 'already' ? 'done' : st === 'failed' ? 'failed' : 'pending';

    let minute: number | null = null;
    let detail = '';

    if (a.checkinNextAt) {
      const minuteOfDay = beijingMinuteOfDay(a.checkinNextAt);
      if (minuteOfDay != null) {
        minute = minuteOfDay;
        detail = `下次 ${formatNextCheckin(a.checkinNextAt, nowMs)}`;
      }
    }
    if (minute == null && r?.enabled) {
      const mode = inferCheckinMode(r);
      if (mode === 'fixed') {
        const m = parseHHMMToMinutes(r.start);
        if (m != null) {
          minute = Math.max(0, Math.min(1439, m + (r.offset || 0)));
          detail = `固定 ${r.start}`;
        }
      } else if (mode === 'window') {
        const s = parseHHMMToMinutes(r.start);
        const e = parseHHMMToMinutes(r.end);
        if (s != null && e != null && e > s) {
          minute = Math.round((s + e) / 2);
          detail = `窗口 ${r.start}–${r.end}`;
        }
      }
    }

    if (minute != null) {
      const hh = String(Math.floor(minute / 60)).padStart(2, '0');
      const mm = String(minute % 60).padStart(2, '0');
      points.push({
        id: a.id,
        label: a.label || a.id,
        minute,
        hhmm: `${hh}:${mm}`,
        status,
        detail,
      });
    }
  }
  return points.sort((x, y) => x.minute - y.minute);
}

export interface Checkin48hProgress {
  days: number;
  text: string;
  title: string;
}

/**
 * 48h 成功签到进度。后端语义：最近 48 小时内成功签到的北京时间自然日数，
 * 同一自然日只计 1 天；旧后端可能返回 >2，前端仍夹紧到 0..2，避免显示 3/2。
 */
export function checkin48hProgress(raw?: number | null): Checkin48hProgress {
  const n = Number(raw);
  const days = Number.isFinite(n) ? Math.min(2, Math.max(0, Math.floor(n))) : 0;
  return {
    days,
    text: `${days}/2`,
    title: `最近 48 小时成功签到的北京时间自然日 ${days} 天（目标 2 天，每日最多计 1 天）`,
  };
}
