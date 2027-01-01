package accounts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/wnddd839/codebuddy-proxy/internal/atomicwrite"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/egress"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

var (
	ErrNoAccounts         = errors.New("no enabled CodeBuddy accounts with credentials available")
	ErrAccountNotFound    = errors.New("CodeBuddy account not found")
	ErrAccountDisabled    = errors.New("CodeBuddy account is disabled")
	ErrNoCredentials      = errors.New("CodeBuddy account has no credentials")
	ErrAccountCoolingDown = errors.New("CodeBuddy account is cooling down")
	ErrQuotaBelowFloor    = errors.New("CodeBuddy account is below the quota floor")
	// ErrProfileIdentityMismatch reports that a fetched profile belongs to a
	// different uid than the account it would be written to.
	ErrProfileIdentityMismatch = errors.New("profile uid does not match account identity")
	// ErrProfileStale reports that ApplyProfile received an older snapshot than
	// the cached profile; the call is a no-op and the cache stays untouched.
	ErrProfileStale = errors.New("profile snapshot is older than cached profile")
)

// 持久化 IO 间接化，便于并发竞态测试编排精确的读写交错（默认仍走真实文件）。
var (
	poolReadFile  = os.ReadFile
	poolWriteFile = atomicwrite.Write
)

// CooldownUntil 的两种来源。见 Account.CooldownSource。
const (
	CooldownSourceQuota    = "quota"
	CooldownSourceUpstream = "upstream"
)

// normalizeCooldownSource 归一冷却来源，并把加字段之前写入的旧数据分类。
// 旧数据没有标记，但额度冷却的 CooldownUntil 与 QuotaResetAt 精确相等，
// 可以据此无歧义地认出来。
func normalizeCooldownSource(source string, cooldownUntil, quotaResetAt int64) string {
	if cooldownUntil <= 0 {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(source)) {
	case CooldownSourceQuota:
		return CooldownSourceQuota
	case CooldownSourceUpstream:
		return CooldownSourceUpstream
	}
	if quotaResetAt > 0 && cooldownUntil == quotaResetAt {
		return CooldownSourceQuota
	}
	return CooldownSourceUpstream
}

// ModelCooldownError 表示当前模型的所有候选账号仍在上游限流窗口内。
// 与「账号整体冷却」区分：换模型还有救，不该降级打上游。
type ModelCooldownError struct {
	Model string
	Until int64
}

func (e *ModelCooldownError) Error() string {
	return fmt.Sprintf("CodeBuddy model rate limit: model=%s will reset at %s",
		e.Model, time.UnixMilli(e.Until).UTC().Format(time.RFC3339))
}

func (e *ModelCooldownError) Unwrap() error { return ErrAccountCoolingDown }

// RetryAfterHeader 给出建议的等待秒数（至少 1 秒）。
func (e *ModelCooldownError) RetryAfterHeader() string {
	secs := (e.Until - time.Now().UnixMilli()) / 1000
	if secs < 1 {
		secs = 1
	}
	return fmt.Sprintf("%d", secs)
}

func (a *Account) UnmarshalJSON(data []byte) error {
	type alias Account
	aux := &struct {
		Enabled *bool `json:"enabled"`
		*alias
	}{alias: (*alias)(a)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Enabled == nil {
		a.Enabled = true
		a.enabledSet = false
	} else {
		a.Enabled = *aux.Enabled
		a.enabledSet = true
	}
	return nil
}

type AuthStatus struct {
	LoggedIn     *bool  `json:"loggedIn,omitempty"`
	UserID       string `json:"userId,omitempty"`
	UserName     string `json:"userName,omitempty"`
	UserNickname string `json:"userNickname,omitempty"`
	AuthMode     string `json:"authMode,omitempty"`
}

// IdentityGuard records the outcome of WorkBuddy identity verification for
// an account. DriftFields only contains field names (never raw values).
type IdentityGuard struct {
	VerifiedAt  int64    `json:"verifiedAt,omitempty"`
	DriftAt     int64    `json:"driftAt,omitempty"`
	DriftFields []string `json:"driftFields,omitempty"`
	LastError   string   `json:"lastError,omitempty"`
}

type Account struct {
	ID                  string `json:"id"`
	Provider            string `json:"provider"`
	Label               string `json:"label"`
	Enabled             bool   `json:"enabled"`
	enabledSet          bool   `json:"-"`
	Source              string `json:"source"`
	Site                string `json:"site"`
	BaseURL             string `json:"baseUrl"`
	InternetEnvironment string `json:"internetEnvironment"`
	APIEndpoint         string `json:"apiEndpoint,omitempty"`
	ChatCompletionsPath string `json:"chatCompletionsPath,omitempty"`
	Domain              string `json:"domain,omitempty"`
	EnterpriseID        string `json:"enterpriseId,omitempty"`
	TenantID            string `json:"tenantId,omitempty"`
	DepartmentFullName  string `json:"departmentFullName,omitempty"`
	// DisplayName / EnterpriseUserName are optional local display names from
	// imported desktop credentials; they are never used as identity keys.
	DisplayName        string `json:"displayName,omitempty"`
	EnterpriseUserName string `json:"enterpriseUserName,omitempty"`
	Transport          string `json:"transport"`
	// Proxy 是该账号的专用出口（空 = 直连）。形如 socks5h://user:pass@host:port。
	// 绑死后不随请求漂移：同号换 IP 比同 IP 多号更容易触发风控。
	Proxy          string     `json:"proxy,omitempty"`
	AuthType       string     `json:"authType"`
	APIKey         string     `json:"apiKey,omitempty"`
	BearerToken    string     `json:"bearerToken,omitempty"`
	RefreshToken   string     `json:"refreshToken,omitempty"`
	TokenExpiresAt int64      `json:"tokenExpiresAt,omitempty"`
	CredentialHash string     `json:"credentialHash,omitempty"`
	AuthStatus     AuthStatus `json:"authStatus"`
	// Profile is the sanitized cached WorkBuddy profile (no raw tokens or
	// sensitive identifiers). Nil means never fetched.
	Profile         *profile.Profile `json:"profile,omitempty"`
	IdentityGuard   IdentityGuard    `json:"identityGuard,omitempty"`
	CreatedAt       int64            `json:"createdAt"`
	UpdatedAt       int64            `json:"updatedAt"`
	LastUsedAt      int64            `json:"lastUsedAt,omitempty"`
	LastSelectedAt  int64            `json:"lastSelectedAt,omitempty"`
	SuccessRequests int64            `json:"successRequests"`
	FailedRequests  int64            `json:"failedRequests"`
	LastError       string           `json:"lastError,omitempty"`
	CooldownUntil   int64            `json:"cooldownUntil,omitempty"`
	// CooldownSource 记录冷却的来由，决定它能不能自动解除：
	//   quota    —— 上游额度耗尽，冷却到 QuotaResetAt；余额恢复就成了脏数据，必须清掉。
	//   upstream —— 请求被上游限流，只能靠一次成功请求（MarkResult ok）解除。
	// 空值按 upstream 处理，兼容加字段之前写入的数据。
	CooldownSource string   `json:"cooldownSource,omitempty"`
	QuotaRemaining *float64 `json:"quotaRemaining,omitempty"`
	QuotaUnlimited bool     `json:"quotaUnlimited,omitempty"`
	QuotaResetAt   int64    `json:"quotaResetAt,omitempty"`
	QuotaCheckedAt int64    `json:"quotaCheckedAt,omitempty"`
	// QuotaSpentSinceCheck 是「上次向上游核实之后，本地累计记账的消耗」。
	// 用途有两个：
	//   1. 对账：与「服务端余额的变化量」比对，偏差大说明漏记/重复记（如套餐扣减）
	//   2. 观测：面板显示「本地认为花了多少」与「服务端掉了多少」
	//
	// QuotaRemaining 已在每次成功的 MarkResult 里按 credit 扣减，
	// 所以这个字段是**冗余的记账凭证**，不参与选号判断。
	QuotaSpentSinceCheck float64 `json:"quotaSpentSinceCheck,omitempty"`
	// quotaSpentTotal 是进程内单调递增的累计扣费基线，用于在途 billing 探测回包时扣掉探测期间刚完成的本地消耗。
	quotaSpentTotal float64 `json:"-"`

	ModelCooldowns map[string]int64 `json:"modelCooldowns,omitempty"`
}

type Store struct {
	Version   int       `json:"version"`
	Provider  string    `json:"provider"`
	NextIndex int       `json:"nextIndex"`
	Accounts  []Account `json:"accounts"`
}

type Selection struct {
	Source  string
	Account Account
	Index   int
	// Store is deprecated and intentionally left zero: Select no longer
	// deep-copies the whole pool for every selection. Callers needing a snapshot
	// should call Pool.Read/View.
	Store            Store
	BypassedCooldown bool // 全部账号冷却时降级选最快恢复者
	FreeModel        bool // 本次请求是 0 credit 免费模型（豁免 quota 保护）
	Model            string
	ModelRateLimited bool
	RequestID        string
}

// 额度事件的操作类型。取值必须与 decision 包一致：
// accounts 不 import decision（decision 是纯数据包，反过来依赖会绕圈），
// 一致性由 decision 包的跨包测试守住。
const (
	QuotaOpDeduct  = "deduct"
	QuotaOpClear   = "clear"
	QuotaOpRefresh = "refresh"
	QuotaOpImport  = "import"
	QuotaOpReset   = "reset"
)

// 允许把余额清成 nil 的理由。取值必须与 decision 的白名单一致
// （crosscheck_test.go 强制两套同步）。
const (
	ClearReasonQuotaRecovered  = "quota_recovered"  // 付费成功证明旧「耗尽」快照过期
	ClearReasonInvalidSnapshot = "invalid_snapshot" // 上游回包 NaN/Inf，只能清空
)

// 扣减被跳过的原因。值必须与 decision 的 DeductSkip* 一致。
const (
	DeductSkipQuotaUnknown = "quota_unknown" // 从未核实过余额，凭空造值只会误导下限判断
	DeductSkipUnlimited    = "unlimited"     // 不限量账号没有余额概念
	DeductSkipNoCredit     = "no_credit"     // credit<=0：免费模型或上游没回扣费字段
	// DeductSkipQuotaCleared：付费成功但走的是「清空额度快照」路径
	// （全冷却兜底 + 原本额度阻塞 + credit>0）。这条路径不扣减，
	// 因为它的语义是「旧快照已过期，重建」，不是记账。
	DeductSkipQuotaCleared = "quota_cleared"
)

// QuotaEvent 是一次额度状态变化。
type QuotaEvent struct {
	AccountID string
	RequestID string // 与 request 决策对账用（I2a）
	Op        string
	Before    *float64
	After     *float64
	Credit    float64
	// SpentSinceCheck 是变更前的本地累计消耗（refresh 用它做漂移对账）。
	SpentSinceCheck float64
	CheckedAtBefore int64
	CheckedAtAfter  int64
	Reason          string
	// Skipped 非空表示这次**没有扣减**，值说明原因（DeductSkip*）。
	Skipped string
}

// 选号路径来源。用于回答「多少流量走会话亲和，多少真正轮转」。
const (
	SelSourcePin         = "pin"
	SelSourcePreferQuota = "prefer_quota"
	SelSourceRotation    = "rotation"
)

// 选号跳过原因。I7 只校验「有跳过就必须有原因」，不校验具体 key，
// 但 key 必须稳定，否则面板的历史聚合会碎成很多行。
const (
	SkipDisabled      = "disabled"
	SkipNoCredentials = "no_credentials"
	SkipSiteMismatch  = "site_mismatch"
	SkipExcluded      = "excluded"
	SkipModelCooldown = "model_cooldown"
	SkipQuotaFloor    = "quota_floor"
	SkipQuotaBlocked  = "quota_blocked"
	SkipCoolingDown   = "cooldown"
	SkipIdentityDrift = "identity_drift"
)

// SelectionEvent 是一次选号（成功或失败都记，失败时 Chosen 为空）。
type SelectionEvent struct {
	RequestID string
	Site      string
	Model     string
	// Candidates 是池里「同站点、已启用、有凭据」的账号总数（口径用于展示）。
	Candidates int
	// Examined 是本次选号**真正检查过**的账号数。
	//
	// 与 Candidates 必须分开：轮转选号在遇到第一个可用号就返回，
	// 后面没被看的号既不算「跳过」也不该被要求交代。
	// 只用一个数字会让 I7 在健康池上稳定误报。
	Examined int
	Chosen   string
	Skipped  map[string]int
	// Source 说明这次选号走的是哪条路径：
	//   pin          会话软钉（指定账号，本就不检查别人）
	//   prefer_quota 按剩余额度最大选（快路径）
	//   rotation     顺序轮转（主循环）
	Source string
}

// Observer 接收额度与选号事件。
//
// 契约：**不得回调 Pool 的任何方法** —— 这些回调发生在 p.mu 持有期间，
// 回调进 Pool 会自死锁。实现方只应做内存记账或投递到自己的队列。
type Observer interface {
	ObserveQuota(QuotaEvent)
	ObserveSelection(SelectionEvent)
}

type Pool struct {
	observer Observer
	path     string

	// mu 保护内存态；persistMu 与写盘串行，避免并发 rename 冲突。
	mu     sync.RWMutex
	mem    Store
	loaded bool
	// deletedIDs 是尚未成功落盘的删除墓碑：Flush merge 绝不能从磁盘把它们
	// 复活；成功写入一个不含该 ID 的快照后清除。
	deletedIDs map[string]struct{}
	// degraded 表示身份漂移安全标记未能持久化，自动选号必须 fail-closed，
	// 直到主文件成功写入漂移状态。
	degraded bool
	// driftMarkerDegraded 表示启动时身份漂移 sidecar 已损坏并被隔离；丢失的
	// 漂移记录无法通过普通写入补回，本进程内自动选号保持 fail-closed，重启后
	// （损坏文件已隔离）可恢复。
	driftMarkerDegraded bool
	// mergeDisabled 在删除墓碑 sidecar 损坏后保持 fail-safe：此时无法知道哪些
	// 账号已被删除，Flush 不得再从磁盘合并账号，避免误复活已删除账号。
	mergeDisabled bool
	// fetchedAt 保存轻量 sidecar 中的 FetchedAt 覆盖值（id -> 毫秒时间戳），
	// 避免 no-op profile 刷新为了推进元数据而重写整个 accounts.json。
	fetchedAt map[string]int64
	closed    bool
	closeErr  error
	// gen 在每次内存态变更时递增；persistedGen 是最近一次成功落盘覆盖到的 gen。
	// dirty 由 gen > persistedGen 推导，避免「旧快照写盘却把 dirty 清掉」。
	gen          uint64
	persistedGen uint64
	dirReady     bool

	persistMu sync.Mutex
	// auxMu 串行化安全标记/墓碑 sidecar 的读写；锁顺序固定 auxMu -> mu。
	auxMu sync.Mutex
	// diskObserved/diskModTime/diskSize 记录本进程最近一次落盘或读取的
	// accounts.json 状态（仅 persistMu 下访问），用于跳过对未变磁盘文件的重复 readDisk。
	diskObserved bool
	diskModTime  time.Time
	diskSize     int64
	diskHash     [32]byte
	wakeCh       chan struct{}
	stopCh       chan struct{}
	doneCh       chan struct{}
	closeOnce    sync.Once

	// quotaFloorMilli 是选号时积分低于该值的账号直接跳过（0 = 不启用）。
	// 存「积分×1000」的整数（atomic 无 Float64 类型），管理台热更新时写入。
	quotaFloorMilli atomic.Int64
}

// SetQuotaFloor 热更新积分阈值（并发安全）。负值按 0 处理。
func (p *Pool) SetQuotaFloor(credits float64) {
	if p == nil {
		return
	}
	if credits < 0 {
		credits = 0
	}
	p.quotaFloorMilli.Store(int64(credits * 1000))
}

// QuotaFloor 返回当前阈值（积分）。
func (p *Pool) QuotaFloor() float64 {
	if p == nil {
		return 0
	}
	return float64(p.quotaFloorMilli.Load()) / 1000
}

func NewPool(path string) *Pool {
	p := &Pool{
		path:       path,
		mem:        EmptyStore(),
		deletedIDs: make(map[string]struct{}),
		wakeCh:     make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
	go p.flushLoop()
	return p
}

func (p *Pool) Path() string { return p.path }

func EmptyStore() Store {
	return Store{Version: 1, Provider: "codebuddy", NextIndex: 0, Accounts: []Account{}}
}

func cloneAccount(a Account) Account {
	a.AuthStatus.LoggedIn = cloneBoolPtr(a.AuthStatus.LoggedIn)
	a.ModelCooldowns = maps.Clone(a.ModelCooldowns)
	a.QuotaRemaining = cloneFloatPtr(a.QuotaRemaining)
	a.Profile = profile.Clone(a.Profile)
	a.IdentityGuard.DriftFields = append([]string(nil), a.IdentityGuard.DriftFields...)
	return a
}

// cloneAccountForSelection returns a snapshot safe to hand to a request
// handler without deep-copying every profile identity. Profile/Identity/slices
// are treated as immutable after publication; we copy the Profile struct and
// identity slice headers so caller-visible field changes cannot mutate the pool.
func cloneAccountForSelection(a Account) Account {
	a.AuthStatus.LoggedIn = cloneBoolPtr(a.AuthStatus.LoggedIn)
	a.ModelCooldowns = maps.Clone(a.ModelCooldowns)
	a.QuotaRemaining = cloneFloatPtr(a.QuotaRemaining)
	a.IdentityGuard.DriftFields = append([]string(nil), a.IdentityGuard.DriftFields...)
	if a.Profile != nil {
		p := *a.Profile
		if len(a.Profile.Identities) > 0 {
			p.Identities = append([]profile.Identity(nil), a.Profile.Identities...)
		}
		if len(a.Profile.Accounts) > 0 {
			p.Accounts = append([]profile.Identity(nil), a.Profile.Accounts...)
		}
		a.Profile = &p
	}
	return a
}

func cloneStore(store Store) Store {
	out := store
	// Always allocate a non-nil slice: an empty store must serialize as
	// "accounts":[] rather than null, otherwise the strict loader rejects the
	// next start as corrupt.
	out.Accounts = make([]Account, len(store.Accounts))
	for i := range store.Accounts {
		out.Accounts[i] = cloneAccount(store.Accounts[i])
	}
	return out
}

// mergeByID 把磁盘上本进程还没有的账号吸收进内存快照。
// 同一 id 以 mem 为准（热字段和凭据都是本进程正在服务的）；磁盘独有 id 追加；内存独有 id 保留。
func mergeByID(disk, mem Store) Store {
	return mergeByIDExcluding(disk, mem, nil)
}

// mergeByIDExcluding is mergeByID with deletion tombstones excluded so a
// failed Delete can never be resurrected by a background merge Flush.
func mergeByIDExcluding(disk, mem Store, exclude map[string]struct{}) Store {
	out := cloneStore(mem)
	index := make(map[string]struct{}, len(out.Accounts))
	for _, acc := range out.Accounts {
		if acc.ID != "" {
			index[acc.ID] = struct{}{}
		}
	}
	for _, acc := range disk.Accounts {
		if acc.ID == "" || !HasCredentials(acc) {
			continue
		}
		if _, banned := exclude[acc.ID]; banned {
			continue
		}
		if _, exists := index[acc.ID]; exists {
			continue
		}
		index[acc.ID] = struct{}{}
		out.Accounts = append(out.Accounts, acc)
	}
	return out
}

func (p *Pool) Read() (Store, error) {
	p.mu.RLock()
	if p.loaded {
		snap := cloneStore(p.mem)
		p.mu.RUnlock()
		return snap, nil
	}
	p.mu.RUnlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureLoadedLocked(); err != nil {
		return Store{}, err
	}
	return cloneStore(p.mem), nil
}

// CloneAccount returns a deep copy of account (pointer/map fields detached),
// for callers that need to retain an account read through View/ForEachAccount.
func CloneAccount(account Account) Account { return cloneAccount(account) }

// View invokes fn with a read-only view of the current in-memory store while
// the pool read lock is held. Unlike Read it does not deep-copy the store,
// which makes it suitable for read-only scans (summaries, filters, existence
// checks) on hot paths.
//
// Contract: fn must not mutate the store/accounts, retain the slices/maps/
// pointers it observes after returning (use CloneAccount), perform blocking
// I/O, or call any Pool method (that would deadlock on the held lock).
func (p *Pool) View(fn func(Store)) error {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	if p.loaded {
		defer p.mu.RUnlock()
		if fn != nil {
			fn(p.mem)
		}
		return nil
	}
	p.mu.RUnlock()
	// First use lazily loads from disk; ensureLoadedLocked requires the write lock.
	p.mu.Lock()
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return err
	}
	p.mu.Unlock()
	p.mu.RLock()
	defer p.mu.RUnlock()
	if fn != nil {
		fn(p.mem)
	}
	return nil
}

// ForEachAccount walks accounts with the same read-only/no-retain contract as
// View, without copying the whole store. Return false from fn to stop early.
func (p *Pool) ForEachAccount(fn func(Account) bool) error {
	if fn == nil {
		return nil
	}
	return p.View(func(store Store) {
		for _, account := range store.Accounts {
			if !fn(account) {
				return
			}
		}
	})
}

func (p *Pool) Write(store Store) (Store, error) {
	normalized := NormalizeStore(store)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Store{}, err
	}
	oldIDs := make(map[string]struct{}, len(p.mem.Accounts))
	for _, acc := range p.mem.Accounts {
		oldIDs[acc.ID] = struct{}{}
	}
	newIDs := make(map[string]struct{}, len(normalized.Accounts))
	for _, acc := range normalized.Accounts {
		newIDs[acc.ID] = struct{}{}
		delete(p.deletedIDs, acc.ID)
	}
	for id := range oldIDs {
		if _, kept := newIDs[id]; !kept && id != "" {
			p.deletedIDs[id] = struct{}{}
		}
	}
	p.mem = cloneStore(normalized)
	p.loaded = true
	p.gen++
	p.mu.Unlock()
	_ = p.syncDeletedMarker()
	if err := p.persist(false); err != nil {
		p.kickFlush()
		return Store{}, err
	}
	return cloneStore(normalized), nil
}

