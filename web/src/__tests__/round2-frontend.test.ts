// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { AccountSummary, AccountUsageItem, StatusPayload } from '@/types/api';
import {
  bareModelId,
  formatBytes,
  formatCompactNumber,
  formatPercent,
  formatResetAt,
  formatTime,
  normalizeProduct,
  normalizeSite,
  proxyHost,
  safeHttpUrl,
  shortId,
  truncateText,
} from '@/lib/format';
import {
  accountConsumerCreditDisplay,
  accountDisplayStates,
  consumerCreditLevel,
  isEnterpriseAccount,
  poolCreditsFallbackLabel,
  profileAccountTypeKey,
  resolveCreditAmounts,
  summarizePoolAccountCounts,
} from '@/lib/profile';
import { computeExpirySummary } from '@/lib/domain';
import { ToastProvider } from '@/hooks/useToast';
import { ConfirmProvider } from '@/hooks/useConfirm';
import { CheckinPage } from '@/pages/CheckinPage';
import App from '@/App';

const NOW = 1_800_000_000_000;

function acc(overrides: Partial<AccountSummary> & { id: string }): AccountSummary {
  return { enabled: true, hasCredentials: true, loggedIn: true, site: 'domestic', ...overrides };
}

function usage(accountId: string, overrides: Partial<AccountUsageItem> = {}): AccountUsageItem {
  return { accountId, ok: true, ...overrides };
}

describe('Round2 P2 企业 usage / profile 标记口径（纯函数）', () => {
  it('isEnterpriseAccount 同时识别 usage.enterprise / usage.credits.enterprise / 内嵌 profile 标记', () => {
    const personal = acc({ id: 'e1', accountType: 'personal', quotaRemaining: 0 });
    expect(isEnterpriseAccount(personal, usage('e1', { enterprise: true }))).toBe(true);
    expect(isEnterpriseAccount(personal, usage('e1', { credits: { enterprise: true } }))).toBe(true);
    expect(isEnterpriseAccount(acc({ id: 'e2', profile: { isEnterprise: true } }))).toBe(true);
    expect(isEnterpriseAccount(acc({ id: 'e3', profile: { accountType: 'enterprise' } }))).toBe(true);
    expect(isEnterpriseAccount(acc({ id: 'e4', accountType: '   ', type: 'enterprise' }))).toBe(true);
    // 显式 usage 企业标记优先于陈旧的 account.isEnterprise=false。
    expect(isEnterpriseAccount(acc({ id: 'e5', isEnterprise: false }), usage('e5', { enterprise: true }))).toBe(true);
  });

  it('账号尚无 profile 标记但 usage 是企业时：不计消费者 remaining/unlimited/withSnapshot/issue', () => {
    const accounts: AccountSummary[] = [
      acc({ id: 'ent-usage', accountType: 'personal', quotaRemaining: 0, quotaExhausted: true, quotaResetAt: NOW + 60_000 }),
      acc({ id: 'p', accountType: 'personal' }),
    ];
    const usageMap: Record<string, AccountUsageItem> = {
      'ent-usage': usage('ent-usage', {
        enterprise: true,
        credits: { enterprise: true, remaining: 5000, total: -1, unlimited: true },
        notify: { level: 'bad' },
      }),
      p: usage('p', { credits: { remaining: 42, total: 58 } }),
    };
    const counts = summarizePoolAccountCounts(accounts, usageMap, NOW);
    expect(counts.enterprise).toBe(1);
    expect(counts.personalEnabled).toBe(1);
    expect(counts.issue).toBe(0);
    expect(counts.ok).toBe(2);
    expect(counts.withSnapshot).toBe(1);
    expect(counts.remaining).toBe(42);
    expect(counts.total).toBe(58);
    expect(counts.unlimited).toBe(false);
    expect(consumerCreditLevel(accounts[0], usageMap[accounts[0].id])).toBe('good');
    expect(accountDisplayStates(accounts[0], NOW, usageMap[accounts[0].id])).toEqual([]);
    expect(accountConsumerCreditDisplay(accounts[0], usageMap[accounts[0].id]).kind).toBe('enterprise-loaded');
  });
});

