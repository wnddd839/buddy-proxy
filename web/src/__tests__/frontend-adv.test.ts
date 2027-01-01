import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import type { AccountSummary, AccountUsageItem } from '@/types/api';
import {
  accountTypeLabel,
  applyAccountProfilePatch,
  currentOneIdLabel,
  deployStatusLabel,
  formatProfileTime,
  identityMismatchAccountUpdate,
  identityTypeLabel,
  isEnterpriseProfileAccount,
  isProfileRefreshStale,
  loginMethodLabel,
  PROFILE_REFRESH_STALE_NOTICE,
  resolveCreditAmounts,
  shouldApplyAccountProfilePatch,
  sortAccountsByConsumerCredits,
  summarizePoolAccountCounts,
  wecomStatusLabel,
  extractAccountFromProfileResponse,
} from '@/lib/profile';
import { tokBucketLabel } from '@/pages/UsagePage';
import { bucketLabel } from '@/pages/TokPage';

const here = dirname(fileURLToPath(import.meta.url));
const src = (p: string) => readFileSync(join(here, '..', p), 'utf8');
const pool = src('pages/PoolPage.tsx');
const profileModal = src('components/profile/AccountProfileModal.tsx');
const profileLib = src('lib/profile.ts');
const app = src('App.tsx');
const apiTypes = src('types/api.ts');

const NOW = 1_800_000_000_000;
const DAY = 86_400_000;

function account(overrides: Partial<AccountSummary> & { id: string }): AccountSummary {
  return {
    enabled: true,
    hasCredentials: true,
    loggedIn: true,
    site: 'domestic',
    ...overrides,
  };
}

function usage(accountId: string, overrides: Partial<AccountUsageItem> = {}): AccountUsageItem {
  return { accountId, ok: true, ...overrides };
}

describe('profile patch freshness and stale responses', () => {
  it('服务端 updatedAt 更新时忽略旧 patch，且旧 false 不能清除服务端漂移', () => {
    const server = account({
      id: 'a1',
      updatedAt: 2000,
      identityDrift: true,
      identityDriftFields: ['uid'],
    });
    const oldPatch = {
      updatedAt: 1000,
      identityDrift: false,
      identityDriftFields: [],
      identityVerifiedAt: 1500,
    };
    expect(shouldApplyAccountProfilePatch(server, oldPatch)).toBe(false);
    const applied = applyAccountProfilePatch(server, oldPatch);
    expect(applied.identityDrift).toBe(true);
    expect(applied.identityDriftFields).toEqual(['uid']);
    expect(applied.identityVerifiedAt).toBeUndefined();
    expect(applied.updatedAt).toBe(2000);
  });

  it('缺少 patch 时间戳或服务端漂移时不得无证据清除漂移；较新 patch 可正常清除', () => {
    const drifting = account({
      id: 'a1',
      updatedAt: 1000,
      identityDrift: true,
      identityDriftFields: ['uid'],
    });
    expect(shouldApplyAccountProfilePatch(drifting, { identityDrift: false })).toBe(false);
    expect(shouldApplyAccountProfilePatch(drifting, { hasAvatar: true })).toBe(false);
    const noTimestamp = account({ id: 'a2', identityDrift: true, identityDriftFields: ['uid'] });
    expect(shouldApplyAccountProfilePatch(noTimestamp, { identityDrift: false })).toBe(false);
    expect(shouldApplyAccountProfilePatch(noTimestamp, { hasAvatar: true })).toBe(true);
    const newer = {
      updatedAt: 2000,
      identityDrift: false,
      identityDriftFields: [],
      identityVerifiedAt: 2500,
      hasAvatar: true,
    };
    const cleared = applyAccountProfilePatch(drifting, newer);
    expect(cleared.identityDrift).toBe(false);
    expect(cleared.identityDriftFields).toEqual([]);
    expect(cleared.identityVerifiedAt).toBe(2500);
    expect(cleared.hasAvatar).toBe(true);
    expect(cleared.updatedAt).toBe(2000);
    expect(shouldApplyAccountProfilePatch(drifting, newer)).toBe(true);
  });

  it('patch 修改漂移字段时清洗为白名单技术标识', () => {
    const server = account({ id: 'a1', updatedAt: 1000, identityDrift: true, identityDriftFields: ['uid'] });
    const applied = applyAccountProfilePatch(server, {
      updatedAt: 1000,
      identityDrift: true,
      identityDriftFields: ['type', 'alice@example.com'],
    });
    expect(applied.identityDriftFields).toEqual(['type']);
  });

  it('stale:true / updated:false 被识别为已有更新缓存，不当作成功刷新', () => {
    expect(isProfileRefreshStale({ stale: true })).toBe(true);
    expect(isProfileRefreshStale({ updated: false })).toBe(true);
    expect(isProfileRefreshStale({ stale: true, updated: false, warning: 'cached newer' })).toBe(true);
    expect(isProfileRefreshStale({ data: { stale: true } })).toBe(true);
    expect(isProfileRefreshStale({ updated: true })).toBe(false);
    expect(isProfileRefreshStale({ stale: false, updated: true })).toBe(false);
    expect(isProfileRefreshStale({})).toBe(false);
    expect(isProfileRefreshStale(null)).toBe(false);
    expect(PROFILE_REFRESH_STALE_NOTICE).toContain('已有更新缓存');
    expect(PROFILE_REFRESH_STALE_NOTICE).toContain('本次刷新已跳过');
  });

  it('刷新响应 account 保留 updatedAt / identityVerifiedAt，PoolPage 补丁同步这些字段', () => {
    const extracted = extractAccountFromProfileResponse(
      {
        ok: true,
        account: {
          id: 'a1',
          updatedAt: 123456789,
          identityVerifiedAt: 123456000,
          identityDrift: false,
        },
      },
      'a1',
    );
    expect(extracted).toMatchObject({
      id: 'a1',
      updatedAt: 123456789,
      identityVerifiedAt: 123456000,
    });
    expect(pool).toContain('patch.updatedAt = updated.updatedAt');
    expect(pool).toContain('patch.identityVerifiedAt = updated.identityVerifiedAt');
    expect(pool).toContain('patch.identityDriftFields = []');
  });
});