func (p *Pool) ensureLoadedLocked() error {
	if p.loaded {
		return nil
	}
	store, err := p.readDisk()
	if err != nil {
		return err
	}
	if p.deletedIDs == nil {
		p.deletedIDs = make(map[string]struct{})
	}
	if p.fetchedAt == nil {
		p.fetchedAt = make(map[string]int64)
	}
	pending := false
	deleted, err := readDeletedMarker(p.deletedMarkerPath())
	if err != nil {
		// A corrupt tombstone sidecar must not brick the whole pool. Quarantine
		// it and fail safe by disabling merge so disk-only accounts cannot be
		// resurrected without explicit operator action.
		p.mergeDisabled = true
		p.quarantineSidecar(p.deletedMarkerPath(), err)
		deleted = nil
	}
	if len(deleted) > 0 {
		drop := make(map[string]struct{}, len(deleted))
		for _, id := range deleted {
			drop[id] = struct{}{}
			p.deletedIDs[id] = struct{}{}
		}
		kept := make([]Account, 0, len(store.Accounts))
		for _, acc := range store.Accounts {
			if _, removed := drop[acc.ID]; removed {
				continue
			}
			kept = append(kept, acc)
		}
		store.Accounts = kept
		store = NormalizeStore(store)
		pending = true
	}
	drifts, err := readDriftMarker(p.driftMarkerPath())
	if err != nil {
		// We no longer know which accounts drifted: quarantine and keep
		// automatic selection fail-closed for this process (explicit AccountID
		// selection and management stay available).
		p.degraded = true
		p.driftMarkerDegraded = true
		p.quarantineSidecar(p.driftMarkerPath(), err)
		drifts = nil
	}
	if len(drifts) > 0 {
		for i := range store.Accounts {
			rec, ok := drifts[store.Accounts[i].ID]
			if !ok {
				continue
			}
			g := store.Accounts[i].IdentityGuard
			if g.DriftAt >= rec.DriftAt {
				continue
			}
			if g.DriftAt == 0 && g.VerifiedAt > rec.DriftAt {
				continue
			}
			if rec.DriftAt > g.DriftAt {
				g.DriftAt = rec.DriftAt
				g.DriftFields = append([]string(nil), rec.DriftFields...)
				g.LastError = rec.LastError
			}
			if rec.VerifiedAt > g.VerifiedAt {
				g.VerifiedAt = rec.VerifiedAt
			}
			if len(g.DriftFields) == 0 {
				g.DriftFields = []string{"identity"}
			}
			store.Accounts[i].IdentityGuard = normalizeIdentityGuard(g)
		}
		pending = true
	}
	if overrides, err := readFetchedAtSidecar(p.fetchedAtSidecarPath()); err != nil {
		p.quarantineSidecar(p.fetchedAtSidecarPath(), err)
	} else if len(overrides) > 0 {
		for id, ts := range overrides {
			p.fetchedAt[id] = ts
		}
		for i := range store.Accounts {
			if store.Accounts[i].Profile == nil {
				continue
			}
			if ts := overrides[store.Accounts[i].ID]; ts > store.Accounts[i].Profile.FetchedAt {
				store.Accounts[i].Profile.FetchedAt = ts
			}
		}
	}
	p.mem = store
	p.loaded = true
	p.gen = 0
	p.persistedGen = 0
	if pending {
		// Schedule a repair write so the marker is folded into accounts.json
		// and then cleared; until it succeeds the marker itself is fail-closed.
		p.gen = 1
		p.kickFlush()
	}
	return nil
}

func (p *Pool) readDisk() (Store, error) {
	data, err := poolReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return EmptyStore(), nil
	}
	if err != nil {
		return Store{}, err
	}
	store, err := decodeStoreStrict(data)
	if err != nil {
		return Store{}, fmt.Errorf("%w: refusing to load %s (last-good backup: %s): %v", ErrStoreCorrupt, p.path, backupPathFor(p.path), err)
	}
	if len(store.Accounts) > 0 {
		ensurePoolBackup(p.path, data)
	}
	return store, nil
}

// writeDiskLocked 写盘；调用方必须持有 persistMu，保证写入顺序与 p.path 一致。
func (p *Pool) writeDiskLocked(store Store) error {
	if !p.dirReady {
		if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
			return err
		}
		p.dirReady = true
	}
	payload, err := json.Marshal(store)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	rot := beginPoolBackupRotation(p.path)
	if err := poolWriteFile(p.path, payload, 0o600); err != nil {
		rot.abort()
		p.diskObserved = false
		return err
	}
	rot.commit(payload)
	if info, err := os.Stat(p.path); err == nil {
		p.diskObserved = true
		p.diskModTime = info.ModTime()
		p.diskSize = info.Size()
		p.diskHash = sha256.Sum256(payload)
	} else {
		p.diskObserved = false
	}
	return nil
}

func (p *Pool) markDirtyLocked() {
	p.gen++
	p.kickFlush()
}

func (p *Pool) kickFlush() {
	select {
	case p.wakeCh <- struct{}{}:
	default:
	}
}

