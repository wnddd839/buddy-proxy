import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import {
  annotateModelList,
  buildCheckinTimelinePoints,
  computeModelAvailability,
  groupCheckinTimelinePoints,
  checkin48hProgress,
  isModelFree,
  mergeModelLists,
  modelFreeSites,
  modelPriceBadges,
} from '@/lib/domain';
import {
  beijingMinuteOfDay,
  formatBeijingMonthDayTime,
  formatNextCheckin,
} from '@/lib/format';
import { buildClientSnippet, CLIENT_SNIPPET_OPTIONS } from '@/lib/snippets';
import type { AccountSummary, ModelItem } from '@/types/api';

const here = dirname(fileURLToPath(import.meta.url));
const src = (p: string) => readFileSync(join(here, '..', p), 'utf8');

function region(text: string, start: string, end: string): string {
  const i = text.indexOf(start);
  expect(i, `找不到起始标记 ${start}`).toBeGreaterThanOrEqual(0);
  const j = text.indexOf(end, i + start.length);
  expect(j, `找不到结束标记 ${end}`).toBeGreaterThanOrEqual(0);
  return text.slice(i, j + end.length);
}

describe('PoolPage 出口匹配', () => {
  it('优先使用稳定 proxyId，避免同 host 不同凭据被去重匹配到错误候选', () => {
    const pool = src('pages/PoolPage.tsx');
    expect(pool).toContain('account.proxyId && c.id === account.proxyId');
  });
});

describe('PoolPage 批量操作结果保留', () => {
  const pool = src('pages/PoolPage.tsx');

  it('切换站点才清空日志，批次结束的 busy 变化不得清掉刚写入的结果', () => {
    const i = pool.indexOf('切换站点时清空上次批量操作输出');
    expect(i, '缺少站点切换清空日志 effect 注释').toBeGreaterThanOrEqual(0);
    const start = pool.indexOf('useEffect(() => {', i);
    expect(start).toBeGreaterThanOrEqual(0);
    const end = pool.indexOf('}, [activeSite]);', start);
    expect(end, '清空 effect 必须只依赖 activeSite，不能依赖 busy 状态').toBeGreaterThan(start);
    const block = pool.slice(start, end);
    expect(block).not.toContain('checkinBusy');
    expect(block).not.toContain('poolTestBusy');
    expect(block).toContain("setCheckinLog('')");
    expect(block).toContain("setPoolTestLog('')");
  });

  it('结果明细 pre 面板仍在', () => {
    expect(pool).toContain('id="checkinRaw"');
    expect(pool).toContain('id="poolTestRaw"');
  });
});

describe('ClientPage 代码片段复制使用真实 Key', () => {
  const client = src('pages/ClientPage.tsx');

  it('界面展示仍使用打码 preview，复制路径重新读取并使用真实 apiKey', () => {
    const display = region(client, 'const snippetText = useMemo(', 'const currentSnippetMeta');
    expect(display).toContain('config?.apiKeyPreview');
    expect(display).not.toMatch(/config\?\.apiKey\b/);

    expect(client).toContain('const handleCopySnippet = async () => {');
    const handler = region(client, 'const handleCopySnippet = async () => {', 'const accountNameMap');
    expect(handler).toContain('await onRefresh()');
    expect(handler).toContain('fresh.apiKey');
    expect(handler).toContain('buildClientSnippet(');
    expect(handler).not.toContain('apiKeyPreview');
    expect(client).toContain('onClick={handleCopySnippet}');
    expect(client).not.toContain("flashCopy('snippet', snippetText");
  });

  it('带 Key 的模板会写入传入的真实 Key', () => {
    const key = 'cbp_real_key_123';
    for (const id of ['codex', 'cursor', 'claude', 'curl', 'python'] as const) {
      expect(buildClientSnippet(id, 'https://x.test/v1', 'auto', key)).toContain(key);
    }
    expect(CLIENT_SNIPPET_OPTIONS.length).toBeGreaterThanOrEqual(6);
  });
});

