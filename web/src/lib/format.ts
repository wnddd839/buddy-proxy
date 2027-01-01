import type { Product, Site } from '@/types/api';

/** 安全管理任意入参转文本：Object.create(null)/对象/数组/符号都不抛异常，也不产出 "[object Object]"。 */
function scalarText(raw: unknown): string {
  if (typeof raw === 'string') return raw;
  if (typeof raw === 'number') return Number.isFinite(raw) ? String(raw) : '';
  if (typeof raw === 'boolean') return String(raw);
  return '';
}

/** 截断超长名称（aria-label/title 等）：保留前 max-1 个字符并追加省略号。 */
export function truncateText(raw: unknown, max = 40): string {
  const s = scalarText(raw).trim();
  if (!s) return '';
  const limit = Math.max(1, Math.floor(max));
  const chars = Array.from(s);
  if (chars.length <= limit) return s;
  return `${chars.slice(0, Math.max(1, limit - 1)).join('')}…`;
}

export function normalizeSite(site?: string): Site {
  const s = scalarText(site).toLowerCase().trim();
  if (s === 'domestic' || s === 'cn' || s === 'china' || s === 'internal') {
    return 'domestic';
  }
  return 'global';
}

export function siteLabel(site?: string): string {
  return normalizeSite(site) === 'domestic' ? '国内' : '国际';
}

export function normalizeProduct(product?: string): Product {
  const p = scalarText(product).toLowerCase().trim();
  if (p === 'workbuddy' || p === 'wb' || p === 'ide') {
    return 'workbuddy';
  }
  return 'codebuddy';
}

export function productLabel(product?: string): string {
  return normalizeProduct(product) === 'workbuddy' ? 'WorkBuddy' : 'CodeBuddy';
}

export function bareModelId(raw?: string): string {
  const id = scalarText(raw).trim();
  if (!id) return 'auto';
  return id.replace(/^codebuddy[/:]/i, '') || 'auto';
}

/** 只放行 http(s) 协议链接，避免 javascript: 等危险协议 */
export function safeHttpUrl(raw: unknown, fallback: string): string {
  const s = scalarText(raw).trim();
  return /^https?:\/\//i.test(s) ? s : fallback;
}

