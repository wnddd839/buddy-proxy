// @vitest-environment jsdom
import { act, createElement, useState } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { AccountSummary, AccountUsageItem, StatusPayload } from '@/types/api';
import { summarizeConcurrency } from '@/lib/domain';
import { AppShell } from '@/components/layout/AppShell';
import { ConfirmProvider } from '@/hooks/useConfirm';
import { ToastProvider } from '@/hooks/useToast';
import { Modal } from '@/components/ui/Modal';
import { CheckinPage } from '@/pages/CheckinPage';
import { OverviewPage } from '@/pages/OverviewPage';
import App from '@/App';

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

async function flush(n = 8) {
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

function acc(overrides: Partial<AccountSummary> & { id: string }): AccountSummary {
  return { enabled: true, hasCredentials: true, loggedIn: true, site: 'domestic', ...overrides };
}

function apiMock(statusPayload: StatusPayload) {
  return (call: Call) => {
    const u = call.url;
    if (u === '/direct-admin/api/status') return jsonResponse(200, statusPayload);
    if (u.startsWith('/direct-admin/api/usage')) return jsonResponse(200, { ok: true, summary: { totalTokens: 0, requests: 0, failed: 0, cacheHitRate: 0, creditRows: 0, credits: 0 }, series: [], byModel: [] });
    if (u === '/direct-admin/api/concurrency') return jsonResponse(200, { ok: true, concurrency: { globalInFlight: 0, accounts: [], rateLimits: 0 } });
    if (u === '/direct-admin/api/quota-floor') return jsonResponse(200, { ok: true, quotaFloor: 0 });
    if (u === '/direct-admin/api/checkin-config') return jsonResponse(200, { ok: true, auto: false, rules: [] });
    if (u === '/direct-admin/api/model-routes') return jsonResponse(200, { ok: true, rules: [], titleRoute: {} });
    if (u === '/direct-admin/api/system-prompt') return jsonResponse(200, { ok: true, mode: 'auto' });
    if (u === '/direct-admin/api/invariants?limit=20') return jsonResponse(200, { enabled: false, counts: {}, findings: [], dropped: 0, writeErrors: 0 });
    if (u === '/direct-admin/api/client-config') return jsonResponse(200, { ok: true });
    if (u === '/direct-admin/api/codebuddy/proxies') return jsonResponse(200, { ok: true, candidates: [], used: [], direct: 0, total: 0 });
    if (u.startsWith('/direct-admin/api/codebuddy/models')) return jsonResponse(200, { ok: true, models: [] });
    if (u === '/direct-admin/api/update') return jsonResponse(200, { ok: true, phase: 'idle' });
    if (u.includes('/usage')) return jsonResponse(200, { ok: true, accountId: 'a1', credits: { remaining: 7, total: 10 } });
    return jsonResponse(200, { ok: true });
  };
}

describe('P1 App/Overview 企业/漂移口径与侧边栏一致（DOM）', () => {
  it('10 企业 quota=0 + 1 漂移账号：侧边栏与 Overview 都显示 1 需处理，而非 10', async () => {
    const accounts: AccountSummary[] = [
      ...Array.from({ length: 10 }, (_, i) =>
        acc({
          id: 'ent-' + i,
          label: '企业' + i,
          isEnterprise: true,
          accountType: 'enterprise',
          quotaRemaining: 0,
          quotaExhausted: true,
          quotaResetAt: Date.now() + 60_000,
        }),
      ),
      acc({ id: 'drift-1', label: '漂移账号', accountType: 'personal', identityDrift: true, identityDriftFields: ['uid'] }),
      acc({ id: 'p-ok', label: '正常个人', accountType: 'personal' }),
    ];
    const usages: AccountUsageItem[] = accounts.map((a) => ({
      accountId: a.id,
      ok: true,
      ...(a.isEnterprise
        ? { enterprise: true, credits: { enterprise: true, remaining: 5000, total: -1, unlimited: true } }
        : { credits: { remaining: 42, total: 58 } }),
    }));
    const statusPayload = {
      ok: true,
      version: 'test',
      poolSite: 'domestic',
      poolProduct: 'codebuddy',
      accounts: {
        accounts,
        primary: { id: 'none', hasCredentials: false } as AccountSummary,
        loggedIn: true,
        domesticCount: accounts.length,
        globalCount: 0,
      },
      accountUsages: usages,
    } as StatusPayload;
    mockFetch(apiMock(statusPayload));
    await act(async () => { root.render(createElement(App)); });
    await flush(10);
    const text = container.textContent || '';
    const poolTab = container.querySelector('button[data-tab="tab-pool"]');
    expect(poolTab).not.toBeNull();
    expect(poolTab?.textContent || '').toMatch(/1/);
    expect(text).toContain('1 需处理');
    expect(text).not.toContain('10 需处理');
    expect(text).toContain('1 个账号需关注');
  });

  it('Overview 剩余积分只统计消费者，不混入企业企业积分（DOM）', async () => {
    const accounts: AccountSummary[] = [
      acc({ id: 'ent', isEnterprise: true, accountType: 'enterprise', quotaRemaining: 0 }),
      acc({ id: 'p', accountType: 'personal' }),
    ];
    const usageByAccount: Record<string, AccountUsageItem> = {
      ent: { accountId: 'ent', ok: true, enterprise: true, credits: { enterprise: true, remaining: 5000, total: -1, unlimited: true } },
      p: { accountId: 'p', ok: true, credits: { remaining: 42, total: 100 } },
    };
    const statusPayload = {
      ok: true,
      poolSite: 'domestic',
      accounts: { accounts, loggedIn: true, domesticCount: 2, globalCount: 0 },
    } as StatusPayload;
    mockFetch(apiMock(statusPayload));
    await act(async () => {
      root.render(
        createElement(
          ToastProvider,
          null,
          createElement(OverviewPage, {
            active: true,
            refreshTick: 0,
            status: statusPayload,
            activeSite: 'domestic',
            usageByAccount,
            concurrency: summarizeConcurrency(null),
            invariantHits: null,
            invariantEnabled: false,
            invariantDropped: 0,
            invariantWriteErrors: 0,
            invariantStale: false,
            onNavigate: vi.fn(),
            onNavigatePoolIssues: vi.fn(),
          } as never),
        ),
      );
    });
    await flush();
    const text = container.textContent || '';
    expect(text).toContain('42 分');
    expect(text).not.toContain('5042');
    expect(text).not.toContain('不限量');
  });
});

describe('P2 长无断词账号名/ID 不溢出（DOM/SSR）', () => {
  it('CheckinPage 规则行与手动行标签带 min-w-0 break-all', async () => {
    const longLabel = 'L'.repeat(120);
    const longId = 'ID-' + 'X'.repeat(120);
    const accounts = [acc({ id: longId, label: longLabel, accountType: 'personal' })];
    await act(async () => {
      root.render(
        createElement(
          ToastProvider,
          null,
          createElement(CheckinPage, {
            accounts,
            config: { auto: false, rules: [] } as never,
            loadError: '',
            onConfigSaved: vi.fn(),
            onRefreshStatus: vi.fn(async () => {}),
          } as never),
        ),
      );
    });
    await flush();
    for (const row of Array.from(container.querySelectorAll('.checkin-rule, .checkin-manual-row'))) {
      const label = Array.from(row.querySelectorAll('span')).find((el) => el.textContent === longLabel);
      expect(label, 'row=' + String(row.className)).toBeTruthy();
      expect(label?.className || '').toContain('min-w-0');
      expect(label?.className || '').toContain('break-all');
    }
  });
});

describe('P3 可访问性（DOM）', () => {
  it('Modal 打开时背景 aria-hidden + inert，关闭后精确还原且不破坏焦点恢复', async () => {
    const bg = document.createElement('div');
    const trigger = document.createElement('button');
    trigger.textContent = 'open';
    bg.appendChild(trigger);
    bg.setAttribute('aria-hidden', 'false');
    document.body.appendChild(bg);
    trigger.focus();
    let closeCalls = 0;
    function Harness() {
      const [open, setOpen] = useState(true);
      return createElement(Modal, {
        open,
        onClose: () => {
          closeCalls++;
          setOpen(false);
        },
        title: '标题',
        subtitle: '说明',
        children: createElement('button', { id: 'inner' }, 'ok'),
      });
    }
    await act(async () => { root.render(createElement(Harness)); });
    expect(bg.getAttribute('aria-hidden')).toBe('true');
    expect(bg.hasAttribute('inert')).toBe(true);
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    });
    await flush();
    expect(closeCalls).toBe(1);
    expect(bg.getAttribute('aria-hidden')).toBe('false');
    expect(bg.hasAttribute('inert')).toBe(false);
    expect(document.activeElement).toBe(trigger);
  });

  it('AppShell tablist 支持方向键/Home/End 移动焦点并切换标签', async () => {
    const onSelectTab = vi.fn();
    await act(async () => {
      root.render(
        createElement(
          ConfirmProvider,
          null,
          createElement(
            ToastProvider,
            null,
            createElement(
              AppShell,
              {
                activeTab: 'tab-overview',
                onSelectTab,
                healthOk: true,
                healthText: '服务正常',
                healthTitle: '',
                transport: 'protocol_direct',
                poolSite: 'global',
                poolProduct: 'codebuddy',
                onSwitchSite: vi.fn(),
                onSwitchProduct: vi.fn(),
                switchingSite: false,
                switchingProduct: false,
                onRefreshStatus: vi.fn(),
                refreshing: false,
                attentionCount: 0,
                invariantHits: null,
                invariantEnabled: false,
                invariantDropped: 0,
                invariantWriteErrors: 0,
                invariantStale: false,
                poolCountLabel: '',
                checkinAutoEnabled: false,
                spMode: null,
                version: 'dev',
                uiRevision: '',
                theme: 'atelier-light',
                isDark: false,
                onSetTheme: vi.fn(),
                onToggleDark: vi.fn(),
                uiScale: 1,
                onSetUiScale: vi.fn(),
              } as never,
              createElement('div', null, 'content'),
            ),
          ),
        ),
      );
    });
    await flush(4);
    const overview = container.querySelector('button[data-tab="tab-overview"]') as HTMLButtonElement;
    expect(overview).not.toBeNull();
    overview.focus();
    await act(async () => {
      overview.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
    });
    expect(onSelectTab).toHaveBeenLastCalledWith('tab-usage');
    expect(document.activeElement).toBe(container.querySelector('button[data-tab="tab-usage"]'));
    const usageTab = container.querySelector('button[data-tab="tab-usage"]') as HTMLButtonElement;
    await act(async () => {
      usageTab.dispatchEvent(new KeyboardEvent('keydown', { key: 'End', bubbles: true, cancelable: true }));
    });
    expect(onSelectTab).toHaveBeenLastCalledWith('tab-system-prompt');
    expect(document.activeElement).toBe(container.querySelector('button[data-tab="tab-system-prompt"]'));
  });
});

describe('P3 单次余额查询请求数（DOM）', () => {
  it('余额查询只触发 usage + status 两个请求（此前为 5 个）', async () => {
    window.location.hash = '#accounts';
    const accounts = [acc({ id: 'a1', label: 'A1', accountType: 'personal', quotaRemaining: 0 })];
    const statusPayload = {
      ok: true,
      version: 'test',
      poolSite: 'domestic',
      poolProduct: 'codebuddy',
      accounts: {
        accounts,
        primary: { id: 'none', hasCredentials: false } as AccountSummary,
        loggedIn: true,
        domesticCount: 1,
        globalCount: 0,
      },
    } as StatusPayload;
    mockFetch(apiMock(statusPayload));
    await act(async () => { root.render(createElement(App)); });
    await flush(12);
    const btn = container.querySelector('button[aria-label="查询余额 A1"]') as HTMLButtonElement | null;
    expect(btn).not.toBeNull();
    calls = [];
    await act(async () => { btn!.click(); });
    await flush(8);
    const urls = calls.map((c) => c.method + ' ' + c.url);
    expect(urls).toEqual([
      'GET /direct-admin/api/codebuddy/accounts/a1/usage',
      'GET /direct-admin/api/status',
    ]);
  });
});