// persist 串行化所有写盘，并在持锁后重新读取最新内存快照，
// 保证旧快照永远不会晚于新快照落盘。merge=true 用于 Flush：
// 吸收磁盘上本进程未持有的账号，但绝不把本进程已删除的账号合并回来。
func (p *Pool) persist(merge bool) error {
	p.persistMu.Lock()
	defer p.persistMu.Unlock()

	p.mu.Lock()
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return err
	}
	if p.gen <= p.persistedGen {
		p.mu.Unlock()
		return nil
	}
	snap := cloneStore(p.mem)
	snapGen := p.gen
	deleted := make(map[string]struct{}, len(p.deletedIDs))
	for id := range p.deletedIDs {
		deleted[id] = struct{}{}
	}
	p.mu.Unlock()

	var (
		disk     Store
		diskRead bool
	)
	merged := snap
	if merge && !p.mergeDisabled {
		needRead := true
		if p.diskObserved {
			if info, err := os.Stat(p.path); err == nil && info.Size() == p.diskSize && info.ModTime().Equal(p.diskModTime) {
				// Verify content hash as well: external writers can replace the
				// file with same size and restored mtime (cp -p/rsync -t).
				if data, err := poolReadFile(p.path); err == nil && sha256.Sum256(data) == p.diskHash {
					needRead = false
				}
			}
		}
		if needRead {
			d, err := p.readDisk()
			if err != nil {
				// Corrupt/unreadable disk must fail closed instead of being
				// overwritten by a merge Flush.
				return err
			}
			disk, diskRead = d, true
			merged = mergeByIDExcluding(disk, snap, deleted)
			if info, err := os.Stat(p.path); err == nil {
				p.diskObserved = true
				p.diskModTime = info.ModTime()
				p.diskSize = info.Size()
			} else {
				p.diskObserved = false
			}
		}
	}
	if err := p.writeDiskLocked(merged); err != nil {
		return err
	}
	p.afterWrite(merged, snap, snapGen, disk, diskRead)
	return nil
}

// persistSnapshot writes a previously captured snapshot without cloning the
// whole store again. If a newer in-memory generation exists by the time the
// persist lock is acquired, it falls back to the latest state so an older
// snapshot can never overwrite newer updates.
func (p *Pool) persistSnapshot(snap Store, snapGen uint64, onWriteError func()) error {
	if snapGen == 0 {
		return nil
	}
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.Lock()
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return err
	}
	if p.gen <= p.persistedGen {
		p.mu.Unlock()
		return nil
	}
	if p.gen != snapGen {
		snap = cloneStore(p.mem)
		snapGen = p.gen
	}
	p.mu.Unlock()
	if err := p.writeDiskLocked(snap); err != nil {
		if onWriteError != nil {
			onWriteError()
		}
		return err
	}
	p.afterWrite(snap, snap, snapGen, Store{}, false)
	return nil
}

func (p *Pool) Flush() error { return p.persist(true) }

func (p *Pool) Close() error {
	if p == nil {
		return nil
	}
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		close(p.stopCh)
		<-p.doneCh
		p.closeErr = p.Flush()
	})
	return p.closeErr
}

func (p *Pool) flushLoop() {
	// 250ms 防抖合并高频 MarkResult；失败后指数退避持续重试，成功后停止。
	defer close(p.doneCh)
	retryDelay := 100 * time.Millisecond
	const retryMax = 5 * time.Second
	var retryTimer *time.Timer
	var retryC <-chan time.Time
	stopRetry := func() {
		if retryTimer == nil {
			return
		}
		if !retryTimer.Stop() {
			select {
			case <-retryTimer.C:
			default:
			}
		}
		retryTimer = nil
		retryC = nil
	}
	armRetry := func() {
		stopRetry()
		retryTimer = time.NewTimer(retryDelay)
		retryC = retryTimer.C
		retryDelay *= 2
		if retryDelay > retryMax {
			retryDelay = retryMax
		}
	}
	drainWake := func() {
		for {
			select {
			case <-p.wakeCh:
			default:
				return
			}
		}
	}
	for {
		select {
		case <-p.stopCh:
			stopRetry()
			_ = p.Flush()
			return
		case <-p.wakeCh:
			stopRetry()
			retryDelay = 100 * time.Millisecond
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-timer.C:
			case <-p.stopCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				stopRetry()
				_ = p.Flush()
				return
			}
			drainWake()
			if err := p.Flush(); err != nil && p.hasPending() {
				armRetry()
			} else {
				stopRetry()
				retryDelay = 100 * time.Millisecond
			}
		case <-retryC:
			retryTimer = nil
			retryC = nil
			p.retryAuxMarkers()
			if err := p.Flush(); err != nil && p.hasPending() {
				armRetry()
			} else {
				stopRetry()
				retryDelay = 100 * time.Millisecond
			}
		}
	}
}

func (p *Pool) hasPending() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gen > p.persistedGen
}

func NormalizeStore(store Store) Store {
	out := EmptyStore()
	if store.Version > 0 {
		out.Version = store.Version
	}
	for _, raw := range store.Accounts {
		account := NormalizeAccount(raw, time.Now().UnixMilli())
		if !HasCredentials(account) {
			continue
		}
		out.Accounts = append(out.Accounts, account)
	}
	if len(out.Accounts) == 0 {
		out.NextIndex = 0
		return out
	}
	next := store.NextIndex % len(out.Accounts)
	if next < 0 {
		next += len(out.Accounts)
	}
	out.NextIndex = next
	return out
}

func NormalizeAccount(raw Account, now int64) Account {
	if now <= 0 {
		now = time.Now().UnixMilli()
	}
	site := config.NormalizeSite(raw.Site)
	if site == "" {
		site = inferSite(raw)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(raw.BaseURL), "/")
	if baseURL == "" {
		if site == "domestic" {
			baseURL = "https://www.codebuddy.cn"
		} else {
			baseURL = "https://www.codebuddy.ai"
		}
	}
	internet := strings.TrimSpace(raw.InternetEnvironment)
	if internet == "" {
		if site == "domestic" {
			internet = "domestic"
		} else {
			internet = "public"
		}
	}
	auth := AuthStatus{
		LoggedIn:     cloneBoolPtr(raw.AuthStatus.LoggedIn),
		UserID:       strutil.Compact(raw.AuthStatus.UserID),
		UserName:     strutil.Compact(raw.AuthStatus.UserName),
		UserNickname: strutil.Compact(raw.AuthStatus.UserNickname),
		AuthMode:     strutil.Compact(raw.AuthStatus.AuthMode),
	}
	bearer := strutil.Compact(raw.BearerToken)
	apiKey := strutil.Compact(raw.APIKey)
	authType := ""
	switch {
	case bearer != "":
		authType = "bearer"
	case apiKey != "":
		authType = "api_key"
	}
	credHash := strutil.Compact(raw.CredentialHash)
	if credHash == "" {
		credHash = hashSecret(bearer + apiKey)
	}
	identity := strutil.First(auth.UserID, auth.UserName, raw.Label)
	id := strutil.Compact(raw.ID)
	if id == "" {
		id = hashSecret(fmt.Sprintf("%s|%s|%s|%s", identity, credHash, baseURL, site))
	}
	created := raw.CreatedAt
	if created == 0 {
		created = now
	}
	updated := raw.UpdatedAt
	if updated == 0 {
		updated = now
	}
	label := strutil.Compact(raw.Label)
	if label == "" {
		label = strutil.First(SanitizeIdentityValue(auth.UserName), SanitizeIdentityValue(auth.UserID), "CodeBuddy "+id[:min(6, len(id))])
	}
	enabled := raw.Enabled
	if !raw.enabledSet && raw.ID == "" && raw.CreatedAt == 0 {
		enabled = true
	}
	transport := strutil.Compact(raw.Transport)
	if transport == "" {
		transport = config.DefaultTransport
	}
	if transport != "protocol_direct" {
		transport = config.DefaultTransport
	}

	// 保留非空出口配置，读取旧文件时也不能因配置错误悄悄回落到直连。
	proxy := strings.TrimSpace(raw.Proxy)

	expiresAt := raw.TokenExpiresAt
	rawEnterprise := strutil.Compact(raw.EnterpriseID)
	enterpriseID := profile.NormalizeEnterpriseID(rawEnterprise)
	personalEnterprise := isPersonalEnterpriseSentinel(rawEnterprise)
	if personalEnterprise {
		enterpriseID = ""
	}
	tenantID := profile.NormalizeEnterpriseID(strutil.Compact(raw.TenantID))
	departmentFullName := strutil.Compact(raw.DepartmentFullName)
	if personalEnterprise {
		tenantID = ""
		departmentFullName = ""
	} else if tenantID == "" {
		tenantID = enterpriseID
	}
	account := Account{
		ID:                   id,
		Provider:             "codebuddy",
		Label:                label,
		Enabled:              enabled,
		Source:               strutil.First(raw.Source, "pool"),
		Site:                 site,
		BaseURL:              baseURL,
		InternetEnvironment:  internet,
		APIEndpoint:          strings.TrimRight(strutil.Compact(raw.APIEndpoint), "/"),
		ChatCompletionsPath:  strutil.Compact(raw.ChatCompletionsPath),
		Domain:               strutil.Compact(raw.Domain),
		EnterpriseID:         enterpriseID,
		TenantID:             tenantID,
		DepartmentFullName:   departmentFullName,
		DisplayName:          SanitizeDisplayName(raw.DisplayName),
		EnterpriseUserName:   SanitizeDisplayName(raw.EnterpriseUserName),
		Transport:            transport,
		Proxy:                proxy,
		AuthType:             authType,
		APIKey:               apiKey,
		BearerToken:          bearer,
		RefreshToken:         strutil.Compact(raw.RefreshToken),
		TokenExpiresAt:       expiresAt,
		CredentialHash:       credHash,
		AuthStatus:           auth,
		Profile:              profile.Normalize(raw.Profile),
		IdentityGuard:        normalizeIdentityGuard(raw.IdentityGuard),
		CreatedAt:            created,
		UpdatedAt:            updated,
		LastUsedAt:           raw.LastUsedAt,
		LastSelectedAt:       raw.LastSelectedAt,
		SuccessRequests:      raw.SuccessRequests,
		FailedRequests:       raw.FailedRequests,
		LastError:            RedactPII(strutil.Compact(raw.LastError)),
		CooldownUntil:        raw.CooldownUntil,
		CooldownSource:       normalizeCooldownSource(raw.CooldownSource, raw.CooldownUntil, raw.QuotaResetAt),
		ModelCooldowns:       maps.Clone(raw.ModelCooldowns),
		QuotaRemaining:       cloneFloatPtr(raw.QuotaRemaining),
		QuotaUnlimited:       raw.QuotaUnlimited,
		QuotaResetAt:         raw.QuotaResetAt,
		QuotaCheckedAt:       raw.QuotaCheckedAt,
		QuotaSpentSinceCheck: raw.QuotaSpentSinceCheck,
		quotaSpentTotal:      raw.quotaSpentTotal,
	}
	return account
}

// isPersonalEnterpriseSentinel matches the same personal variants that
// profile.NormalizeEnterpriseID maps to empty (case/full-width/space/zero-width/
// NUL/control variants) so Account normalization keeps TenantID and
// DepartmentFullName consistent with the cleared EnterpriseID.
func isPersonalEnterpriseSentinel(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == 0 || unicode.Is(unicode.Cf, r) || unicode.IsControl(r) {
			continue
		}
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		case r == 0x3000:
			r = ' '
		}
		b.WriteRune(r)
	}
	return strings.EqualFold(strings.Join(strings.Fields(b.String()), ""), "personal")
}

// CreateAccount 构建规范化账号；未显式设置 enabled 时默认为 true。
func CreateAccount(raw Account) Account {
	now := time.Now().UnixMilli()
	if !raw.enabledSet {
		raw.Enabled = true
		raw.enabledSet = true
	}
	if raw.CreatedAt == 0 {
		raw.CreatedAt = now
	}
	raw.UpdatedAt = now
	if raw.Transport == "" {
		raw.Transport = config.DefaultTransport
	}
	return NormalizeAccount(raw, now)
}

func HasCredentials(account Account) bool {
	return strutil.Compact(account.BearerToken) != "" || strutil.Compact(account.APIKey) != ""
}

// AccountEffectiveUserID returns the authoritative WorkBuddy uid for the
// account: Profile.UID wins when present, otherwise the legacy
// authStatus.UserID is used as a fallback.
func AccountEffectiveUserID(account Account) string {
	if account.Profile != nil {
		if uid := strings.TrimSpace(account.Profile.UID); uid != "" {
			return uid
		}
	}
	return strings.TrimSpace(account.AuthStatus.UserID)
}

// ProfileIdentityDriftFields compares a locally bound account identity with a
// freshly fetched profile and returns the safe field names that conflict.
// Empty/unknown values on either side never count as drift. The field order
// is stable: uid, type, enterpriseId, departmentFullName, idp.
func ProfileIdentityDriftFields(account Account, fetched profile.Profile) []string {
	var fields []string
	localUID := ""
	if account.Profile != nil {
		localUID = strings.TrimSpace(account.Profile.UID)
	}
	if localUID == "" {
		if legacy := strings.TrimSpace(account.AuthStatus.UserID); profile.IsWorkBuddyUID(legacy) {
			localUID = legacy
		}
	}
	freshUID := strings.TrimSpace(fetched.UID)
	if localUID != "" && freshUID != "" && localUID != freshUID {
		fields = append(fields, "uid")
	}
	localType := ""
	if account.Profile != nil {
		localType = strings.ToLower(strings.TrimSpace(strutil.First(account.Profile.AccountType, account.Profile.Type)))
	}
	freshType := strings.ToLower(strings.TrimSpace(strutil.First(fetched.AccountType, fetched.Type)))
	if localType != "" && freshType != "" && localType != freshType {
		fields = append(fields, "type")
	}
	localEnt := ""
	if account.Profile != nil {
		localEnt = profile.NormalizeEnterpriseID(account.Profile.EnterpriseID)
	}
	if localEnt == "" {
		localEnt = profile.NormalizeEnterpriseID(account.EnterpriseID)
	}
	freshEnt := profile.NormalizeEnterpriseID(fetched.EnterpriseID)
	if localEnt != "" && freshEnt != "" && localEnt != freshEnt {
		fields = append(fields, "enterpriseId")
	}
	localDept := ""
	if account.Profile != nil {
		localDept = strings.TrimSpace(account.Profile.DepartmentFullName)
	}
	if localDept == "" {
		localDept = strings.TrimSpace(account.DepartmentFullName)
	}
	freshDept := strings.TrimSpace(fetched.DepartmentFullName)
	if localDept != "" && freshDept != "" && localDept != freshDept {
		fields = append(fields, "departmentFullName")
	}
	localIDP := ""
	if account.Profile != nil {
		localIDP = strings.TrimSpace(account.Profile.IDP)
	}
	freshIDP := strings.TrimSpace(fetched.IDP)
	if localIDP != "" && freshIDP != "" && !strings.EqualFold(localIDP, freshIDP) {
		fields = append(fields, "idp")
	}
	return fields
}