describe('identity_mismatch fields and OneID/enterprise semantics', () => {
  const cur = account({ id: 'a1', label: '旧备注', identityDrift: false, identityDriftFields: [] });

  it('读取 errorData.fields / data.fields / account.identityDriftFields，全部为空回退 identity', () => {
    expect(
      identityMismatchAccountUpdate(cur, { ok: false, fields: ['type'] }, 'a1', 100)?.identityDriftFields,
    ).toEqual(['type']);
    expect(
      identityMismatchAccountUpdate(cur, { ok: false, data: { fields: ['departmentFullName'] } }, 'a1', 100)
        ?.identityDriftFields,
    ).toEqual(['departmentFullName']);
    expect(
      identityMismatchAccountUpdate(cur, { ok: false, fields: ['type'], data: { fields: ['idp'] } }, 'a1', 100)
        ?.identityDriftFields,
    ).toEqual(['type']);
    expect(
      identityMismatchAccountUpdate(cur, { ok: false, fields: ['alice@example.com'] }, 'a1', 100)
        ?.identityDriftFields,
    ).toEqual(['identity']);
    expect(
      identityMismatchAccountUpdate(cur, { ok: false, code: 'identity_mismatch', error: 'uid mismatch' }, 'a1', 100)
        ?.identityDriftFields,
    ).toEqual(['identity']);
  });

  it('account 字段优先于 errorData.fields，并保留当前账号其余安全字段', () => {
    const next = identityMismatchAccountUpdate(
      cur,
      {
        ok: false,
        fields: ['type'],
        account: {
          id: 'a1',
          identityDrift: true,
          identityDriftFields: ['departmentFullName', 'bad-field'],
          hasAvatar: true,
        },
      },
      'a1',
      200,
    );
    expect(next).toMatchObject({
      id: 'a1',
      label: '旧备注',
      identityDrift: true,
      identityDriftFields: ['departmentFullName'],
      hasAvatar: true,
    });
  });

  it('OneID 仅两侧都明确 false 才显示非 OneID，单侧 false 为未知', () => {
    expect(currentOneIdLabel({ isCurrentOneIdEnterprise: false })).toBe('未知');
    expect(currentOneIdLabel({ isCurrentOneIdPersonal: false })).toBe('未知');
    expect(
      currentOneIdLabel({ isCurrentOneIdEnterprise: false, isCurrentOneIdPersonal: false }),
    ).toBe('非 OneID');
  });

  it('isEnterpriseProfileAccount：account 显式 bool 优先，缓存 profile 不降级 account true', () => {
    expect(isEnterpriseProfileAccount({ isEnterprise: true }, { isEnterprise: false })).toBe(true);
    expect(isEnterpriseProfileAccount({ isEnterprise: false }, { isEnterprise: true })).toBe(false);
    expect(isEnterpriseProfileAccount({ accountType: 'personal' }, { isEnterprise: true })).toBe(true);
    expect(isEnterpriseProfileAccount({ accountType: 'enterprise' }, { isEnterprise: false })).toBe(false);
    expect(isEnterpriseProfileAccount({ accountType: 'enterprise' }, null)).toBe(true);
    expect(isEnterpriseProfileAccount({ type: 'enterprise' }, null)).toBe(true);
    expect(isEnterpriseProfileAccount({ accountType: 'personal' }, { accountType: 'enterprise' })).toBe(false);
    expect(isEnterpriseProfileAccount({}, { accountType: 'enterprise' })).toBe(true);
    expect(isEnterpriseProfileAccount(null, null)).toBe(false);
  });
});