describe('签到北京时间口径', () => {
  it('formatNextCheckin 按北京时间判定同日/明天', () => {
    const now = Date.UTC(2026, 11, 27, 0, 0, 0); // 北京 12-27 08:00
    expect(formatNextCheckin(Date.UTC(2026, 11, 27, 0, 30, 0), now)).toBe('08:30');
    const late = Date.UTC(2026, 11, 26, 15, 30, 0); // 北京 12-26 23:30
    const next = Date.UTC(2026, 11, 26, 16, 30, 0); // 北京 12-27 00:30
    expect(formatNextCheckin(next, late)).toBe('明天 00:30');
    expect(formatNextCheckin(next, now)).toBe('00:30');
    expect(beijingMinuteOfDay(next)).toBe(30);
  });

  it('formatBeijingMonthDayTime 按北京时间格式化审计日志时间', () => {
    expect(formatBeijingMonthDayTime(Date.UTC(2026, 11, 26, 16, 30, 0))).toBe('12/27 00:30');
  });

  it('buildCheckinTimelinePoints 使用北京时间分钟数，不受浏览器本地时区影响', () => {
    const next = Date.UTC(2026, 11, 26, 16, 30, 0); // 北京 12-27 00:30
    const now = Date.UTC(2026, 11, 26, 15, 30, 0); // 北京 12-26 23:30
    const accounts: AccountSummary[] = [
      {
        id: 'a1',
        label: 'A',
        site: 'domestic',
        enabled: true,
        hasCredentials: true,
        checkinNextAt: next,
        checkinToday: 'none',
      },
    ];
    const pts = buildCheckinTimelinePoints(accounts, [], now);
    expect(pts).toHaveLength(1);
    expect(pts[0]).toMatchObject({
      id: 'a1',
      minute: 30,
      hhmm: '00:30',
      detail: '下次 明天 00:30',
    });
  });

  it('CheckinPage 时间轴/审计日志统一走北京时间 helper', () => {
    const checkin = src('pages/CheckinPage.tsx');
    expect(checkin).toContain('buildCheckinTimelinePoints(');
    expect(checkin).toContain('formatBeijingMonthDayTime(');
    expect(checkin).toContain('时间（北京时间）');
    expect(checkin).not.toContain('new Date(a.checkinNextAt)');
    expect(checkin).not.toContain('d.getHours()');
  });
});

describe('App 状态切换/轮询/模型编目竞态', () => {
  const app = src('App.tsx');

  it('站点/产品切换响应先作废在途状态轮询再应用', () => {
    const siteFn = region(app, 'const handleSwitchSite = async', 'const handleSwitchProduct = async');
    const prodStart = app.indexOf('const handleSwitchProduct = async');
    expect(prodStart).toBeGreaterThanOrEqual(0);
    const prodEnd = app.indexOf('// 派生全局顶部展示态', prodStart);
    expect(prodEnd).toBeGreaterThan(prodStart);
    const prodFn = app.slice(prodStart, prodEnd);
    for (const fn of [siteFn, prodFn]) {
      const bump = fn.indexOf('statusSeqRef.current += 1');
      const apply = fn.indexOf('applyStatusPayload(data)');
      expect(bump, '切换响应必须递增 statusSeqRef 使旧轮询失效').toBeGreaterThanOrEqual(0);
      expect(apply).toBeGreaterThan(bump);
    }
  });

  it('refreshModels 失败分支同样受序号守卫（旧错误不得覆盖新成功）', () => {
    const fn = region(app, 'const refreshModels = useCallback', '\n  }, []);');
    const catchIdx = fn.lastIndexOf('} catch (e: unknown) {');
    expect(catchIdx).toBeGreaterThan(0);
    const beforeError = fn.slice(catchIdx, fn.indexOf('setModelsError', catchIdx));
    expect(beforeError).toContain('if (seq !== modelsSeqRef.current) return;');
  });

  it('首屏模型编目跟随状态站点而非硬编码 domestic', () => {
    expect(app).not.toContain("useRef<Site>('domestic')");
    expect(app).not.toContain("useState<'domestic' | 'global' | 'both'>('domestic')");
    expect(app).not.toContain("|| 'domestic'");
    const init = region(app, '// 初始化并行拉取各模块配置', '}, []);');
    const statusCall = init.indexOf('refreshStatus(false)');
    const modelsCall = init.indexOf('refreshModels(');
    expect(statusCall).toBeGreaterThanOrEqual(0);
    expect(modelsCall, '首屏模型拉取必须等 status 返回后按真实站点触发').toBeGreaterThan(statusCall);
    expect(init).toContain('normalizeSite(');
  });

  it('ModelsPage 在 scope 尚未加载时显示未加载，不伪装成国内站', () => {
    const models = src('pages/ModelsPage.tsx');
    expect(models).toContain("modelsScope: 'domestic' | 'global' | 'both' | null");
    expect(models).toContain('尚未加载模型编目');
  });
});

