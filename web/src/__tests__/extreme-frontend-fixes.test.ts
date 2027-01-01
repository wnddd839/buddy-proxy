import { createElement } from 'react';
import { renderToStaticMarkup, renderToString } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { AccountSummary, AccountUsageItem } from '@/types/api';
import {
  formatBytes,
  formatCompactNumber,
  formatHitRate,
  formatPercent,
  formatResetAt,
  formatTime,
  normalizeProduct,
  normalizeSite,
} from '@/lib/format';
import {
  checkin48hProgress,
  computeCreditLevel,
  computeExpirySummary,
  parseHHMMToMinutes,
  summarizeConcurrency,
} from '@/lib/domain';
import {
  accountDisplayStates,
  accountTypeLabel,
  accountTypeTone,
  consumerCreditLevel,
  deployStatusLabel,
  hasIdentityDrift,
  identityTypeLabel,
  loginMethodLabel,
  summarizePoolAccountCounts,
  wecomStatusLabel,
} from '@/lib/profile';
import { tokBucketLabel } from '@/pages/UsagePage';
import { bucketLabel } from '@/pages/TokPage';
import { profileAvatarAriaLabel, ProfileAvatar } from '@/components/profile/AccountProfileModal';
import { Modal } from '@/components/ui/Modal';
import App from '@/App';

const NOW = 1_800_000_000_000;
const DAY = 86_400_000;

function account(overrides: Partial<AccountSummary> & { id: string }): AccountSummary {
  return { enabled: true, hasCredentials: true, loggedIn: true, site: 'domestic', ...overrides };
}

function usage(accountId: string, overrides: Partial<AccountUsageItem> = {}): AccountUsageItem {
  return { accountId, ok: true, ...overrides };
}

function rawCredits(raw: Record<string, unknown>): NonNullable<AccountUsageItem['credits']> {
  return raw as unknown as NonNullable<AccountUsageItem['credits']>;
}

