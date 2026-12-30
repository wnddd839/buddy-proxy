import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import {
  accountConcurrencyDisplay,
  extractConcurrencyPayload,
  nextTimelineIndex,
  parseQuotaFloorInput,
  parseQuotaFloorResponse,
  resolveModelCatalogState,
  summarizeConcurrency,
} from '@/lib/domain';
import { collectFocusable, resolveTabTrapAction } from '@/components/ui/dialogFocus';

const here = dirname(fileURLToPath(import.meta.url));
const src = (p: string) => readFileSync(join(here, '..', p), 'utf8');
const app = src('App.tsx');
const pool = src('pages/PoolPage.tsx');
const models = src('pages/ModelsPage.tsx');
const checkin = src('pages/CheckinPage.tsx');
const modal = src('components/ui/Modal.tsx');
const drawer = src('components/ui/SlideDrawer.tsx');
const hook = src('components/ui/useDialogFocus.ts');
const button = src('components/ui/Button.tsx');

function region(text: string, start: string, end: string): string {
  const i = text.indexOf(start);
  expect(i, `找不到起始标记 ${start}`).toBeGreaterThanOrEqual(0);
  const j = text.indexOf(end, i + start.length);
  expect(j, `找不到结束标记 ${end}`).toBeGreaterThanOrEqual(0);
  return text.slice(i, j + end.length);
}

