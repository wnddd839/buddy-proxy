import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import type { AccountSummary, AccountUsageItem } from '@/types/api';
import {
  accountConsumerCreditDisplay,
  accountDisplayStates,
  consumerCreditLevel,
  ENTERPRISE_BALANCE_LABEL,
  ENTERPRISE_BALANCE_TITLE,
  enterpriseUsageStatus,
  hasIdentityDrift,
  isEnterpriseAccount,
  isEnterpriseUsage,
  sortAccountsByConsumerCredits,
  summarizePoolAccountCounts,
} from '@/lib/profile';

const here = dirname(fileURLToPath(import.meta.url));
const src = (p: string) => readFileSync(join(here, '..', p), 'utf8');
const pool = src('pages/PoolPage.tsx');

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

function usage(
  accountId: string,
  overrides: Partial<AccountUsageItem> = {},
): AccountUsageItem {
  return { accountId, ok: true, ...overrides };
}

describe('企业账号余额/积分展示 helper', () => {
  it('isEnterpriseAccount 识别 isEnterprise 与 accountType/type，不误伤个人付费档', () => {
    expect(isEnterpriseAccount(account({ id: 'e', isEnterprise: true }))).toBe(true);
    expect(isEnterpriseAccount(account({ id: 'e', isEnterprise: true, accountType: 'personal' }))).toBe(
      true,
    );
    expect(isEnterpriseAccount(account({ id: 'e', accountType: 'enterprise' }))).toBe(true);
    expect(isEnterpriseAccount(account({ id: 'e', type: 'enterprise' }))).toBe(true);
    expect(
      isEnterpriseAccount(account({ id: 'e', isEnterprise: false, accountType: 'enterprise' })),
    ).toBe(false);
    // ultimate/exclusive 仍是消费者付费档，保留 credits 展示与统计。
    expect(isEnterpriseAccount(account({ id: 'p1', accountType: 'ultimate' }))).toBe(false);
    expect(isEnterpriseAccount(account({ id: 'p2', accountType: 'exclusive' }))).toBe(false);
    expect(isEnterpriseAccount(account({ id: 'p3', accountType: 'personal' }))).toBe(false);
    expect(isEnterpriseAccount(null)).toBe(false);
  });

  it('企业账号无企业积分数据时显示「企业积分未加载/不适用」，不显示缓存 quotaRemaining=0', () => {
    const ent = account({ id: 'e', isEnterprise: true, quotaRemaining: 0 });
    const withZeroUsage = usage('e', {
      credits: { remaining: 0, total: 100, unlimited: false },
    });
    const display = accountConsumerCreditDisplay(ent, withZeroUsage);
    expect(display).toMatchObject({
      applicable: false,
      kind: 'enterprise',
      tableRemaining: ENTERPRISE_BALANCE_LABEL,
      tableTotal: '',
      cardValue: ENTERPRISE_BALANCE_LABEL,
    });
    expect(ENTERPRISE_BALANCE_LABEL).toBe('企业积分未加载/不适用');
    expect(display.tableRemaining).not.toContain('0');
    expect(display.cardValue).not.toContain('0');
    expect(accountConsumerCreditDisplay(ent, undefined).kind).toBe('enterprise');
    // 消费者积分（无 enterprise 标记）不能当企业积分展示。
    expect(accountConsumerCreditDisplay(ent, withZeroUsage).tableRemaining).toBe(
      ENTERPRISE_BALANCE_LABEL,
    );
    expect(accountConsumerCreditDisplay(ent, usage('e', { error: 'boom' }))).toMatchObject({
      kind: 'enterprise-error',
      tableRemaining: '查询失败',
      cardValue: '查询失败',
    });
    expect(ENTERPRISE_BALANCE_TITLE).toContain('个人积分/签到不适用');
    expect(ENTERPRISE_BALANCE_TITLE).toContain('企业积分');
  });

  it('企业 usage（enterprise/credits.enterprise）展示企业积分，含不限量与已用', () => {
    const ent = account({ id: 'e', isEnterprise: true, quotaRemaining: 0 });
    const loaded = usage('e', {
      enterprise: true,
      credits: {
        enterprise: true,
        remaining: 120,
        total: 500,
        used: 380,
        packages: [{ packageName: '企业积分', remaining: 120, total: 500, used: 380 }],
      },
    });
    expect(isEnterpriseUsage(loaded)).toBe(true);
    expect(enterpriseUsageStatus(loaded)).toBe('loaded');
    expect(accountConsumerCreditDisplay(ent, loaded)).toMatchObject({
      applicable: true,
      kind: 'enterprise-loaded',
      remaining: 120,
      total: 500,
      unlimited: false,
      tableRemaining: '120',
      tableTotal: ' / 500',
      cardValue: '120 / 500',
    });

    const unlimited = usage('e', {
      enterprise: true,
      credits: {
        enterprise: true,
        unlimited: true,
        remaining: 0,
        total: 0,
        packages: [{ packageName: '企业积分', unlimited: true }],
      },
    });
    expect(accountConsumerCreditDisplay(ent, unlimited)).toMatchObject({
      kind: 'enterprise-loaded',
      unlimited: true,
      tableRemaining: '不限量',
      tableTotal: '',
      cardValue: '不限量',
    });

    const pkgUnlimited = usage('e', {
      credits: {
        enterprise: true,
        remaining: null,
        total: null,
        packages: [{ packageName: '企业积分', unlimited: true }],
      },
    });
    expect(accountConsumerCreditDisplay(ent, pkgUnlimited)).toMatchObject({
      kind: 'enterprise-loaded',
      unlimited: true,
      tableRemaining: '不限量',
    });
  });

  it('企业积分查询失败显示错误，即使带缓存/零值也不显示 0；未加载显示固定回退文案', () => {
    const ent = account({ id: 'e', isEnterprise: true, quotaRemaining: 0 });
    const failed = usage('e', {
      error: 'enterprise timeout',
      enterprise: true,
      credits: { enterprise: true, remaining: 0, total: 0, unlimited: false },
    });
    const display = accountConsumerCreditDisplay(ent, failed);
    expect(display).toMatchObject({
      kind: 'enterprise-error',
      tableRemaining: '查询失败',
      tableTotal: '',
      cardValue: '查询失败',
    });
    expect(display.tableRemaining).not.toBe('0');
    expect(display.cardValue).not.toContain('0');

    const consumerCreditsForEnterprise = usage('e', {
      credits: { remaining: 88, total: 100 },
    });
    expect(isEnterpriseUsage(consumerCreditsForEnterprise)).toBe(false);
    expect(accountConsumerCreditDisplay(ent, consumerCreditsForEnterprise)).toMatchObject({
      kind: 'enterprise',
      tableRemaining: ENTERPRISE_BALANCE_LABEL,
    });
    expect(accountConsumerCreditDisplay(ent, consumerCreditsForEnterprise).cardValue).not.toContain('88');
  });

  it('个人账号保持原有余额/缓存/错误/未加载展示语义', () => {
    const personal = account({ id: 'p', accountType: 'personal' });
    expect(
      accountConsumerCreditDisplay(
        personal,
        usage('p', { credits: { remaining: 12, total: 100 } }),
      ),
    ).toMatchObject({
      applicable: true,
      kind: 'loaded',
      remaining: 12,
      total: 100,
      tableRemaining: '12',
      tableTotal: ' / 100',
      cardValue: '12 / 100',
    });
    expect(
      accountConsumerCreditDisplay(
        personal,
        usage('p', { credits: { unlimited: true, remaining: 0, total: 0 } }),
      ),
    ).toMatchObject({
      kind: 'loaded',
      unlimited: true,
      tableRemaining: '不限量',
      tableTotal: '',
      cardValue: '不限量',
    });
    expect(
      accountConsumerCreditDisplay(
        account({ id: 'p', quotaRemaining: 0 }),
        undefined,
      ),
    ).toMatchObject({
      kind: 'cached',
      tableRemaining: '0',
      cardValue: '0（缓存）',
    });
    expect(
      accountConsumerCreditDisplay(
        account({ id: 'p', quotaRemaining: 5 }),
        usage('p', { error: 'timeout' }),
      ),
    ).toMatchObject({
      kind: 'error',
      tableRemaining: '5',
      cardValue: '查询失败',
    });
    expect(accountConsumerCreditDisplay(personal, undefined)).toMatchObject({
      kind: 'unloaded',
      tableRemaining: '—',
      cardValue: '尚未查询',
    });
  });

  it('企业账号忽略消费者配额状态，个人账号仍保留配额警告', () => {
    const ent = account({
      id: 'e',
      isEnterprise: true,
      quotaRemaining: 0,
      quotaExhausted: true,
      quotaResetAt: NOW + 60_000,
      cooldownUntil: NOW + 60_000,
      cooldownSource: 'quota',
    });
    expect(accountDisplayStates(ent, NOW)).toEqual([]);
    const entModelCool = account({
      id: 'e2',
      isEnterprise: true,
      quotaRemaining: 0,
      modelCooldowns: { 'model-x': NOW + 60_000 },
    });
    expect(accountDisplayStates(entModelCool, NOW).map((s) => s.text)).toEqual([
      expect.stringContaining('模型冷却'),
    ]);
    const personal = account({ id: 'p', quotaRemaining: 0, accountType: 'personal' });
    expect(accountDisplayStates(personal, NOW).map((s) => s.text)).toContain('配额可能已耗尽');
  });

  it('企业账号不因 credits=0 / notify bad 被判为积分问题，个人账号仍判 bad', () => {
    const badUsage = usage('x', {
      credits: { remaining: 0, total: 100 },
      notify: { level: 'bad' },
    });
    expect(consumerCreditLevel(account({ id: 'e', isEnterprise: true }), badUsage)).toBe('good');
    expect(consumerCreditLevel(account({ id: 'p', accountType: 'personal' }), badUsage)).toBe('bad');
  });
});