var allowedIdentityDriftFields = []string{"uid", "type", "enterpriseId", "departmentFullName", "idp"}

func normalizeIdentityGuard(g IdentityGuard) IdentityGuard {
	out := IdentityGuard{VerifiedAt: g.VerifiedAt, DriftAt: g.DriftAt, LastError: strutil.Truncate(RedactPII(g.LastError), 300)}
	if g.DriftAt > 0 {
		seen := map[string]bool{}
		for _, f := range g.DriftFields {
			seen[strings.TrimSpace(f)] = true
		}
		for _, name := range allowedIdentityDriftFields {
			if seen[name] {
				out.DriftFields = append(out.DriftFields, name)
			}
		}
		if len(out.DriftFields) == 0 {
			out.DriftFields = []string{"identity"}
		}
	}
	return out
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	return new(*v)
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	return new(*v)
}

const quotaCacheMaxAge = 6 * time.Hour

// QuotaBlocked reports whether cached billing says the account is exhausted until QuotaResetAt.
func QuotaBlocked(account Account, nowMillis int64) bool {
	return quotaBlockedFloor(account, nowMillis, 0)
}

// quotaSnapshotAuthoritative 回答「这份余额快照值不值得信」。
//
// 两个判定（QuotaBelowFloor / quotaBlockedFloor）必须共用它：
// 同一份数据一处拦住、另一处放行，就是 2026-11 那个额度后门的成因
// （checkedAt==0 时 QuotaBelowFloor 放行、quotaBlockedFloor 拦住）。
//
// 规则：
//   - 不限量 / 余额未知（nil）      → 不可信（nil 按设计放行）
//   - 重置时刻已过（resetAt<=now）  → 不可信
//   - 快照超过 6 小时              → 不可信（先去刷新，别拿旧值判死）
//   - checkedAt==0 不特殊对待：值本身可信、时间未知，释放交给上面的两条
func quotaSnapshotAuthoritative(account Account, nowMillis int64) bool {
	if account.QuotaUnlimited || account.QuotaRemaining == nil {
		return false
	}
	if account.QuotaResetAt > 0 && account.QuotaResetAt <= nowMillis {
		return false
	}
	if account.QuotaCheckedAt > 0 && nowMillis-account.QuotaCheckedAt > quotaCacheMaxAge.Milliseconds() {
		return false
	}
	return true
}

// QuotaBelowFloor 报告账号积分是否低于阈值（floor>0 时启用）。
// 低于阈值 = 不再参与选号，即使还没到 0——避免把号打到负数或触发上游风控。
func QuotaBelowFloor(account Account, nowMillis int64, floor float64) bool {
	if floor <= 0 || !quotaSnapshotAuthoritative(account, nowMillis) {
		return false
	}
	return *account.QuotaRemaining < floor
}

func quotaBlockedFloor(account Account, nowMillis int64, floor float64) bool {
	if !quotaSnapshotAuthoritative(account, nowMillis) {
		return false
	}
	return *account.QuotaRemaining <= floor
}

func unavailableUntil(account Account, nowMillis int64, model string) int64 {
	return unavailableUntilForModel(account, nowMillis, model, false)
}

// unavailableUntilForModel 与 unavailableUntil 相同，但免费模型忽略 quota 来源
// 冷却与额度耗尽阻塞（上游/模型级冷却仍然生效）。
func unavailableUntilForModel(account Account, nowMillis int64, model string, freeModel bool) int64 {
	cooldown := account.CooldownUntil
	if freeModel && account.CooldownSource == CooldownSourceQuota {
		cooldown = 0
	}
	until := max(cooldown, account.ModelCooldowns[model])
	if !freeModel && QuotaBlocked(account, nowMillis) {
		until = max(until, account.QuotaResetAt)
	}
	return until
}

// UsableForModel 是「这个号现在能不能真的被 Select 选中」的唯一判据。
//
// 之前网关里有 5 份各自实现的候选筛选（listSelectableAccounts /
// nextSelectableAccount / hasAlternativeAccount / siteHasUsableAccount /
// listQuotaRefreshCandidates），检查项各不相同，导致同一个号在一处算「可用」、
// 在另一处算「不可用」。典型后果：换号重试挑中一个额度已耗尽的号，
// 白打一次上游再失败。任何判断候选的代码都必须走这里。
//
// 注意：这里不包含 Select 的「全冷却兜底」——那个兜底只在确实无号时降级，
// 不属于「有可用候选」的语义。
func UsableForModel(account Account, nowMillis int64, model string, floor float64) bool {
	return UsableForModelEx(account, nowMillis, model, floor, false)
}

// UsableForModelEx 是 UsableForModel 的免费模型感知版本：freeModel=true 时
// 忽略积分下限、额度耗尽阻塞与 quota 来源冷却保护。
func UsableForModelEx(account Account, nowMillis int64, model string, floor float64, freeModel bool) bool {
	if !account.Enabled || !HasCredentials(account) {
		return false
	}
	if account.IdentityGuard.DriftAt > 0 {
		return false
	}
	if !freeModel && QuotaBelowFloor(account, nowMillis, floor) {
		return false
	}
	return unavailableUntilForModel(account, nowMillis, model, freeModel) <= nowMillis
}

// deductQuotaLocked 按上游实际扣费扣减余额并累计记账。
//
// 调用方必须已持有 p.mu 且已确认 ok==true。
//
// 三种情况跳过扣减（都不猜）：
//   - credit <= 0：免费额度/套餐内请求，或上游没返回扣费字段
//   - QuotaUnlimited：不限量账号没有余额概念
//   - QuotaRemaining == nil：从未核实过余额，凭空造一个值只会误导下限判断
//
// 允许扣成负数：宁可多算，不可少算。负数会让下限立刻拦住该账号，
// 而「保守地不扣」会让账号继续被打穿。
func (p *Pool) deductQuotaLocked(account *Account, credit float64, requestID string) {
	if account == nil {
		return
	}
	// 跳过的三种情形都要发事件并带上原因：I2a 靠它区分
	// 「设计内扣不了」与「上游收费了但扣减没跑」。
	switch {
	case math.IsNaN(credit) || math.IsInf(credit, 0) || credit <= 0:
		p.emitDeductSkipped(account, requestID, DeductSkipNoCredit)
		return
	case account.QuotaUnlimited:
		p.emitDeductSkipped(account, requestID, DeductSkipUnlimited)
		return
	case account.QuotaRemaining == nil:
		p.emitDeductSkipped(account, requestID, DeductSkipQuotaUnknown)
		return
	}
	before := *account.QuotaRemaining
	next := before - credit
	spent := account.QuotaSpentSinceCheck + credit
	total := account.quotaSpentTotal + credit
	if math.IsNaN(next) || math.IsInf(next, 0) || math.IsNaN(spent) || math.IsInf(spent, 0) {
		return
	}
	account.QuotaRemaining = &next
	account.QuotaSpentSinceCheck = spent
	if !math.IsNaN(total) && !math.IsInf(total, 0) {
		account.quotaSpentTotal = total
	}
	beforeCopy, afterCopy := before, next
	p.emitQuota(QuotaEvent{
		AccountID: account.ID, RequestID: requestID, Op: QuotaOpDeduct,
		Before: &beforeCopy, After: &afterCopy,
		Credit:          credit,
		SpentSinceCheck: spent,
		CheckedAtBefore: account.QuotaCheckedAt,
		CheckedAtAfter:  account.QuotaCheckedAt,
	})
}

// emitDeductSkipped 报告「这次请求没有扣减」及其原因。
// Before/After 相同 ⇒ I1 不会误当成清空；Credit 保留上游值供 I2a 对账。
func (p *Pool) emitDeductSkipped(account *Account, requestID, reason string) {
	var remaining *float64
	if account.QuotaRemaining != nil {
		v := *account.QuotaRemaining
		remaining = &v
	}
	p.emitQuota(QuotaEvent{
		AccountID: account.ID, RequestID: requestID, Op: QuotaOpDeduct,
		Before: remaining, After: remaining,
		Skipped: reason,
	})
}

// clearQuotaCache 清空额度快照。
//
// 只在「真实扣费成功 + 全冷却兜底 + 原本额度阻塞」时触发（见 MarkResult）。
// 清空后该号会短暂处于「未知」状态并放行，靠下一次 billing 探测重建数字；
// 这条路径罕见，且已排除免费模型（credit=0 不清空）。
func (p *Pool) clearQuotaCache(account *Account, reason, requestID string) {
	if account == nil {
		return
	}
	var before *float64
	if account.QuotaRemaining != nil {
		v := *account.QuotaRemaining
		before = &v
	}
	checkedAtBefore, spentBefore := account.QuotaCheckedAt, account.QuotaSpentSinceCheck
	account.QuotaRemaining = nil
	account.QuotaUnlimited = false
	account.QuotaResetAt = 0
	account.QuotaCheckedAt = 0
	account.QuotaSpentSinceCheck = 0
	p.emitQuota(QuotaEvent{
		AccountID: account.ID, RequestID: requestID, Op: QuotaOpClear,
		Before: before, After: nil,
		SpentSinceCheck: spentBefore,
		CheckedAtBefore: checkedAtBefore, CheckedAtAfter: 0,
		Reason: reason,
	})
}

// emitQuota 把额度事件交给观察者。调用时可能持有 p.mu —— 观察者不得回调 Pool。
func (p *Pool) emitQuota(e QuotaEvent) {
	if p != nil && p.observer != nil {
		p.observer.ObserveQuota(e)
	}
}

// SetObserver 安装事件观察者；传 nil 关闭。
func (p *Pool) SetObserver(o Observer) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.observer = o
	p.mu.Unlock()
}

func (p *Pool) Select(opts SelectOptions) (Selection, error) {
	floor := p.QuotaFloor()
	return p.selectFloor(opts, floor)
}

