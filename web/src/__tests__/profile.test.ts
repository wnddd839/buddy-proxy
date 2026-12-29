import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import {
  accountTypeLabel,
  accountTypeTone,
  booleanText,
  buildProfileIdentities,
  currentOneIdLabel,
  deployStatusLabel,
  ENTERPRISE_CREDITS_NOTE,
  ENTERPRISE_CREDITS_FALLBACK,
  enterpriseUsageStatus,
  extractAccountFromProfileResponse,
  formatProfileTime,
  hasIdentityDrift,
  identityDriftAriaLabel,
  identityDriftFieldText,
  identityDriftTitle,
  identityTypeLabel,
  isEnterpriseAccount,
  isEnterpriseUsage,
  loginMethodLabel,
  maskedText,
  normalizeAccountProfile,
  parseProfileResponse,
  PROFILE_PRIVACY_NOTE,
  profileAccountTypeKey,
  profileAvatarInitial,
  profileDisplayName,
  profileHasAvatar,
  profileUsageStatus,
  sanitizeIdentityDriftFields,
  wecomStatusLabel,
} from '@/lib/profile';
import { ProfileAvatar } from '@/components/profile/AccountProfileModal';

const here = dirname(fileURLToPath(import.meta.url));
const src = (p: string) => readFileSync(join(here, '..', p), 'utf8');
const pool = src('pages/PoolPage.tsx');
const profileModal = src('components/profile/AccountProfileModal.tsx');
const modal = src('components/ui/Modal.tsx');
const apiTypes = src('types/api.ts');
const profileLib = src('lib/profile.ts');

describe('用户画像映射与未知状态', () => {
  it('账号类型使用中性中文映射，未知类型原样显示', () => {
    expect(accountTypeLabel('personal')).toBe('个人版');
    expect(accountTypeLabel('ultimate')).toBe('旗舰版');
    expect(accountTypeLabel('exclusive')).toBe('尊享版');
    expect(accountTypeLabel('enterprise')).toBe('企业版');
    expect(accountTypeLabel('Enterprise')).toBe('企业版');
    expect(accountTypeLabel('vip-gold')).toBe('vip-gold');
    expect(accountTypeLabel('')).toBe('未知');
    expect(accountTypeLabel(undefined)).toBe('未知');
    expect(accountTypeLabel(null)).toBe('未知');
    expect(accountTypeTone('enterprise')).toBe('ok');
    expect(accountTypeTone('unknown')).toBe('neutral');
  });

  it('身份类型、登录方式、企业微信状态与部署状态如实映射', () => {
    expect(identityTypeLabel('personal')).toBe('个人');
    expect(identityTypeLabel('enterprise')).toBe('企业');
    expect(identityTypeLabel('ultra-new')).toBe('ultra-new');
    expect(identityTypeLabel('')).toBe('未知');

    expect(loginMethodLabel('wechat')).toBe('微信');
    expect(loginMethodLabel('phone')).toBe('手机号');
    expect(loginMethodLabel('email')).toBe('邮箱');
    expect(loginMethodLabel('wecom')).toBe('企业微信');
    expect(loginMethodLabel('wechat,sms')).toBe('微信、短信验证码');
    expect(loginMethodLabel(['email', 'sso'])).toBe('邮箱、SSO');
    expect(loginMethodLabel('mystery-method')).toBe('mystery-method');
    expect(loginMethodLabel('')).toBe('未知');
    expect(loginMethodLabel([])).toBe('未知');

    expect(wecomStatusLabel('bound')).toBe('已绑定');
    expect(wecomStatusLabel('not_bound')).toBe('未绑定');
    expect(wecomStatusLabel('custom-status')).toBe('custom-status');
    expect(wecomStatusLabel(undefined)).toBe('未知');

    expect(deployStatusLabel('deployed')).toBe('已部署');
    expect(deployStatusLabel('not_deployed')).toBe('未部署');
    expect(deployStatusLabel('failed')).toBe('部署失败');
    expect(deployStatusLabel('weird')).toBe('weird');
    expect(deployStatusLabel('')).toBe('未知');
  });

  it('布尔字段缺失显示未知，不伪造为否', () => {
    expect(booleanText(true)).toBe('是');
    expect(booleanText(false)).toBe('否');
    expect(booleanText(undefined)).toBe('未知');
    expect(booleanText(null)).toBe('未知');
  });

  it('OneID 当前身份仅在明确布尔值时下结论', () => {
    expect(currentOneIdLabel({ isCurrentOneIdEnterprise: true })).toBe('企业 OneID');
    expect(currentOneIdLabel({ isCurrentOneIdPersonal: true })).toBe('个人 OneID');
    expect(currentOneIdLabel({ isCurrentOneIdEnterprise: false })).toBe('非 OneID');
    expect(currentOneIdLabel({})).toBe('未知');
    expect(currentOneIdLabel(null)).toBe('未知');
  });

  it('账号类型键优先 accountType，其次 type', () => {
    expect(profileAccountTypeKey({ accountType: 'enterprise', type: 'personal' })).toBe(
      'enterprise',
    );
    expect(profileAccountTypeKey({ type: 'ultimate' })).toBe('ultimate');
    expect(profileAccountTypeKey(null)).toBe('');
  });

  it('企业账号判定优先 isEnterprise，缺失时回退 enterprise 类型', () => {
    expect(isEnterpriseAccount({ isEnterprise: true, accountType: 'personal' })).toBe(true);
    expect(isEnterpriseAccount({ isEnterprise: false, accountType: 'enterprise' })).toBe(false);
    expect(isEnterpriseAccount({ accountType: 'enterprise' })).toBe(true);
    expect(isEnterpriseAccount({ type: 'enterprise' })).toBe(true);
    expect(isEnterpriseAccount({ accountType: 'personal' })).toBe(false);
    expect(isEnterpriseAccount({})).toBe(false);
    expect(isEnterpriseAccount(null)).toBe(false);
  });
});