describe('enum prototype-key hardening', () => {
  it('__proto__ / constructor / toString 等原型键输入返回原文而不是对象', () => {
    for (const key of ['__proto__', 'constructor', 'toString', 'hasOwnProperty']) {
      expect(accountTypeLabel(key)).toBe(key);
      expect(identityTypeLabel(key)).toBe(key);
      expect(loginMethodLabel(key)).toBe(key);
      expect(wecomStatusLabel(key)).toBe(key);
      expect(deployStatusLabel(key)).toBe(key);
      expect(tokBucketLabel(key)).toBe(key);
      expect(bucketLabel(key)).toBe(key);
    }
    expect(accountTypeLabel('constructor')).not.toBe(Object.prototype.constructor as unknown);
    expect(wecomStatusLabel('toString')).toBe('toString');
  });
});

describe('formatProfileTime date-only and numeric guards', () => {
  it('纯日期按本地日历日解析，不按 UTC 倒推一天；8 位数字串不当作时间戳', () => {
    const proc = (globalThis as unknown as { process?: { env: Record<string, string | undefined> } })
      .process;
    const prevTz = proc?.env.TZ;
    if (proc) proc.env.TZ = 'America/Los_Angeles';
    try {
      expect(formatProfileTime('2026-01-02')).toBe(new Date(2026, 0, 2).toLocaleString());
      expect(formatProfileTime('2026-01-02')).not.toBe(new Date('2026-01-02').toLocaleString());
      expect(formatProfileTime('2026-02-31')).toBe('—');
      expect(formatProfileTime('20261229')).toBe('—');
      expect(formatProfileTime(20261229)).toBe('—');
      expect(formatProfileTime('999999999')).toBe('—');
      const seconds = 1767323045;
      expect(formatProfileTime(String(seconds))).toBe(new Date(seconds * 1000).toLocaleString());
      expect(formatProfileTime(seconds)).toBe(new Date(seconds * 1000).toLocaleString());
    } finally {
      if (proc) {
        if (prevTz === undefined) delete proc.env.TZ;
        else proc.env.TZ = prevTz;
      }
    }
  });
});

describe('pool summaries and sorting use resolved credits', () => {
  it('汇总与排序使用 resolveCreditAmounts 处理套餐回退和不限量，升序未知排最后', () => {
    expect(
      resolveCreditAmounts({ packages: [{ packageName: '个人包', remaining: 30, total: 100 }] }),
    ).toEqual({ unlimited: false, remaining: 30, total: 100 });
    const accounts: AccountSummary[] = [
      account({ id: 'pkg', accountType: 'personal' }),
      account({ id: 'top', accountType: 'personal', quotaRemaining: 20 }),
      account({ id: 'unknown', accountType: 'personal' }),
      account({ id: 'unlimited', accountType: 'personal' }),
      account({ id: 'ent', isEnterprise: true, quotaRemaining: 999 }),
    ];
    const usageMap: Record<string, AccountUsageItem> = {
      pkg: usage('pkg', {
        credits: {
          packages: [
            { packageName: '个人包', remaining: 30, total: 100, expiresAt: NOW + 2 * DAY },
          ],
        },
      }),
      top: usage('top', { credits: { remaining: 20, total: 50 } }),
      unlimited: usage('unlimited', {
        credits: { packages: [{ packageName: '个人包', unlimited: true, total: -1 }] },
      }),
      ent: usage('ent', { credits: { enterprise: true, remaining: 0, total: 500 } }),
    };
    const counts = summarizePoolAccountCounts(accounts, usageMap, NOW);
    expect(counts.remaining).toBe(30 + 20);
    expect(counts.total).toBe(100 + 50);
    expect(counts.unlimited).toBe(true);
    expect(counts.withSnapshot).toBe(3);
    expect(counts.enterprise).toBe(1);
    expect(counts.expiring7d).toBe(30);
    expect(
      sortAccountsByConsumerCredits(accounts, usageMap, 'credits-desc').map((a) => a.id),
    ).toEqual(['unlimited', 'pkg', 'top', 'unknown', 'ent']);
    expect(
      sortAccountsByConsumerCredits(accounts, usageMap, 'credits-asc').map((a) => a.id),
    ).toEqual(['top', 'pkg', 'unlimited', 'unknown', 'ent']);
  });
});