describe('Round2 P3 边界纯函数', () => {
  it('profileAccountTypeKey 对空白/对象 accountType 回退 type', () => {
    expect(profileAccountTypeKey({ accountType: '   ', type: 'enterprise' })).toBe('enterprise');
    expect(profileAccountTypeKey({ accountType: {} as unknown as string, type: 'ultimate' })).toBe('ultimate');
    expect(profileAccountTypeKey({ accountType: [] as unknown as string, type: 'personal' })).toBe('personal');
    expect(profileAccountTypeKey({ accountType: null as unknown as string, type: undefined })).toBe('');
  });

  it('resolveCreditAmounts 排除空串/空数组/false→0 与负数，并识别非首项不限量包', () => {
    expect(resolveCreditAmounts({ remaining: '' as unknown as number, total: [] as unknown as number })).toEqual({
      unlimited: false,
      remaining: null,
      total: null,
    });
    expect(resolveCreditAmounts({ remaining: false as unknown as number, total: false as unknown as number })).toEqual({
      unlimited: false,
      remaining: null,
      total: null,
    });
    expect(resolveCreditAmounts({ remaining: -5, total: -9 })).toEqual({
      unlimited: false,
      remaining: null,
      total: null,
    });
    expect(resolveCreditAmounts({ remaining: 10, total: -1 })).toEqual({
      unlimited: true,
      remaining: 10,
      total: -1,
    });
    expect(
      resolveCreditAmounts({
        packages: [
          { packageName: 'p1', remaining: 5, total: 10 },
          { packageName: 'p2', unlimited: true, remaining: 0, total: 0 },
        ],
      }),
    ).toEqual({ unlimited: true, remaining: 5, total: 10 });
    // 顶层空值回退套餐包数值。
    expect(
      resolveCreditAmounts({
        remaining: '' as unknown as number,
        total: false as unknown as number,
        packages: [{ packageName: 'p', remaining: 30, total: 100 }],
      }),
    ).toEqual({ unlimited: false, remaining: 30, total: 100 });
  });

  it('极端有限值格式化输出有界、不出现超长数字串', () => {
    expect(formatCompactNumber(1e20)).toBe('1.00e+20');
    expect(formatCompactNumber(-1e20)).toBe('-1.00e+20');
    expect(formatCompactNumber(1e12)).toBe('1.00T');
    expect(formatCompactNumber(1e20).length).toBeLessThan(15);
    expect(formatPercent(1e20)).toContain('e');
    expect(formatPercent(1e20).length).toBeLessThan(20);
    expect(formatBytes(1e20)).toBe('86.7 EB');
    expect(formatBytes(1024 ** 7).length).toBeLessThan(20);
    expect(formatTime(1e20)).toBe('—');
    expect(formatResetAt(1e20)).toBe('-');
    const expiry = computeExpirySummary(
      usage('x', { credits: { packages: [{ packageName: 'big', remaining: 1e20, total: 1e20, used: 1e20 }] } }),
      NOW,
    );
    expect(expiry.rows[0].remainingText).toBe('1.00e+20');
    expect(expiry.rows[0].remainingText.length).toBeLessThan(15);
  });

  it('normalizeSite/normalizeProduct/bareModelId/safeHttpUrl/proxyHost/shortId 对 Object.create(null) 不抛异常', () => {
    const np = Object.create(null) as Record<string, unknown>;
    expect(() => normalizeSite(np as unknown as string)).not.toThrow();
    expect(normalizeSite(np as unknown as string)).toBe('global');
    expect(normalizeProduct(np as unknown as string)).toBe('codebuddy');
    expect(bareModelId(np as unknown as string)).toBe('auto');
    expect(safeHttpUrl(np, 'https://fallback.example')).toBe('https://fallback.example');
    expect(proxyHost(np as unknown as string)).toBe('');
    expect(shortId(np as unknown as string)).toBe('—');
    // 正常值语义不变。
    expect(normalizeSite('cn')).toBe('domestic');
    expect(normalizeProduct('wb')).toBe('workbuddy');
    expect(bareModelId('codebuddy/gpt-x')).toBe('gpt-x');
    expect(safeHttpUrl('https://a.example/x', '#')).toBe('https://a.example/x');
    expect(proxyHost('http://user:pass@proxy.example:8080/path')).toBe('proxy.example:8080');
    expect(shortId('123456789012')).toBe('12345678…');
  });

  it('truncateText / poolCreditsFallbackLabel 统一截断与全企业池文案', () => {
    const t = truncateText('甲'.repeat(100), 20);
    expect(Array.from(t).length).toBe(20);
    expect(t.endsWith('…')).toBe(true);
    expect(truncateText('短名', 20)).toBe('短名');
    expect(truncateText('', 20)).toBe('');
    expect(poolCreditsFallbackLabel({ personalEnabled: 0, enterprise: 2 })).toBe('不适用');
    expect(poolCreditsFallbackLabel({ personalEnabled: 1, enterprise: 2 })).toBe('—');
    expect(poolCreditsFallbackLabel({ personalEnabled: 0, enterprise: 0 })).toBe('—');
  });
});