describe('P1 未知余额与真实零余额', () => {
  it('computeCreditLevel 不把未知余额当作 0：null/undefined/空串/false 保持 good，真实 0 仍 bad', () => {
    for (const unknown of [null, undefined, '', '   ', false, true, [], {}]) {
      expect(
        computeCreditLevel(usage('x', { credits: rawCredits({ remaining: unknown, total: 100 }) })),
      ).toBe('good');
    }
    // 缺失 remaining 或 total 都不能被 Number() 转成 0 后触发阈值。
    expect(computeCreditLevel(usage('x', { credits: rawCredits({ total: 100 }) }))).toBe('good');
    expect(computeCreditLevel(usage('x', { credits: rawCredits({ remaining: 0 }) }))).toBe('good');

    // 真实 0 余额仍需告警；5/100=0.05 bad，20/100=0.2 warn，21/100 good。
    expect(computeCreditLevel(usage('x', { credits: { remaining: 0, total: 100 } }))).toBe('bad');
    expect(computeCreditLevel(usage('x', { credits: { remaining: 5, total: 100 } }))).toBe('bad');
    expect(computeCreditLevel(usage('x', { credits: { remaining: 20, total: 100 } }))).toBe('warn');
    expect(computeCreditLevel(usage('x', { credits: { remaining: 21, total: 100 } }))).toBe('good');

    // 非空数字字符串属于已知数值，可用于真实零余额阈值判定。
    expect(computeCreditLevel(usage('x', { credits: rawCredits({ remaining: '0', total: '100' }) }))).toBe('bad');
    expect(computeCreditLevel(usage('x', { credits: rawCredits({ remaining: '20', total: '100' }) }))).toBe('warn');
    expect(computeCreditLevel(usage('x', { credits: rawCredits({ remaining: '50', total: '100' }) }))).toBe('good');
    // package 级不限量/哨兵 total=-1 与 resolveCreditAmounts 口径一致；非布尔 truthy 不豁免。
    expect(
      computeCreditLevel(
        usage('x', {
          credits: rawCredits({
            remaining: 2,
            total: 100,
            packages: [{ packageName: 'unlimited', unlimited: true, total: -1 }],
          }),
        }),
      ),
    ).toBe('good');
    expect(
      computeCreditLevel(
        usage('x', {
          credits: rawCredits({ remaining: 2, total: 100, packages: [{ packageName: 'sentinel', total: -1 }] }),
        }),
      ),
    ).toBe('good');
    expect(
      computeCreditLevel(usage('x', { credits: rawCredits({ remaining: 0, total: 100, unlimited: 'false' }) })),
    ).toBe('bad');
    // 顶层缺省时回退 package 数值；负 remaining 与 resolveCreditAmounts 一样视为未知。
    expect(
      computeCreditLevel(
        usage('x', {
          credits: rawCredits({ packages: [{ packageName: 'fallback', remaining: 0, total: 100 }] }),
        }),
      ),
    ).toBe('bad');
    expect(
      computeCreditLevel(
        usage('x', {
          credits: rawCredits({ packages: [{ packageName: 'fallback', remaining: 20, total: 100 }] }),
        }),
      ),
    ).toBe('warn');
    expect(
      computeCreditLevel(usage('x', { credits: rawCredits({ remaining: -5, total: 100 }) })),
    ).toBe('good');
  });

  it('computeCreditLevel 保留 notify 等级、unlimited 豁免与非有限/非正总额', () => {
    // remaining 未知时仍尊重 notify.level。
    expect(
      computeCreditLevel(usage('x', { credits: { remaining: null, total: 100 }, notify: { level: 'warn' } })),
    ).toBe('warn');
    expect(
      computeCreditLevel(usage('x', { credits: { remaining: null, total: 100 }, notify: { level: 'bad' } })),
    ).toBe('bad');
    // 真实 bad 不被更低的 notify 等级降级。
    expect(
      computeCreditLevel(usage('x', { credits: { remaining: 0, total: 100 }, notify: { level: 'warn' } })),
    ).toBe('bad');
    // unlimited 不参与比例判定；显式 notify.bad 仍保留（与既有行为一致）。
    expect(
      computeCreditLevel(usage('x', { credits: { remaining: 0, total: 100, unlimited: true } })),
    ).toBe('good');
    expect(
      computeCreditLevel(
        usage('x', { credits: { remaining: null, total: 100, unlimited: true }, notify: { level: 'bad' } }),
      ),
    ).toBe('bad');
    // total 非有限/非正/未知不参与比例判定。
    for (const total of [Infinity, -Infinity, NaN, 0, -1, null, undefined, '', '   ', false, 'abc', {}]) {
      expect(
        computeCreditLevel(usage('x', { credits: rawCredits({ remaining: 0, total }) })),
      ).toBe('good');
    }
  });

  it('summarizePoolAccountCounts：未知余额不判问题且计入快照，真实 0 判问题，企业账号余额豁免', () => {
    const accounts: AccountSummary[] = [
      account({ id: 'p-null', accountType: 'personal' }),
      account({ id: 'p-missing', accountType: 'personal' }),
      account({ id: 'p-empty', accountType: 'personal' }),
      account({ id: 'p-false', accountType: 'personal' }),
      account({ id: 'p-zero', accountType: 'personal' }),
      account({ id: 'p-package-zero', accountType: 'personal' }),
      account({ id: 'ent-zero', accountType: 'enterprise', isEnterprise: true }),
    ];
    const usageMap: Record<string, AccountUsageItem> = {
      'p-null': usage('p-null', { credits: { remaining: null, total: 100 } }),
      'p-missing': usage('p-missing', { credits: { total: 100 } }),
      'p-empty': usage('p-empty', { credits: rawCredits({ remaining: '', total: 100 }) }),
      'p-false': usage('p-false', { credits: rawCredits({ remaining: false, total: 100 }) }),
      'p-zero': usage('p-zero', { credits: { remaining: 0, total: 100 } }),
      'p-package-zero': usage('p-package-zero', {
        credits: rawCredits({ packages: [{ packageName: 'fallback', remaining: 0, total: 100 }] }),
      }),
      'ent-zero': usage('ent-zero', {
        enterprise: true,
        credits: { enterprise: true, remaining: 0, total: 100 },
      }),
    };
    const counts = summarizePoolAccountCounts(accounts, usageMap, NOW);
    expect(counts.all).toBe(7);
    // p-zero 与 packages-only 的真实零余额都计入问题；未知余额账号保持正常。
    expect(counts.issue).toBe(2);
    expect(counts.ok).toBe(5);
    expect(counts.enabled).toBe(7);
    expect(counts.personalEnabled).toBe(6);
    expect(counts.enterprise).toBe(1);
    // 4 个未知余额个人账号 + 2 个真实零余额个人账号有快照；企业账号不计入消费者快照。
    expect(counts.withSnapshot).toBe(6);
    // 未知余额不贡献假 0；个人总量 6 * 100。
    expect(counts.remaining).toBe(0);
    expect(counts.total).toBe(600);
    expect(counts.unlimited).toBe(false);
  });
});