describe('frontend adversarial fix source contracts', () => {
  it('PoolPage 使用新鲜度感知 patch、live 派生 Modal 账号与 creditDisplay 展示', () => {
    expect(pool).toContain('applyAccountProfilePatch');
    expect(pool).toContain('shouldApplyAccountProfilePatch');
    expect(pool).toContain('profileModalAccountId');
    expect(pool).toContain('profileModalAccount = useMemo');
    expect(pool).not.toMatch(/setProfileModalAccount(?!Id)/);
    expect(pool).toContain('data-profile-trigger={a.id}');
    expect(pool).toContain('closeAccountProfileModal');
    expect(pool).toContain('trigger.focus({ preventScroll: true })');
    expect(pool).not.toContain('usage.credits.unlimited');
    expect(pool).not.toContain('usage.credits.remaining');
    expect(pool).not.toContain('usage.credits.total');
    expect(pool).toContain("creditDisplay.kind === 'loaded'");
    expect(pool).toContain('!result.superseded');
  });

  it('Modal 处理 stale / superseded / 安全错误文案 / 可访问性与换行', () => {
    expect(profileModal).toContain('isProfileRefreshStale(data)');
    expect(profileModal).toContain('PROFILE_REFRESH_STALE_NOTICE');
    expect(profileModal).toContain('role="status"');
    expect(profileModal).toContain('aria-label="刷新资料（用户资料）"');
    expect(profileModal).toContain('title={errorTitle || undefined}');
    expect(profileModal).toContain('请求失败，请稍后重试');
    expect(profileModal).toContain('result.superseded');
    expect(profileModal).toContain('isEnterpriseProfileAccount(accountRef.current, profileRef.current)');
    expect(profileModal).toContain('isEnterpriseProfileAccount(activeAccount, profile)');
    expect((profileModal.match(/min-w-0 break-all/g) || []).length).toBeGreaterThanOrEqual(2);
    const staleStart = profileModal.indexOf('if (isProfileRefreshStale(data))');
    const successStart = profileModal.indexOf('// 刷新成功：', staleStart);
    expect(staleStart).toBeGreaterThan(-1);
    expect(successStart).toBeGreaterThan(staleStart);
    const staleBranch = profileModal.slice(staleStart, successStart);
    expect(staleBranch).toContain('setProfile(next)');
    expect(staleBranch).not.toContain('mergeAccountProfileUpdate');
    expect(staleBranch).not.toContain('onAccountUpdated');
    expect(staleBranch).not.toContain('identityVerifiedAt');
    expect(profileLib).toContain('已有更新缓存，本次刷新已跳过');
  });

  it('App 维护 per-account 请求序号，旧响应/旧错误标记 superseded', () => {
    expect(app).toContain('usageSeqRef');
    expect(app).toContain('usageSeqRef.current[accountId] = seq');
    expect(app).toContain('const isLatest = () => usageSeqRef.current[accountId] === seq;');
    expect(app).toContain('superseded: true');
    expect(app).toContain('if (result.ok && !result.superseded) await refreshStatusAfterUsage();');
    expect(apiTypes).toContain('superseded?: boolean');
    expect(apiTypes).toContain('stale?: boolean');
    expect(apiTypes).toContain('updated?: boolean');
    expect(apiTypes).toContain('warning?: string');
    expect(apiTypes).toContain('updatedAt?: number');
  });
});
