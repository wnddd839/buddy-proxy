import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import {
  AlertTriangle,
  Building2,
  CreditCard,
  IdCard,
  Info,
  Mail,
  RefreshCw,
  Shield,
  Smartphone,
} from 'lucide-react';
import type {
  AccountProfile,
  AccountProfileResponse,
  AccountSummary,
  AccountUsageFetchResult,
  AccountUsageItem,
} from '@/types/api';
import { computeExpirySummary } from '@/lib/domain';
import { formatTime, productLabel, siteLabel } from '@/lib/format';
import {
  accountTypeLabel,
  accountTypeTone,
  booleanText,
  buildProfileIdentities,
  currentOneIdLabel,
  deployStatusLabel,
  ENTERPRISE_CREDITS_NOTE,
  ENTERPRISE_CREDITS_FALLBACK,
  ENTERPRISE_CREDITS_TITLE,
  enterpriseUsageStatus,
  extractAccountFromProfileResponse,
  formatProfileTime,
  hasIdentityDrift,
  isEnterpriseProfileAccount,
  isProfileRefreshStale,
  identityMismatchAccountUpdate,
  identityDriftFieldText,
  identityDriftTitle,
  isEnterpriseUsage,
  loginMethodLabel,
  mergeAccountProfileUpdate,
  mergeProfileDerivedEnterpriseFields,
  maskedText,
  parseProfileResponse,
  PROFILE_PRIVACY_NOTE,
  PROFILE_REFRESH_STALE_NOTICE,
  profileAccountTypeKey,
  profileAvatarInitial,
  profileHasAvatar,
  profileDisplayName,
  profileUsageStatus,
  resolveCreditAmounts,
  wecomStatusLabel,
} from '@/lib/profile';
import { ApiRequestError, apiRequest } from '@/lib/api';
import { useToast } from '@/hooks/useToast';
import { Button } from '@/components/ui/Button';
import { Modal } from '@/components/ui/Modal';
import { StatusBadge } from '@/components/ui/StatusBadge';

interface AccountProfileModalProps {
  account: AccountSummary | null;
  product?: string;
  usage?: AccountUsageItem | null;
  onFetchAccountUsage: (
    accountId: string,
    silent?: boolean,
  ) => Promise<AccountUsageFetchResult | void> | void;
  /** 刷新资料成功拿到更新后的账号摘要（身份漂移清除/更新、hasAvatar 等）。 */
  onAccountUpdated?: (account: AccountSummary) => void;
  onClose: () => void;
}

// 后端 stale/updated:false 时的固定中文提示（不直接展示上游 warning 原文）。
const PROFILE_STALE_NOTICE_FALLBACK = '已有更新缓存，本次刷新已跳过';

/**
 * 头像：不再加载外部图片（原头像 URL 去 query 后实测 403），
 * 统一回退显示名首字母；hasAvatar 仅用于标注上游头像是否存在。
 * aria-label 对超长名字截断，避免 10k 字符全名进入可访问性树。
 */
export function profileAvatarAriaLabel(name: string, hasAvatar?: boolean): string {
  const raw = String(name ?? '').trim() || '未命名用户';
  const chars = Array.from(raw);
  const shortName = chars.length > 40 ? `${chars.slice(0, 40).join('')}…` : raw;
  return `${shortName}的头像（回退首字母${hasAvatar ? '，上游有头像但不加载外部图片' : ''}）`;
}

export function ProfileAvatar({ name, hasAvatar }: { name: string; hasAvatar?: boolean }) {
  const initial = profileAvatarInitial(name);
  return (
    <div
      role="img"
      aria-label={profileAvatarAriaLabel(name, hasAvatar)}
      data-has-avatar={hasAvatar ? 'true' : 'false'}
      className="w-14 h-14 rounded-full border border-[var(--border)] bg-[var(--surface-2)] text-[var(--fg-2)] ds-heading text-lg flex items-center justify-center shrink-0 select-none"
    >
      {initial}
    </div>
  );
}

function ProfileSection({
  title,
  icon,
  children,
}: {
  title: string;
  icon?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="ds-surface-2 p-3.5 space-y-2.5 min-w-0">
      <h4 className="text-xs font-medium text-[var(--fg)] m-0 flex items-center gap-1.5">
        {icon}
        <span className="break-words">{title}</span>
      </h4>
      {children}
    </section>
  );
}

function ProfileField({
  label,
  mono = false,
  children,
}: {
  label: string;
  mono?: boolean;
  children: ReactNode;
}) {
  return (
    <div className="min-w-0">
      <dt className="text-[11px] text-[var(--fg-3)]">{label}</dt>
      <dd
        className={`m-0 mt-0.5 text-xs text-[var(--fg)] break-words ${
          mono ? 'ds-mono break-all' : ''
        }`}
      >
        {children}
      </dd>
    </div>
  );
}