describe('用户画像脱敏与隐私', () => {
  it('parseProfileResponse 只保留白名单安全字段，丢弃原始敏感键与 uin/uinMasked', () => {
    const profile = parseProfileResponse({
      ok: true,
      profile: {
        uid: 'u-1',
        nickname: '小明',
        preferredName: '小明（企业）',
        hasAvatar: true,
        phoneMasked: '138****0000',
        emailMasked: 'a***@example.com',
        phone: '13800000000',
        email: 'real@example.com',
        wechat: 'wx_original',
        oneid: 'oneid-original',
        uin: '123456789',
        uinMasked: '***789',
        accessToken: 'secret-token',
        password: 'secret-password',
        accountType: 'personal',
        isEnterprise: true,
        hasWechat: true,
        hasMP: false,
        hasOneID: true,
        hasSSO: false,
        hasIDP: false,
        areaInfoComplete: 1,
        identities: [
          {
            enterpriseId: 'ent-1',
            enterpriseName: '示例企业',
            type: 'enterprise',
            current: true,
            lastLogin: 1700000000000,
            department: '研发部',
            phone: '13900000000',
            email: 'raw@enterprise.com',
            token: 'identity-token',
            extraSecret: 'do-not-copy',
          },
        ],
      },
    });
    expect(profile).not.toBeNull();
    expect(profile?.nickname).toBe('小明');
    expect(profile?.phoneMasked).toBe('138****0000');
    expect(profile?.emailMasked).toBe('a***@example.com');
    expect(profile?.isEnterprise).toBe(true);
    expect(profile?.hasAvatar).toBe(true);
    expect(profile?.hasWechat).toBe(true);
    expect(profile?.areaInfoComplete).toBe(true);
    expect(profile?.identities?.[0]).toEqual({
      enterpriseId: 'ent-1',
      enterpriseName: '示例企业',
      type: 'enterprise',
      current: true,
      lastLogin: 1700000000000,
      department: '研发部',
    });
    const obj = profile as unknown as Record<string, unknown>;
    for (const rawKey of [
      'phone',
      'email',
      'wechat',
      'oneid',
      'uin',
      'uinMasked',
      'accessToken',
      'password',
      'avatar',
      'avatarUrl',
    ]) {
      expect(Object.prototype.hasOwnProperty.call(obj, rawKey), rawKey).toBe(false);
    }
    const identityObj = profile?.identities?.[0] as unknown as Record<string, unknown>;
    for (const rawKey of ['phone', 'email', 'token', 'extraSecret']) {
      expect(Object.prototype.hasOwnProperty.call(identityObj, rawKey), rawKey).toBe(false);
    }
  });

  it('parseProfileResponse 支持 profile:null、data.profile 与直接对象', () => {
    expect(parseProfileResponse({ ok: true, profile: null })).toBeNull();
    expect(parseProfileResponse({ ok: true })).toBeNull();
    expect(parseProfileResponse(null)).toBeNull();
    expect(parseProfileResponse('x')).toBeNull();
    expect(parseProfileResponse({ ok: true, data: { profile: { nickname: '直接' } } })).toEqual({
      nickname: '直接',
    });
    expect(parseProfileResponse({ nickname: '扁平' })).toEqual({ nickname: '扁平' });
  });

  it('hasAvatar 仅保留布尔标记，不保留/不接受外部头像 URL', () => {
    const withFlag = parseProfileResponse({ profile: { nickname: 'A', hasAvatar: true } });
    expect(withFlag?.hasAvatar).toBe(true);
    const falseFlag = parseProfileResponse({ profile: { nickname: 'B', hasAvatar: 0 } });
    expect(falseFlag?.hasAvatar).toBe(false);
    const rawAvatar = parseProfileResponse({
      profile: { nickname: 'C', avatarUrl: 'https://cdn.example/a.png?token=SIGNED' },
    });
    expect(rawAvatar).toEqual({ nickname: 'C' });
    expect(profileHasAvatar({ hasAvatar: true }, null)).toBe(true);
    expect(profileHasAvatar({ hasAvatar: false }, { id: 'a', enabled: true, hasCredentials: true, hasAvatar: true })).toBe(true);
    expect(profileHasAvatar({ hasAvatar: false }, null)).toBe(false);
  });

  it('normalizeAccountProfile 拒绝非对象/空对象并丢弃 uinMasked', () => {
    expect(normalizeAccountProfile(null)).toBeNull();
    expect(normalizeAccountProfile([])).toBeNull();
    expect(normalizeAccountProfile({})).toBeNull();
    expect(normalizeAccountProfile({ uinMasked: '***789', phone: '13800000000' })).toBeNull();
  });

  it('脱敏字段缺失显示「未提供」而非空白或 0', () => {
    expect(maskedText('138****0000')).toBe('138****0000');
    expect(maskedText('a***@example.com')).toBe('a***@example.com');
    expect(maskedText('')).toBe('未提供');
    expect(maskedText(undefined)).toBe('未提供');
    expect(maskedText(null)).toBe('未提供');
    expect(maskedText(0)).toBe('未提供');
  });

  it('显示名优先 account.label，其次 profile.nickname、preferredName、账号昵称', () => {
    expect(
      profileDisplayName({ nickname: '资料昵称', preferredName: '首选名' }, '账号备注', '账号昵称'),
    ).toBe('账号备注');
    expect(profileDisplayName({ nickname: '资料昵称', preferredName: '首选名' }, '', '账号昵称')).toBe(
      '资料昵称',
    );
    expect(profileDisplayName({ preferredName: '首选名' }, '', '账号昵称')).toBe('首选名');
    expect(profileDisplayName({}, '', '账号昵称')).toBe('账号昵称');
    expect(profileDisplayName(null, '', '')).toBe('未命名用户');
  });

  it('头像统一首字母回退：不加载外部图片，hasAvatar 仅作标记', () => {
    expect(profileAvatarInitial('张三')).toBe('张');
    expect(profileAvatarInitial('  alice')).toBe('A');
    expect(profileAvatarInitial('')).toBe('?');
    const fallback = renderToStaticMarkup(
      createElement(ProfileAvatar, { name: '张三' }),
    );
    expect(fallback).not.toContain('<img');
    expect(fallback).toContain('张');
    expect(fallback).toContain('头像（回退首字母）');
    expect(fallback).toContain('data-has-avatar="false"');
    const hasAvatar = renderToStaticMarkup(
      createElement(ProfileAvatar, { name: '李四', hasAvatar: true }),
    );
    expect(hasAvatar).not.toContain('<img');
    expect(hasAvatar).toContain('李');
    expect(hasAvatar).toContain('data-has-avatar="true"');
    expect(hasAvatar).toContain('上游有头像但不加载外部图片');
  });

  it('资料时间兼容毫秒/秒/ISO，无效显示破折号', () => {
    const ms = Date.UTC(2026, 0, 2, 3, 4, 5);
    expect(formatProfileTime(null)).toBe('—');
    expect(formatProfileTime('')).toBe('—');
    expect(formatProfileTime('not-a-date')).toBe('—');
    expect(formatProfileTime(ms)).toBe(new Date(ms).toLocaleString());
    expect(formatProfileTime(Math.floor(ms / 1000))).toBe(new Date(ms).toLocaleString());
    expect(formatProfileTime(new Date(ms).toISOString())).toBe(new Date(ms).toLocaleString());
  });

  it('身份漂移字段仅保留安全技术标识，不泄露原值', () => {
    expect(sanitizeIdentityDriftFields(['uid', 'type', 'enterpriseId'])).toEqual([
      'uid',
      'type',
      'enterpriseId',
    ]);
    expect(
      sanitizeIdentityDriftFields([
        'uid',
        'uid',
        'alice@example.com',
        '13800130000',
        'type<script>',
        'a/b',
        '',
        123,
        'departmentFullName',
      ]),
    ).toEqual(['uid', 'departmentFullName']);
    expect(sanitizeIdentityDriftFields('uid')).toEqual([]);
    expect(sanitizeIdentityDriftFields(null)).toEqual([]);

    expect(hasIdentityDrift({ identityDrift: true, identityDriftFields: ['uid'] })).toBe(true);
    expect(hasIdentityDrift({ identityDrift: false, identityDriftFields: ['type'] })).toBe(true);
    expect(hasIdentityDrift({ identityDrift: false, identityDriftFields: [] })).toBe(false);
    expect(hasIdentityDrift(null)).toBe(false);
    expect(identityDriftFieldText({ identityDriftFields: ['uid', 'type'] })).toBe('uid、type');
    expect(identityDriftFieldText({ identityDriftFields: [] })).toBe('未知字段');
    expect(identityDriftTitle({ identityDriftFields: ['uid'] })).toContain('uid');
    expect(identityDriftTitle({ identityDriftFields: ['uid'] })).toContain('重新登录');
    expect(identityDriftAriaLabel('账号A', { identityDriftFields: ['type'] })).toBe(
      '身份漂移 账号A：type',
    );
  });

  it('刷新响应提取 account/accounts 更新摘要（含 data 信封与字段清洗）', () => {
    const base = {
      ok: true,
      profile: { nickname: '小明' },
      account: {
        id: 'a1',
        enabled: true,
        hasCredentials: true,
        identityDrift: false,
        identityDriftFields: [],
        identityVerifiedAt: 123456,
        hasAvatar: false,
      },
    };
    expect(extractAccountFromProfileResponse(base, 'a1')).toMatchObject({
      id: 'a1',
      identityDrift: false,
      identityDriftFields: [],
      identityVerifiedAt: 123456,
      hasAvatar: false,
    });
    expect(extractAccountFromProfileResponse(base, 'other')).toBeNull();
    expect(extractAccountFromProfileResponse({ accounts: [{ id: 'b1' }, { id: 'a1' }] }, 'a1')).toMatchObject({
      id: 'a1',
      identityDrift: false,
    });
    expect(
      extractAccountFromProfileResponse(
        {
          data: {
            accounts: [
              {
                id: 'a1',
                identityDrift: true,
                identityDriftFields: ['uid', 'alice@example.com'],
              },
            ],
          },
        },
        'a1',
      )?.identityDriftFields,
    ).toEqual(['uid']);
    expect(extractAccountFromProfileResponse(null, 'a1')).toBeNull();
  });

  it('企业 usage 判定需显式 enterprise 标记，消费者积分不算企业积分', () => {
    expect(isEnterpriseUsage({ enterprise: true })).toBe(true);
    expect(isEnterpriseUsage({ credits: { enterprise: true } })).toBe(true);
    expect(isEnterpriseUsage({ credits: { remaining: 10 } })).toBe(false);
    expect(isEnterpriseUsage(null)).toBe(false);
    expect(enterpriseUsageStatus(undefined)).toBe('empty');
    expect(enterpriseUsageStatus({ error: 'boom' })).toBe('error');
    expect(enterpriseUsageStatus({ credits: { remaining: 10 } })).toBe('empty');
    expect(enterpriseUsageStatus({ enterprise: true, credits: { enterprise: true, remaining: 0 } })).toBe(
      'loaded',
    );
    expect(ENTERPRISE_CREDITS_FALLBACK).toBe('企业积分未加载/不适用');
  });
});

