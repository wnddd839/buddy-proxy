import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type {
  AccountSummary,
  AccountUsageFetchResult,
  AccountUsageItem,
  CheckinConfigPayload,
  ClientConfigPayload,
  ConcurrencyPayload,
  ModelItem,
  ModelRouteRule,
  ModelRoutesPayload,
  Product,
  ProxiesPayload,
  Site,
  StatusPayload,
  SystemPromptMode,
  SystemPromptOverview,
  TitleRoute,
} from '@/types/api';
import type { InvariantsPayload } from '@/types/invariants';
import { apiRequest } from '@/lib/api';
import {
  annotateModelList,
  extractConcurrencyPayload,
  mergeModelLists,
  parseQuotaFloorResponse,
  summarizeConcurrency,
} from '@/lib/domain';
import { normalizeProduct, normalizeSite } from '@/lib/format';
import {
  applyAccountProfilePatch,
  isAccountProfilePatchSupersededByServer,
  shouldApplyAccountProfilePatch,
  summarizePoolAccountCounts,
  type AccountProfilePatch,
} from '@/lib/profile';
import { useTheme } from '@/hooks/useTheme';
import { useUiScale } from '@/hooks/useUiScale';
import { ToastProvider, useToast } from '@/hooks/useToast';
import { ConfirmProvider } from '@/hooks/useConfirm';
import { ToastViewport } from '@/components/ui/ToastViewport';
import { AppShell, type TabId } from '@/components/layout/AppShell';
import { OverviewPage } from '@/pages/OverviewPage';
import { PoolPage } from '@/pages/PoolPage';
import { CheckinPage } from '@/pages/CheckinPage';
import { ClientPage } from '@/pages/ClientPage';
import { ModelsPage } from '@/pages/ModelsPage';
import { SystemPromptPage } from '@/pages/SystemPromptPage';
import { UsagePage } from '@/pages/UsagePage';
import { InvariantsPage } from '@/pages/InvariantsPage';
import { TokPage } from '@/pages/TokPage';

const CHAPTER_HASHES: Record<TabId, string> = {
  'tab-overview': '#overview',
  'tab-pool': '#accounts',
  'tab-checkin': '#checkin',
  'tab-client': '#client-config',
  'tab-models': '#models',
  'tab-system-prompt': '#system-prompt',
  'tab-usage': '#usage',
  'tab-invariants': '#invariants',
  'tab-tok': '#tok',
};

function resolveHashToTab(hash: string): {
  tab: TabId;
  poolModal: 'oauth' | 'import' | 'strategy' | null;
} {
  if (hash === '#codebuddy') return { tab: 'tab-pool', poolModal: 'oauth' };
  if (hash === '#quota-floor') return { tab: 'tab-pool', poolModal: 'strategy' };
  if (hash === '#tab-checkin') return { tab: 'tab-checkin', poolModal: null };
  const entry = (Object.entries(CHAPTER_HASHES) as Array<[TabId, string]>).find(
    ([, h]) => h === hash,
  );
  return { tab: entry ? entry[0] : 'tab-overview', poolModal: null };
}

function extractModelList(data: unknown): ModelItem[] {
  const arr = Array.isArray(data)
    ? data
    : Array.isArray((data as { models?: unknown })?.models)
      ? (data as { models: unknown[] }).models
      : Array.isArray((data as { data?: unknown })?.data)
        ? (data as { data: unknown[] }).data
        : [];
  return arr.map((m) => (typeof m === 'string' ? { id: m, modelId: m } : (m as ModelItem)));
}