func (p *Pool) selectFloor(opts SelectOptions, floor float64) (Selection, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return Selection{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		return Selection{}, err
	}
	if opts.AccountID == "" && (p.degraded || p.driftMarkerDegraded) {
		return Selection{}, ErrIdentityGuardDegraded
	}
	store := p.mem
	now := time.Now().UnixMilli()
	if opts.AccountID != "" {
		for i, account := range store.Accounts {
			if account.ID != opts.AccountID {
				continue
			}
			if !account.Enabled {
				return Selection{}, fmt.Errorf("%w: %s", ErrAccountDisabled, opts.AccountID)
			}
			if !HasCredentials(account) {
				return Selection{}, fmt.Errorf("%w: %s", ErrNoCredentials, opts.AccountID)
			}
			if opts.Site != "" && config.NormalizeSite(account.Site) != config.NormalizeSite(opts.Site) {
				return Selection{}, fmt.Errorf("CodeBuddy account site mismatch: account=%s, configured=%s", account.Site, config.NormalizeSite(opts.Site))
			}
			if !opts.FreeModel && QuotaBelowFloor(account, now, floor) {
				return Selection{}, fmt.Errorf("%w: %s", ErrQuotaBelowFloor, opts.AccountID)
			}
			if opts.CheckCooldown && unavailableUntilForModel(account, now, opts.Model, opts.FreeModel) > now {
				return Selection{}, fmt.Errorf("%w: %s", ErrAccountCoolingDown, opts.AccountID)
			}
			store.Accounts[i].LastSelectedAt = now
			p.mem = store
			p.markDirtyLocked()
			// 指定账号（会话软钉 / 固定 Key）也是「选号」：只检查了 1 个号、
			// 没有跳过任何人，但仍必须记录 —— 否则这条路径的流量在决策日志里
			// 完全不可见（实测占多数请求）。
			p.emitSelection(SelectionEvent{
				RequestID:  opts.RequestID,
				Site:       opts.Site,
				Model:      opts.Model,
				Candidates: len(store.Accounts),
				Examined:   1,
				Chosen:     store.Accounts[i].ID,
				Source:     SelSourcePin,
			})
			return Selection{Source: "pool", Account: cloneAccountForSelection(store.Accounts[i]), Index: i, FreeModel: opts.FreeModel, Model: opts.Model, RequestID: opts.RequestID}, nil
		}
		return Selection{}, fmt.Errorf("%w: %s", ErrAccountNotFound, opts.AccountID)
	}

	if len(store.Accounts) == 0 {
		// 与「全被拦住」保持同一诊断口径：candidates=0 且无跳过原因，
		// 一眼看出是真没配号，而不是额度/冷却把整池挡住了。
		p.emitSelection(SelectionEvent{RequestID: opts.RequestID, Site: opts.Site, Model: opts.Model, Candidates: 0})
		return Selection{}, fmt.Errorf("%w (candidates=0)", ErrNoAccounts)
	}
	exclude := map[string]struct{}{}
	for _, id := range opts.ExcludeIDs {
		exclude[id] = struct{}{}
	}
	if opts.PreferQuota {
		if sel, ok := p.pickHighestQuotaLocked(&store, now, opts.Site, opts.Model, opts.RequestID, exclude, opts.FreeModel); ok {
			p.mem = store
			p.markDirtyLocked()
			return sel, nil
		}
	}
	var (
		fallbackIdx   = -1
		fallbackUntil int64
		// modelResetAt 记录「该模型」最早解除限流的时刻，用于区分
		// 「号池真空了」与「只是这个模型在限流窗口内」。
		modelResetAt int64
		// skipped 记每个「看过但没选」的号的原因。
		// 成功时也要交（「成功了但跳过了 5 个号」正是某个号悄悄坏掉的唯一线索）。
		skipped = map[string]int{}
		// examined 记本次**真正检查过**几个号。轮转会在第一个可用号返回，
		// 只用一个「总数」会让 I7 在健康池上稳定误报。
		examined = 0
	)
	// candidates 用**全部账号数**，与 skipped 的统计域必须一致：
	// 主循环对所有账号逐条计数跳过原因（含禁用、无凭据、跨站点），
	// 若这里过滤一遍，I7 的「原因总数 == 分母」就永远对不上。
	// 对外的「同站点可用号」由面板另算。
	candidates := len(store.Accounts)
	for offset := 0; offset < len(store.Accounts); offset++ {
		idx := (store.NextIndex + offset) % len(store.Accounts)
		account := store.Accounts[idx]
		examined++
		if !account.Enabled {
			skipped[SkipDisabled]++
			continue
		}
		if !HasCredentials(account) {
			skipped[SkipNoCredentials]++
			continue
		}
		if opts.Site != "" && config.NormalizeSite(account.Site) != config.NormalizeSite(opts.Site) {
			skipped[SkipSiteMismatch]++
			continue
		}
		if _, skip := exclude[account.ID]; skip {
			skipped[SkipExcluded]++
			continue
		}
		if account.IdentityGuard.DriftAt > 0 {
			skipped[SkipIdentityDrift]++
			continue
		}
		// 上游已明确限制该模型：不能借「全冷却降级」提前再打一次上游，
		// 只记录解除时刻，供调用方返回 Retry-After。
		if until := account.ModelCooldowns[opts.Model]; until > now {
			if modelResetAt == 0 || until < modelResetAt {
				modelResetAt = until
			}
			skipped[SkipModelCooldown]++
			continue
		}
		// The floor is a hard exclusion, never an all-cooling fallback candidate.
		//
		// QuotaBlocked 也要算进来：它判的是「上游已明确说余额耗尽、且重置未到」。
		// 这类号成为「全冷却兜底」候选的唯一后果就是白打一次上游换 429，
		// 更糟的是它一旦侥幸成功（免费模型）就会触发 clearQuotaCache，
		// 把「额度耗尽」这个事实抹掉。
		if !opts.FreeModel && QuotaBelowFloor(account, now, floor) {
			skipped[SkipQuotaFloor]++
			continue
		}
		if !opts.FreeModel && QuotaBlocked(account, now) {
			skipped[SkipQuotaBlocked]++
			continue
		}
		if blockedUntil := unavailableUntilForModel(account, now, opts.Model, opts.FreeModel); blockedUntil > now {
			if blockedUntil > 0 && (fallbackIdx < 0 || blockedUntil < fallbackUntil) {
				fallbackIdx = idx
				fallbackUntil = blockedUntil
			}
			skipped[SkipCoolingDown]++
			continue
		}
		store.Accounts[idx].LastSelectedAt = now
		store.NextIndex = (idx + 1) % len(store.Accounts)
		p.mem = store
		p.markDirtyLocked()
		p.emitSelection(SelectionEvent{RequestID: opts.RequestID, Site: opts.Site, Model: opts.Model, Candidates: candidates, Examined: examined, Chosen: store.Accounts[idx].ID, Skipped: cloneCounts(skipped), Source: SelSourceRotation})
		return Selection{Source: "pool", Account: cloneAccountForSelection(store.Accounts[idx]), Index: idx, FreeModel: opts.FreeModel, Model: opts.Model, RequestID: opts.RequestID}, nil
	}
	// 全部候选都只是「这个模型」在限流窗口内 ⇒ 不降级、明确报错。
	if modelResetAt > 0 && fallbackIdx < 0 {
		p.emitSelection(SelectionEvent{RequestID: opts.RequestID, Site: opts.Site, Model: opts.Model, Candidates: candidates, Examined: examined, Skipped: cloneCounts(skipped), Source: SelSourceRotation})
		return Selection{}, &ModelCooldownError{Model: opts.Model, Until: modelResetAt}
	}
	if fallbackIdx >= 0 {
		// 兜底候选在循环里被计过 SkipCoolingDown，但它现在是**选中的号**，
		// 不该再算「被跳过」——否则 I7 的「原因覆盖 Examined-1」判据
		// 会因 sum == Examined 而稳定误报（池内 ≥2 号时必现）。
		if skipped[SkipCoolingDown] > 0 {
			skipped[SkipCoolingDown]--
			if skipped[SkipCoolingDown] == 0 {
				delete(skipped, SkipCoolingDown)
			}
		}
		store.Accounts[fallbackIdx].LastSelectedAt = now
		store.NextIndex = (fallbackIdx + 1) % len(store.Accounts)
		p.mem = store
		p.markDirtyLocked()
		p.emitSelection(SelectionEvent{RequestID: opts.RequestID, Site: opts.Site, Model: opts.Model, Candidates: candidates, Examined: examined, Chosen: store.Accounts[fallbackIdx].ID, Skipped: cloneCounts(skipped), Source: SelSourceRotation})
		return Selection{
			Source:           "pool",
			Account:          cloneAccountForSelection(store.Accounts[fallbackIdx]),
			Index:            fallbackIdx,
			BypassedCooldown: true,
			FreeModel:        opts.FreeModel,
			Model:            opts.Model,
			RequestID:        opts.RequestID,
		}, nil
	}
	p.emitSelection(SelectionEvent{RequestID: opts.RequestID, Site: opts.Site, Model: opts.Model, Candidates: candidates, Examined: examined, Skipped: cloneCounts(skipped), Source: SelSourceRotation})
	// 报错带上计数：「真没配账号」与「全被额度/冷却拦住」必须能区分，
	// 否则排查时会先怀疑配置而不是额度。errors.Is(ErrNoAccounts) 仍成立。
	detail := formatSkipCounts(skipped)
	if opts.Site != "" {
		return Selection{}, fmt.Errorf("%w for site=%s (candidates=%d%s)", ErrNoAccounts, config.NormalizeSite(opts.Site), candidates, detail)
	}
	return Selection{}, fmt.Errorf("%w (candidates=%d%s)", ErrNoAccounts, candidates, detail)
}

// cloneCounts 复制跳过原因直方图（调用方可能在锁释放后继续用）。
func cloneCounts(in map[string]int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// formatSkipCounts 把直方图渲染成 ` quota_floor=2 cooldown=1` 形式（含前导空格）。
func formatSkipCounts(counts map[string]int) string {
	if len(counts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys) // 稳定输出，便于测试断言与日志比对
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(" ")
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(strconv.Itoa(counts[k]))
	}
	return b.String()
}

// emitSelection 把选号事件交给观察者。调用时持有 p.mu —— 观察者不得回调 Pool。
func (p *Pool) emitSelection(e SelectionEvent) {
	if p != nil && p.observer != nil {
		p.observer.ObserveSelection(e)
	}
}

func quotaScore(account Account) (float64, bool) {
	if account.QuotaUnlimited {
		return 1e18, true
	}
	if account.QuotaRemaining == nil {
		return 0, false
	}
	return *account.QuotaRemaining, true
}

func (p *Pool) pickHighestQuotaLocked(store *Store, now int64, site, model, requestID string, exclude map[string]struct{}, freeModel bool) (Selection, bool) {
	floor := p.QuotaFloor()
	bestIdx := -1
	var bestRemaining float64
	hasQuota := false
	for i, account := range store.Accounts {
		if !account.Enabled || !HasCredentials(account) {
			continue
		}
		if site != "" && config.NormalizeSite(account.Site) != config.NormalizeSite(site) {
			continue
		}
		if _, skip := exclude[account.ID]; skip {
			continue
		}
		if account.IdentityGuard.DriftAt > 0 {
			continue
		}
		if !freeModel && QuotaBelowFloor(account, now, floor) {
			continue
		}
		if unavailableUntilForModel(account, now, model, freeModel) > now {
			continue
		}
		remaining, ok := quotaScore(account)
		if !ok {
			continue
		}
		if !hasQuota || remaining > bestRemaining {
			hasQuota = true
			bestRemaining = remaining
			bestIdx = i
		}
	}
	if !hasQuota || bestIdx < 0 {
		return Selection{}, false
	}
	store.Accounts[bestIdx].LastSelectedAt = now
	store.NextIndex = (bestIdx + 1) % len(store.Accounts)
	// 这条快路径同样「选了 1 个号」，也要交代（虽然它不检查其余号），
	// 更要紧的是必须把 RequestID 带下去 —— 否则后续 deduct 事件没有
	// requestID，I2a 就永远对不上账（上线首分钟即复现过）。
	p.emitSelection(SelectionEvent{
		RequestID: requestID, Site: site, Model: model,
		Candidates: len(store.Accounts), Examined: 1,
		Chosen: store.Accounts[bestIdx].ID,
		Source: SelSourcePreferQuota,
	})
	return Selection{
		Source: "pool", Account: cloneAccountForSelection(store.Accounts[bestIdx]),
		Index: bestIdx, FreeModel: freeModel, Model: model,
		RequestID: requestID,
	}, true
}

type SelectOptions struct {
	AccountID     string
	Site          string
	ExcludeIDs    []string
	PreferQuota   bool
	Model         string
	RequestID     string // 代理请求 ID，透传进 Selection 供额度对账
	CheckCooldown bool   // 会话软钉号检查冷却；显式固定账号仍可直接请求。
	// FreeModel 表示本次请求使用不计费（0 credit）的免费模型：不应用积分下限、
	// 额度耗尽阻塞与 quota 来源冷却保护，但仍尊重普通/模型级上游冷却。
	FreeModel bool
}

// InCooldown reports whether the account is temporarily excluded from pool rotation.
func InCooldown(account Account, nowMillis int64) bool {
	return account.CooldownUntil > 0 && account.CooldownUntil > nowMillis
}

// MarkResult 记一次请求结果。
//
// credit 是上游本次实际扣费（Usage.Credit）。>0 时立即从 QuotaRemaining 扣减，
// 让积分下限（QuotaBelowFloor）在**每次请求后**就生效，而不是等下一次
// 轮询刷新（quotaCacheMaxAge 默认 6 小时，期间账号可能被打穿）。
//
// 为什么必须这样：2026-11-16 实测账号 70b8cc3ac591cef7 连续 70 次请求
// 全部成功、累计扣费 21.90 直到 rem=0，全程没有被下限 20 拦住 ——
// 因为余额只在 6 小时一次的轮询里更新。
//
// credit<=0 时不做任何扣减（22.9% 的请求扣费为 0，属免费/套餐内额度；
// 失败请求也不能扣）。无法判断时不猜 —— 猜错会误伤可用账号。
func (p *Pool) MarkResult(selection Selection, ok bool, errMsg string, cooldown time.Duration, credit float64) error {
	if selection.Source != "pool" || selection.Account.ID == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	for i := range p.mem.Accounts {
		if p.mem.Accounts[i].ID != selection.Account.ID {
			continue
		}
		p.mem.Accounts[i].LastUsedAt = now
		if ok {
			p.mem.Accounts[i].SuccessRequests++
			p.mem.Accounts[i].LastError = ""
			// 只有免费模型请求（selection.FreeModel）且 credit<=0 的成功不能证明
			// 额度冷却已恢复；保留 quota 来源冷却，避免免费请求把付费模型的积分
			// 保护清掉。付费模型缺失 billing credit（credit=0）仍按原逻辑清除。
			preserveQuotaCooldown := selection.FreeModel && credit <= 0 &&
				p.mem.Accounts[i].CooldownSource == CooldownSourceQuota
			if !preserveQuotaCooldown {
				p.mem.Accounts[i].CooldownUntil = 0
				p.mem.Accounts[i].CooldownSource = ""
			}
			p.mem.Accounts[i].ModelCooldowns = maps.Clone(p.mem.Accounts[i].ModelCooldowns)
			delete(p.mem.Accounts[i].ModelCooldowns, selection.Model)
			// 全冷却降级打成功且原本是「额度耗尽阻塞」快照时，说明旧快照已过期，清空它；
			// 普通 upstream 冷却降级恢复时必须保留有效正余额并正常扣减，否则会抹掉积分下限保护。
			wasQuotaBlocked := QuotaBlocked(p.mem.Accounts[i], now)
			// credit > 0 是必须的：免费模型（credit=0）打成功只能证明
			// 「这个模型不花钱」，**不能证明余额恢复了**。只有真实扣费
			// 成功（说明上游真的扣了钱还允许继续）才说明旧快照过期。
			// 不加这一条，免费模型就是清空额度快照的稳定钥匙。
			if selection.BypassedCooldown && wasQuotaBlocked && credit > 0 {
				p.clearQuotaCache(&p.mem.Accounts[i], ClearReasonQuotaRecovered, selection.RequestID)
			} else {
				p.deductQuotaLocked(&p.mem.Accounts[i], credit, selection.RequestID)
			}
		} else {
			p.mem.Accounts[i].FailedRequests++
			p.mem.Accounts[i].LastError = strutil.Truncate(RedactPII(errMsg), 600)
			if cooldown > 0 {
				if selection.ModelRateLimited && selection.Model != "" {
					cooldowns := maps.Clone(p.mem.Accounts[i].ModelCooldowns)
					if cooldowns == nil {
						cooldowns = make(map[string]int64)
					}
					cooldowns[selection.Model] = now + cooldown.Milliseconds()
					p.mem.Accounts[i].ModelCooldowns = cooldowns
				} else {
					until := now + cooldown.Milliseconds()
					// 额度类失败时调用方（resolveFailureCooldown）已经用上游 billing
					// 快照把 CooldownUntil 对齐到 QuotaResetAt 并标了 quota 来源。
					// 这里必须让位，否则每次真实 429 都会把可自愈的额度冷却改回
					// upstream，自愈逻辑等于没写（旧实现就是这么废掉两个号的）。
					//
					// 判据不能比时间戳：until 是 now+cooldown，而 quota 冷却记的是
					// 上游给的 resetAt，两次取 now 之间有毫秒级漂移，精确比较会误判。
					// 只要现有冷却还没到期、且来源是 quota，就说明额度探测给出的
					// 时间窗仍然有效，保留它。
					keepQuota := p.mem.Accounts[i].CooldownSource == CooldownSourceQuota &&
						p.mem.Accounts[i].CooldownUntil > now
					if !keepQuota {
						p.mem.Accounts[i].CooldownUntil = until
						p.mem.Accounts[i].CooldownSource = CooldownSourceUpstream
					}
				}
			}
		}
		p.markDirtyLocked()
		return nil
	}
	return nil
}