describe('P1 企业/漂移口径统一（10 企业 + 1 漂移场景）', () => {
  it('summarizePoolAccountCounts 与 Pool/Overview/侧边栏同口径：企业 quota=0 不计问题、漂移计入、积分仅消费者', () => {
    const accounts: AccountSummary[] = [
      ...Array.from({ length: 10 }, (_, i) =>
        account({
          id: 'ent-' + i,
          isEnterprise: true,
          accountType: 'enterprise',
          quotaRemaining: 0,
          quotaExhausted: true,
          quotaResetAt: NOW + 60_000,
        }),
      ),
      account({
        id: 'drift-1',
        accountType: 'personal',
        identityDrift: true,
        identityDriftFields: ['uid'],
      }),
      account({ id: 'p-ok', accountType: 'personal' }),
    ];
    const usageMap: Record<string, AccountUsageItem> = {};
    for (let i = 0; i < 10; i++) {
      usageMap['ent-' + i] = usage('ent-' + i, {
        enterprise: true,
        // 企业积分即使很大/不限量也绝不能混入消费者剩余积分。
        credits: { enterprise: true, remaining: 5000, total: -1, unlimited: true },
      });
    }
    usageMap['drift-1'] = usage('drift-1', { credits: { remaining: 100, total: 100 } });
    usageMap['p-ok'] = usage('p-ok', { credits: { remaining: 42, total: 58 } });

    const counts = summarizePoolAccountCounts(accounts, usageMap, NOW);
    expect(counts.all).toBe(12);
    expect(counts.enterprise).toBe(10);
    expect(counts.personalEnabled).toBe(2);
    // 10 个企业账号不因消费者 quota=0 / 配额耗尽计入问题；唯一问题是漂移账号。
    expect(counts.issue).toBe(1);
    expect(counts.ok).toBe(11);
    expect(counts.enabled).toBe(12);
    // 企业不限量不泄漏到消费者汇总；剩余仅 100 + 42。
    expect(counts.unlimited).toBe(false);
    expect(counts.withSnapshot).toBe(2);
    expect(counts.remaining).toBe(142);
    expect(counts.total).toBe(158);

    for (let i = 0; i < 10; i++) {
      const ent = accounts[i];
      expect(accountDisplayStates(ent, NOW)).toEqual([]);
      expect(consumerCreditLevel(ent, usageMap[ent.id])).toBe('good');
    }
    expect(hasIdentityDrift(accounts[10])).toBe(true);
    expect(accountDisplayStates(accounts[10], NOW)).toEqual([]);
  });

  it('App 侧边栏与 Overview 复用 summarizePoolAccountCounts，不再直接 computeAccountStates/computeCreditLevel', async () => {
    const { readFileSync } = await import('node:fs');
    const { dirname, join } = await import('node:path');
    const { fileURLToPath } = await import('node:url');
    const here = dirname(fileURLToPath(import.meta.url));
    const app = readFileSync(join(here, '..', 'App.tsx'), 'utf8');
    const overview = readFileSync(join(here, '..', 'pages/OverviewPage.tsx'), 'utf8');
    expect(app).toContain('summarizePoolAccountCounts(siteAccounts, usageByAccount)');
    expect(overview).toContain('summarizePoolAccountCounts(siteAccounts, usageByAccount)');
    expect(app).not.toContain('computeAccountStates(');
    expect(app).not.toContain('computeCreditLevel(');
    expect(overview).not.toContain('computeAccountStates(');
    expect(overview).not.toContain('computeCreditLevel(');
  });
});