describe('多身份列表', () => {
  it('优先使用 identities 并标记当前/首次登录/最近登录', () => {
    const rows = buildProfileIdentities({
      isFirstLogin: true,
      identities: [
        {
          enterpriseId: 'ent-1',
          enterpriseName: '示例企业',
          type: 'enterprise',
          current: true,
          department: '研发部',
          lastLogin: 1700000000000,
        },
        {
          enterpriseName: '个人账号',
          type: 'personal',
          current: false,
        },
      ],
    });
    expect(rows).toHaveLength(2);
    expect(rows[0].enterpriseName).toBe('示例企业');
    expect(rows[0].typeLabel).toBe('企业');
    expect(rows[0].department).toBe('研发部');
    expect(rows[0].current).toBe(true);
    expect(rows[0].firstLogin).toBe(true);
    expect(rows[0].lastLoginText).not.toBe('—');
    expect(rows[1].current).toBe(false);
    expect(rows[1].firstLogin).toBe(false);
    expect(rows[1].lastLoginText).toBe('—');
  });

  it('identities 缺失时按企业/类型合成当前身份，没有身份线索则返回空', () => {
    const enterpriseRows = buildProfileIdentities({
      isEnterprise: true,
      enterpriseName: '企业 A',
      departmentFullName: '平台部',
      isFirstLogin: true,
    });
    expect(enterpriseRows).toHaveLength(1);
    expect(enterpriseRows[0].typeLabel).toBe('企业');
    expect(enterpriseRows[0].enterpriseName).toBe('企业 A');
    expect(enterpriseRows[0].department).toBe('平台部');
    expect(enterpriseRows[0].current).toBe(true);
    expect(enterpriseRows[0].firstLogin).toBe(true);

    const personalRows = buildProfileIdentities({ accountType: 'personal' });
    expect(personalRows).toHaveLength(1);
    expect(personalRows[0].typeLabel).toBe('个人');
    expect(buildProfileIdentities({})).toEqual([]);
    expect(buildProfileIdentities(null)).toEqual([]);
  });
});

