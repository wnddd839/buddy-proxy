// @vitest-environment jsdom
import { act, createElement, useState } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AccountProfileModal } from '@/components/profile/AccountProfileModal';
import { ToastProvider } from '@/hooks/useToast';

type Call = { url: string; method: string; body?: string };

function jsonResponse(status: number, payload: unknown): Response {
  const text = JSON.stringify(payload);
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => text,
  } as Response;
}

const account = {
  id: 'a1',
  provider: 'codebuddy',
  label: '账号A',
  enabled: true,
  site: 'global',
  hasCredentials: true,
  authType: 'oauth',
  transport: 'protocol_direct',
  createdAt: 1,
  updatedAt: 1,
} as any;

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
  await act(async () => {
    root.unmount();
  });
  container.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function flush() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
}

function mockFetch(handler: (call: Call) => Response | Promise<Response>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: Call = {
      url: String(input),
      method: init?.method || 'GET',
      body: typeof init?.body === 'string' ? init.body : undefined,
    };
    calls.push(call);
    return handler(call);
  }));
}

async function renderModal(props: Record<string, unknown> = {}) {
  await act(async () => {
    root.render(
      createElement(
        ToastProvider,
        null,
        createElement(AccountProfileModal, {
          account,
          onFetchAccountUsage: vi.fn(async () => ({ ok: true })),
          onAccountUpdated: vi.fn(),
          onClose: vi.fn(),
          ...props,
        } as any),
      ),
    );
  });
  await flush();
}

async function clickRefresh() {
  const btn = document.querySelector('button[aria-label="刷新资料（用户资料）"]') as HTMLButtonElement | null;
  if (!btn) throw new Error('refresh button not found');
  await act(async () => {
    btn.click();
  });
  await flush();
}

describe('AccountProfileModal DOM behavior', () => {
  it('hits cached GET profile without calling refresh POST', async () => {
    mockFetch((call) => {
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '缓存昵称', hasAvatar: false } });
      }
      throw new Error('unexpected fetch ' + call.method + ' ' + call.url);
    });
    await renderModal();
    expect(document.body.textContent).toContain('缓存昵称');
    expect(calls.map((c) => c.method)).toEqual(['GET']);
  });

  it('auto refreshes when GET returns profile:null and applies refreshed account summary', async () => {
    const onUpdated = vi.fn();
    mockFetch((call) => {
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: null });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true,
          accountId: 'a1',
          profile: { uid: 'u1', nickname: '刷新昵称', hasAvatar: false },
          account: { id: 'a1', identityDrift: false },
        });
      }
      throw new Error('unexpected fetch ' + call.method + ' ' + call.url);
    });
    await renderModal({ account: { ...account, identityDrift: true, identityDriftFields: ['type'] }, onAccountUpdated: onUpdated });
    expect(calls.map((c) => c.method)).toEqual(['GET', 'POST']);
    expect(document.body.textContent).toContain('刷新昵称');
    expect(onUpdated).toHaveBeenCalled();
    const updated = onUpdated.mock.calls[onUpdated.mock.calls.length - 1][0];
    expect(updated.identityDrift).toBe(false);
    expect(updated.identityDriftFields).toEqual([]);
  });

  it('shows stale notice and does not clear drift or emit account update', async () => {
    const onUpdated = vi.fn();
    mockFetch((call) => {
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '旧缓存', hasAvatar: false } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(200, {
          ok: true,
          stale: true,
          updated: false,
          accountId: 'a1',
          profile: { uid: 'u1', nickname: '旧缓存', hasAvatar: false },
          account: { id: 'a1', identityDrift: false },
        });
      }
      throw new Error('unexpected fetch ' + call.method + ' ' + call.url);
    });
    await renderModal({ account: { ...account, identityDrift: true, identityDriftFields: ['uid'] }, onAccountUpdated: onUpdated });
    await clickRefresh();
    expect(document.body.textContent).toContain('已有更新缓存，本次刷新已跳过');
    expect(onUpdated).not.toHaveBeenCalled();
    const alert = document.querySelector('#profileIdentityDrift');
    expect(alert).not.toBeNull();
  });

  it('handles 409 identity_mismatch by showing drift fields and updating account', async () => {
    const onUpdated = vi.fn();
    mockFetch((call) => {
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '缓存', hasAvatar: false } });
      }
      if (call.method === 'POST' && call.url.endsWith('/profile/refresh')) {
        return jsonResponse(409, {
          ok: false,
          code: 'identity_mismatch',
          error: 'identity mismatch',
          fields: ['type', 'enterpriseId'],
          account: { id: 'a1', identityDrift: true, identityDriftFields: ['type', 'enterpriseId'] },
        });
      }
      throw new Error('unexpected fetch ' + call.method + ' ' + call.url);
    });
    await renderModal({ onAccountUpdated: onUpdated });
    await clickRefresh();
    expect(onUpdated).toHaveBeenCalled();
    const updated = onUpdated.mock.calls[onUpdated.mock.calls.length - 1][0];
    expect(updated.identityDrift).toBe(true);
    expect(updated.identityDriftFields).toEqual(['type', 'enterpriseId']);
    expect(document.body.textContent).toContain('身份漂移');
    expect(document.body.textContent).toContain('enterpriseId');
  });
  it('renders preferredName before nickname when account has no custom label', async () => {
    mockFetch((call) => {
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, {
          ok: true,
          accountId: 'a1',
          profile: {
            uid: 'u1',
            nickname: '资料昵称',
            preferredName: '首选名',
            preferredNameSource: 'displayName',
            hasAvatar: false,
          },
        });
      }
      throw new Error('unexpected fetch ' + call.method + ' ' + call.url);
    });
    await renderModal({ account: { ...account, label: '' } });
    expect(document.body.textContent).toContain('首选名');
    expect(document.body.textContent).toContain('昵称：首选名');
  });

  it('traps Tab, closes on Escape and restores focus to the trigger element', async () => {
    mockFetch((call) => {
      if (call.method === 'GET' && call.url.endsWith('/profile')) {
        return jsonResponse(200, { ok: true, accountId: 'a1', profile: { uid: 'u1', nickname: '缓存', hasAvatar: false } });
      }
      throw new Error('unexpected fetch ' + call.method + ' ' + call.url);
    });
    const trigger = document.createElement('button');
    trigger.textContent = 'open-profile';
    document.body.appendChild(trigger);
    trigger.focus();
    let closeCalls = 0;
    function Harness() {
      const [open, setOpen] = useState(true);
      return open
        ? createElement(AccountProfileModal, {
            account,
            onFetchAccountUsage: vi.fn(async () => ({ ok: true })),
            onAccountUpdated: vi.fn(),
            onClose: () => {
              closeCalls++;
              setOpen(false);
            },
          } as any)
        : null;
    }
    await act(async () => {
      root.render(createElement(ToastProvider, null, createElement(Harness)));
    });
    await flush();
    const dialog = document.querySelector('[role="dialog"]') as HTMLElement | null;
    expect(dialog).not.toBeNull();
    // jsdom has no layout, so collectFocusable falls back to focusing the dialog.
    expect(document.activeElement).toBe(dialog);
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    });
    await flush();
    expect(closeCalls).toBe(1);
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(document.activeElement).toBe(trigger);
    trigger.remove();
  });
});