describe('P3 数值极端防护', () => {
  it('formatCompactNumber / formatHitRate / formatPercent / formatTime / formatResetAt 不输出 0/NaN/Infinity/Invalid Date', () => {
    expect(formatCompactNumber(NaN)).toBe('—');
    expect(formatCompactNumber(Infinity)).toBe('—');
    expect(formatCompactNumber(-Infinity)).toBe('—');
    expect(formatCompactNumber(null)).toBe('0');
    expect(formatCompactNumber(1_420_000)).toBe('1.42M');
    expect(formatHitRate(NaN)).toBe('—');
    expect(formatHitRate(Infinity)).toBe('—');
    expect(formatHitRate(-1)).toBe('—');
    expect(formatHitRate(0)).toBe('0.0%');
    expect(formatPercent(NaN)).toBe('—');
    expect(formatPercent(Infinity)).toBe('—');
    expect(formatPercent(0.5)).toBe('50.0%');
    expect(formatTime(1e20)).toBe('—');
    expect(formatTime(NaN)).toBe('—');
    expect(formatTime(Number.POSITIVE_INFINITY)).toBe('—');
    expect(formatResetAt(1e20)).toBe('-');
    expect(formatResetAt(Infinity)).toBe('-');
    expect(formatBytes(Infinity)).toBe('—');
    expect(formatBytes(1024)).toBe('1.0 KB');
  });

  it('domain 不限量/-1/Infinity/NaN 边界安全', () => {
    const summary = computeExpirySummary(
      usage('a', {
        credits: {
          packages: [
            { packageName: 'unlimited', remaining: 0, total: -1, used: -1, expiresAt: NOW + DAY },
            { packageName: 'inf-expiry', remaining: 5, total: 10, expiresAt: Infinity },
            { packageName: 'nan', remaining: NaN, total: NaN, used: Infinity, expiresAt: NaN },
            { packageName: 'inf-values', remaining: Infinity, total: Infinity, expiresAt: 1e20 },
          ],
        },
        quota: { checkedAt: Infinity },
      }),
      NOW,
    );
    expect(summary.checkedAt).toBeNull();
    expect(Number.isFinite(summary.remainingTotal)).toBe(true);
    expect(summary.remainingTotal).toBe(5);
    expect(summary.rows.find((r) => r.packageName === 'unlimited')).toMatchObject({
      totalText: '不限量',
      usedText: '不限量',
      remainingText: '0',
    });
    expect(summary.rows.find((r) => r.packageName === 'inf-expiry')).toMatchObject({
      statusLabel: '到期未知',
      expiresAt: 0,
    });
    expect(summary.rows.find((r) => r.packageName === 'nan')).toMatchObject({
      statusLabel: '到期未知',
      remainingText: '未知',
      totalText: '未知',
      usedText: '未知',
    });
    expect(summary.rows.find((r) => r.packageName === 'inf-values')).toMatchObject({
      remainingText: '未知',
      totalText: '未知',
    });

    expect(computeCreditLevel(usage('x', { credits: { remaining: 5, total: Infinity } }))).toBe('good');
    expect(computeCreditLevel(usage('x', { credits: { remaining: NaN, total: 100 } }))).toBe('good');
    expect(computeCreditLevel(usage('x', { credits: { remaining: 0, total: 100 } }))).toBe('bad');
    expect(checkin48hProgress(NaN).text).toBe('0/2');
    expect(checkin48hProgress(Infinity).text).toBe('0/2');
    expect(parseHHMMToMinutes({} as unknown as string)).toBeNull();

    const conc = summarizeConcurrency({
      globalInFlight: NaN,
      accounts: [
        { accountId: '__proto__', inFlight: 1, peakInFlight: 2, rateLimits60: -5 } as never,
        { accountId: 'a', inFlight: NaN, peakInFlight: Infinity, rateLimits60: Infinity } as never,
      ],
    });
    expect(conc.globalInFlight).toBe(0);
    expect(conc.rateLimits).toBe(0);
    expect(conc.peakInFlight).toBe(2);
    expect(Object.prototype.hasOwnProperty.call(conc.byAccount, '__proto__')).toBe(true);
    expect(conc.byAccount['a']).toMatchObject({ inFlight: 0, peakInFlight: 0, rateLimits60: 0 });
  });

  it('枚举对象/数组入参不回退为 [object Object]', () => {
    expect(accountTypeLabel({} as unknown as string)).toBe('未知');
    expect(accountTypeLabel({ type: 'enterprise' } as unknown as string)).toBe('未知');
    expect(identityTypeLabel({} as unknown as string)).toBe('未知');
    expect(loginMethodLabel({} as unknown)).toBe('未知');
    expect(loginMethodLabel(['wechat', {} as unknown])).toBe('微信');
    expect(wecomStatusLabel({} as unknown)).toBe('未知');
    expect(deployStatusLabel({} as unknown)).toBe('未知');
    expect(accountTypeTone({} as unknown as string)).toBe('neutral');
    expect(tokBucketLabel({} as unknown as string)).toBe('');
    expect(bucketLabel({} as unknown as string)).toBe('—');
    for (const value of [accountTypeLabel({} as unknown as string), identityTypeLabel({} as unknown as string), loginMethodLabel({}), wecomStatusLabel({}), deployStatusLabel({}), tokBucketLabel({} as unknown as string), bucketLabel({} as unknown as string)]) {
      expect(value).not.toContain('[object Object]');
    }
    expect(normalizeSite({} as unknown as string)).toBe('global');
    expect(normalizeProduct({} as unknown as string)).toBe('codebuddy');
    // 数字等标量仍按原文保留。
    expect(accountTypeLabel(123 as unknown as string)).toBe('123');
  });
});