describe('资源摘要状态', () => {
  it('区分未加载/加载失败/已加载，企业账号有专门说明且不展示为 0', () => {
    expect(profileUsageStatus(undefined)).toBe('empty');
    expect(profileUsageStatus({})).toBe('empty');
    expect(profileUsageStatus({ error: 'boom' })).toBe('error');
    expect(profileUsageStatus({ credits: { remaining: 10 } })).toBe('loaded');
    expect(ENTERPRISE_CREDITS_NOTE).toContain('企业账号');
    expect(ENTERPRISE_CREDITS_NOTE).toContain('个人积分/签到不适用');
    expect(ENTERPRISE_CREDITS_NOTE).toContain('WorkBuddy 官方');
  });
});

describe('用户画像入口与 Modal 可访问性', () => {
  it('PoolPage 卡片菜单与紧凑表都提供用户画像入口并复用弹框', () => {
    expect(pool).toContain("import { AccountProfileModal } from '@/components/profile/AccountProfileModal'");
    expect(pool).toContain('openAccountProfileModal');
    expect(pool).toContain('用户画像');
    expect(pool).toMatch(/aria-label={`用户画像 ${a.label || a.id}`}/);
    expect(pool).toContain('onClick={() => openAccountProfileModal(a)}');
    expect(pool).toContain('<AccountProfileModal');
    expect(pool).toContain('usage={profileModalAccount ? usageByAccount[profileModalAccount.id] : undefined}');
    expect(pool).toContain('onFetchAccountUsage={onFetchAccountUsage}');
    expect(pool).toContain('onAccountUpdated={handleProfileAccountUpdated}');
  });

  it('画像 Modal 首开 GET 缓存、无缓存自动 POST refresh、手动刷新与错误保留', () => {
    expect(profileModal).toContain('/direct-admin/api/codebuddy/accounts/');
    expect(profileModal).toContain('/profile`');
    expect(profileModal).toContain('/profile/refresh`');
    expect(profileModal).toContain("method: 'POST'");
    expect(profileModal).toContain('parseProfileResponse');
    expect(profileModal).toContain('刷新用户资料失败');
    expect(profileModal).toContain('已保留上次缓存的资料');
    expect(profileModal).toContain('showToast');
    expect(profileModal).toContain('btnProfileRefresh');
    expect(profileModal).toContain('btnProfileRetry');
    expect(profileModal).toContain('onFetchAccountUsage');
    expect(profileModal).toContain('ENTERPRISE_CREDITS_NOTE');
    expect(profileModal).toContain('profileUsageStatus');
  });

  it('刷新/余额按钮禁用防重入并展示骨架/空/错误状态', () => {
    expect(profileModal).toContain('refreshFlightRef.current?.epoch === epoch');
    expect(profileModal).toContain('usageFlightRef.current');
    expect(profileModal).toContain('loading={refreshing}');
    expect(profileModal).toContain('disabled={busy}');
    expect(profileModal).toContain('role="status"');
    expect(profileModal).toContain('aria-busy="true"');
    expect(profileModal).toContain('id="profileLoading"');
    expect(profileModal).toContain('id="profileEmpty"');
    expect(profileModal).toContain('id="profileError"');
    expect(profileModal).toContain('role="alert"');
    expect(profileModal).toContain('正在从 WorkBuddy 拉取用户资料…');
  });

  it('复用现有 Modal 焦点陷阱与 aria 关联，头像不加载外部图片并回退首字母', () => {
    expect(profileModal).toContain('from \'@/components/ui/Modal\'');
    expect(profileModal).toContain('<Modal');
    expect(profileModal).toContain('titleId="profileTitle"');
    expect(profileModal).toContain('id="profileModal"');
    expect(profileModal).toContain('open={!!account}');
    expect(profileModal).toContain('onClose={onClose}');
    expect(modal).toContain('useDialogFocus(open, onClose)');
    expect(modal).toContain('role="dialog"');
    expect(modal).toContain('aria-modal="true"');
    expect(modal).toContain('aria-labelledby={resolvedTitleId}');
    expect(profileModal).not.toContain('safeHttpUrl');
    expect(profileModal).not.toContain('<img');
    expect(profileModal).not.toContain('onError={() => setFailed(true)}');
    expect(profileModal).toContain('data-has-avatar');
    expect(profileModal).toContain('ProfileAvatar');
    expect(profileModal).toContain('hasAvatar={profileHasAvatar(profile, activeAccount)}');
  });

  it('隐私说明与脱敏展示：不展示原始敏感字段与 uin/uinMasked', () => {
    expect(PROFILE_PRIVACY_NOTE).toContain('WorkBuddy API');
    expect(PROFILE_PRIVACY_NOTE).toContain('脱敏');
    expect(PROFILE_PRIVACY_NOTE).toContain('完整手机号');
    expect(PROFILE_PRIVACY_NOTE).toContain('凭据');
    expect(profileModal).toContain('PROFILE_PRIVACY_NOTE');
    expect(profileModal).toContain('phoneMasked');
    expect(profileModal).toContain('emailMasked');
    expect(profileModal).not.toContain('uinMasked');
    expect(profileModal).not.toMatch(/\buin\b/i);
    expect(profileModal).not.toMatch(/profile\??\.(phone|email|wechat|oneid|uin|uinMasked)\b/);
    expect(profileModal).not.toContain('profile.wechat');
    expect(profileModal).not.toContain('profile.oneid');
    expect(profileModal).toContain('手机（脱敏）');
    expect(profileModal).toContain('邮箱（脱敏）');
    expect(profileModal).toContain('未提供');
  });

  it('企业账号不依赖消费者积分展示，个人账号仍可触发 onFetchAccountUsage', () => {
    expect(profileModal).toContain('isEnterpriseAccount(profile)');
    expect(profileModal).toContain('id="profileEnterpriseCredits"');
    expect(profileModal).toContain('企业账号不展示消费者个人积分');
    expect(profileModal).toContain('btnProfileFetchUsage');
    expect(profileModal).toContain('computeExpirySummary');
    expect(profileModal).toContain('enterpriseUsageStatus');
    expect(profileModal).toContain('ENTERPRISE_CREDITS_FALLBACK');
    expect(profileModal).toContain('查询企业积分');
    expect(profileModal).toContain('企业积分查询失败');
  });

  it('身份漂移：PoolPage 卡片/紧凑表标记与 Modal 顶部警告、刷新清除', () => {
    expect(pool).toContain('hasIdentityDrift(a)');
    expect(pool).toContain('identityDriftTitle(a)');
    expect(pool).toContain('identityDriftAriaLabel(a.label || a.id, a)');
    expect(pool).toContain('identityDriftFieldText(a)');
    expect(pool).toContain('身份漂移 · ');
    expect(pool).toContain('handleProfileAccountUpdated');
    expect(pool).toContain('identityDriftFields');
    expect(pool).toContain('identityVerifiedAt');

    expect(profileModal).toContain('id="profileIdentityDrift"');
    expect(profileModal).toContain('role="alert"');
    expect(profileModal).toContain('identityDriftTitle(activeAccount)');
    expect(profileModal).toContain('identityDriftFieldText(activeAccount)');
    expect(profileModal).toContain('漂移字段（仅技术标识，不含原值）');
    expect(profileModal).toContain('重新登录');
    expect(profileModal).toContain('刷新资料');
    expect(profileModal).toContain('extractAccountFromProfileResponse');
    expect(profileModal).toContain('onAccountUpdatedRef.current?.(nextAccount)');
    expect(profileModal).toContain('identityDrift: false');
    expect(profileModal).toContain('identityDriftFields: []');
    // 刷新失败分支不得清除漂移。
    expect(profileModal).toMatch(/catch \(e: unknown\)[\s\S]*setError\(`刷新用户资料失败/);
  });

  it('类型与源码契约：移除 avatarUrl，新增 hasAvatar/identityDrift/企业 usage 字段', () => {
    for (const text of [apiTypes, profileLib, profileModal, pool]) {
      expect(text).not.toContain('avatarUrl');
    }
    expect(profileLib).not.toContain('resolveProfileAvatarUrl');
    expect(profileLib).toContain('hasAvatar');
    expect(apiTypes).toContain('hasAvatar?: boolean');
    expect(apiTypes).toContain('identityDrift?: boolean');
    expect(apiTypes).toContain('identityDriftFields?: string[]');
    expect(apiTypes).toContain('identityVerifiedAt?: number');
    expect(apiTypes).toContain('enterprise?: boolean');
    expect(apiTypes).toContain('account?: AccountSummary | null');
    expect(apiTypes).toContain('accounts?: AccountSummary[]');
    expect(apiTypes).toContain('unlimited?: boolean');
  });

  it('390px 移动端布局使用换行/断词避免横向溢出', () => {
    expect(profileModal).toContain('flex-wrap');
    expect(profileModal).toContain('break-words');
    expect(profileModal).toContain('break-all');
    expect(profileModal).toContain('grid-cols-1 sm:grid-cols-2');
    expect(profileModal).toContain('min-w-0');
    expect(profileModal).not.toContain('min-w-[960px]');
  });
});