function ConsoleApp() {
  const { theme, isDark, setTheme, toggleDarkMode } = useTheme();
  const { scale: uiScale, setScale: setUiScale } = useUiScale();
  const { showToast } = useToast();

  // SSR 保护：服务端渲染没有 window，首屏路由回退到默认总览，绝不在渲染期抛 ReferenceError。
  const initialRoute = useMemo(
    () => resolveHashToTab(typeof window !== 'undefined' && window.location ? window.location.hash : ''),
    [],
  );
  const [activeTab, setActiveTab] = useState<TabId>(initialRoute.tab);
  const [poolInitialModal, setPoolInitialModal] = useState<
    'oauth' | 'import' | 'strategy' | null
  >(initialRoute.poolModal);
  const [poolInitialFilter, setPoolInitialFilter] = useState<'all' | 'ok' | 'issue' | 'disabled' | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  const [status, setStatus] = useState<StatusPayload | null>(null);
  const [statusError, setStatusError] = useState('');
  const [refreshing, setRefreshing] = useState(false);
  const [switchingSite, setSwitchingSite] = useState(false);
  const [switchingProduct, setSwitchingProduct] = useState(false);

  const [usageByAccount, setUsageByAccount] = useState<Record<string, AccountUsageItem>>({});
  // 画像刷新返回的账号摘要补丁提升到 App 层：侧边栏/Overview/Pool 共用同一份账号视图，
  // 刷新成功后立即全局一致，无需额外请求，也不会出现短暂时序跳变。
  const [accountProfilePatches, setAccountProfilePatches] = useState<
    Record<string, AccountProfilePatch>
  >({});
  const [concurrencyRaw, setConcurrencyRaw] = useState<ConcurrencyPayload | null>(null);
  const [concurrencyError, setConcurrencyError] = useState('');
  const concurrencySeqRef = useRef(0);
  const [egressState, setEgressState] = useState<ProxiesPayload>({
    candidates: [],
    used: [],
    direct: 0,
    total: 0,
  });

  const [clientConfig, setClientConfig] = useState<ClientConfigPayload | null>(null);
  const [checkinConfig, setCheckinConfig] = useState<CheckinConfigPayload | null>(null);
  const [checkinLoadError, setCheckinLoadError] = useState('');

  // null = 尚未成功加载过任何编目；首屏跟随 status 返回的真实站点，
  // 不再在拿到 status 前硬编码 domestic 去拉错站点的模型。
  const [modelsScope, setModelsScope] = useState<'domestic' | 'global' | 'both' | null>(null);
  const [modelsList, setModelsList] = useState<ModelItem[]>([]);
  const [modelsRaw, setModelsRaw] = useState('[]');
  const [modelsError, setModelsError] = useState('');
  const [modelsLoading, setModelsLoading] = useState(true);
  const [modelsRequestedScope, setModelsRequestedScope] = useState<
    'domestic' | 'global' | 'both' | null
  >(null);

  const [routesPayload, setRoutesPayload] = useState<ModelRoutesPayload | null>(null);
  const [routesError, setRoutesError] = useState('');

  const [quotaFloorSaved, setQuotaFloorSaved] = useState<number | null>(null);
  const [quotaFloorLoading, setQuotaFloorLoading] = useState(true);
  const [quotaFloorLoadError, setQuotaFloorLoadError] = useState('');
  // null = 未知（配置接口尚未返回或失败）。绝不能默认 auto：
  // 那会在接口挂掉时把顶栏/模式卡伪装成「auto 当前生效」，而线上可能是 strip。
  const [spMode, setSpMode] = useState<SystemPromptMode | null>(null);

  // 静默失效命中数：概览首屏与导航徽标都要能直接看到。旧面板把它摆在
  // 首屏，移植后只剩一个入口 —— 等于让「静默失效」本身静默了。
  // null = 未知（加载中或接口失败），绝不伪装成 0。
  const [invariantHits, setInvariantHits] = useState<number | null>(null);
  const [invariantEnabled, setInvariantEnabled] = useState<boolean | null>(null);
  // 证据丢失（队列丢弃 / 写盘失败）与过期标记：命中数 0 不能掩盖这两种状态。
  const [invariantDropped, setInvariantDropped] = useState(0);
  const [invariantWriteErrors, setInvariantWriteErrors] = useState(0);
  const [invariantStale, setInvariantStale] = useState(false);

  const statusSeqRef = useRef(0);
  const usageKickRef = useRef(false);
  // 每个账号独立的余额请求序号：旧响应/旧错误不得覆盖后发请求的结果。
  const usageSeqRef = useRef<Record<string, number>>({});
  const activeSiteRef = useRef<Site | null>(null);
  const switchingBusyRef = useRef(false);
  const modelsSeqRef = useRef(0);
  const invariantSeqRef = useRef(0);
  const quotaFloorSeqRef = useRef(0);

  const uiRevision = useMemo(() => {
    if (typeof document === 'undefined') return '';
    const meta = document.querySelector('meta[name="cbp-ui-revision"]');
    return meta?.getAttribute('content') || '';
  }, []);

  const refreshInvariants = useCallback(async () => {
    const seq = ++invariantSeqRef.current;
    try {
      // limit=20 与体检页一致：命中数取 max(Σcounts, 列表条数)，
      // 避免「24h 累计 200 次但页面只拉 20 条」时主数字被压成 20。
      const data = await apiRequest<InvariantsPayload>('/direct-admin/api/invariants?limit=20');
      if (seq !== invariantSeqRef.current) return;
      setInvariantEnabled(data.enabled !== false);
      setInvariantStale(false);
      if (data.enabled === false) {
        setInvariantHits(null);
        setInvariantDropped(0);
        setInvariantWriteErrors(0);
        return;
      }
      const counts = data.counts || {};
      const countsTotal = Object.values(counts).reduce<number>(
        (sum, n) => sum + (Number(n) || 0),
        0,
      );
      setInvariantHits(Math.max(countsTotal, (data.findings || []).length));
      // 丢弃 / 写盘失败意味着「命中数不可信」，必须和命中数一起展示；
      // 否则空 counts 会被渲染成「无命中」，恰好掩盖了证据丢失。
      setInvariantDropped(Number(data.dropped) || 0);
      setInvariantWriteErrors(Number(data.writeErrors) || 0);
    } catch {
      if (seq !== invariantSeqRef.current) return;
      // 失败不伪装成 0，也不把旧值当成最新：保留旧值但标为已过期。
      setInvariantStale(true);
    }
  }, []);

  useEffect(() => {
    refreshInvariants().catch(() => {});
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'hidden') return;
      refreshInvariants().catch(() => {});
    }, 60_000);
    return () => window.clearInterval(timer);
  }, [refreshInvariants, refreshTick]);

  const selectTab = useCallback((tab: TabId, pushHash = true) => {
    setActiveTab(tab);
    const targetHash = CHAPTER_HASHES[tab];
    if (pushHash && typeof window !== 'undefined' && window.location.hash !== targetHash) {
      window.history.pushState(null, '', targetHash);
    }
  }, []);

  useEffect(() => {
    const onHash = () => {
      const resolved = resolveHashToTab(window.location.hash);
      setActiveTab(resolved.tab);
      if (resolved.poolModal) setPoolInitialModal(resolved.poolModal);
    };
    window.addEventListener('hashchange', onHash);
    window.addEventListener('popstate', onHash);
    return () => {
      window.removeEventListener('hashchange', onHash);
      window.removeEventListener('popstate', onHash);
    };
  }, []);

  const refreshConcurrency = useCallback(async () => {
    const seq = ++concurrencySeqRef.current;
    try {
      const data = await apiRequest<{ concurrency?: ConcurrencyPayload } & ConcurrencyPayload>(
        '/direct-admin/api/concurrency',
      );
      if (seq !== concurrencySeqRef.current) return;
      const payload = extractConcurrencyPayload(data);
      if (!payload) throw new Error('并发接口响应缺少 concurrency 数据');
      setConcurrencyRaw(payload);
      setConcurrencyError('');
    } catch (e: unknown) {
      // 并发快照失败不影响主状态页，但必须留痕：界面要显示「未知/上次快照」，
      // 不能把缺失数据伪装成 0 在途。
      if (seq !== concurrencySeqRef.current) return;
      setConcurrencyError(e instanceof Error ? e.message : String(e));
    }
  }, []);

  const refreshQuotaFloor = useCallback(async () => {
    const seq = ++quotaFloorSeqRef.current;
    setQuotaFloorLoading(true);
    setQuotaFloorLoadError('');
    try {
      const data = await apiRequest<{ quotaFloor?: number }>('/direct-admin/api/quota-floor');
      if (seq !== quotaFloorSeqRef.current) return;
      const parsed = parseQuotaFloorResponse(data);
      setQuotaFloorSaved(parsed);
    } catch (e: unknown) {
      if (seq !== quotaFloorSeqRef.current) return;
      // 失败时保留 null（未知）；绝不默认成 0，0 的前端语义是「已加载且未启用」。
      setQuotaFloorLoadError(e instanceof Error ? e.message : String(e));
    } finally {
      if (seq === quotaFloorSeqRef.current) setQuotaFloorLoading(false);
    }
  }, []);

  const refreshEgress = useCallback(async () => {
    try {
      const data = await apiRequest<ProxiesPayload>('/direct-admin/api/codebuddy/proxies');
      setEgressState({
        candidates: data.candidates || [],
        used: data.used || [],
        direct: data.direct || 0,
        total: data.total || 0,
      });
    } catch {
      // 出口池为附加信息，失败不打断主流程
    }
  }, []);

  const fetchAccountUsage = useCallback(
    async (accountId: string, silent = false): Promise<AccountUsageFetchResult> => {
      const seq = (usageSeqRef.current[accountId] || 0) + 1;
      usageSeqRef.current[accountId] = seq;
      const isLatest = () => usageSeqRef.current[accountId] === seq;
      try {
        const result = await apiRequest<AccountUsageItem>(
          `/direct-admin/api/codebuddy/accounts/${encodeURIComponent(accountId)}/usage`,
        );
        if (!isLatest()) return { ok: false, superseded: true };
        setUsageByAccount((prev) => ({ ...prev, [accountId]: result }));
        if (!silent) {
          const credits = result.credits || {};
          showToast(credits.display || credits.label || '余额已更新', 'success');
        }
        return { ok: true };
      } catch (e: unknown) {
        if (!isLatest()) return { ok: false, superseded: true };
        const msg = e instanceof Error ? e.message : String(e);
        setUsageByAccount((prev) => ({
          ...prev,
          [accountId]: { accountId, error: msg },
        }));
        // 错误文案由调用方按企业/个人场景展示（Modal 与企业积分按钮），避免重复 toast。
        return { ok: false, error: msg };
      }
    },
    [showToast],
  );

  const applyStatusPayload = useCallback(
    (data: StatusPayload) => {
      setStatus(data);
      setStatusError('');
      const site = normalizeSite(data.poolSite || data.config?.poolSite || data.config?.site || 'global');
      activeSiteRef.current = site;
      if (data.concurrency) {
        setConcurrencyRaw((prev) => prev || data.concurrency || null);
      }
      if (Array.isArray(data.accountUsages)) {
        setUsageByAccount((prev) => {
          const next = { ...prev };
          for (const item of data.accountUsages || []) {
            if (item?.accountId) next[item.accountId] = item;
          }
          return next;
        });
      }
      const primary = data.accounts?.primary || data.accounts?.accounts?.[0] || null;
      if (primary?.id && primary.hasCredentials && !usageKickRef.current) {
        usageKickRef.current = true;
        fetchAccountUsage(primary.id, true).catch(() => {});
      }
    },
    [fetchAccountUsage],
  );

  const refreshStatus = useCallback(
    async (fresh = false): Promise<StatusPayload | null> => {
      const seq = ++statusSeqRef.current;
      if (fresh) setRefreshing(true);
      try {
        const data = await apiRequest<StatusPayload>(
          '/direct-admin/api/status' + (fresh ? '?fresh=1' : ''),
        );
        // 切换站点/产品的 POST 在途时，旧的 GET /status 快照不代表切换后的状态，直接丢弃。
        if (seq !== statusSeqRef.current || switchingBusyRef.current) return null;
        applyStatusPayload(data);
        setRefreshTick((t) => t + 1);
        if (fresh && data.creditsRefreshed) {
          showToast('额度已从上游刷新', 'success');
        }
        refreshConcurrency();
        refreshEgress();
        return data;
      } catch (e: unknown) {
        if (seq !== statusSeqRef.current || switchingBusyRef.current) return null;
        const msg = e instanceof Error ? e.message : String(e);
        setStatusError(msg);
        if (fresh) showToast(`刷新失败：${msg}`, 'error');
        return null;
      } finally {
        if (fresh) setRefreshing(false);
      }
    },
    [applyStatusPayload, refreshConcurrency, refreshEgress, showToast],
  );

  // 单次余额查询后只需要更新账号/额度快照：不再顺带拉并发、出口池、静默体检
  // （这些数据与单账号余额无关，之前一次点击会放大成 5 个请求）。
  const refreshStatusAfterUsage = useCallback(async () => {
    const seq = ++statusSeqRef.current;
    try {
      const data = await apiRequest<StatusPayload>('/direct-admin/api/status');
      if (seq !== statusSeqRef.current || switchingBusyRef.current) return null;
      applyStatusPayload(data);
      return data;
    } catch {
      // 余额查询本身已成功；状态补拉失败不弹错，保留已写入的 usage 快照，等待下轮轮询/手动刷新。
      return null;
    }
  }, [applyStatusPayload]);

  const refreshModels = useCallback(async (scope?: 'domestic' | 'global' | 'both') => {
    const target = scope || activeSiteRef.current || 'global';
    const seq = ++modelsSeqRef.current;
    setModelsLoading(true);
    setModelsRequestedScope(target);
    // 重试期间先清掉旧的失败提示，让界面进入「加载中」而不是一直挂着上次错误。
    setModelsError('');
    try {
      if (target === 'both') {
        const [dom, glob] = await Promise.all([
          apiRequest('/direct-admin/api/codebuddy/models?fresh=1&site=domestic').catch((e: unknown) => ({
            error: e instanceof Error ? e.message : String(e),
          })),
          apiRequest('/direct-admin/api/codebuddy/models?fresh=1&site=global').catch((e: unknown) => ({
            error: e instanceof Error ? e.message : String(e),
          })),
        ]);
        // 单站失败时不能把「两站合并」显示成只剩一站 —— 那看起来像另一站
        // 真的没有模型。整次作废、保留上一份编目，并把错误抛给界面。
        const failures = [
          (dom as { error?: string }).error ? `国内站：${(dom as { error?: string }).error}` : '',
          (glob as { error?: string }).error ? `国际站：${(glob as { error?: string }).error}` : '',
        ].filter(Boolean);
        if (failures.length) throw new Error(failures.join('；'));
        if (seq !== modelsSeqRef.current) return;
        const merged = mergeModelLists(dom, glob);
        setModelsRaw(JSON.stringify({ domestic: dom, global: glob }, null, 2));
        setModelsList(merged);
      } else {
        const data = await apiRequest(
          `/direct-admin/api/codebuddy/models?fresh=1&site=${encodeURIComponent(target)}`,
        );
        if (seq !== modelsSeqRef.current) return;
        setModelsRaw(JSON.stringify(data, null, 2));
        setModelsList(annotateModelList(extractModelList(data), target));
      }
      // 范围标签跟着「真的拉到了哪一份」走。先切标签会让界面在失败时
      // 显示「国际站」却挂着国内站的列表。
      setModelsScope(target);
      setModelsError('');
    } catch (e: unknown) {
      // 旧请求的失败不得覆盖更新请求的结果/错误。
      if (seq !== modelsSeqRef.current) return;
      setModelsError(e instanceof Error ? e.message : String(e));
      throw e;
    } finally {
      if (seq === modelsSeqRef.current) setModelsLoading(false);
    }
  }, []);

  const refreshClientConfig = useCallback(async () => {
    const data = await apiRequest<ClientConfigPayload>('/direct-admin/api/client-config');
    setClientConfig(data);
    return data;
  }, []);

  // 初始化并行拉取各模块配置
  useEffect(() => {
    refreshStatus(false)
      .then((initialStatus) => {
        // 用户已经手动拉过模型编目时不再用首屏站点覆盖它。
        if (modelsSeqRef.current !== 0) return;
        const initialSite = normalizeSite(
          initialStatus?.poolSite ||
            initialStatus?.config?.poolSite ||
            initialStatus?.config?.site ||
            'global',
        );
        refreshModels(initialSite).catch(() => {});
      })
      .catch(() => {});
    refreshClientConfig().catch((e) =>
      showToast(e instanceof Error ? e.message : String(e), 'error'),
    );
    apiRequest<CheckinConfigPayload>('/direct-admin/api/checkin-config')
      .then((d) => {
        setCheckinConfig(d);
        setCheckinLoadError('');
      })
      .catch((e: unknown) => setCheckinLoadError(e instanceof Error ? e.message : String(e)));
    apiRequest<ModelRoutesPayload>('/direct-admin/api/model-routes')
      .then((d) => {
        setRoutesPayload(d);
        setRoutesError('');
      })
      .catch((e: unknown) => setRoutesError(e instanceof Error ? e.message : String(e)));
    refreshConcurrency();
    refreshQuotaFloor();
    apiRequest<SystemPromptOverview>('/direct-admin/api/system-prompt')
      .then((d) => {
        if (d.mode) setSpMode(d.mode);
      })
      .catch(() => {});
  }, []);

  // 15 秒常规轮询（严禁传 fresh=true）
  useEffect(() => {
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'hidden') return;
      refreshStatus(false);
    }, 15_000);
    return () => window.clearInterval(timer);
  }, [refreshStatus]);

  const handleSwitchSite = async (site: Site) => {
    if (switchingBusyRef.current) return;
    switchingBusyRef.current = true;
    setSwitchingSite(true);
    try {
      const data = await apiRequest<StatusPayload>('/direct-admin/api/pool-site', {
        method: 'POST',
        body: JSON.stringify({ site }),
      });
      // 先作废切换前发出的 status 轮询/刷新，避免旧响应晚到把站点改回去。
      statusSeqRef.current += 1;
      applyStatusPayload(data);
      setRefreshTick((t) => t + 1);
      if (data.note) showToast(data.note);
      refreshModels(site).catch((e: unknown) =>
        showToast(`站点已切换，但模型编目拉取失败：${e instanceof Error ? e.message : String(e)}`, 'error'),
      );
    } catch (e: unknown) {
      showToast(e instanceof Error ? e.message : String(e), 'error');
    } finally {
      switchingBusyRef.current = false;
      setSwitchingSite(false);
    }
  };

  const handleSwitchProduct = async (product: Product) => {
    if (switchingBusyRef.current) return;
    switchingBusyRef.current = true;
    setSwitchingProduct(true);
    try {
      const data = await apiRequest<StatusPayload>('/direct-admin/api/pool-product', {
        method: 'POST',
        body: JSON.stringify({ product }),
      });
      // 同站点切换：先作废在途的旧 status 响应。
      statusSeqRef.current += 1;
      applyStatusPayload(data);
      setRefreshTick((t) => t + 1);
      if (data.note) showToast(data.note);
      refreshModels(activeSiteRef.current || 'global').catch((e: unknown) =>
        showToast(`产品已切换，但模型编目拉取失败：${e instanceof Error ? e.message : String(e)}`, 'error'),
      );
    } catch (e: unknown) {
      showToast(e instanceof Error ? e.message : String(e), 'error');
    } finally {
      switchingBusyRef.current = false;
      setSwitchingProduct(false);
    }
  };

  // 派生全局顶部展示态
  const poolSite = normalizeSite(
    status?.poolSite || status?.config?.poolSite || status?.config?.site || 'global',
  );
  const poolProduct = normalizeProduct(
    status?.poolProduct || status?.product || status?.config?.poolProduct || status?.config?.product || 'codebuddy',
  );
  const concurrency = useMemo(() => summarizeConcurrency(concurrencyRaw), [concurrencyRaw]);
  const allAccounts = status?.accounts?.accounts || [];
  const accountIdsKey = useMemo(() => allAccounts.map((a) => a.id).sort().join('|'), [allAccounts]);

  const effectiveAccounts = useMemo(
    () => allAccounts.map((a) => applyAccountProfilePatch(a, accountProfilePatches[a.id])),
    [allAccounts, accountProfilePatches],
  );
  const effectiveStatus = useMemo<StatusPayload | null>(() => {
    if (!status || !status.accounts) return status;
    const primary = status.accounts.primary;
    return {
      ...status,
      accounts: {
        ...status.accounts,
        accounts: effectiveAccounts,
        primary: primary
          ? applyAccountProfilePatch(primary, accountProfilePatches[primary.id])
          : primary,
      },
    };
  }, [status, effectiveAccounts, accountProfilePatches]);

  const handleAccountProfileUpdated = useCallback(
    (updated: AccountSummary, patch: AccountProfilePatch) => {
      setAccountProfilePatches((prev) => ({
        ...prev,
        [updated.id]: { ...(prev[updated.id] || {}), ...patch },
      }));
    },
    [],
  );

  // 对账：服务端快照已追平（updatedAt >= 补丁时间）或账号已消失时清理补丁，避免旧补丁永久滞留。
  useEffect(() => {
    const liveAccounts = status?.accounts?.accounts || [];
    setAccountProfilePatches((prev) => {
      const entries = Object.entries(prev);
      if (!entries.length) return prev;
      let changed = false;
      const next = { ...prev };
      for (const [id, patch] of entries) {
        const live = liveAccounts.find((a) => a.id === id);
        if (
          !live ||
          isAccountProfilePatchSupersededByServer(live, patch) ||
          !shouldApplyAccountProfilePatch(live, patch)
        ) {
          delete next[id];
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [status, accountProfilePatches]);

  // 账号新增/导入后，后端会自动给国内账号写入默认启用的签到规则；账号集合变化时
  // 重新拉一次签到配置，让签到页拿到最新规则（不显示虚假的「未保存」状态）。
  useEffect(() => {
    apiRequest<CheckinConfigPayload>('/direct-admin/api/checkin-config')
      .then((d) => {
        setCheckinConfig(d);
        setCheckinLoadError('');
      })
      .catch((e: unknown) => setCheckinLoadError(e instanceof Error ? e.message : String(e)));
  }, [accountIdsKey]);

  const { healthOk, healthText, healthTitle } = useMemo(() => {
    if (statusError) {
      return { healthOk: false, healthText: '无法连接', healthTitle: statusError };
    }
    if (!status) {
      return { healthOk: true, healthText: '检查中', healthTitle: '正在获取网关状态' };
    }
    const loggedIn = !!status.accounts?.loggedIn;
    const up = status.upstream || {};
    let ok = !!status.ok;
    let text = ok ? (loggedIn ? '服务正常' : '服务正常 · 号池未登录') : '状态异常';
    if (up.probed && up.ok === false) {
      ok = false;
      text = '上游不可达';
    } else if (up.probed && up.ok) {
      text = '服务正常 · 上游可达';
    }
    return { healthOk: ok, healthText: text, healthTitle: up.message || text };
  }, [status, statusError]);

  const siteAccounts = useMemo(
    () => effectiveAccounts.filter((a) => normalizeSite(a.site) === poolSite),
    [effectiveAccounts, poolSite],
  );

  // 侧边栏「需要关注」角标计数：必须与 PoolPage / Overview 使用同一套口径
  // （企业账号忽略消费者配额、企业积分不判坏、身份漂移计入问题账号）。
  const attentionCount = useMemo(
    () => summarizePoolAccountCounts(siteAccounts, usageByAccount).issue,
    [siteAccounts, usageByAccount],
  );

  const siteAccountsCount = siteAccounts.length;
  const siteEnabledCount = siteAccounts.filter((a) => a.enabled).length;
  const version = status?.version || status?.build?.version || 'dev';

  return (
    <>
      <AppShell
        activeTab={activeTab}
        onSelectTab={(t) => selectTab(t, true)}
        healthOk={healthOk}
        healthText={healthText}
        healthTitle={healthTitle}
        transport={status?.transport || 'protocol_direct'}
        poolSite={poolSite}
        poolProduct={poolProduct}
        onSwitchSite={handleSwitchSite}
        onSwitchProduct={handleSwitchProduct}
        switchingSite={switchingSite}
        switchingProduct={switchingProduct}
        onRefreshStatus={() => {
          void refreshStatus(true);
        }}
        refreshing={refreshing}
        attentionCount={attentionCount}
        invariantHits={invariantHits}
        invariantEnabled={invariantEnabled}
        invariantDropped={invariantDropped}
        invariantWriteErrors={invariantWriteErrors}
        invariantStale={invariantStale}
        poolCountLabel={siteAccountsCount ? `${siteEnabledCount}/${siteAccountsCount}` : ''}
        checkinAutoEnabled={!!checkinConfig?.auto}
        spMode={spMode}
        version={version}
        uiRevision={uiRevision}
        theme={theme}
        isDark={isDark}
        onSetTheme={setTheme}
        onToggleDark={toggleDarkMode}
        uiScale={uiScale}
        onSetUiScale={setUiScale}
      >
        {activeTab === 'tab-overview' && (
          <OverviewPage
            active={activeTab === 'tab-overview'}
            refreshTick={refreshTick}
            status={effectiveStatus}
            activeSite={poolSite}
            usageByAccount={usageByAccount}
            concurrency={concurrency}
            invariantHits={invariantHits}
            invariantEnabled={invariantEnabled}
            invariantDropped={invariantDropped}
            invariantWriteErrors={invariantWriteErrors}
            invariantStale={invariantStale}
            onNavigate={(t) => selectTab(t, true)}
            onNavigatePoolIssues={() => {
              setPoolInitialFilter('issue');
              selectTab('tab-pool', true);
            }}
          />
        )}

        {activeTab === 'tab-pool' && (
          <PoolPage
            status={effectiveStatus}
            accountProfilePatches={accountProfilePatches}
            profilePatchesApplied
            onAccountProfileUpdated={handleAccountProfileUpdated}
            activeSite={poolSite}
            usageByAccount={usageByAccount}
            concurrency={concurrency}
            concurrencyError={concurrencyError}
            onRetryConcurrency={refreshConcurrency}
            models={modelsList}
            quotaFloorSaved={quotaFloorSaved}
            quotaFloorLoading={quotaFloorLoading}
            quotaFloorLoadError={quotaFloorLoadError}
            onRetryQuotaFloor={refreshQuotaFloor}
            onQuotaFloorSavedChange={(v) => {
              setQuotaFloorSaved(v);
              setQuotaFloorLoadError('');
            }}
            egressState={egressState}
            onRefreshEgress={refreshEgress}
            onRefreshStatus={async (fresh) => {
              await refreshStatus(fresh);
            }}
            onFetchAccountUsage={async (id, silent) => {
              const result = await fetchAccountUsage(id, silent);
              if (result.ok && !result.superseded) await refreshStatusAfterUsage();
              return result;
            }}
            onNavigate={(t) => selectTab(t, true)}
            onSwitchSite={handleSwitchSite}
            initialModal={poolInitialModal}
            onClearInitialModal={() => setPoolInitialModal(null)}
            initialFilter={poolInitialFilter}
            onClearInitialFilter={() => setPoolInitialFilter(null)}
          />
        )}

        {activeTab === 'tab-checkin' && (
          <CheckinPage
            accounts={effectiveAccounts}
            config={checkinConfig}
            loadError={checkinLoadError}
            onConfigSaved={(next) => setCheckinConfig(next)}
            onRefreshStatus={async () => {
              await refreshStatus(false);
            }}
          />
        )}

        {activeTab === 'tab-client' && (
          <ClientPage
            config={clientConfig}
            accounts={effectiveAccounts}
            onRefresh={refreshClientConfig}
            onConfigUpdated={(next) => setClientConfig(next)}
          />
        )}

        {activeTab === 'tab-models' && (
          <ModelsPage
            accounts={effectiveAccounts}
            quotaFloorSaved={quotaFloorSaved || 0}
            models={modelsList}
            modelsRaw={modelsRaw}
            modelsError={modelsError}
            modelsScope={modelsScope}
            modelsLoading={modelsLoading}
            modelsRequestedScope={modelsRequestedScope}
            onRefreshModels={refreshModels}
            routesPayload={routesPayload}
            routesError={routesError}
            onRoutesSaved={(nextRules: ModelRouteRule[], nextTitleRoute?: TitleRoute) =>
              setRoutesPayload((prev) =>
                prev
                  ? {
                      ...prev,
                      rules: nextRules,
                      ...(nextTitleRoute ? { titleRoute: nextTitleRoute } : {}),
                    }
                  : prev,
              )
            }
          />
        )}

        {activeTab === 'tab-system-prompt' && (
          <SystemPromptPage
            active={activeTab === 'tab-system-prompt'}
            onModeSynced={setSpMode}
          />
        )}

        {activeTab === 'tab-usage' && <UsagePage active={activeTab === 'tab-usage'} />}

        {activeTab === 'tab-invariants' && (
          <InvariantsPage active={activeTab === 'tab-invariants'} />
        )}

        {activeTab === 'tab-tok' && <TokPage active={activeTab === 'tab-tok'} />}
      </AppShell>

      <ToastViewport />
    </>
  );
}

export default function App() {
  return (
    <ToastProvider>
      <ConfirmProvider>
        <ConsoleApp />
      </ConfirmProvider>
    </ToastProvider>
  );
}