describe('未知数据状态 UX', () => {
  it('parseQuotaFloorResponse 不把缺失字段当成 0', () => {
    expect(parseQuotaFloorResponse({ quotaFloor: 0 })).toBe(0);
    expect(parseQuotaFloorResponse({ quotaFloor: '12' })).toBe(12);
    expect(() => parseQuotaFloorResponse({})).toThrow();
    expect(() => parseQuotaFloorResponse({ quotaFloor: null })).toThrow();
    expect(() => parseQuotaFloorResponse({ quotaFloor: -1 })).toThrow();
    expect(() => parseQuotaFloorResponse(null)).toThrow();
  });

  it('parseQuotaFloorInput 拒绝空串/负数，空输入不会被当成 0 保存', () => {
    expect(parseQuotaFloorInput('0')).toBe(0);
    expect(parseQuotaFloorInput(' 12 ')).toBe(12);
    expect(parseQuotaFloorInput('')).toBeNull();
    expect(parseQuotaFloorInput('   ')).toBeNull();
    expect(parseQuotaFloorInput('abc')).toBeNull();
    expect(parseQuotaFloorInput('-1')).toBeNull();
  });

  it('App 区分 quotaFloor 加载中/失败并暴露重试', () => {
    const fn = region(app, 'const refreshQuotaFloor = useCallback', '}, []);');
    expect(fn).toContain('setQuotaFloorLoading(true)');
    expect(fn).toContain('setQuotaFloorLoadError(\'\')');
    expect(fn).toContain('parseQuotaFloorResponse(');
    expect(fn).toContain('setQuotaFloorLoadError(');
    expect(app).toContain('quotaFloorLoadError={quotaFloorLoadError}');
    expect(app).toContain('quotaFloorLoading={quotaFloorLoading}');
    expect(app).toContain('onRetryQuotaFloor={refreshQuotaFloor}');
    expect(app).not.toContain("apiRequest<{ quotaFloor?: number }>('/direct-admin/api/quota-floor')\n      .then");
  });

  it('PoolPage 在 quotaFloor 未知/失败时显示明确状态并禁用保存', () => {
    expect(pool).toMatch(/useState\(\s*quotaFloorSaved != null \? String\(quotaFloorSaved\) : '',/);
    expect(pool).not.toContain("quotaFloorSaved != null ? String(quotaFloorSaved) : '0'");
    expect(pool).toContain('quotaFloorLoadError');
    expect(pool).toContain('quotaFloorLoading');
    expect(pool).toContain('onRetryQuotaFloor');
    expect(pool).toContain('积分下限状态未知：读取失败');
    expect(pool).toContain('正在读取当前积分下限');
    expect(pool).toContain('重试读取积分下限');
    expect(pool).toContain('门槛 未知');
    expect(pool).toContain('disabled={quotaFloorSaved === null}');
    expect(pool).toContain('parseQuotaFloorInput(quotaFloorInput)');
    expect(pool).toContain("quotaFloorInput.trim() === ''");
  });

  it('summarizeConcurrency 区分全局摘要与逐账号快照', () => {
    expect(summarizeConcurrency(null).accountsKnown).toBe(false);
    const summary = summarizeConcurrency({ globalInFlight: 3, accounts: 2, rateLimits: 0 });
    expect(summary.known).toBe(true);
    expect(summary.accountsKnown).toBe(false);
    const snapshot = summarizeConcurrency({
      globalInFlight: 1,
      accounts: [
        { accountId: 'a', inFlight: 1, rpm1: 2, rpm5: 1, rpm60: 1, peakInFlight: 2, rateLimits60: 0 },
      ],
    });
    expect(snapshot.accountsKnown).toBe(true);
  });

  it('extractConcurrencyPayload 校验并发响应，拒绝缺失字段', () => {
    expect(extractConcurrencyPayload({ ok: true, concurrency: { globalInFlight: 1, accounts: [] } })).toMatchObject({
      globalInFlight: 1,
    });
    expect(extractConcurrencyPayload({ globalInFlight: 1, accounts: [] })).toMatchObject({ globalInFlight: 1 });
    expect(extractConcurrencyPayload({ ok: true })).toBeNull();
    expect(extractConcurrencyPayload({ ok: true, concurrency: null })).toBeNull();
    expect(extractConcurrencyPayload(null)).toBeNull();
  });

  it('accountConcurrencyDisplay 在并发未知时返回 null 而非 0', () => {
    expect(accountConcurrencyDisplay(undefined, false)).toEqual({
      known: false,
      inFlight: null,
      rpm1: null,
      peakInFlight: null,
    });
    expect(accountConcurrencyDisplay(undefined, true)).toEqual({
      known: true,
      inFlight: 0,
      rpm1: 0,
      peakInFlight: 0,
    });
  });

  it('App 记录并发加载失败并传给 PoolPage，不静默吞错', () => {
    const fn = region(app, 'const refreshConcurrency = useCallback', '}, []);');
    expect(fn).toContain('extractConcurrencyPayload(');
    expect(fn).toContain('setConcurrencyError(');
    expect(app).toContain('concurrencyError={concurrencyError}');
    expect(app).toContain('onRetryConcurrency');
  });

  it('PoolPage 不再把缺失并发显示成 0 在途', () => {
    expect(pool).toContain('accountConcurrencyDisplay(');
    expect(pool).toContain('concurrency.accountsKnown');
    expect(pool).toContain('并发未知');
    expect(pool).toContain('并发数据加载失败');
    expect(pool).not.toContain("'0 在途'");
    expect(pool).not.toContain('cc?.inFlight ?? 0');
  });

  it('resolveModelCatalogState 区分 loading / error / empty / ready', () => {
    expect(
      resolveModelCatalogState({ modelsCount: 0, modelsError: '', modelsLoading: true, hasLoadedOnce: false }),
    ).toBe('loading');
    expect(
      resolveModelCatalogState({ modelsCount: 0, modelsError: '超时', modelsLoading: false, hasLoadedOnce: false }),
    ).toBe('error');
    expect(
      resolveModelCatalogState({ modelsCount: 0, modelsError: '超时', modelsLoading: true, hasLoadedOnce: false }),
    ).toBe('loading');
    expect(
      resolveModelCatalogState({ modelsCount: 0, modelsError: '', modelsLoading: false, hasLoadedOnce: true }),
    ).toBe('empty');
    expect(
      resolveModelCatalogState({ modelsCount: 3, modelsError: '', modelsLoading: false, hasLoadedOnce: true }),
    ).toBe('ready');
    expect(
      resolveModelCatalogState({ modelsCount: 3, modelsError: '刷新失败', modelsLoading: false, hasLoadedOnce: true }),
    ).toBe('ready');
  });

  it('App 跟踪模型加载中/失败/请求范围并传给 ModelsPage', () => {
    const fn = region(app, 'const refreshModels = useCallback', '\n  }, []);');
    const start = fn.indexOf('setModelsLoading(true)');
    const beforeTry = fn.slice(start, fn.indexOf('try {', start));
    expect(beforeTry).toContain("setModelsError('')");
    expect(fn).toContain('setModelsLoading(true)');
    expect(fn).toContain('setModelsRequestedScope(target)');
    expect(fn).toContain('setModelsLoading(false)');
    expect(app).toContain('modelsLoading={modelsLoading}');
    expect(app).toContain('modelsRequestedScope={modelsRequestedScope}');
  });

  it('ModelsPage 区分加载中/失败/空并给出重试', () => {
    expect(models).toContain('resolveModelCatalogState(');
    expect(models).toContain('modelCatalogState');
    expect(models).toContain('模型编目加载中');
    expect(models).toContain('模型编目为空');
    expect(models).toContain('重试拉取');
    expect(models).toContain('handleFetchScope(retryScope)');
    expect(models).toContain('modelsLoading');
    expect(models).toContain('modelsRequestedScope');
  });
});

describe('Modal / SlideDrawer 焦点与 aria', () => {
  it('resolveTabTrapAction 在焦点位于弹框外/容器时也把 Tab 拉回内部', () => {
    expect(resolveTabTrapAction({ itemCount: 3, activeIndex: -1, shiftKey: false })).toBe('focus-first');
    expect(resolveTabTrapAction({ itemCount: 3, activeIndex: -1, shiftKey: true })).toBe('focus-last');
    expect(resolveTabTrapAction({ itemCount: 3, activeIndex: 0, shiftKey: true })).toBe('focus-last');
    expect(resolveTabTrapAction({ itemCount: 3, activeIndex: 2, shiftKey: false })).toBe('focus-first');
    expect(resolveTabTrapAction({ itemCount: 3, activeIndex: 1, shiftKey: false })).toBe('native');
    expect(resolveTabTrapAction({ itemCount: 3, activeIndex: 1, shiftKey: true })).toBe('native');
    expect(resolveTabTrapAction({ itemCount: 0, activeIndex: -1, shiftKey: false })).toBe('focus-dialog');
  });

  it('collectFocusable 过滤禁用/隐藏/tabindex=-1 与不可见元素', () => {
    const make = (id: string, opts: {
      tabIndex?: number;
      hidden?: boolean;
      hiddenAttr?: boolean;
      disabled?: boolean;
      ariaHidden?: boolean;
      ariaHiddenFalse?: boolean;
      hiddenAncestor?: boolean;
      noRects?: boolean;
    } = {}) => ({
      id,
      tabIndex: opts.tabIndex ?? 0,
      hidden: !!opts.hidden,
      hasAttribute(name: string) {
        if (name === 'hidden') return !!opts.hiddenAttr;
        if (name === 'disabled') return !!opts.disabled;
        if (name === 'aria-hidden') return !!opts.ariaHidden || !!opts.ariaHiddenFalse;
        return false;
      },
      getAttribute(name: string) {
        if (name === 'aria-hidden') {
          if (opts.ariaHidden) return 'true';
          if (opts.ariaHiddenFalse) return 'false';
        }
        return null;
      },
      matches() {
        return false;
      },
      closest() {
        return opts.hiddenAncestor ? ({} as Element) : null;
      },
      getClientRects() {
        return (opts.noRects ? [] : [{}]) as unknown as DOMRectList;
      },
    }) as unknown as HTMLElement;
    const list = [
      make('ok'),
      make('disabled', { disabled: true }),
      make('minus', { tabIndex: -1 }),
      make('hidden-prop', { hidden: true }),
      make('hidden-attr', { hiddenAttr: true }),
      make('aria-hidden', { ariaHidden: true }),
      make('aria-hidden-false', { ariaHiddenFalse: true }),
      make('ancestor', { hiddenAncestor: true }),
      make('no-rects', { noRects: true }),
      make('ok2'),
    ];
    const root = { querySelectorAll: () => list } as unknown as ParentNode;
    expect(collectFocusable(root).map((el) => el.id)).toEqual(['ok', 'aria-hidden-false', 'ok2']);
    expect(collectFocusable(null)).toEqual([]);
  });

  it('Modal 与 SlideDrawer 绑定 aria-describedby 并让 hook 使用共享 helper', () => {
    expect(modal).toContain('aria-describedby={resolvedDescId}');
    expect(modal).toContain('id={resolvedDescId}');
    expect(drawer).toContain('aria-describedby={resolvedDescId}');
    expect(drawer).toContain('id={resolvedDescId}');
    expect(hook).toContain('collectFocusable(');
    expect(hook).toContain('resolveTabTrapAction(');
  });
});

describe('CheckinPage 时间轴分组/键盘/触屏', () => {
  it('nextTimelineIndex 支持左右循环、Home/End', () => {
    expect(nextTimelineIndex(0, 3, 'ArrowLeft')).toBe(2);
    expect(nextTimelineIndex(2, 3, 'ArrowRight')).toBe(0);
    expect(nextTimelineIndex(1, 3, 'ArrowRight')).toBe(2);
    expect(nextTimelineIndex(1, 3, 'ArrowLeft')).toBe(0);
    expect(nextTimelineIndex(2, 3, 'Home')).toBe(0);
    expect(nextTimelineIndex(0, 3, 'End')).toBe(2);
    expect(nextTimelineIndex(0, 3, 'Escape')).toBeNull();
    expect(nextTimelineIndex(0, 0, 'ArrowRight')).toBeNull();
  });

  it('CheckinPage 时间轴支持方向键循环、Escape 关闭与空态', () => {
    expect(checkin).toContain('nextTimelineIndex');
    expect(checkin).toContain('handleTimelineKeyDown');
    expect(checkin).toContain('data-timeline-dot');
    expect(checkin).toContain('ref={timelineRef}');
    expect(checkin).toContain('aria-controls=');
    expect(checkin).toContain("ev.key === 'Escape'");
    expect(checkin).toContain('当前没有可展示的签到时刻');
    expect(checkin).toContain('focusOpenedRef.current');
  });

  it('时间轴触屏目标与 tooltip 不横向溢出', () => {
    expect(checkin).toContain('w-6 h-6');
    expect(checkin).toContain('max-w-[min(12rem,50vw)]');
    expect(checkin).toContain('whitespace-normal');
    expect(checkin).toContain('pct <= 40');
    expect(checkin).toContain('pct >= 60');
    expect(checkin).toContain('role="tooltip"');
  });

  it('审计日志加载失败有内联错误与重试，不伪装成空记录', () => {
    expect(checkin).toContain('logError');
    expect(checkin).toContain('setLogError(');
    expect(checkin).toContain('审计日志加载失败');
    expect(checkin).toMatch(/logError\s*\?/);
  });
});

describe('PoolPage 紧凑表操作', () => {
  it('行操作带账号上下文 aria-label、禁用防重入并声明 aria-busy', () => {
    expect(pool).toContain('aria-label="账号池紧凑表"');
    expect(pool).toContain('aria-label={`签到 ${accountAriaName(a)}`}');
    expect(pool).toContain('aria-label={`删除账号 ${accountAriaName(a)}`}');
    expect(pool).toContain('disabled={!!busyAction}');
    expect(pool).toContain('busyActionRef');
  });

  it('handleAccountAction 有同步 busy 守卫，避免并发操作覆盖', () => {
    expect(pool).toContain('if (busyActionRef.current) return;');
    expect(pool).toContain('busyActionRef.current = key;');
    expect(pool).toContain("busyActionRef.current = '';");
  });

  it('Button 声明 aria-busy', () => {
    expect(button).toContain('aria-busy={loading || undefined}');
  });
});
