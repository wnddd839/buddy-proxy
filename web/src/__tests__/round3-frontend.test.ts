// @vitest-environment jsdom
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { act, createElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { AccountSummary, AccountUsageItem, StatusPayload } from '@/types/api';
import {
  accountConsumerCreditDisplay,
  isAccountProfilePatchSupersededByServer,
  mergeProfileDerivedEnterpriseFields,
  profileAccountTypeKey,
  resolveCreditAmounts,
} from '@/lib/profile';
import { summarizeConcurrency } from '@/lib/domain';
import { ToastProvider } from '@/hooks/useToast';
import { ConfirmProvider } from '@/hooks/useConfirm';
import { PoolPage } from '@/pages/PoolPage';
import App from '@/App';

const here = dirname(fileURLToPath(import.meta.url));
const src = (p: string) => readFileSync(join(here, '..', p), 'utf8');
const appSrc = src('App.tsx');
const poolSrc = src('pages/PoolPage.tsx');

type Call = { url: string; method: string };

function jsonResponse(status: number, payload: unknown): Response {
  const text = JSON.stringify(payload);
  return { ok: status >= 200 && status < 300, status, text: async () => text } as Response;
}

function acc(overrides: Partial<AccountSummary> & { id: string }): AccountSummary {
  return { enabled: true, hasCredentials: true, loggedIn: true, site: 'domestic', ...overrides };
}

function statusPayload(accounts: AccountSummary[], usages: AccountUsageItem[] = []): StatusPayload {
  return {
    ok: true,
    version: 'test',
    poolSite: 'domestic',
    poolProduct: 'codebuddy',
    accounts: {
      accounts,
      primary: { id: 'none', enabled: false, hasCredentials: false },
      loggedIn: true,
      domesticCount: accounts.length,
      globalCount: 0,
    },
    accountUsages: usages,
  } as StatusPayload;
}

function defaultApi(call: Call): Response {
  const u = call.url;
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
  return jsonResponse(200, { ok: true });
}

describe('Round3 P3 纯函数安全边界', () => {
  it('profileAccountTypeKey 对数值 0/布尔 false/空白/对象 accountType 回退 type', () => {
    expect(profileAccountTypeKey({ accountType: 0 as unknown as string, type: 'enterprise' })).toBe('enterprise');
    expect(profileAccountTypeKey({ accountType: false as unknown as string, type: 'ultimate' })).toBe('ultimate');
    expect(profileAccountTypeKey({ accountType: 0 as unknown as string, type: false as unknown as string })).toBe('');
    expect(profileAccountTypeKey({ accountType: 'enterprise', type: 0 as unknown as string })).toBe('enterprise');
    expect(profileAccountTypeKey({ accountType: '   ', type: 'personal' })).toBe('personal');
  });

  it('resolveCreditAmounts/accountConsumerCreditDisplay 对 packages 中 null/非对象元素不抛错', () => {
    const dirty = {
      packages: [null, 'bad', 0, false, [], { packageName: '企业积分', remaining: 7, total: 20 }],
    } as unknown as Parameters<typeof resolveCreditAmounts>[0];
    expect(() => resolveCreditAmounts(dirty)).not.toThrow();
    expect(resolveCreditAmounts(dirty)).toEqual({ unlimited: false, remaining: 7, total: 20 });
    expect(
      resolveCreditAmounts({ packages: [null, undefined, 5] as unknown as never[] }),
    ).toEqual({ unlimited: false, remaining: null, total: null });

    const ent = acc({ id: 'e', isEnterprise: true, accountType: 'enterprise' });
    const display = accountConsumerCreditDisplay(ent, {
      accountId: 'e',
      enterprise: true,
      credits: {
        enterprise: true,
        packages: [null, 'bad', { packageName: '企业积分', remaining: 7, total: 20 }] as unknown as never[],
      },
    });
    expect(display).toMatchObject({
      kind: 'enterprise-loaded',
      remaining: 7,
      total: 20,
      tableRemaining: '7',
      tableTotal: ' / 20',
    });
    const entNull = accountConsumerCreditDisplay(ent, {
      accountId: 'e',
      enterprise: true,
      credits: { enterprise: true, packages: [null] as unknown as never[] },
    });
    expect(entNull.kind).toBe('enterprise-loaded');
    expect(entNull.remaining).toBeNull();
    expect(entNull.tableRemaining).toBe('—');
    const personal = acc({ id: 'p', accountType: 'personal' });
    expect(
      accountConsumerCreditDisplay(personal, {
        accountId: 'p',
        credits: { packages: [null, 'bad'] as unknown as never[] },
      }),
    ).toMatchObject({ kind: 'loaded', remaining: null, total: null, tableRemaining: '—' });
  });

  it('补丁追平判断与 profile 企业字段推导', () => {
    const live = acc({ id: 'a1', updatedAt: 200 });
    expect(isAccountProfilePatchSupersededByServer(live, { updatedAt: 200 })).toBe(true);
    expect(isAccountProfilePatchSupersededByServer(live, { updatedAt: 100 })).toBe(true);
    expect(isAccountProfilePatchSupersededByServer(live, { updatedAt: 300 })).toBe(false);
    expect(isAccountProfilePatchSupersededByServer(undefined, { updatedAt: 200 })).toBe(false);
    expect(
      mergeProfileDerivedEnterpriseFields(acc({ id: 'a1' }), {
        isEnterprise: true,
        accountType: 'enterprise',
        type: 'enterprise',
        enterpriseName: '企业 A',
      }),
    ).toMatchObject({
      accountType: 'enterprise',
      type: 'enterprise',
      isEnterprise: true,
      enterpriseName: '企业 A',
    });
    // 账号摘要已有显式字段时不得被 profile 覆盖。
    expect(
      mergeProfileDerivedEnterpriseFields(
        acc({ id: 'a2', accountType: 'personal', isEnterprise: false }),
        { isEnterprise: true, accountType: 'enterprise' },
      ),
    ).toMatchObject({ accountType: 'personal', isEnterprise: false });
  });

  it('源码契约：App/PoolPage 对账条件包含账号消失与追平清理，Pool 标记单次应用', () => {
    expect(appSrc).toContain('isAccountProfilePatchSupersededByServer(live, patch)');
    expect(appSrc).toContain('!live ||');
    expect(appSrc).toContain('profilePatchesApplied');
    expect(poolSrc).toContain('isAccountProfilePatchSupersededByServer(live, patch)');
    expect(poolSrc).toContain('patchesAlreadyApplied');
    expect(poolSrc).toContain('updated.accountType');
    expect(poolSrc).toContain('updated.type');
    expect(poolSrc).toContain('updated.isEnterprise');
    expect(poolSrc).toContain('updated.profile');
  });
});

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

async function openProfileAndRefresh() {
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
  await flush(10);
  await act(async () => {
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
  });
  await flush(6);
}

async function clickRefreshStatus() {
  const btn = container.querySelector('#btnRefresh') as HTMLButtonElement | null;
  expect(btn).not.toBeNull();
  await act(async () => { btn!.click(); });
  await flush(10);
}

describe('Round3 P2 DOM：补丁对账清理与企业字段同步', () => {
  it('服务端 updatedAt 追平补丁时间后清理补丁，不再用旧补丁抹掉服务端漂移', async () => {
    window.location.hash = '#accounts';
    let phase = 0;
    const initial = acc({
      id: 'a1', label: '对账账号', accountType: 'personal',
      identityDrift: true, identityDriftFields: ['uid'], updatedAt: 100, hasAvatar: false,
    });
    const caughtUp = acc({
      id: 'a1', label: '对账账号', accountType: 'personal',
      identityDrift: true, identityDriftFields: ['uid'], updatedAt: 200, hasAvatar: false,
    });
    const refreshAccount = {
      id: 'a1', updatedAt: 200, identityDrift: false, identityDriftFields: [], hasAvatar: true,
    };
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/status' || call.url.startsWith('/direct-admin/api/status?')) {
        return jsonResponse(200, statusPayload([phase === 0 ? initial : caughtUp]));
      }
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '资料' } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '资料', hasAvatar: true },
          account: refreshAccount,
        });
      }
      return defaultApi(call);
    });
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    expect(container.textContent).toContain('身份漂移');
    await openProfileAndRefresh();
    expect(container.textContent).not.toContain('身份漂移');
    phase = 1;
    await clickRefreshStatus();
    // serverAt === patchAt 已追平：补丁必须被清理，服务端漂移状态恢复显示。
    expect(container.textContent).toContain('身份漂移');
  });

  it('账号删除后清理补丁，账号以旧快照重新出现时不会复活旧补丁', async () => {
    window.location.hash = '#accounts';
    let phase = 0;
    const initial = acc({
      id: 'a1', label: '删除账号', accountType: 'personal',
      identityDrift: true, identityDriftFields: ['uid'], updatedAt: 100, hasAvatar: false,
    });
    const refreshAccount = {
      id: 'a1', updatedAt: 200, identityDrift: false, identityDriftFields: [], hasAvatar: true,
    };
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/status' || call.url.startsWith('/direct-admin/api/status?')) {
        if (phase === 0) return jsonResponse(200, statusPayload([initial]));
        if (phase === 1) return jsonResponse(200, statusPayload([]));
        return jsonResponse(200, statusPayload([initial]));
      }
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '资料' } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '资料', hasAvatar: true },
          account: refreshAccount,
        });
      }
      return defaultApi(call);
    });
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    await openProfileAndRefresh();
    expect(container.textContent).not.toContain('身份漂移');
    phase = 1;
    await clickRefreshStatus();
    expect(container.textContent).not.toContain('删除账号');
    phase = 2;
    await clickRefreshStatus();
    // 旧补丁已随账号删除清理；重新出现的旧快照应显示服务端漂移。
    expect(container.textContent).toContain('身份漂移');
  });

  it('刷新响应 account 的企业判定字段同步进补丁（App 单次应用后 Pool 卡片立即按企业展示）', async () => {
    window.location.hash = '#accounts';
    const initial = acc({ id: 'a1', label: '转企业账号', accountType: 'personal', updatedAt: 100 });
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/status' || call.url.startsWith('/direct-admin/api/status?')) {
        return jsonResponse(200, statusPayload([initial]));
      }
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '资料' } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true,
          accountId: 'a1',
          profile: { uid: 'u1', nickname: '资料', isEnterprise: true, accountType: 'enterprise' },
          account: {
            id: 'a1',
            updatedAt: 200,
            identityDrift: false,
            identityDriftFields: [],
            hasAvatar: true,
            accountType: 'enterprise',
            type: 'enterprise',
            isEnterprise: true,
            enterpriseName: '企业 A',
            profile: { isEnterprise: true, accountType: 'enterprise', type: 'enterprise' },
          },
        });
      }
      return defaultApi(call);
    });
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    expect(container.textContent).not.toContain('企业账号 · 签到不适用');
    await openProfileAndRefresh();
    expect(container.textContent).toContain('企业账号 · 签到不适用');
  });

  it('响应 account 缺少企业字段时从 profile 推导并同步，Pool 卡片更新为企业口径', async () => {
    window.location.hash = '#accounts';
    const initial = acc({ id: 'a1', label: '推导企业账号', accountType: 'personal', updatedAt: 100 });
    mockFetch((call) => {
      if (call.url === '/direct-admin/api/status' || call.url.startsWith('/direct-admin/api/status?')) {
        return jsonResponse(200, statusPayload([initial]));
      }
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '资料' } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true,
          accountId: 'a1',
          profile: { uid: 'u1', nickname: '资料', isEnterprise: true, accountType: 'enterprise', type: 'enterprise' },
          account: { id: 'a1', updatedAt: 200, identityDrift: false, identityDriftFields: [] },
        });
      }
      return defaultApi(call);
    });
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    expect(container.textContent).not.toContain('企业账号 · 签到不适用');
    await openProfileAndRefresh();
    expect(container.textContent).toContain('企业账号 · 签到不适用');
  });

  it('PoolPage 独立渲染（无共享补丁）保留本地补丁 fallback 且只应用一次', async () => {
    const initial = acc({ id: 'a1', label: '独立渲染账号', accountType: 'personal', updatedAt: 100 });
    const payload = statusPayload([initial]);
    mockFetch((call) => {
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '资料' } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true,
          accountId: 'a1',
          profile: { uid: 'u1', nickname: '资料', isEnterprise: true, accountType: 'enterprise' },
          account: {
            id: 'a1',
            updatedAt: 200,
            identityDrift: false,
            identityDriftFields: [],
            accountType: 'enterprise',
            isEnterprise: true,
          },
        });
      }
      return defaultApi(call);
    });
    await act(async () => {
      root.render(
        createElement(
          ToastProvider,
          null,
          createElement(
            ConfirmProvider,
            null,
            createElement(PoolPage, {
              status: payload,
              activeSite: 'domestic',
              usageByAccount: {},
              concurrency: summarizeConcurrency(null),
              concurrencyError: '',
              models: [],
              quotaFloorSaved: 0,
              quotaFloorLoading: false,
              quotaFloorLoadError: '',
              onRetryQuotaFloor: vi.fn(),
              onRetryConcurrency: vi.fn(),
              onQuotaFloorSavedChange: vi.fn(),
              egressState: { candidates: [], used: [], direct: 0, total: 0 },
              onRefreshEgress: vi.fn(async () => {}),
              onRefreshStatus: vi.fn(async () => {}),
              onFetchAccountUsage: vi.fn(),
              onNavigate: vi.fn(),
              onSwitchSite: vi.fn(),
            } as never),
          ),
        ),
      );
    });
    await flush(8);
    expect(container.textContent).not.toContain('企业账号 · 签到不适用');
    await openProfileAndRefresh();
    expect(container.textContent).toContain('企业账号 · 签到不适用');
  });
});