describe('号池汇总与排序排除企业账号', () => {
  it('顶部汇总不计入企业账号的 credits/quota/到期包，也不因企业积分 0 计入 issue', () => {
    const accounts: AccountSummary[] = [
      account({
        id: 'p-ok',
        accountType: 'personal',
        quotaRemaining: 50,
      }),
      account({
        id: 'p-credits',
        accountType: 'personal',
      }),
      account({
        id: 'p-bad',
        accountType: 'personal',
      }),
      account({
        id: 'ent',
        isEnterprise: true,
        accountType: 'enterprise',
        quotaRemaining: 0,
        quotaExhausted: true,
        quotaResetAt: NOW + 60_000,
      }),
      account({
        id: 'ent-disabled',
        isEnterprise: true,
        enabled: false,
        quotaRemaining: 999,
      }),
    ];
    const usageMap: Record<string, AccountUsageItem> = {
      'p-credits': usage('p-credits', {
        credits: {
          remaining: 100,
          total: 200,
          packages: [
            { packageName: '个人包', remaining: 20, total: 20, expiresAt: NOW + 2 * DAY },
          ],
        },
      }),
      'p-bad': usage('p-bad', {
        credits: {
          remaining: 0,
          total: 100,
          packages: [
            { packageName: '空包', remaining: 0, total: 100, expiresAt: NOW + 2 * DAY },
          ],
        },
      }),
      ent: usage('ent', {
        credits: {
          remaining: 0,
          total: 500,
          packages: [
            { packageName: '企业包', remaining: 50, total: 50, expiresAt: NOW + DAY },
          ],
        },
        notify: { level: 'bad' },
      }),
      'ent-disabled': usage('ent-disabled', { credits: { remaining: 999, total: 999 } }),
    };

    const counts = summarizePoolAccountCounts(accounts, usageMap, NOW);
    expect(counts.all).toBe(5);
    expect(counts.disabled).toBe(1);
    expect(counts.enterprise).toBe(2);
    expect(counts.personalEnabled).toBe(3);
    // p-ok(50) + p-credits(100) + p-bad(0)；企业账号的 0/500/999 均不计入。
    expect(counts.remaining).toBe(150);
    expect(counts.total).toBe(300);
    expect(counts.withSnapshot).toBe(3);
    expect(counts.expiring7d).toBe(20);
    // p-ok + p-credits 正常；p-bad 积分 0 为问题；企业账号不因 0/配额耗尽成为问题。
    expect(counts.ok).toBe(3);
    expect(counts.issue).toBe(1);
  });

  it('站点仅企业账号时汇总为空快照且 personalEnabled=0（UI 显示不适用）', () => {
    const counts = summarizePoolAccountCounts(
      [
        account({ id: 'ent', isEnterprise: true, quotaRemaining: 0 }),
        account({ id: 'ent2', accountType: 'enterprise' }),
      ],
      { ent: usage('ent', { credits: { remaining: 0, total: 0 } }) },
      NOW,
    );
    expect(counts.enterprise).toBe(2);
    expect(counts.personalEnabled).toBe(0);
    expect(counts.withSnapshot).toBe(0);
    expect(counts.remaining).toBe(0);
    expect(counts.total).toBe(0);
    expect(counts.ok).toBe(2);
    expect(counts.issue).toBe(0);
  });

  it('按剩余积分排序时企业账号始终排在个人账号之后', () => {
    const accounts: AccountSummary[] = [
      account({ id: 'ent', isEnterprise: true, quotaRemaining: 0 }),
      account({ id: 'low', accountType: 'personal', quotaRemaining: 10 }),
      account({ id: 'high', accountType: 'personal', quotaRemaining: 100 }),
    ];
    const usageMap: Record<string, AccountUsageItem> = {
      ent: usage('ent', { credits: { remaining: 0, total: 100 } }),
    };
    expect(
      sortAccountsByConsumerCredits(accounts, usageMap, 'credits-asc').map((a) => a.id),
    ).toEqual(['low', 'high', 'ent']);
    expect(
      sortAccountsByConsumerCredits(accounts, usageMap, 'credits-desc').map((a) => a.id),
    ).toEqual(['high', 'low', 'ent']);
  });

  it('身份漂移账号标记为问题账号，字段名经清洗不含敏感原值', () => {
    const drift = account({
      id: 'drift',
      accountType: 'personal',
      identityDrift: true,
      identityDriftFields: ['uid', 'alice@example.com'],
    });
    expect(hasIdentityDrift(drift)).toBe(true);
    const counts = summarizePoolAccountCounts([drift], {}, NOW);
    expect(counts.issue).toBe(1);
    expect(counts.ok).toBe(0);
  });
});