// QuotaBaseline 返回账号当前进程内累计扣费基线，供发起上游 billing 探测前快照。
func (p *Pool) QuotaBaseline(accountID string) float64 {
	if p == nil {
		return 0
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for i := range p.mem.Accounts {
		if p.mem.Accounts[i].ID == accountID {
			return p.mem.Accounts[i].quotaSpentTotal
		}
	}
	return 0
}

// ApplyQuotaState 将上游 billing 快照直接写入账号，并让 cooldownUntil 跟着额度走。
func (p *Pool) ApplyQuotaState(accountID string, remaining *float64, unlimited bool, resetAt, checkedAt int64) (Account, error) {
	return p.ApplyQuotaProbe(accountID, math.Inf(1), remaining, unlimited, resetAt, checkedAt)
}

// ApplyQuotaProbe 将探测回包的 billing 快照写入账号，并扣除探测发起（baseline）之后在途请求刚记下的本地消耗，
// 防止较慢的 billing 响应把探测期间已扣穿门槛的余额重新覆盖回旧高值。
func (p *Pool) ApplyQuotaProbe(accountID string, baseline float64, remaining *float64, unlimited bool, resetAt, checkedAt int64) (Account, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return Account{}, fmt.Errorf("%w: empty id", ErrAccountNotFound)
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Account{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Account{}, err
	}
	now := time.Now().UnixMilli()
	found := false
	var updated Account
	for i := range p.mem.Accounts {
		if p.mem.Accounts[i].ID != accountID {
			continue
		}
		account := &p.mem.Accounts[i]
		beforeRemaining := cloneFloatPtr(account.QuotaRemaining)
		beforeSpent := account.QuotaSpentSinceCheck
		beforeCheckedAt := account.QuotaCheckedAt
		legacyQuotaCooldown := account.CooldownSource == "" &&
			account.CooldownUntil > 0 && account.CooldownUntil == account.QuotaResetAt
		inFlightSpent := 0.0
		if !math.IsNaN(baseline) && account.quotaSpentTotal > baseline {
			inFlightSpent = account.quotaSpentTotal - baseline
		}
		nextRemaining := cloneFloatPtr(remaining)
		if !unlimited && nextRemaining != nil {
			if math.IsNaN(*nextRemaining) || math.IsInf(*nextRemaining, 0) {
				nextRemaining = nil
			} else if inFlightSpent > 0 {
				adj := *nextRemaining - inFlightSpent
				nextRemaining = &adj
			}
		}
		exhausted := !unlimited && nextRemaining != nil && *nextRemaining <= 0
		recovered := unlimited || (nextRemaining != nil && *nextRemaining > 0)
		account.QuotaRemaining = nextRemaining
		account.QuotaUnlimited = unlimited
		account.QuotaResetAt = resetAt
		account.QuotaCheckedAt = checkedAt
		account.QuotaSpentSinceCheck = inFlightSpent
		switch {
		case exhausted && resetAt > now && resetAt > account.CooldownUntil:
			account.CooldownUntil = resetAt
			account.CooldownSource = CooldownSourceQuota
		case recovered && (account.CooldownSource == CooldownSourceQuota || legacyQuotaCooldown):
			account.CooldownUntil = 0
			account.CooldownSource = ""
		}
		reason := ""
		if nextRemaining == nil && beforeRemaining != nil {
			reason = ClearReasonInvalidSnapshot
		}
		p.emitQuota(QuotaEvent{
			AccountID: account.ID, Op: QuotaOpRefresh,
			Before: beforeRemaining, After: cloneFloatPtr(nextRemaining),
			SpentSinceCheck: beforeSpent,
			CheckedAtBefore: beforeCheckedAt, CheckedAtAfter: checkedAt,
			Reason: reason,
		})
		updated = cloneAccount(*account)
		found = true
		break
	}
	if !found {
		p.mu.Unlock()
		return Account{}, fmt.Errorf("%w: %s", ErrAccountNotFound, accountID)
	}
	p.markDirtyLocked()
	p.mu.Unlock()
	return updated, nil
}

func (p *Pool) Upsert(account Account) (Account, Store, error) {
	if !HasCredentials(account) {
		return Account{}, Store{}, ErrNoCredentials
	}
	if _, err := egress.Parse(account.Proxy); err != nil {
		return Account{}, Store{}, err
	}
	normalized := CreateAccount(account)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Account{}, Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Account{}, Store{}, err
	}
	saved := upsertAccountInStore(&p.mem, normalized)
	delete(p.deletedIDs, saved.ID)
	p.gen++
	snap := cloneStore(p.mem)
	p.mu.Unlock()
	if err := p.persist(false); err != nil {
		p.kickFlush()
		return Account{}, Store{}, err
	}
	for _, item := range snap.Accounts {
		if item.ID == saved.ID {
			return item, cloneStore(snap), nil
		}
	}
	return saved, cloneStore(snap), nil
}

// upsertAccountInStore applies Upsert's matching/merge rules to store.
func upsertAccountInStore(store *Store, normalized Account) Account {
	replaced := false
	for i, existing := range store.Accounts {
		if existing.ID == normalized.ID ||
			(normalized.CredentialHash != "" && existing.CredentialHash == normalized.CredentialHash) ||
			(normalized.AuthStatus.UserID != "" &&
				existing.AuthStatus.UserID == normalized.AuthStatus.UserID &&
				config.NormalizeSite(existing.Site) == config.NormalizeSite(normalized.Site)) {
			normalized.ID = existing.ID
			normalized.CreatedAt = existing.CreatedAt
			normalized.SuccessRequests = existing.SuccessRequests
			normalized.FailedRequests = existing.FailedRequests
			normalized.LastUsedAt = existing.LastUsedAt
			normalized.LastSelectedAt = existing.LastSelectedAt
			normalized.CooldownUntil = existing.CooldownUntil
			normalized.ModelCooldowns = maps.Clone(existing.ModelCooldowns)
			normalized.QuotaRemaining = cloneFloatPtr(existing.QuotaRemaining)
			normalized.QuotaUnlimited = existing.QuotaUnlimited
			normalized.QuotaResetAt = existing.QuotaResetAt
			normalized.QuotaCheckedAt = existing.QuotaCheckedAt
			normalized.QuotaSpentSinceCheck = existing.QuotaSpentSinceCheck
			normalized.quotaSpentTotal = existing.quotaSpentTotal
			// 导入数据里没有出口字段时保留原绑定：重新导入不该把号扔回本机 IP。
			// 要解绑请走 POST /accounts/{id}/proxy {clear:true}。
			if strings.TrimSpace(normalized.Proxy) == "" {
				normalized.Proxy = existing.Proxy
			}
			// Re-importing a credential snapshot must not erase the cached safe
			// profile; only an explicit profile payload replaces it.
			if normalized.Profile == nil {
				normalized.Profile = profile.Clone(existing.Profile)
			}
			if normalized.IdentityGuard.DriftAt == 0 && normalized.IdentityGuard.VerifiedAt == 0 && normalized.IdentityGuard.LastError == "" {
				normalized.IdentityGuard = normalizeIdentityGuard(existing.IdentityGuard)
			}
			store.Accounts[i] = normalized
			replaced = true
			break
		}
	}
	if !replaced {
		store.Accounts = append(store.Accounts, normalized)
	}
	*store = NormalizeStore(*store)
	for _, item := range store.Accounts {
		if item.ID == normalized.ID {
			return item
		}
	}
	return normalized
}

// AccountBatch is a transactional workspace for applying several account
// writes under a single pool lock. Successful operations accumulate in memory
// and EditAccounts persists them with one disk write. Callbacks passed to
// EditAccounts must not call Pool methods (the pool lock is already held).
type AccountBatch struct {
	store   *Store
	changed bool
}

// Upsert applies the same validation, normalization and matching rules as
// Pool.Upsert against the batch's working store.
func (b *AccountBatch) Upsert(account Account) (Account, error) {
	if !HasCredentials(account) {
		return Account{}, ErrNoCredentials
	}
	if _, err := egress.Parse(account.Proxy); err != nil {
		return Account{}, err
	}
	normalized := CreateAccount(account)
	saved := upsertAccountInStore(b.store, normalized)
	b.changed = true
	return cloneAccount(saved), nil
}

// UpdateAccount applies a local field update with the same semantics as
// Pool.UpdateAccount (latest account under lock, credentials required).
func (b *AccountBatch) UpdateAccount(id string, update func(Account) Account) (Account, error) {
	for i := range b.store.Accounts {
		if b.store.Accounts[i].ID != id {
			continue
		}
		prevTotal := b.store.Accounts[i].quotaSpentTotal
		account := update(cloneAccount(b.store.Accounts[i]))
		if !HasCredentials(account) {
			return Account{}, ErrNoCredentials
		}
		account.ID = id
		account.UpdatedAt = time.Now().UnixMilli()
		if account.quotaSpentTotal == 0 {
			account.quotaSpentTotal = prevTotal
		}
		b.store.Accounts[i] = account
		*b.store = NormalizeStore(*b.store)
		b.changed = true
		return cloneAccount(account), nil
	}
	return Account{}, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
}

// EditAccounts runs fn while holding the pool lock and persists all successful
// writes as a single atomic transaction. Per-operation validation errors are
// returned by AccountBatch methods and do not abort the batch; an error from fn
// rolls the whole batch back (nothing is committed or written).
func (p *Pool) EditAccounts(fn func(*AccountBatch) error) (Store, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Store{}, err
	}
	working := cloneStore(p.mem)
	batch := &AccountBatch{store: &working}
	if fn != nil {
		if err := fn(batch); err != nil {
			p.mu.Unlock()
			return Store{}, err
		}
	}
	if !batch.changed {
		out := cloneStore(p.mem)
		p.mu.Unlock()
		return out, nil
	}
	p.mem = working
	for _, acc := range p.mem.Accounts {
		delete(p.deletedIDs, acc.ID)
	}
	p.gen++
	snap := cloneStore(p.mem)
	p.mu.Unlock()
	if err := p.persist(false); err != nil {
		p.kickFlush()
		return Store{}, err
	}
	return snap, nil
}

func (p *Pool) Delete(id string) (Store, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Store{}, err
	}
	store := p.mem
	next := make([]Account, 0, len(store.Accounts))
	found := false
	for _, account := range store.Accounts {
		if account.ID == id {
			found = true
			continue
		}
		next = append(next, account)
	}
	if !found {
		out := cloneStore(store)
		p.mu.Unlock()
		return out, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
	}
	store.Accounts = next
	store = NormalizeStore(store)
	p.mem = store
	if p.deletedIDs == nil {
		p.deletedIDs = make(map[string]struct{})
	}
	p.deletedIDs[id] = struct{}{}
	p.gen++
	snap := cloneStore(store)
	p.mu.Unlock()
	// Persist the tombstone before the main file so a restart cannot
	// resurrect the account if the main write fails part-way.
	_ = p.syncDeletedMarker()
	if err := p.persist(false); err != nil {
		p.kickFlush()
		return Store{}, err
	}
	return cloneStore(snap), nil
}

func (p *Pool) SetEnabled(id string, enabled bool) (Account, Store, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Account{}, Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Account{}, Store{}, err
	}
	for i := range p.mem.Accounts {
		if p.mem.Accounts[i].ID != id {
			continue
		}
		p.mem.Accounts[i].Enabled = enabled
		p.mem.Accounts[i].UpdatedAt = time.Now().UnixMilli()
		acc := cloneAccount(p.mem.Accounts[i])
		p.gen++
		snap := cloneStore(p.mem)
		p.mu.Unlock()
		if err := p.persist(false); err != nil {
			p.kickFlush()
			return Account{}, Store{}, err
		}
		return acc, cloneStore(snap), nil
	}
	out := cloneStore(p.mem)
	p.mu.Unlock()
	return Account{}, out, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
}

// SetProxy 给单个账号绑定出口（空字符串 = 改回直连）。
func (p *Pool) SetProxy(id, proxy string) (Account, Store, error) {
	return p.AssignProxies(map[string]string{id: proxy})
}