export function proxyHost(url?: string): string {
  const s = scalarText(url);
  const at = s.lastIndexOf('@');
  const rest = at >= 0 ? s.slice(at + 1) : s.replace(/^[a-z0-9+.-]+:\/\//i, '');
  return rest.replace(/\/.*$/, '');
}

export function shortId(id?: string): string {
  const s = scalarText(id);
  if (s.length <= 10) return s || '—';
  return `${s.slice(0, 8)}…`;
}

export function formatTime(ms?: number): string {
  const n = Number(ms);
  if (!ms || !Number.isFinite(n) || n <= 0) return '—';
  const d = new Date(n);
  return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString();
}

export function formatShortClock(ms?: number): string {
  if (!ms) return '—';
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return '—';
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const ss = String(d.getSeconds()).padStart(2, '0');
  return `${hh}:${mm}:${ss}`;
}

export function formatMonthDayTime(ms?: number): string {
  if (!ms) return '—';
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return '—';
  const mo = d.getMonth() + 1;
  const da = d.getDate();
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  return `${mo}/${da} ${hh}:${mm}`;
}

export function formatResetAt(ms?: number): string {
  const n = Number(ms);
  if (!ms || !Number.isFinite(n) || n <= 0) return '-';
  const d = new Date(n);
  return Number.isNaN(d.getTime()) ? '-' : d.toLocaleString();
}

/** 后端签到调度/日志固定使用北京时间（UTC+8），与浏览器本地时区无关。 */
export const BEIJING_OFFSET_MS = 8 * 60 * 60 * 1000;

export interface BeijingParts {
  year: number;
  month: number;
  day: number;
  hours: number;
  minutes: number;
  seconds: number;
}

export function beijingParts(ms?: number): BeijingParts | null {
  const n = Number(ms);
  if (!Number.isFinite(n)) return null;
  const d = new Date(n + BEIJING_OFFSET_MS);
  if (Number.isNaN(d.getTime())) return null;
  return {
    year: d.getUTCFullYear(),
    month: d.getUTCMonth() + 1,
    day: d.getUTCDate(),
    hours: d.getUTCHours(),
    minutes: d.getUTCMinutes(),
    seconds: d.getUTCSeconds(),
  };
}

/** 返回该时刻在北京时间当天的分钟数（0..1439）；无效或 0 值返回 null。 */
export function beijingMinuteOfDay(ms?: number): number | null {
  const n = Number(ms || 0);
  if (!n) return null;
  const p = beijingParts(n);
  if (!p) return null;
  return p.hours * 60 + p.minutes;
}

/** 北京时间 MM/DD HH:mm（签到审计日志等后端固定 UTC+8 的时间）。 */
export function formatBeijingMonthDayTime(ms?: number): string {
  if (!ms) return '—';
  const p = beijingParts(ms);
  if (!p) return '—';
  const hh = String(p.hours).padStart(2, '0');
  const mm = String(p.minutes).padStart(2, '0');
  return `${p.month}/${p.day} ${hh}:${mm}`;
}

export function formatNextCheckin(ms?: number, nowMs = Date.now()): string {
  const n = Number(ms || 0);
  if (!n || !Number.isFinite(n)) return '';
  const at = beijingParts(n);
  if (!at) return '';
  const hh = String(at.hours).padStart(2, '0');
  const mm = String(at.minutes).padStart(2, '0');
  const now = beijingParts(nowMs);
  const sameDay =
    !!now && at.year === now.year && at.month === now.month && at.day === now.day;
  return sameDay ? `${hh}:${mm}` : `明天 ${hh}:${mm}`;
}

export function formatHitRate(rate?: number | null): string {
  if (rate == null) return '—';
  const n = Number(rate);
  if (!Number.isFinite(n) || n < 0) return '—';
  return `${formatFixedCompact(n, 1)}%`;
}

export function formatPercent(ratio?: number | null): string {
  if (ratio == null) return '—';
  const n = Number(ratio);
  if (!Number.isFinite(n)) return '—';
  return `${formatFixedCompact(n * 100, 1)}%`;
}

/** 定点小数；极端有限值改用科学计数法，避免超长百分比/比率撑宽。 */
function formatFixedCompact(n: number, digits: number): string {
  if (Math.abs(n) >= 1e12) return n.toExponential(2);
  return n.toFixed(digits);
}

export function formatCompactNumber(value?: number | null): string {
  if (value == null) return '0';
  const n = Number(value);
  // 非有限值（NaN/±Infinity）绝不能伪装成 0：统一显示破折号。
  if (!Number.isFinite(n)) return '—';
  const abs = Math.abs(n);
  // 极端有限值（1e15+）用科学计数法，避免 100000000000.00B 这类超长文本撑破布局。
  if (abs >= 1e15) return n.toExponential(2);
  if (abs >= 1_000_000_000_000) return `${(n / 1_000_000_000_000).toFixed(2)}T`;
  if (abs >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
  if (abs >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (abs >= 10_000) return `${(n / 1_000).toFixed(1)}K`;
  return n.toLocaleString('en-US');
}

export function formatBytes(bytes?: number | null): string {
  const n = Number(bytes);
  if (!bytes || !Number.isFinite(n) || n <= 0) return '—';
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB', 'EB'];
  let value = n;
  let idx = 0;
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx++;
  }
  // 超出 EB 的极端值同样用科学计数法，避免长数字撑宽。
  if (value >= 1024) return `${value.toExponential(1)} ${units[idx]}`;
  if (idx === 0) return `${value} B`;
  return `${value.toFixed(1)} ${units[idx]}`;
}