type Call = { url: string; method: string };

function jsonResponse(status: number, payload: unknown): Response {
  const text = JSON.stringify(payload);
  return { ok: status >= 200 && status < 300, status, text: async () => text } as Response;
}

let container: HTMLDivElement;
let root: Root;
let calls: Call[];

beforeEach(() => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement('div');
  document.body.appendChild(container);
  root = createRoot(container);
  calls = [];
});

afterEach(async () => {
  await act(async () => { root.unmount(); });
  container.remove();
  document.body.innerHTML = '';
  window.location.hash = '';
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function flush(n = 10) {
  for (let i = 0; i < n; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
  }
}

function mockFetch(handler: (call: Call) => Response | Promise<Response>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: Call = { url: String(input), method: init?.method || 'GET' };
    calls.push(call);
    return handler(call);
  }));
}

function defaultApi(call: Call): Response {
  const u = call.url;
  if (u === '/direct-admin/api/status') return jsonResponse(200, {
    ok: true, version: 'test', poolSite: 'domestic', poolProduct: 'codebuddy',
    accounts: { accounts: [], primary: { id: 'none', hasCredentials: false }, loggedIn: true, domesticCount: 0, globalCount: 0 },
  });
  if (u.startsWith('/direct-admin/api/usage')) return jsonResponse(200, { ok: true, summary: { totalTokens: 0, requests: 0, failed: 0, cacheHitRate: 0, creditRows: 0, credits: 0 }, series: [], byModel: [] });
  if (u === '/direct-admin/api/concurrency') return jsonResponse(200, { ok: true, concurrency: { globalInFlight: 0, accounts: [], rateLimits: 0 } });
  if (u === '/direct-admin/api/quota-floor') return jsonResponse(200, { ok: true, quotaFloor: 0 });
  if (u === '/direct-admin/api/checkin-config') return jsonResponse(200, { ok: true, auto: false, rules: [] });
  if (u === '/direct-admin/api/model-routes') return jsonResponse(200, { ok: true, rules: [], titleRoute: {} });
  if (u === '/direct-admin/api/system-prompt') return jsonResponse(200, { ok: true, mode: 'auto' });
  if (u.startsWith('/direct-admin/api/invariants')) return jsonResponse(200, { enabled: false, counts: {}, findings: [], dropped: 0, writeErrors: 0 });
  if (u === '/direct-admin/api/client-config') return jsonResponse(200, { ok: true });
  if (u === '/direct-admin/api/codebuddy/proxies') return jsonResponse(200, { ok: true, candidates: [], used: [], direct: 0, total: 0 });
  if (u.startsWith('/direct-admin/api/codebuddy/models')) return jsonResponse(200, { ok: true, models: [] });
  if (u === '/direct-admin/api/update') return jsonResponse(200, { ok: true, phase: 'idle' });
  if (u.includes('/usage')) return jsonResponse(200, { ok: true, accountId: 'a1', credits: { remaining: 7, total: 10 } });
  return jsonResponse(200, { ok: true });
}