function RefreshSkeleton({ refreshing }: { refreshing: boolean }) {
  return (
    <div
      id="profileLoading"
      role="status"
      aria-live="polite"
      aria-busy="true"
      className="space-y-3"
    >
      <div className="animate-pulse space-y-3" aria-hidden="true">
        <div className="ds-surface-2 p-3.5 flex items-start gap-3">
          <div className="w-14 h-14 rounded-full bg-[var(--border)] shrink-0" />
          <div className="flex-1 space-y-2">
            <div className="h-4 w-2/3 rounded bg-[var(--border)]" />
            <div className="h-3 w-1/2 rounded bg-[var(--border)]" />
            <div className="h-3 w-3/4 rounded bg-[var(--border)]" />
          </div>
        </div>
        <div className="ds-surface-2 p-3.5 space-y-2">
          <div className="h-3 w-1/3 rounded bg-[var(--border)]" />
          <div className="h-3 w-full rounded bg-[var(--border)]" />
          <div className="h-3 w-5/6 rounded bg-[var(--border)]" />
        </div>
      </div>
      <p className="text-xs text-[var(--fg-3)] m-0">
        {refreshing ? '正在从 WorkBuddy 拉取用户资料…' : '正在读取用户资料缓存…'}
      </p>
    </div>
  );
}