// AssignProxies 批量绑定出口，只落一次盘。proxy 为空表示改回直连；
// 未出现在 map 里的账号保持原状。
func (p *Pool) AssignProxies(proxies map[string]string) (Account, Store, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Account{}, Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Account{}, Store{}, err
	}
	now := time.Now().UnixMilli()
	target := map[string]string{}
	for id, raw := range proxies {
		proxy := strings.TrimSpace(raw)
		if proxy != "" {
			if _, err := egress.Parse(proxy); err != nil {
				out := cloneStore(p.mem)
				p.mu.Unlock()
				return Account{}, out, err
			}
		}
		target[id] = proxy
	}
	var first Account
	changed := 0
	found := false
	for i := range p.mem.Accounts {
		proxy, ok := target[p.mem.Accounts[i].ID]
		if !ok {
			continue
		}
		if !found {
			first = cloneAccount(p.mem.Accounts[i])
			found = true
		}
		p.mem.Accounts[i].Proxy = proxy
		p.mem.Accounts[i].UpdatedAt = now
		first = cloneAccount(p.mem.Accounts[i])
		changed++
	}
	if changed == 0 {
		out := cloneStore(p.mem)
		p.mu.Unlock()
		return Account{}, out, fmt.Errorf("%w: %s", ErrAccountNotFound, "no matching account")
	}
	p.gen++
	snap := cloneStore(p.mem)
	p.mu.Unlock()
	if err := p.persist(false); err != nil {
		p.kickFlush()
		return Account{}, Store{}, err
	}
	return first, cloneStore(snap), nil
}

func (p *Pool) ReplaceAccount(account Account) (Account, Store, error) {
	return p.UpdateAccount(account.ID, func(Account) Account { return account })
}

// ApplyProfile stores a freshly fetched sanitized profile with the same
// concurrency and persistence rules as UpdateAccount (gen + persist). It
// refuses to overwrite an account whose authStatus.UserID disagrees with the
// fetched uid, and never clears existing identity fields with empty values.
func (p *Pool) ApplyProfile(id string, fresh profile.Profile) (Account, Store, error) {
	fresh = *profile.Normalize(&fresh)
	freshUID := strings.TrimSpace(fresh.UID)
	if freshUID == "" {
		return Account{}, Store{}, fmt.Errorf("%w: profile has no uid", ErrProfileIdentityMismatch)
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Account{}, Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Account{}, Store{}, err
	}
	for i := range p.mem.Accounts {
		if p.mem.Accounts[i].ID != id {
			continue
		}
		current := cloneAccount(p.mem.Accounts[i])
		oldProfileUID := ""
		currentFetched := int64(0)
		if current.Profile != nil {
			oldProfileUID = strings.TrimSpace(current.Profile.UID)
			currentFetched = current.Profile.FetchedAt
		}
		legacyUID := strings.TrimSpace(current.AuthStatus.UserID)
		if oldProfileUID != "" {
			if oldProfileUID != freshUID {
				out := cloneStore(p.mem)
				p.mu.Unlock()
				return Account{}, out, fmt.Errorf("%w: account=%s", ErrProfileIdentityMismatch, id)
			}
		} else if legacyUID != "" && profile.IsWorkBuddyUID(legacyUID) && legacyUID != freshUID {
			// A legacy authStatus.UserID is authoritative only when it already
			// has the WorkBuddy UUID shape; email/phone/login names are ignored.
			out := cloneStore(p.mem)
			p.mu.Unlock()
			return Account{}, out, fmt.Errorf("%w: account=%s", ErrProfileIdentityMismatch, id)
		}
		if fields := ProfileIdentityDriftFields(current, fresh); len(fields) > 0 {
			out := cloneStore(p.mem)
			p.mu.Unlock()
			return Account{}, out, fmt.Errorf("%w: account=%s fields=%s", ErrProfileIdentityMismatch, id, strings.Join(fields, ","))
		}
		// Monotonic fetchedAt protection: an older snapshot must not overwrite
		// a newer cached profile; return the current account unchanged.
		if current.Profile != nil && fresh.FetchedAt > 0 && fresh.FetchedAt < currentFetched {
			out := cloneStore(p.mem)
			p.mu.Unlock()
			return cloneAccount(current), out, fmt.Errorf("%w: account=%s", ErrProfileStale, id)
		}
		if fresh.FetchedAt <= 0 {
			fresh.FetchedAt = time.Now().UnixMilli()
		}
		merged := profile.MergeProfiles(current.Profile, fresh)
		if merged.FetchedAt == 0 {
			merged.FetchedAt = time.Now().UnixMilli()
		}
		if strings.TrimSpace(merged.UID) == "" {
			merged.UID = freshUID
		}
		profile.ClearPresence(&merged)
		// Never persist email/phone-shaped nicknames, even if a caller bypassed
		// profile.Parse.
		if IsPIIIdentifier(merged.Nickname) {
			merged.Nickname = ""
		}
		for i := range merged.Identities {
			if IsPIIIdentifier(merged.Identities[i].Nickname) {
				merged.Identities[i].Nickname = ""
			}
		}
		for i := range merged.Accounts {
			if IsPIIIdentifier(merged.Accounts[i].Nickname) {
				merged.Accounts[i].Nickname = ""
			}
		}
		updated := current
		updated.Profile = &merged
		// authStatus.UserID/UserName and the custom label stay untouched: the
		// WorkBuddy uid is authoritative only inside Profile.UID.
		if merged.Nickname != "" {
			updated.AuthStatus.UserNickname = merged.Nickname
		} else if IsPIIIdentifier(updated.AuthStatus.UserNickname) {
			updated.AuthStatus.UserNickname = ""
		}
		if strings.TrimSpace(updated.EnterpriseID) == "" && strings.TrimSpace(merged.EnterpriseID) != "" {
			updated.EnterpriseID = strings.TrimSpace(merged.EnterpriseID)
			if strings.TrimSpace(updated.TenantID) == "" {
				updated.TenantID = updated.EnterpriseID
			}
		}
		if strings.TrimSpace(updated.DepartmentFullName) == "" && strings.TrimSpace(merged.DepartmentFullName) != "" {
			updated.DepartmentFullName = merged.DepartmentFullName
		}
		// No-op refresh (same profile content and already verified): avoid
		// rewriting accounts.json. FetchedAt/VerifiedAt are bookkeeping stamps,
		// not content, so identical refreshes must not churn the store. Drift
		// clearing still persists below.
		if freshProfileHasContent(fresh) && accountRefreshContentEqual(current, updated) && current.IdentityGuard.DriftAt == 0 && current.IdentityGuard.VerifiedAt > 0 {
			// Keep in-memory fetchedAt monotonic and persist only the lightweight
			// FetchedAt sidecar; never trigger a full accounts.json rewrite for a
			// metadata-only refresh.
			advanced := false
			prevOverride, hadOverride := p.fetchedAt[id]
			if current.Profile != nil && fresh.FetchedAt > current.Profile.FetchedAt {
				current.Profile.FetchedAt = fresh.FetchedAt
				p.mem.Accounts[i] = current
				if p.fetchedAt == nil {
					p.fetchedAt = make(map[string]int64)
				}
				p.fetchedAt[id] = fresh.FetchedAt
				advanced = true
			}
			out := cloneStore(p.mem)
			p.mu.Unlock()
			if advanced {
				if err := p.flushFetchedAtSidecar(); err != nil {
					// Never lose the advanced FetchedAt silently when the sidecar
					// write fails: fall back to one synchronous full store write.
					// The steady-state no-op path above remains sidecar-only.
					p.mu.Lock()
					p.gen++
					fallbackGen := p.gen
					snap := cloneStore(p.mem)
					p.mu.Unlock()
					rollback := func() {
						p.mu.Lock()
						defer p.mu.Unlock()
						if p.fetchedAt == nil {
							p.fetchedAt = make(map[string]int64)
						}
						if hadOverride {
							p.fetchedAt[id] = prevOverride
						} else {
							delete(p.fetchedAt, id)
						}
						for j := range p.mem.Accounts {
							if p.mem.Accounts[j].ID != id {
								continue
							}
							cur := p.mem.Accounts[j]
							if cur.Profile != nil && cur.Profile.FetchedAt == fresh.FetchedAt {
								cur.Profile.FetchedAt = currentFetched
								p.mem.Accounts[j] = cur
							}
							p.gen++
							break
						}
					}
					if persistErr := p.persistSnapshot(snap, fallbackGen, rollback); persistErr != nil {
						p.kickFlush()
						return Account{}, Store{}, persistErr
					}
					for _, item := range snap.Accounts {
						if item.ID == id {
							return item, snap, nil
						}
					}
					return cloneAccount(current), snap, nil
				}
			}
			return cloneAccount(current), out, nil
		}
		updated.UpdatedAt = time.Now().UnixMilli()
		// A successful identity-matched profile refresh clears any recorded
		// drift and marks the account as verified.
		now := updated.UpdatedAt
		updated.IdentityGuard.VerifiedAt = now
		updated.IdentityGuard.DriftAt = 0
		updated.IdentityGuard.DriftFields = nil
		updated.IdentityGuard.LastError = ""
		previous := cloneAccount(p.mem.Accounts[i])
		// Only the updated account needs normalization; re-normalizing the whole
		// pool here is O(N × identities) on every profile refresh.
		updated = NormalizeAccount(updated, now)
		if !HasCredentials(updated) {
			out := cloneStore(p.mem)
			p.mu.Unlock()
			return Account{}, out, ErrNoCredentials
		}
		p.mem.Accounts[i] = updated
		p.gen++
		updatedGen := p.gen
		snap := cloneStore(p.mem)
		p.mu.Unlock()
		// Roll back the target account's update when persistence fails so the
		// caller never observes a profile that was not written to disk. The
		// rollback is conditional on the account still matching this update,
		// so concurrent changes to other accounts (or newer target updates) are
		// preserved instead of being skipped by a global generation check.
		rollback := func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			for j := range p.mem.Accounts {
				if p.mem.Accounts[j].ID != id {
					continue
				}
				cur := p.mem.Accounts[j]
				if reflect.DeepEqual(cur, updated) {
					p.mem.Accounts[j] = previous
					p.gen++
				} else if cur.Profile != nil && updated.Profile != nil && reflect.DeepEqual(cur.Profile, updated.Profile) {
					// Concurrent counter/field updates touched this account but not
					// its profile: restore the failed profile while keeping them.
					cur.Profile = profile.Clone(previous.Profile)
					if cur.AuthStatus.UserNickname == updated.AuthStatus.UserNickname {
						cur.AuthStatus.UserNickname = previous.AuthStatus.UserNickname
					}
					if cur.EnterpriseID == updated.EnterpriseID {
						cur.EnterpriseID = previous.EnterpriseID
					}
					if cur.TenantID == updated.TenantID {
						cur.TenantID = previous.TenantID
					}
					if cur.DepartmentFullName == updated.DepartmentFullName {
						cur.DepartmentFullName = previous.DepartmentFullName
					}
					p.mem.Accounts[j] = cur
					p.gen++
				}
				break
			}
		}
		if err := p.persistSnapshot(snap, updatedGen, rollback); err != nil {
			p.kickFlush()
			return Account{}, Store{}, err
		}
		for _, item := range snap.Accounts {
			if item.ID == id {
				return item, snap, nil
			}
		}
		return Account{}, snap, nil
	}
	out := cloneStore(p.mem)
	p.mu.Unlock()
	return Account{}, out, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
}

func accountRefreshContentEqual(a, b Account) bool {
	a.Profile = profile.Clone(a.Profile)
	b.Profile = profile.Clone(b.Profile)
	profile.ClearPresence(a.Profile)
	profile.ClearPresence(b.Profile)
	if a.Profile != nil {
		a.Profile.FetchedAt = 0
	}
	if b.Profile != nil {
		b.Profile.FetchedAt = 0
	}
	a.IdentityGuard.VerifiedAt = 0
	b.IdentityGuard.VerifiedAt = 0
	return reflect.DeepEqual(a, b)
}

// freshProfileHasContent reports whether a refresh payload carried anything
// beyond the identity uid/timestamp. A uid-only payload is treated as a
// metadata refresh and still advances FetchedAt.
func freshProfileHasContent(f profile.Profile) bool {
	probe := f
	probe.FetchedAt = 0
	probe.UID = ""
	probe.Current = false
	return !reflect.DeepEqual(probe, profile.Profile{})
}

// RecordIdentityDrift persists a detected identity mismatch without touching
// the cached Profile or credentials. Only field names are stored.
func (p *Pool) RecordIdentityDrift(id string, fields []string, lastErr string) (Account, Store, error) {
	if p == nil {
		return Account{}, Store{}, ErrAccountNotFound
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Account{}, Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Account{}, Store{}, err
	}
	for i := range p.mem.Accounts {
		if p.mem.Accounts[i].ID != id {
			continue
		}
		previous := cloneAccount(p.mem.Accounts[i])
		guard := normalizeIdentityGuard(IdentityGuard{
			VerifiedAt:  previous.IdentityGuard.VerifiedAt,
			DriftAt:     time.Now().UnixMilli(),
			DriftFields: fields,
			LastError:   RedactPII(lastErr),
		})
		if len(guard.DriftFields) == 0 {
			guard.DriftFields = []string{"identity"}
		}
		updated := previous
		updated.IdentityGuard = guard
		updated.UpdatedAt = time.Now().UnixMilli()
		updated = NormalizeAccount(updated, updated.UpdatedAt)
		p.mem.Accounts[i] = updated
		p.gen++
		snap := cloneStore(p.mem)
		p.mu.Unlock()
		// Write the independent durable safety marker first. If the main
		// accounts.json update then fails (or crashes), the next process start
		// still sees the drift and refuses automatic selection for this account.
		markerErr := p.writeDriftMarkerEntry(id, guard)
		if err := p.persist(false); err != nil {
			// Drift marking is security-critical: never roll it back from memory
			// just because the disk write failed. Keep routing fail-closed and let
			// the background flush retry; callers still receive the drifted account.
			p.kickFlush()
			if markerErr != nil {
				// Neither the main file nor the independent marker could be
				// persisted: refuse automatic selection until a later write
				// succeeds and folds the drift into accounts.json.
				p.mu.Lock()
				p.degraded = true
				p.mu.Unlock()
			}
			var returned Account
			for _, item := range snap.Accounts {
				if item.ID == id {
					returned = item
					break
				}
			}
			if returned.ID == "" {
				returned = cloneAccount(updated)
			}
			return returned, snap, err
		}
		for _, item := range snap.Accounts {
			if item.ID == id {
				return item, snap, nil
			}
		}
		return cloneAccount(updated), snap, nil
	}
	out := cloneStore(p.mem)
	p.mu.Unlock()
	return Account{}, out, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
}