describe('签到 48h 计数展示与后端新语义配合', () => {
  it('前端对异常值夹紧到 0..2，并说明北京时间自然日口径', () => {
    expect(checkin48hProgress(0)).toMatchObject({ days: 0, text: '0/2' });
    expect(checkin48hProgress(2)).toMatchObject({ days: 2, text: '2/2' });
    expect(checkin48hProgress(3)).toMatchObject({ days: 2, text: '2/2' });
    expect(checkin48hProgress(-1)).toMatchObject({ days: 0, text: '0/2' });
    expect(checkin48hProgress(2).title).toContain('北京时间自然日');
  });

  it('PoolPage/CheckinPage 共用 helper 而不是裸拼 count/2', () => {
    const pool = src('pages/PoolPage.tsx');
    const checkin = src('pages/CheckinPage.tsx');
    for (const page of [pool, checkin]) {
      expect(page).toContain('checkin48hProgress');
      expect(page).not.toMatch(/\$\{count\}\/2/);
      expect(page).not.toMatch(/checkinCount48h \|\| 0\)\}\/2/);
    }
  });
});

describe('模型公开目录规范化（-free）+ sitePricing 展示契约', () => {
  it('canonical -free 目录在合并后仍正确识别免费/跨站徽标', () => {
    const dom = {
      models: [
        { id: 'hy4.1-flash-free', modelId: 'hy4.1-flash-free', upstreamId: 'hy4.1-flash', credits: 'x0.00', creditMultiplier: 0, free: true, name: 'HY4 Flash' },
        { id: 'hy4.1-flash', modelId: 'hy4.1-flash', upstreamId: 'hy4.1-flash-paid', credits: 'x0.11', creditMultiplier: 0.11, free: false, name: 'HY4 Flash' },
      ],
    };
    const glob = {
      models: [
        { id: 'hy4.1-flash-free', modelId: 'hy4.1-flash-free', upstreamId: 'hy4.1-flash', credits: 'x0.00', creditMultiplier: 0, free: true, name: 'HY4 Flash' },
        { id: 'hy4.1-flash', modelId: 'hy4.1-flash', upstreamId: 'hy4.1-flash-paid', credits: 'x0.20', creditMultiplier: 0.2, free: false, name: 'HY4 Flash' },
      ],
    };
    const merged = mergeModelLists(dom, glob);
    const free = merged.find((m) => m.modelId === 'hy4.1-flash-free')!;
    const paid = merged.find((m) => m.modelId === 'hy4.1-flash')!;
    expect(free).toBeDefined();
    expect(paid).toBeDefined();
    expect(isModelFree(free)).toBe(true);
    expect(modelPriceBadges(free)).toEqual(['免费']);
    expect(isModelFree(paid)).toBe(false);
    expect(modelFreeSites(paid)).toEqual([]);
    expect(modelPriceBadges(paid)).toEqual(['国内 0.11x', '国际 0.2x']);
  });

  it('公开 id 优先于 upstreamId，避免把免费公开模型键成上游 raw 变体', () => {
    const merged = mergeModelLists(
      {
        models: [
          { id: 'foo-free', upstreamId: 'foo', free: true, credits: 'x0.00', creditMultiplier: 0 },
          { id: 'foo', upstreamId: 'foo-paid', free: false, credits: 'x0.10', creditMultiplier: 0.1 },
        ],
      },
      { models: [] },
    );
    expect(merged.map((m) => m.modelId)).toEqual(['foo', 'foo-free']);
    expect(isModelFree(merged.find((m) => m.modelId === 'foo-free')!)).toBe(true);
    expect(isModelFree(merged.find((m) => m.modelId === 'foo')!)).toBe(false);
  });

  it('ModelsPage 规范化与标题免费回退都优先公开 id/modelId', () => {
    const models = src('pages/ModelsPage.tsx');
    expect(models).toContain("const raw = m.id || m.modelId || m.upstreamId || m.name || m.model || 'model';");
    const fallback = region(models, 'const fallbackFreeModels =', 'const titleDomOptions');
    expect(fallback).toContain('m.id || m.modelId || m.upstreamId');
  });

  it('免费模型不受积分下限保护：ModelsPage 对 free 模型按 floor=0 计算可用性', () => {
    const models = src('pages/ModelsPage.tsx');
    expect(models).toContain('freeSites');
    expect(models).toContain('computeModelAvailability(id, sites, accounts, quotaFloorSaved, Date.now(), freeSites)');
    const now = Date.now();
    const low = { id: 'a', enabled: true, hasCredentials: true, site: 'domestic', quotaRemaining: 5, quotaCheckedAt: now, quotaUnlimited: false } as AccountSummary;
    expect(computeModelAvailability('foo', ['domestic'], [low], 20, now).blocked).toBe(1);
    expect(computeModelAvailability('foo-free', ['domestic'], [low], 20, now, ['domestic']).ok).toBe(1);
    const exhausted = { id: 'b', enabled: true, hasCredentials: true, site: 'domestic', quotaRemaining: 0, quotaCheckedAt: now, quotaResetAt: now + 3600000, cooldownUntil: now + 3600000, cooldownSource: 'quota', quotaUnlimited: false } as AccountSummary;
    const paidExhausted = computeModelAvailability('foo', ['domestic'], [exhausted], 20, now);
    expect(paidExhausted.ok).toBe(0);
    expect(paidExhausted.cool + paidExhausted.blocked).toBe(1);
    expect(computeModelAvailability('foo-free', ['domestic'], [exhausted], 20, now, ['domestic']).ok).toBe(1);
    const upstream = { id: 'c', enabled: true, hasCredentials: true, site: 'domestic', quotaCheckedAt: now, cooldownUntil: now + 3600000, cooldownSource: 'upstream', quotaUnlimited: false } as AccountSummary;
    expect(computeModelAvailability('foo-free', ['domestic'], [upstream], 20, now, ['domestic']).cool).toBe(1);
  });

  it('annotateModelList 单站模型在无 sitePricing 时仍按 fallbackSite 识别免费', () => {
    const list = annotateModelList([
      { id: 'kimi-free', upstreamId: 'kimi', credits: 'x0.00', creditMultiplier: 0, free: true } as ModelItem,
    ], 'global');
    expect(list[0].sites).toEqual(['global']);
    expect(modelFreeSites(list[0], 'global')).toEqual(['global']);
    expect(modelPriceBadges(list[0], 'global')).toEqual(['免费']);
  });
});