export function AccountProfileModal({
  account,
  product,
  usage,
  onFetchAccountUsage,
  onAccountUpdated,
  onClose,
}: AccountProfileModalProps) {
  const { showToast } = useToast();
  const accountId = account?.id || '';

  const [profile, setProfile] = useState<AccountProfile | null>(null);
  const [accountOverride, setAccountOverride] = useState<AccountSummary | null>(null);
  const [loading, setLoading] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState('');
  const [errorKind, setErrorKind] = useState<'' | 'load' | 'refresh'>('');
  const [errorTitle, setErrorTitle] = useState('');
  const [notice, setNotice] = useState('');
  const [usageBusy, setUsageBusy] = useState(false);
  const [reloadNonce, setReloadNonce] = useState(0);
  const [settledAccountId, setSettledAccountId] = useState('');

  const profileRef = useRef<AccountProfile | null>(null);
  const epochRef = useRef(0);
  const refreshFlightRef = useRef<{ epoch: number } | null>(null);
  const usageFlightRef = useRef(false);
  const accountRef = useRef<AccountSummary | null>(account);
  accountRef.current = account;
  const onAccountUpdatedRef = useRef<AccountProfileModalProps['onAccountUpdated']>(onAccountUpdated);
  onAccountUpdatedRef.current = onAccountUpdated;

  const refreshProfile = useCallback(
    async (id: string, epoch: number, auto = false) => {
      if (!id) return;
      if (refreshFlightRef.current?.epoch === epoch) return;
      refreshFlightRef.current = { epoch };
      setRefreshing(true);
      setError('');
      setErrorKind('');
      setErrorTitle('');
      setNotice('');
      try {
        const data = await apiRequest<AccountProfileResponse>(
          `/direct-admin/api/codebuddy/accounts/${encodeURIComponent(id)}/profile/refresh`,
          { method: 'POST', body: '{}' },
        );
        if (epoch !== epochRef.current) return;
        const next = parseProfileResponse(data);
        // 后端标记 stale/updated:false：已有更新缓存，本次刷新被跳过。
        // 不得清除漂移、不得写 identityVerifiedAt、不得覆盖 account；仅允许更新展示的 profile 缓存。
        if (isProfileRefreshStale(data)) {
          if (next) {
            profileRef.current = next;
            setProfile(next);
          }
          setNotice(PROFILE_REFRESH_STALE_NOTICE || PROFILE_STALE_NOTICE_FALLBACK);
          setError('');
          setErrorKind('');
          setErrorTitle('');
          showToast(PROFILE_REFRESH_STALE_NOTICE || PROFILE_STALE_NOTICE_FALLBACK, 'default');
          return;
        }
        // 刷新成功：优先用响应中的 account/accounts（含清除后的 identityDrift），
        // 响应未携带时按「刷新成功且身份一致」清除本地漂移标记，绝不因失败清除。
        const currentAccount = accountRef.current;
        const fromResponse = extractAccountFromProfileResponse(data, id);
        const baseAccount = currentAccount && currentAccount.id === id ? currentAccount : null;
        let nextAccount: AccountSummary | null = mergeAccountProfileUpdate(baseAccount, fromResponse);
        if (!nextAccount && currentAccount && currentAccount.id === id) {
          nextAccount = {
            ...currentAccount,
            identityDrift: false,
            identityDriftFields: [],
            identityVerifiedAt: Date.now(),
          };
        }
        if (nextAccount && next) {
          nextAccount = mergeProfileDerivedEnterpriseFields(nextAccount, next);
        }
        if (nextAccount) {
          setAccountOverride(nextAccount);
          onAccountUpdatedRef.current?.(nextAccount);
        }
        if (next) {
          profileRef.current = next;
          setProfile(next);
          setError('');
          setErrorKind('');
          setErrorTitle('');
          setNotice('');
          showToast(auto ? '用户资料已更新' : '用户资料已刷新', 'success');
        } else if (profileRef.current) {
          showToast('WorkBuddy 未返回新的资料，已保留上次缓存', 'default');
        }
      } catch (e: unknown) {
        if (epoch !== epochRef.current) return;
        const msg = e instanceof Error ? e.message : String(e);
        const errorCode =
          e instanceof ApiRequestError
            ? e.code
            : (e as { code?: unknown } | null)?.code;
        const errorData =
          e instanceof ApiRequestError
            ? e.data
            : (e as { data?: unknown } | null)?.data;
        if (errorCode === 'identity_mismatch') {
          // 刷新失败但后端发现身份漂移：本地更新漂移标记并明确提示，不清除原有资料。
          const currentAccount = accountRef.current;
          const baseAccount =
            currentAccount && currentAccount.id === id ? currentAccount : null;
          const nextAccount = identityMismatchAccountUpdate(baseAccount, errorData, id);
          if (nextAccount) {
            setAccountOverride(nextAccount);
            onAccountUpdatedRef.current?.(nextAccount);
          }
          const driftMsg =
            '刷新用户资料失败：账号身份与 WorkBuddy 资料不一致（身份漂移），已暂停该账号自动选号；请重新登录或核对资料。';
          setError(driftMsg);
          setErrorKind('refresh');
          setErrorTitle(msg);
          showToast(driftMsg, 'error');
        } else {
          const friendly =
            errorCode === 'profile_empty'
              ? 'WorkBuddy 未返回有效资料，已保留上次缓存'
              : errorCode === 'refresh_in_progress'
                ? '该账号资料正在刷新，请稍后重试'
                : errorCode === 'no_credentials'
                  ? '该账号缺少可用凭据，请重新登录后再试'
                  : errorCode === 'upstream_http_error' || errorCode === 'upstream_error'
                    ? 'WorkBuddy 资料接口请求失败，请稍后重试'
                    : errorCode === 'invalid_response'
                      ? 'WorkBuddy 返回的资料格式异常，请稍后重试'
                      : '请求失败，请稍后重试';
          setError(`刷新用户资料失败：${friendly}`);
          setErrorKind('refresh');
          // 未净化上游/HTML 原文不直接展示，仅保留在 title 供排障。
          setErrorTitle(msg);
          showToast(`刷新用户资料失败：${friendly}`, 'error');
        }
      } finally {
        if (refreshFlightRef.current?.epoch === epoch) refreshFlightRef.current = null;
        if (epoch === epochRef.current) setRefreshing(false);
      }
    },
    [showToast],
  );

  // 打开时先 GET 后端安全缓存；无缓存（profile:null）自动 POST refresh；切账号/关闭作废旧请求。
  useEffect(() => {
    if (!accountId) {
      epochRef.current += 1;
      profileRef.current = null;
      refreshFlightRef.current = null;
      setProfile(null);
      setAccountOverride(null);
      setSettledAccountId('');
      setLoading(false);
      setRefreshing(false);
      setError('');
      setErrorKind('');
      setErrorTitle('');
      setNotice('');
      setUsageBusy(false);
      return;
    }
    const epoch = ++epochRef.current;
    profileRef.current = null;
    refreshFlightRef.current = null;
    usageFlightRef.current = false;
    setProfile(null);
    setAccountOverride(null);
    setSettledAccountId('');
    setLoading(true);
    setRefreshing(false);
    setError('');
    setErrorKind('');
    setErrorTitle('');
    setNotice('');
    setUsageBusy(false);
    let cancelled = false;
    (async () => {
      try {
        const data = await apiRequest<AccountProfileResponse>(
          `/direct-admin/api/codebuddy/accounts/${encodeURIComponent(accountId)}/profile`,
        );
        if (cancelled || epoch !== epochRef.current) return;
        const cached = parseProfileResponse(data);
        if (cached) {
          profileRef.current = cached;
          setProfile(cached);
          setLoading(false);
          setSettledAccountId(accountId);
          return;
        }
        setLoading(false);
        setSettledAccountId(accountId);
        await refreshProfile(accountId, epoch, true);
      } catch (e: unknown) {
        if (cancelled || epoch !== epochRef.current) return;
        const msg = e instanceof Error ? e.message : String(e);
        const errorCode =
          e instanceof ApiRequestError ? e.code : (e as { code?: unknown } | null)?.code;
        const friendly =
          errorCode === 'profile_empty'
            ? 'WorkBuddy 未返回有效资料'
            : errorCode === 'no_credentials'
              ? '该账号缺少可用凭据，请重新登录后再试'
              : '请求失败，请稍后重试';
        setLoading(false);
        setSettledAccountId(accountId);
        setError(`读取用户画像缓存失败：${friendly}`);
        setErrorTitle(msg);
        setErrorKind('load');
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [accountId, reloadNonce, refreshProfile]);

  const handleRetry = () => {
    if (!accountId) return;
    if (!profileRef.current && errorKind === 'load') {
      setReloadNonce((n) => n + 1);
      return;
    }
    void refreshProfile(accountId, epochRef.current, false);
  };

  const handleFetchUsage = async () => {
    if (!accountId || usageFlightRef.current) return;
    const requestAccountId = accountId;
    const requestEpoch = epochRef.current;
    usageFlightRef.current = true;
    setUsageBusy(true);
    try {
      const result = await onFetchAccountUsage(requestAccountId, false);
      if (
        requestEpoch !== epochRef.current ||
        requestAccountId !== (accountRef.current?.id || '')
      ) {
        return;
      }
      if (result && result.ok === false) {
        if (result.superseded) return;
        const reason = result.error || '未知错误';
        const enterpriseNow = isEnterpriseProfileAccount(accountRef.current, profileRef.current);
        showToast(
          enterpriseNow ? `企业积分查询失败：${reason}` : `余额查询失败：${reason}`,
          'error',
        );
      }
    } catch (e: unknown) {
      if (
        requestEpoch !== epochRef.current ||
        requestAccountId !== (accountRef.current?.id || '')
      ) {
        return;
      }
      const reason = e instanceof Error ? e.message : String(e);
      const enterpriseNow = isEnterpriseProfileAccount(accountRef.current, profileRef.current);
      showToast(
        enterpriseNow ? `企业积分查询失败：${reason}` : `余额查询失败：${reason}`,
        'error',
      );
    } finally {
      if (
        requestEpoch === epochRef.current &&
        requestAccountId === (accountRef.current?.id || '')
      ) {
        usageFlightRef.current = false;
        setUsageBusy(false);
      }
    }
  };

  const liveAccount = account && account.id === accountId ? account : null;
  const overrideFresh =
    !!accountOverride &&
    accountOverride.id === accountId &&
    (!liveAccount || (accountOverride.updatedAt ?? 0) >= (liveAccount.updatedAt ?? 0));
  const activeAccount = overrideFresh ? accountOverride : liveAccount;
  const enterprise = isEnterpriseProfileAccount(activeAccount, profile);
  const displayName = profileDisplayName(
    profile,
    activeAccount?.label,
    activeAccount?.userNickname || activeAccount?.userName || activeAccount?.userId,
  );
  const typeKey = profileAccountTypeKey(profile) || profileAccountTypeKey(activeAccount);
  const identities = useMemo(() => buildProfileIdentities(profile), [profile]);
  const drift = useMemo(() => hasIdentityDrift(activeAccount), [activeAccount]);
  const driftFieldsText = useMemo(() => identityDriftFieldText(activeAccount), [activeAccount]);
  const usageState = enterprise ? enterpriseUsageStatus(usage) : profileUsageStatus(usage);
  const enterpriseCredits = enterprise && isEnterpriseUsage(usage) ? usage?.credits : null;
  const enterpriseCreditView = enterpriseCredits ? resolveCreditAmounts(enterpriseCredits) : null;
  const consumerCreditView = usage?.credits ? resolveCreditAmounts(usage.credits) : null;
  const expiry = usage?.credits ? computeExpirySummary(usage) : null;
  const hasProfile = !!profile;
  const pendingInitialLoad =
    !!accountId && !profile && !error && settledAccountId !== accountId;
  const busy = loading || refreshing || pendingInitialLoad;
  const nicknameText =
    profile?.preferredName?.trim() ||
    profile?.nickname?.trim() ||
    activeAccount?.userNickname ||
    activeAccount?.userName ||
    '未提供';
  const usageButtonLabel = enterprise
    ? usageState === 'loaded'
      ? '刷新企业积分'
      : usageState === 'error'
        ? '重试查询企业积分'
        : '查询企业积分'
    : usageState === 'loaded'
      ? '刷新余额'
      : usageState === 'error'
        ? '重试查询余额'
        : '查询余额';

  return (
    <Modal
      open={!!account}
      onClose={onClose}
      id="profileModal"
      titleId="profileTitle"
      title={`用户画像 · ${activeAccount?.label || accountId || ''}`}
      subtitle="展示 WorkBuddy 账号资料、身份与登录安全状态；所有敏感信息均为脱敏值。"
      maxWidth="max-w-2xl"
    >
      <div className="space-y-3.5 text-xs min-w-0 max-w-full">
        {drift && (
          <div
            id="profileIdentityDrift"
            role="alert"
            aria-label={`身份漂移警告：${driftFieldsText}`}
            title={identityDriftTitle(activeAccount)}
            className="ds-surface-2 p-3 text-[11px] leading-relaxed text-[var(--warn)] border-l-2 border-[var(--warn)] flex items-start gap-2"
          >
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <div className="min-w-0 space-y-1">
              <div className="font-medium text-xs">
                身份漂移警告：账号身份信息与 WorkBuddy 资料不一致
              </div>
              <div className="break-words text-[var(--fg-2)]">
                漂移字段（仅技术标识，不含原值）：
                <span className="ds-mono break-all">{driftFieldsText}</span>
              </div>
              <div className="break-words text-[var(--fg-2)]">
                已暂停该账号自动选号。请重新登录该账号，或点击「刷新资料」重新核对 WorkBuddy 资料；刷新成功且身份一致后此标记会自动清除。
              </div>
            </div>
          </div>
        )}
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 flex-wrap min-w-0">
            {hasProfile && (
              <>
                <StatusBadge tone={accountTypeTone(typeKey)}>
                  {accountTypeLabel(typeKey)}
                </StatusBadge>
                {enterprise && typeKey.toLowerCase() !== 'enterprise' && (
                  <StatusBadge tone="ok">企业账号</StatusBadge>
                )}
                {profile.isFirstLogin === true && <StatusBadge tone="warn">首次登录</StatusBadge>}
              </>
            )}
            {!hasProfile && (
              <span className="text-[11px] text-[var(--fg-3)]">
                {busy ? '资料读取中…' : error ? '资料读取失败' : '暂无资料'}
              </span>
            )}
          </div>
          <Button
            id="btnProfileRefresh"
            variant="ghost"
            size="xs"
            loading={refreshing}
            disabled={busy}
            aria-label="刷新资料（用户资料）"
            onClick={() => void refreshProfile(accountId, epochRef.current, false)}
          >
            <RefreshCw className="w-3 h-3" />
            刷新资料
          </Button>
        </div>

        {notice && (
          <div
            id="profileNotice"
            role="status"
            className="ds-surface-2 p-3 text-[11px] leading-relaxed text-[var(--fg-2)] border-l-2 border-[var(--info)] flex items-start gap-2"
          >
            <Info className="w-3.5 h-3.5 shrink-0 mt-0.5" />
            <span className="min-w-0 break-words">{notice}</span>
          </div>
        )}

        {error && profile && (
          <div
            role="alert"
            title={errorTitle || undefined}
            className="ds-surface-2 p-3 text-[11px] leading-relaxed text-[var(--warn)] border-l-2 border-[var(--warn)] flex flex-wrap items-center justify-between gap-2"
          >
            <span className="flex items-start gap-1.5 min-w-0 break-words">
              <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
              <span>{error}（已保留上次缓存的资料）</span>
            </span>
            <Button
              id="btnProfileRetry"
              variant="ghost"
              size="xs"
              loading={refreshing}
              disabled={busy}
              onClick={handleRetry}
            >
              重试
            </Button>
          </div>
        )}

        {!profile && busy && <RefreshSkeleton refreshing={refreshing} />}

        {!profile && !busy && error && (
          <div
            id="profileError"
            role="alert"
            title={errorTitle || undefined}
            className="ds-surface-2 p-4 space-y-3 border-l-2 border-[var(--err)]"
          >
            <div className="flex items-start gap-2 text-xs text-[var(--err)]">
              <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
              <div className="min-w-0 space-y-1">
                <div className="font-medium">用户资料加载失败</div>
                <div className="text-[var(--fg-2)] break-words leading-relaxed">{error}</div>
              </div>
            </div>
            <Button
              id="btnProfileRetryEmpty"
              variant="ghost"
              size="xs"
              loading={refreshing || loading}
              disabled={busy}
              onClick={handleRetry}
            >
              重试
            </Button>
          </div>
        )}

        {!profile && !busy && !error && (
          <div id="profileEmpty" className="ds-surface-2 p-4 space-y-3 text-center">
            <div className="text-sm font-medium text-[var(--fg)]">暂无用户资料</div>
            <p className="text-xs text-[var(--fg-3)] m-0 leading-relaxed break-words">
              后端尚未缓存该账号的安全画像，或 WorkBuddy API 未返回可用资料。可点击「刷新资料」从
              WorkBuddy API 拉取。
            </p>
            <div className="flex justify-center">
              <Button
                id="btnProfileRefreshEmpty"
                variant="ghost"
                size="xs"
                loading={refreshing}
                disabled={busy}
                onClick={() => void refreshProfile(accountId, epochRef.current, false)}
              >
                <RefreshCw className="w-3 h-3" />
                刷新资料
              </Button>
            </div>
          </div>
        )}

        {profile && (
          <div className="space-y-3.5 min-w-0 max-w-full">
            <div className="ds-surface-2 p-3.5 flex items-start gap-3 min-w-0">
              <ProfileAvatar
                name={displayName}
                hasAvatar={profileHasAvatar(profile, activeAccount)}
              />
              <div className="min-w-0 flex-1 space-y-1">
                <div className="flex items-center gap-1.5 flex-wrap">
                  <span className="ds-heading text-base text-[var(--fg)] break-all">
                    {displayName}
                  </span>
                  <StatusBadge tone={accountTypeTone(typeKey)}>
                    {accountTypeLabel(typeKey)}
                  </StatusBadge>
                  {profile.isCreator === true && <StatusBadge tone="info">创建者</StatusBadge>}
                  {profile.isAdmin === true && <StatusBadge tone="info">管理员</StatusBadge>}
                  {profile.isFirstLogin === true && <StatusBadge tone="warn">首次登录</StatusBadge>}
                </div>
                <div className="text-[11px] text-[var(--fg-3)] leading-relaxed break-words">
                  昵称：{nicknameText}
                </div>
                <div className="text-[11px] text-[var(--fg-3)] leading-relaxed break-words">
                  备注：{activeAccount?.label || '未提供'} · 站点：{siteLabel(activeAccount?.site)} · 产品：
                  {productLabel(product)}
                </div>
              </div>
            </div>

            <ProfileSection title="企业与部门" icon={<Building2 className="w-3.5 h-3.5 text-[var(--fg-3)]" />}>
              <dl className="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-2.5 m-0">
                <ProfileField label="企业名称">{maskedText(profile.enterpriseName)}</ProfileField>
                <ProfileField label="企业 ID" mono>
                  {maskedText(profile.enterpriseId)}
                </ProfileField>
                <ProfileField label="部门">{maskedText(profile.departmentFullName)}</ProfileField>
              </dl>
            </ProfileSection>

            <ProfileSection
              title={`多身份列表（${identities.length}）`}
              icon={<IdCard className="w-3.5 h-3.5 text-[var(--fg-3)]" />}
            >
              {identities.length ? (
                <ul className="space-y-2 m-0 p-0 list-none">
                  {identities.map((row) => (
                    <li
                      key={row.key}
                      className="rounded-[var(--radius-sm)] border border-[var(--border)] bg-[var(--surface)] p-2.5 min-w-0"
                    >
                      <div className="flex items-center gap-1.5 flex-wrap text-xs">
                        <span className="font-medium text-[var(--fg)] break-all">
                          {row.enterpriseName}
                        </span>
                        <StatusBadge tone={row.current ? 'ok' : 'neutral'}>
                          {row.current ? '当前' : '非当前'}
                        </StatusBadge>
                        <StatusBadge tone="neutral">{row.typeLabel}</StatusBadge>
                        {row.firstLogin && <StatusBadge tone="warn">首次登录</StatusBadge>}
                      </div>
                      <div className="mt-1 text-[11px] text-[var(--fg-3)] leading-relaxed break-words grid grid-cols-1 sm:grid-cols-2 gap-x-3 gap-y-1">
                        <span>部门：{row.department || '未提供'}</span>
                        {row.enterpriseId && (
                          <span className="break-all">企业 ID：{row.enterpriseId}</span>
                        )}
                        <span>最近登录：{row.lastLoginText}</span>
                      </div>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="text-xs text-[var(--fg-3)] m-0">未返回多身份信息。</p>
              )}
            </ProfileSection>

            <ProfileSection title="角色与登录安全" icon={<Shield className="w-3.5 h-3.5 text-[var(--fg-3)]" />}>
              <dl className="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-2.5 m-0">
                <ProfileField label="创建者">{booleanText(profile.isCreator)}</ProfileField>
                <ProfileField label="管理员">{booleanText(profile.isAdmin)}</ProfileField>
                <ProfileField label="插件启用">{booleanText(profile.pluginEnabled)}</ProfileField>
                <ProfileField label="登录方式">{loginMethodLabel(profile.loginMethod)}</ProfileField>
                <ProfileField label="微信状态">{booleanText(profile.hasWechat)}</ProfileField>
                <ProfileField label="企业微信状态">{wecomStatusLabel(profile.wecomStatus)}</ProfileField>
                <ProfileField label="微信小程序">{booleanText(profile.hasMP)}</ProfileField>
                <ProfileField label="OneID">{booleanText(profile.hasOneID)}</ProfileField>
                <ProfileField label="当前 OneID 身份">{currentOneIdLabel(profile)}</ProfileField>
                <ProfileField label="SSO">
                  {booleanText(profile.hasSSO)}
                  {profile.ssoDomain ? `（${profile.ssoDomain}）` : ''}
                </ProfileField>
                <ProfileField label="IDP">
                  {booleanText(profile.hasIDP)}
                  {profile.idp ? `（${profile.idp}）` : ''}
                </ProfileField>
                <ProfileField label="手机（脱敏）" mono>
                  <span className="inline-flex items-center gap-1">
                    <Smartphone className="w-3 h-3 text-[var(--fg-3)] shrink-0" />
                    {maskedText(profile.phoneMasked)}
                  </span>
                </ProfileField>
                <ProfileField label="邮箱（脱敏）" mono>
                  <span className="inline-flex items-center gap-1 min-w-0">
                    <Mail className="w-3 h-3 text-[var(--fg-3)] shrink-0" />
                    <span className="break-all">{maskedText(profile.emailMasked)}</span>
                  </span>
                </ProfileField>
                <ProfileField label="区域信息完善">
                  {booleanText(profile.areaInfoComplete)}
                </ProfileField>
                <ProfileField label="允许退出登录">{booleanText(profile.logOutEnable)}</ProfileField>
                <ProfileField label="部署状态">{deployStatusLabel(profile.deployStatus)}</ProfileField>
              </dl>
            </ProfileSection>

            {enterprise ? (
              <section id="profileEnterpriseCredits" className="ds-surface-2 p-3.5 space-y-2 min-w-0">
                <h4 className="text-xs font-medium text-[var(--fg)] m-0 flex items-center gap-1.5">
                  <CreditCard className="w-3.5 h-3.5 text-[var(--fg-3)]" />
                  资源摘要
                </h4>
                <p className="text-xs text-[var(--fg-2)] m-0 leading-relaxed break-words">
                  {ENTERPRISE_CREDITS_NOTE}
                </p>
                <div className="space-y-2 min-w-0">
                  {usageState === 'loaded' && enterpriseCredits ? (
                    <>
                      <div className="flex flex-wrap items-center gap-2 text-xs">
                        <span className="text-[var(--fg-2)]">企业积分</span>
                        <span className="ds-mono font-medium text-[var(--fg)]">
                          {enterpriseCreditView?.unlimited
                            ? '不限量'
                            : `${enterpriseCreditView?.remaining ?? '-'} / ${enterpriseCreditView?.total ?? '-'}`}
                        </span>
                        {enterpriseCredits.used != null && (
                          <span className="ds-mono text-[11px] text-[var(--fg-3)]">
                            已用 {enterpriseCredits.used}
                          </span>
                        )}
                        {enterpriseCredits.display && (
                          <span className="text-[11px] text-[var(--fg-3)] break-words">
                            {enterpriseCredits.display}
                          </span>
                        )}
                      </div>
                      {Array.isArray(enterpriseCredits.packages) &&
                        enterpriseCredits.packages.length > 0 && (
                          <ul className="space-y-1.5 m-0 p-0 list-none">
                            {enterpriseCredits.packages.map((pkg, index) => (
                              <li
                                key={index}
                                className="rounded-[var(--radius-sm)] border border-[var(--border)] bg-[var(--surface)] px-2.5 py-2 flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-[11px] min-w-0"
                              >
                                <span className="text-[var(--fg)] break-all min-w-0">
                                  {pkg.packageName || '企业积分'}
                                </span>
                                <span className="ds-mono text-[var(--fg-2)]">
                                  {enterpriseCredits.unlimited ||
                                  pkg.unlimited ||
                                  Number(pkg.total) === -1
                                    ? '不限量'
                                    : `${pkg.remaining ?? '-'} / ${pkg.total ?? '-'}`}
                                </span>
                                {pkg.used != null && (
                                  <span className="ds-mono text-[var(--fg-3)]">
                                    已用 {pkg.used}
                                  </span>
                                )}
                              </li>
                            ))}
                          </ul>
                        )}
                      <p className="text-[11px] text-[var(--fg-3)] m-0 leading-relaxed break-words">
                        企业账号不展示消费者个人积分、签到或成长状态，避免误显示为 0；相关额度请以
                        WorkBuddy 官方为准。
                      </p>
                    </>
                  ) : usageState === 'error' ? (
                    <p
                      role="alert"
                      className="text-xs text-[var(--err)] m-0 leading-relaxed break-words"
                    >
                      企业积分查询失败：{usage?.error || '未知错误'}
                    </p>
                  ) : (
                    <p className="text-xs text-[var(--fg-3)] m-0 leading-relaxed break-words">
                      {ENTERPRISE_CREDITS_FALLBACK}。点击「{usageButtonLabel}」通过企业积分接口获取；
                      查询失败会显示错误，不会显示 0 或消费者积分。
                    </p>
                  )}
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-[11px] text-[var(--fg-3)] min-w-0 break-all">
                      {usageState === 'loaded'
                        ? `已加载账号 ${accountId} 的企业积分快照`
                        : '尚未加载企业积分快照'}
                    </span>
                    <Button
                      id="btnProfileFetchUsage"
                      variant="ghost"
                      size="xs"
                      loading={usageBusy}
                      disabled={usageBusy}
                      title={ENTERPRISE_CREDITS_TITLE}
                      onClick={() => void handleFetchUsage()}
                    >
                      {usageButtonLabel}
                    </Button>
                  </div>
                </div>
              </section>
            ) : (
              <ProfileSection
                title="资源摘要"
                icon={<CreditCard className="w-3.5 h-3.5 text-[var(--fg-3)]" />}
              >
                <div className="space-y-2 min-w-0">
                  {usageState === 'loaded' && usage?.credits ? (
                    <>
                      <div className="flex flex-wrap items-center gap-2 text-xs">
                        <span className="text-[var(--fg-2)]">Credits 余额</span>
                        <span className="ds-mono font-medium text-[var(--fg)]">
                          {consumerCreditView?.unlimited
                            ? '不限量'
                            : `${consumerCreditView?.remaining ?? '-'} / ${consumerCreditView?.total ?? '-'}`}
                        </span>
                        {usage.credits.display && (
                          <span className="text-[11px] text-[var(--fg-3)] break-words">
                            {usage.credits.display}
                          </span>
                        )}
                      </div>
                      {expiry && (
                        <div className="text-[11px] text-[var(--fg-3)] leading-relaxed break-words">
                          {expiry.expiringCount7d > 0
                            ? `7 日内到期 ${expiry.expiringCount7d} 个套餐包 / ${expiry.expiringAmount7d.toFixed(0)} 积分`
                            : `共 ${expiry.totalPackages} 个套餐包`}
                          {expiry.checkedAt ? ` · 快照 ${formatTime(expiry.checkedAt)}` : ''}
                        </div>
                      )}
                      {expiry && expiry.rows.length > 0 && (
                        <ul className="space-y-1.5 m-0 p-0 list-none">
                          {expiry.rows.map((row, index) => (
                            <li
                              key={index}
                              className="rounded-[var(--radius-sm)] border border-[var(--border)] bg-[var(--surface)] px-2.5 py-2 flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-[11px] min-w-0"
                            >
                              <span className="text-[var(--fg)] break-all min-w-0">
                                {row.packageName}
                              </span>
                              <span className="ds-mono text-[var(--fg-2)]">
                                {row.remainingText} / {row.totalText}
                              </span>
                              <span className="ds-mono text-[var(--fg-3)]">
                                {row.expiresAt ? formatTime(row.expiresAt) : '到期未知'}
                              </span>
                              <StatusBadge tone={row.tone} className="!text-[10px] !px-1.5 !py-0">
                                {row.statusLabel}
                              </StatusBadge>
                            </li>
                          ))}
                        </ul>
                      )}
                    </>
                  ) : usageState === 'error' ? (
                    <p className="text-xs text-[var(--err)] m-0 leading-relaxed break-words">
                      资源查询失败：{usage?.error || '未知错误'}
                    </p>
                  ) : (
                    <p className="text-xs text-[var(--fg-3)] m-0 leading-relaxed break-words">
                      资源数据尚未加载
                      {activeAccount?.quotaRemaining != null
                        ? `（记录值：${activeAccount?.quotaRemaining}，尚未确认套餐明细）`
                        : ''}
                      。点击「${usageButtonLabel}」通过现有余额接口获取。
                    </p>
                  )}
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-[11px] text-[var(--fg-3)] min-w-0 break-all">
                      {usage?.credits ? `已加载账号 ${accountId} 的资源快照` : '尚未加载资源快照'}
                    </span>
                    <Button
                      id="btnProfileFetchUsage"
                      variant="ghost"
                      size="xs"
                      loading={usageBusy}
                      disabled={usageBusy}
                      onClick={() => void handleFetchUsage()}
                    >
                      {usageButtonLabel}
                    </Button>
                  </div>
                </div>
              </ProfileSection>
            )}

            <div className="ds-surface-2 p-3 space-y-1.5 text-[11px] leading-relaxed text-[var(--fg-3)]">
              <div className="flex items-center gap-1.5 text-[var(--fg-2)]">
                <Info className="w-3.5 h-3.5 shrink-0" />
                <span>资料更新时间：{formatProfileTime(profile.fetchedAt)}</span>
              </div>
              {activeAccount?.identityVerifiedAt != null && (
                <div className="flex items-center gap-1.5 text-[var(--fg-2)]">
                  <Info className="w-3.5 h-3.5 shrink-0" />
                  <span>
                    身份核验时间：{formatProfileTime(activeAccount.identityVerifiedAt)}
                  </span>
                </div>
              )}
              <p className="m-0 break-words">{PROFILE_PRIVACY_NOTE}</p>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