describe('Round2 DOM 行为', () => {
  it('画像补丁提升到 App：刷新成功后侧边栏/Overview/Pool 同步一致且不额外请求 status', async () => {
    window.location.hash = '#accounts';
    const accounts = [
      acc({ id: 'a1', label: '漂移账号', accountType: 'personal', identityDrift: true, identityDriftFields: ['uid'], updatedAt: 100 }),
    ];
    const statusPayload = {
      ok: true, version: 'test', poolSite: 'domestic', poolProduct: 'codebuddy',
      accounts: { accounts, primary: { id: 'none', enabled: false, hasCredentials: false }, loggedIn: true, domesticCount: 1, globalCount: 0 },
      accountUsages: [],
    } as StatusPayload;
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/status') return jsonResponse(200, statusPayload);
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '刷新昵称', hasAvatar: false } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true, accountId: 'a1',
          profile: { uid: 'u1', nickname: '刷新昵称', hasAvatar: false },
          account: { id: 'a1', updatedAt: 200, identityDrift: false, identityDriftFields: [] },
        });
      }
      return defaultApi(call);
    });
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    expect(container.textContent).toContain('身份漂移');
    const poolTabBefore = container.querySelector('button[data-tab="tab-pool"]');
    expect(poolTabBefore?.textContent || '').not.toContain('/');
    await act(async () => {
      (container.querySelector('button[aria-label="更多操作"]') as HTMLButtonElement).click();
    });
    await flush(3);
    const profileMenuBtn = Array.from(container.querySelectorAll('button')).find(
      (b) => (b.textContent || '').trim() === '用户画像',
    ) as HTMLButtonElement | undefined;
    expect(profileMenuBtn).toBeTruthy();
    await act(async () => { profileMenuBtn!.click(); });
    await flush(6);
    const refreshBtn = document.querySelector('button[aria-label="刷新资料（用户资料）"]') as HTMLButtonElement | null;
    expect(refreshBtn).not.toBeNull();
    calls = [];
    await act(async () => { refreshBtn!.click(); });
    await flush(8);
    // 只发 profile refresh，不额外拉 /status。
    expect(calls.filter((c) => c.url.endsWith('/profile/refresh')).length).toBe(1);
    expect(calls.filter((c) => c.url === '/direct-admin/api/status').length).toBe(0);
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    });
    await flush(6);
    // Pool 卡片漂移消失，侧边栏从警示数字回到账号计数。
    expect(container.textContent).not.toContain('身份漂移');
    const poolTabAfter = container.querySelector('button[data-tab="tab-pool"]');
    expect(poolTabAfter?.textContent || '').toContain('/');
    // 切到 Overview 也应立刻看到同一口径。
    await act(async () => {
      (container.querySelector('button[data-tab="tab-overview"]') as HTMLButtonElement).click();
    });
    await flush(8);
    expect(container.textContent).toContain('全部启用账号运行正常');
    expect(container.textContent).not.toContain('1 个账号需关注');
  });

  it('全企业池 Overview 与 Pool 都显示「不适用」', async () => {
    window.location.hash = '#overview';
    const ent = acc({ id: 'ent', label: '企业号', isEnterprise: true, accountType: 'enterprise', quotaRemaining: 0 });
    const statusPayload = {
      ok: true, version: 'test', poolSite: 'domestic', poolProduct: 'codebuddy',
      accounts: { accounts: [ent], primary: { id: 'none', hasCredentials: false }, loggedIn: true, domesticCount: 1, globalCount: 0 },
      accountUsages: [usage('ent', { enterprise: true, credits: { enterprise: true, remaining: 5000, total: -1, unlimited: true } })],
    } as StatusPayload;
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/status') return jsonResponse(200, statusPayload);
      return defaultApi(call);
    });
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    expect(container.querySelector('#mCredits')?.textContent?.trim()).toBe('不适用');
    await act(async () => {
      (container.querySelector('button[data-tab="tab-pool"]') as HTMLButtonElement).click();
    });
    await flush(8);
    const poolRoot = container.querySelector('#tab-pool');
    const headline = Array.from(poolRoot?.querySelectorAll('span') || []).find(
      (el) => el.className.includes('ds-mono text-xl') && el.textContent?.trim() === '不适用',
    );
    expect(headline).toBeTruthy();
  });

  it('Pool 操作按钮与 Checkin aria-label/title 截断超长名称，审计日志长单元格可断词', async () => {
    window.location.hash = '#accounts';
    const longLabel = 'L'.repeat(120);
    const longId = 'ID-' + 'X'.repeat(80);
    const longAccount = acc({ id: longId, label: longLabel, accountType: 'personal' });
    const statusPayload = {
      ok: true, version: 'test', poolSite: 'domestic', poolProduct: 'codebuddy',
      accounts: { accounts: [longAccount], primary: { id: 'none', hasCredentials: false }, loggedIn: true, domesticCount: 1, globalCount: 0 },
    } as StatusPayload;
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/status') return jsonResponse(200, statusPayload);
      return defaultApi(call);
    });
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    const actionBtn = container.querySelector('button[aria-label^="测试 "]') as HTMLButtonElement | null;
    expect(actionBtn).not.toBeNull();
    expect(actionBtn!.getAttribute('aria-label') || '').toContain('…');
    expect((actionBtn!.getAttribute('aria-label') || '').length).toBeLessThan(80);
    expect((actionBtn!.getAttribute('aria-label') || '')).not.toContain(longLabel);

    await act(async () => { root.unmount(); });
    root = createRoot(container);
    const checkinAccount = acc({
      id: longId, label: longLabel, accountType: 'personal', site: 'domestic',
      checkinNextAt: 1767323045000, checkinCount48h: 1, checkinToday: 'none',
    });
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/checkin-log') {
        return jsonResponse(200, {
          ok: true,
          entries: [{
            ranAt: NOW, accountId: longId, ok: true,
            egress: 'http://' + 'E'.repeat(120) + '.example',
            message: 'M'.repeat(200),
          }],
        });
      }
      return defaultApi(call);
    });
    await act(async () => {
      root.render(
        createElement(ToastProvider, null, createElement(ConfirmProvider, null,
          createElement(CheckinPage, {
            accounts: [checkinAccount],
            config: { auto: false, rules: [{ accountId: longId, enabled: true, mode: 'fixed', start: '09:00', end: '', offset: 0 }], allowDirectFallback: false, checkinRetryMin: 10, checkinRetryMax: 1 },
            loadError: '',
            onConfigSaved: vi.fn(),
            onRefreshStatus: vi.fn(async () => {}),
          } as never),
        )),
      );
    });
    await flush(8);
    const dot = container.querySelector('[data-timeline-dot]') as HTMLButtonElement | null;
    expect(dot).not.toBeNull();
    expect((dot!.getAttribute('aria-label') || '').length).toBeLessThan(180);
    expect(dot!.getAttribute('title') || '').toContain('…');
    const manualBtn = container.querySelector('button[aria-label^="立即签到 "]') as HTMLButtonElement | null;
    expect(manualBtn).not.toBeNull();
    expect(manualBtn!.getAttribute('aria-label') || '').toContain('…');
    await act(async () => { (container.querySelector('#btnCheckinLog') as HTMLButtonElement).click(); });
    await flush(8);
    expect(container.querySelector('#checkinLogWrap')?.className || '').toContain('overflow-x-auto');
    const tds = Array.from(container.querySelectorAll('#checkinLogRows td'));
    const longCells = tds.filter((td) => (td.textContent || '').includes('L'.repeat(20)) || (td.textContent || '').includes('E'.repeat(20)) || (td.textContent || '').includes('M'.repeat(20)));
    expect(longCells.length).toBeGreaterThanOrEqual(3);
    for (const td of longCells) {
      expect(td.className).toContain('min-w-0');
      expect(td.className).toContain('break-all');
    }
  });
});