describe('P3 SSR / 可访问性边界', () => {
  it('App SSR 不再因 window.location 崩溃，并输出 tablist/tab/tabpanel 关系', () => {
    let html = '';
    expect(() => {
      html = renderToString(createElement(App));
    }).not.toThrow();
    expect(html).toContain('role="tablist"');
    expect(html).toContain('role="tab"');
    expect(html).toContain('role="tabpanel"');
    expect(html).toContain('aria-labelledby="nav-tab-overview"');
    expect(html).toContain('aria-controls="tab-overview"');
  });

  it('ProfileAvatar aria-label 截断超长名且保留首字母/头像标记语义', () => {
    const longName = '甲'.repeat(10000);
    const label = profileAvatarAriaLabel(longName, true);
    expect(label.length).toBeLessThan(200);
    expect(label).toContain('…');
    expect(label).toContain('上游有头像但不加载外部图片');
    expect(profileAvatarAriaLabel('张三')).toBe('张三的头像（回退首字母）');
    expect(profileAvatarAriaLabel('')).toContain('未命名用户');
    const html = renderToStaticMarkup(createElement(ProfileAvatar, { name: longName }));
    expect(html).toContain('role="img"');
    expect(html).toContain('data-has-avatar="false"');
    expect(html.length).toBeLessThan(2000);
  });

  it('Modal SSR 仍可渲染且带 dialog aria 关系', () => {
    const html = renderToString(
      createElement(Modal, {
        open: true,
        onClose: () => {},
        title: '标题',
        subtitle: '说明',
        titleId: 't1',
        children: createElement('p', null, 'body'),
      }),
    );
    expect(html).toContain('role="dialog"');
    expect(html).toContain('aria-modal="true"');
    expect(html).toContain('aria-labelledby="t1"');
  });

  it('P2 源码：PoolPage/CheckinPage 长无断词标签带 min-w-0/break-all；window.open 走 safeHttpUrl', async () => {
    const { readFileSync } = await import('node:fs');
    const { dirname, join } = await import('node:path');
    const { fileURLToPath } = await import('node:url');
    const here = dirname(fileURLToPath(import.meta.url));
    const pool = readFileSync(join(here, '..', 'pages/PoolPage.tsx'), 'utf8');
    const checkin = readFileSync(join(here, '..', 'pages/CheckinPage.tsx'), 'utf8');
    expect(pool).toContain('ds-heading text-base text-[var(--fg)] min-w-0 break-all');
    expect((checkin.match(/font-medium text-\[var\(--fg\)\] min-w-0 break-all/g) || []).length).toBeGreaterThanOrEqual(2);
    expect(pool).toContain('const safeUrl = safeHttpUrl(url, \'#\');');
    expect(pool).toContain('window.open(safeUrl, \'_blank\', \'noopener,noreferrer\')');
  });
});

describe('P3 单次余额查询减少冗余请求（源码契约）', () => {
  it('余额查询成功后只补拉 /status，不触发并发/出口池/静默体检', async () => {
    const { readFileSync } = await import('node:fs');
    const { dirname, join } = await import('node:path');
    const { fileURLToPath } = await import('node:url');
    const here = dirname(fileURLToPath(import.meta.url));
    const app = readFileSync(join(here, '..', 'App.tsx'), 'utf8');
    expect(app).toContain('const refreshStatusAfterUsage = useCallback');
    expect(app).toContain('if (result.ok && !result.superseded) await refreshStatusAfterUsage();');
    const start = app.indexOf('const refreshStatusAfterUsage = useCallback');
    const end = app.indexOf('const refreshModels = useCallback', start);
    const fn = app.slice(start, end);
    expect(fn).toContain("apiRequest<StatusPayload>('/direct-admin/api/status')");
    expect(fn).not.toContain('refreshConcurrency');
    expect(fn).not.toContain('refreshEgress');
    expect(fn).not.toContain('setRefreshTick');
  });
});