describe('UX 可访问性与性能回归', () => {
  it('签到时间轴按分钟聚合，状态优先级 failed > pending > done', () => {
    const groups = groupCheckinTimelinePoints([
      { id: 'a', label: 'A', minute: 540, hhmm: '09:00', status: 'done', detail: 'x' },
      { id: 'b', label: 'B', minute: 540, hhmm: '09:00', status: 'pending', detail: 'y' },
      { id: 'c', label: 'C', minute: 600, hhmm: '10:00', status: 'done', detail: 'z' },
    ]);
    expect(groups).toHaveLength(2);
    expect(groups[0].points).toHaveLength(2);
    expect(groups[0].status).toBe('pending');
    expect(groups[1].status).toBe('done');
  });
  it('签到时间轴使用可聚焦按钮并支持点击/聚焦展开详情', () => {
    const page = src('pages/CheckinPage.tsx');
    expect(page).toContain('groupCheckinTimelinePoints');
    expect(page).toContain('aria-label={`${group.hhmm}');
    expect(page).toContain('onFocus={() => setActiveTimelineMinute(group.minute)}');
    expect(page).toContain('onClick={(ev) =>');
  });
  it('Modal/SlideDrawer 使用共享焦点陷阱并正确绑定 aria-labelledby', () => {
    const modal = src('components/ui/Modal.tsx');
    const drawer = src('components/ui/SlideDrawer.tsx');
    expect(modal).toContain("useDialogFocus(open, onClose)");
    expect(modal).toContain('ref={dialogRef}');
    expect(modal).toContain('aria-labelledby={resolvedTitleId}');
    expect(drawer).toContain("useDialogFocus(open, onClose)");
    expect(drawer).toContain('aria-labelledby={resolvedTitleId}');
    const hook = src('components/ui/useDialogFocus.ts');
    expect(hook).toContain("e.key === 'Escape'");
    expect(hook).toContain("e.key !== 'Tab'");
    expect(hook).toContain('previous?.focus?.({ preventScroll: true })');
  });
  it('PoolPage 紧凑表补齐禁用/刷新/删除操作', () => {
    const pool = src('pages/PoolPage.tsx');
    expect(pool).toContain("handleAccountAction(a, 'toggle')");
    expect(pool).toContain("handleAccountAction(a, 'refresh')");
    expect(pool).toContain("handleAccountAction(a, 'delete')");
  });
});