describe('PoolPage 企业账号资源展示接入', () => {
  it('使用统一 helper 计算汇总/展示/排序/状态，不再直接展示原始 quotaRemaining', () => {
    expect(pool).toContain('summarizePoolAccountCounts(siteAccounts, usageByAccount)');
    expect(pool).toContain('sortAccountsByConsumerCredits(filtered, usageByAccount, sortBy)');
    expect(pool).toContain('accountDisplayStates(a, Date.now(), usage)');
    expect(pool).toContain('consumerCreditLevel(a, usage)');
    expect(pool).toContain('accountConsumerCreditDisplay(a, usage)');
    expect(pool).toContain('isEnterpriseAccount(a, usage)');
    expect(pool).not.toContain('a.quotaRemaining');
    expect(pool).not.toContain('computeAccountStates(a)');
    expect(pool).not.toContain('computeCreditLevel(usage)');
  });

  it('表格与卡片对企业账号显示企业积分（未加载/失败/已加载），允许查询企业积分但签到不适用', () => {
    expect(pool).toContain('ENTERPRISE_BALANCE_LABEL');
    expect(pool).toContain('ENTERPRISE_BALANCE_TITLE');
    expect(pool).toContain('ENTERPRISE_CREDITS_TITLE');
    expect(pool).toContain("号池总剩余 Credits");
    expect(pool).toContain('不含企业账号');
    expect(pool).toContain('poolCreditsFallbackLabel(counts)');
    expect(pool).toContain('disabled={!!busyAction || enterprise}');
    expect(pool).toContain('title={enterprise ? ENTERPRISE_CREDITS_TITLE : undefined}');
    expect(pool).toContain('查询企业积分');
    expect(pool).toContain('刷新企业积分');
    expect(pool).toContain('企业积分查询失败');
    expect(pool).toContain('enterpriseUsageStatus(usage)');
    expect(pool).toContain("creditDisplay.kind === 'enterprise-loaded'");
    expect(pool).not.toContain('企业账号余额不适用');
    expect(pool).not.toContain('余额不适用');
    expect(pool).toContain('企业账号签到不适用');
    expect(pool).toContain('企业账号无消费者签到，不适用');
  });

  it('企业账号隐藏卡片进度条/套餐明细，且个人 usage 触发路径跳过企业账号', () => {
    expect(pool).toContain("!enterprise && creditDisplay.kind === 'loaded'");
    expect(pool).toContain('const enterpriseIds = new Set(');
    expect(pool).toContain('!enterpriseIds.has(item.accountId)');
    expect(pool).toContain('!item.alreadyCheckedIn && !isEnterpriseAccount(account, usageByAccount[account.id])');
    expect(pool).toContain('if (isEnterpriseAccount(account, usageByAccount[account.id]))');
    expect(pool).toContain('disabled={!consumerCheckinAccountCount}');
  });
});