// UpdateAccount applies a local field update to the latest account under the pool lock.
// The callback must not perform network or disk I/O.
func (p *Pool) UpdateAccount(id string, update func(Account) Account) (Account, Store, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return Account{}, Store{}, ErrPoolClosed
	}
	if err := p.ensureLoadedLocked(); err != nil {
		p.mu.Unlock()
		return Account{}, Store{}, err
	}
	for i := range p.mem.Accounts {
		if p.mem.Accounts[i].ID != id {
			continue
		}
		prevTotal := p.mem.Accounts[i].quotaSpentTotal
		account := update(cloneAccount(p.mem.Accounts[i]))
		if !HasCredentials(account) {
			p.mu.Unlock()
			return Account{}, Store{}, ErrNoCredentials
		}
		account.ID = id
		account.UpdatedAt = time.Now().UnixMilli()
		if account.quotaSpentTotal == 0 {
			account.quotaSpentTotal = prevTotal
		}
		account = NormalizeAccount(account, account.UpdatedAt)
		if !HasCredentials(account) {
			p.mu.Unlock()
			return Account{}, Store{}, ErrNoCredentials
		}
		p.mem.Accounts[i] = account
		p.gen++
		snap := cloneStore(p.mem)
		p.mu.Unlock()
		if err := p.persist(false); err != nil {
			p.kickFlush()
			return Account{}, Store{}, err
		}
		return cloneAccount(account), cloneStore(snap), nil
	}
	out := cloneStore(p.mem)
	p.mu.Unlock()
	return Account{}, out, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
}

type Summary struct {
	ID                  string `json:"id"`
	Provider            string `json:"provider"`
	Label               string `json:"label"`
	Enabled             bool   `json:"enabled"`
	Source              string `json:"source"`
	Site                string `json:"site"`
	BaseURL             string `json:"baseUrl"`
	InternetEnvironment string `json:"internetEnvironment"`
	APIEndpoint         string `json:"apiEndpoint,omitempty"`
	ChatCompletionsPath string `json:"chatCompletionsPath,omitempty"`
	Transport           string `json:"transport"`
	// Proxy 回显为打码后的 URL（完整 userinfo 替换成 ***），前端据此显示「已绑出口」。
	Proxy string `json:"proxy,omitempty"`
	// ProxyID 是原始出口 URL 的稳定短 ID，前端用它匹配候选出口（打码 URL 无法区分同 host 不同凭据）。
	ProxyID             string   `json:"proxyId,omitempty"`
	AuthType            string   `json:"authType"`
	HasCredentials      bool     `json:"hasCredentials"`
	LoggedIn            bool     `json:"loggedIn"`
	UserID              string   `json:"userId,omitempty"`
	ProfileFetchedAt    int64    `json:"profileFetchedAt,omitempty"`
	AccountType         string   `json:"accountType,omitempty"`
	EnterpriseName      string   `json:"enterpriseName,omitempty"`
	HasAvatar           bool     `json:"hasAvatar"`
	Nickname            string   `json:"nickname,omitempty"`
	IsEnterprise        bool     `json:"isEnterprise"`
	UserName            string   `json:"userName,omitempty"`
	UserNickname        string   `json:"userNickname,omitempty"`
	IdentityDrift       bool     `json:"identityDrift"`
	IdentityDriftFields []string `json:"identityDriftFields,omitempty"`
	IdentityVerifiedAt  int64    `json:"identityVerifiedAt,omitempty"`
	AuthMode            string   `json:"authMode,omitempty"`
	BearerTokenPreview  string   `json:"bearerTokenPreview,omitempty"`
	RefreshTokenPreview string   `json:"refreshTokenPreview,omitempty"`
	APIKeyPreview       string   `json:"apiKeyPreview,omitempty"`
	CreatedAt           int64    `json:"createdAt"`
	UpdatedAt           int64    `json:"updatedAt"`
	LastUsedAt          int64    `json:"lastUsedAt,omitempty"`
	LastSelectedAt      int64    `json:"lastSelectedAt,omitempty"`
	SuccessRequests     int64    `json:"successRequests"`
	FailedRequests      int64    `json:"failedRequests"`
	LastError           string   `json:"lastError,omitempty"`
	TokenExpiresAt      int64    `json:"tokenExpiresAt,omitempty"`
	TokenExpired        bool     `json:"tokenExpired"`
	CooldownUntil       int64    `json:"cooldownUntil,omitempty"`
	// CooldownSource 让管理台区分「额度冷却（会自动解除）」与「限流冷却」。
	CooldownSource string   `json:"cooldownSource,omitempty"`
	QuotaRemaining *float64 `json:"quotaRemaining,omitempty"`
	QuotaUnlimited bool     `json:"quotaUnlimited,omitempty"`
	QuotaResetAt   int64    `json:"quotaResetAt,omitempty"`
	QuotaCheckedAt int64    `json:"quotaCheckedAt,omitempty"`
	QuotaExhausted bool     `json:"quotaExhausted"`

	// 签到状态由调用方（服务端）注入：账号池本身不读签到日志，
	// 保持 accounts 包与 checkin 包互不依赖。
	// 取值 none / done / already / failed。
	CheckinToday    string `json:"checkinToday,omitempty"`
	CheckinCount48h int    `json:"checkinCount48h"`
	CheckinLastErr  string `json:"checkinLastError,omitempty"`
	// CheckinNextAt 是下一次自动签到的时刻（毫秒时间戳）。0 表示未启用规则。
	CheckinNextAt int64 `json:"checkinNextAt,omitempty"`

	ModelCooldowns map[string]int64 `json:"modelCooldowns,omitempty"`
}

func summarizeProxyID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:6])
}

func SummarizeAccount(account Account) Summary {
	loggedIn := HasCredentials(account)
	if account.AuthStatus.LoggedIn != nil {
		loggedIn = *account.AuthStatus.LoggedIn && HasCredentials(account)
	}
	profileFetchedAt := int64(0)
	accountType := ""
	enterpriseName := ""
	hasAvatar := false
	nickname := ""
	isEnterprise := false
	if p := account.Profile; p != nil {
		profileFetchedAt = p.FetchedAt
		accountType = strutil.First(p.AccountType, p.Type)
		enterpriseName = p.EnterpriseName
		hasAvatar = p.HasAvatar
		nickname = p.Nickname
		isEnterprise = p.IsEnterprise || strings.TrimSpace(p.EnterpriseID) != ""
	}
	guard := normalizeIdentityGuard(account.IdentityGuard)
	driftFields := append([]string(nil), guard.DriftFields...)
	return Summary{
		ID:                  account.ID,
		Provider:            "codebuddy",
		Label:               MaskPIIIdentifier(account.Label),
		Enabled:             account.Enabled,
		Source:              account.Source,
		Site:                account.Site,
		BaseURL:             account.BaseURL,
		InternetEnvironment: account.InternetEnvironment,
		APIEndpoint:         account.APIEndpoint,
		ChatCompletionsPath: account.ChatCompletionsPath,
		Transport:           account.Transport,
		Proxy:               egress.Mask(account.Proxy),
		ProxyID:             summarizeProxyID(account.Proxy),
		AuthType:            account.AuthType,
		HasCredentials:      HasCredentials(account),
		LoggedIn:            loggedIn,
		UserID:              MaskPIIIdentifier(AccountEffectiveUserID(account)),
		ProfileFetchedAt:    profileFetchedAt,
		AccountType:         accountType,
		EnterpriseName:      MaskPIIIdentifier(enterpriseName),
		HasAvatar:           hasAvatar,
		Nickname:            MaskPIIIdentifier(nickname),
		IsEnterprise:        isEnterprise,
		UserName:            MaskPIIIdentifier(account.AuthStatus.UserName),
		UserNickname:        MaskPIIIdentifier(account.AuthStatus.UserNickname),
		IdentityDrift:       guard.DriftAt > 0,
		IdentityDriftFields: driftFields,
		IdentityVerifiedAt:  guard.VerifiedAt,
		AuthMode:            account.AuthStatus.AuthMode,
		BearerTokenPreview:  strutil.MaskSecret(account.BearerToken, 6),
		RefreshTokenPreview: strutil.MaskSecret(account.RefreshToken, 4),
		APIKeyPreview:       strutil.MaskSecret(account.APIKey, 6),
		CreatedAt:           account.CreatedAt,
		UpdatedAt:           account.UpdatedAt,
		LastUsedAt:          account.LastUsedAt,
		LastSelectedAt:      account.LastSelectedAt,
		SuccessRequests:     account.SuccessRequests,
		FailedRequests:      account.FailedRequests,
		LastError:           RedactPII(account.LastError),
		TokenExpiresAt:      account.TokenExpiresAt,
		TokenExpired:        account.TokenExpiresAt > 0 && account.TokenExpiresAt <= time.Now().UnixMilli(),
		CooldownUntil:       account.CooldownUntil,
		CooldownSource:      account.CooldownSource,
		ModelCooldowns:      maps.Clone(account.ModelCooldowns),
		QuotaRemaining:      cloneFloatPtr(account.QuotaRemaining),
		QuotaUnlimited:      account.QuotaUnlimited,
		QuotaResetAt:        account.QuotaResetAt,
		QuotaCheckedAt:      account.QuotaCheckedAt,
		QuotaExhausted:      QuotaBlocked(account, time.Now().UnixMilli()),
	}
}

type StoreSummary struct {
	OK                 bool      `json:"ok"`
	Provider           string    `json:"provider"`
	Version            int       `json:"version"`
	NextIndex          int       `json:"nextIndex"`
	AccountsPath       string    `json:"accountsPath"`
	Count              int       `json:"count"`
	EnabledCount       int       `json:"enabledCount"`
	DisabledCount      int       `json:"disabledCount"`
	DomesticCount      int       `json:"domesticCount"`
	GlobalCount        int       `json:"globalCount"`
	ActiveSite         string    `json:"activeSite,omitempty"`
	ActiveEnabledCount int       `json:"activeEnabledCount"`
	LoggedIn           bool      `json:"loggedIn"`
	Primary            *Summary  `json:"primary"`
	Accounts           []Summary `json:"accounts"`

	ActiveAvailableCount int `json:"activeAvailableCount"` // 不含整号冷却/配额阻塞；模型限制另计。
}

func SummarizeStore(store Store, path string) StoreSummary {
	return SummarizeStoreForSite(store, path, "")
}

func SummarizeStoreForSite(store Store, path, preferredSite string) StoreSummary {
	preferredSite = strings.TrimSpace(preferredSite)
	if preferredSite != "" {
		preferredSite = config.NormalizeSite(preferredSite)
	}
	accounts := make([]Summary, 0, len(store.Accounts))
	enabled := 0
	domestic := 0
	global := 0
	activeEnabled := 0
	activeAvailable := 0
	now := time.Now().UnixMilli()
	loggedIn := false
	var primary *Summary
	var fallback *Summary
	for _, account := range store.Accounts {
		summary := SummarizeAccount(account)
		accounts = append(accounts, summary)
		site := config.NormalizeSite(summary.Site)
		if site == "domestic" {
			domestic++
		} else {
			global++
		}
		if summary.Enabled {
			enabled++
			if preferredSite == "" || site == preferredSite {
				activeEnabled++
				// 未指定模型的汇总只排除整号阻塞；模型冷却单独展示。
				if summary.HasCredentials && unavailableUntil(account, now, "") <= now {
					activeAvailable++
				}
			}
			if summary.HasCredentials && summary.LoggedIn {
				if preferredSite == "" || site == preferredSite {
					loggedIn = true
				}
			}
			if summary.HasCredentials {
				copy := summary
				if preferredSite != "" && site == preferredSite && primary == nil {
					primary = &copy
				}
				if fallback == nil {
					fallback = &copy
				}
				if preferredSite == "" && primary == nil {
					primary = &copy
				}
			}
		}
	}
	if primary == nil {
		primary = fallback
	}
	if primary == nil && len(accounts) > 0 {
		copy := accounts[0]
		primary = &copy
	}
	return StoreSummary{
		OK:                   true,
		Provider:             "codebuddy",
		Version:              store.Version,
		NextIndex:            store.NextIndex,
		AccountsPath:         path,
		Count:                len(accounts),
		EnabledCount:         enabled,
		DisabledCount:        len(accounts) - enabled,
		DomesticCount:        domestic,
		GlobalCount:          global,
		ActiveSite:           preferredSite,
		ActiveEnabledCount:   activeEnabled,
		ActiveAvailableCount: activeAvailable,
		LoggedIn:             loggedIn,
		Primary:              primary,
		Accounts:             accounts,
	}
}

func inferSite(raw Account) string {
	env := strings.ToLower(strutil.Compact(raw.InternetEnvironment))
	if env == "internal" {
		return "domestic"
	}
	url := strings.ToLower(strutil.Compact(raw.BaseURL))
	if strings.Contains(url, "codebuddy.cn") || strings.Contains(url, "copilot.tencent.com") {
		return "domestic"
	}
	return config.NormalizeSite(raw.Site)
}

func hashSecret(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:16]
}
