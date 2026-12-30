// Package profile fetches and sanitizes WorkBuddy account profiles.
//
// Privacy contract: raw tokens, phoneNumber, email, uin, wechatOpenId,
// mpOpenId, oneidAccountId and uniqueUserId are never persisted, returned
// or logged. Only masked phone/email and presence booleans leave this package.
package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

const (
	CodeNoCredentials    = "no_credentials"
	CodeIdentityMismatch = "identity_mismatch"
	CodeUpstreamHTTP     = "upstream_http_error"
	CodeUpstreamError    = "upstream_error"
	CodeInvalidResponse  = "invalid_response"
	CodeProfileEmpty     = "profile_empty"
)

// Error is a sanitized profile fetch error. It never embeds the raw upstream
// response body or credentials.
type Error struct {
	Code       string
	HTTPStatus int
	RetryAfter time.Duration
	Message    string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

const (
	maxResponseBytes = 1 << 20
	defaultTimeout   = 9 * time.Second
	// maxProfileIdentities bounds the identities list returned to callers.
	maxProfileIdentities = 64
	// maxProfileRows bounds parsing work for hostile/oversized account lists.
	maxProfileRows = 256
	// profileScanThreshold: larger payloads get a streaming row-count precheck
	// before full JSON decoding, so a 1MB list of tiny rows cannot allocate
	// the full any/map tree first.
	profileScanThreshold = 32 << 10
	// maxRetryAfter caps how long a 429 Retry-After may delay an admin refresh.
	maxRetryAfter = time.Second
)

// Identity is the safe, sanitized projection of one WorkBuddy identity.
type Identity struct {
	UID                      string `json:"uid,omitempty"`
	Nickname                 string `json:"nickname,omitempty"`
	DisplayName              string `json:"displayName,omitempty"`
	EnterpriseUserName       string `json:"enterpriseUserName,omitempty"`
	HasAvatar                bool   `json:"hasAvatar"`
	Type                     string `json:"type,omitempty"`
	AccountType              string `json:"accountType,omitempty"`
	EnterpriseID             string `json:"enterpriseId,omitempty"`
	EnterpriseName           string `json:"enterpriseName,omitempty"`
	DepartmentFullName       string `json:"departmentFullName,omitempty"`
	IDP                      string `json:"idp,omitempty"`
	SSODomain                string `json:"ssoDomain,omitempty"`
	IsCreator                bool   `json:"isCreator"`
	IsAdmin                  bool   `json:"isAdmin"`
	PluginEnabled            bool   `json:"pluginEnabled"`
	DeployStatus             string `json:"deployStatus,omitempty"`
	AreaInfoComplete         bool   `json:"areaInfoComplete"`
	IsCurrentOneIDEnterprise bool   `json:"isCurrentOneIdEnterprise"`
	IsCurrentOneIDPersonal   bool   `json:"isCurrentOneIdPersonal"`
	IsFirstLogin             bool   `json:"isFirstLogin"`
	LastLogin                string `json:"lastLogin,omitempty"`
	LogOutEnable             bool   `json:"logOutEnable"`
	LoginMethod              string `json:"loginMethod,omitempty"`
	WecomStatus              string `json:"wecomStatus,omitempty"`
	PhoneMasked              string `json:"phoneMasked,omitempty"`
	EmailMasked              string `json:"emailMasked,omitempty"`
	HasWechat                bool   `json:"hasWechat"`
	HasMP                    bool   `json:"hasMP"`
	HasOneID                 bool   `json:"hasOneID"`
	HasSSO                   bool   `json:"hasSSO"`
	HasIDP                   bool   `json:"hasIDP"`
	IsEnterprise             bool   `json:"isEnterprise"`
	Current                  bool   `json:"current"`

	present map[string]bool
}

// Profile is the persisted safe profile for an account.
type Profile struct {
	FetchedAt int64 `json:"fetchedAt"`
	Identity
	// PreferredName/PreferredNameSource are computed at the API response
	// layer from local display names and the profile nickname; they are not
	// persisted to accounts.json.
	PreferredName       string `json:"preferredName,omitempty"`
	PreferredNameSource string `json:"preferredNameSource,omitempty"`
	// Identities is the normalized, sorted list of identities returned by
	// the upstream account list. Accounts mirrors it for compatibility with
	// older callers and is omitted from JSON.
	Identities []Identity `json:"identities,omitempty"`
	Accounts   []Identity `json:"accounts,omitempty"`
}

func (p *Profile) UnmarshalJSON(data []byte) error {
	// Tolerate legacy persisted profiles that still carry an avatarUrl field:
	// the URL itself is discarded and only presence is kept.
	type identityJSON struct {
		Identity
		LegacyAvatarURL string `json:"avatarUrl"`
	}
	type alias struct {
		FetchedAt int64 `json:"fetchedAt"`
		Identity
		LegacyAvatarURL string         `json:"avatarUrl"`
		Identities      []identityJSON `json:"identities,omitempty"`
		Accounts        []identityJSON `json:"accounts,omitempty"`
	}
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	top := a.Identity
	if !top.HasAvatar && strings.TrimSpace(a.LegacyAvatarURL) != "" {
		top.HasAvatar = true
	}
	identities := make([]Identity, 0, len(a.Identities))
	for _, item := range a.Identities {
		id := item.Identity
		if !id.HasAvatar && strings.TrimSpace(item.LegacyAvatarURL) != "" {
			id.HasAvatar = true
		}
		identities = append(identities, id)
	}
	accounts := make([]Identity, 0, len(a.Accounts))
	for _, item := range a.Accounts {
		id := item.Identity
		if !id.HasAvatar && strings.TrimSpace(item.LegacyAvatarURL) != "" {
			id.HasAvatar = true
		}
		accounts = append(accounts, id)
	}
	*p = Profile{FetchedAt: a.FetchedAt, Identity: top, Identities: identities, Accounts: accounts}
	if len(p.Identities) == 0 && len(p.Accounts) > 0 {
		p.Identities = cloneIdentities(p.Accounts)
	}
	if len(p.Accounts) == 0 && len(p.Identities) > 0 {
		p.Accounts = cloneIdentities(p.Identities)
	}
	return nil
}

func (p Profile) MarshalJSON() ([]byte, error) {
	type alias Profile
	a := alias(p)
	if len(a.Identities) == 0 && len(a.Accounts) > 0 {
		a.Identities = cloneIdentities(a.Accounts)
	}
	a.Accounts = nil
	return json.Marshal(a)
}

// Clone returns a deep copy of p (nil stays nil).
func Clone(p *Profile) *Profile {
	if p == nil {
		return nil
	}
	out := *p
	out.Identity = cloneIdentity(p.Identity)
	out.Identities = cloneIdentities(p.Identities)
	out.Accounts = cloneIdentities(p.Accounts)
	return &out
}

// Normalize synchronizes the compatibility lists and derived markers.
func Normalize(p *Profile) *Profile {
	if p == nil {
		return nil
	}
	out := Clone(p)
	if len(out.Identities) == 0 && len(out.Accounts) > 0 {
		out.Identities = cloneIdentities(out.Accounts)
	}
	if len(out.Accounts) == 0 && len(out.Identities) > 0 {
		out.Accounts = cloneIdentities(out.Identities)
	}
	sanitize := func(id *Identity) {
		id.IsEnterprise = strings.TrimSpace(id.EnterpriseID) != ""
	}
	for i := range out.Identities {
		sanitize(&out.Identities[i])
	}
	for i := range out.Accounts {
		sanitize(&out.Accounts[i])
	}
	sanitize(&out.Identity)
	return out
}

func cloneIdentities(in []Identity) []Identity {
	if in == nil {
		return nil
	}
	out := make([]Identity, len(in))
	for i := range in {
		out[i] = cloneIdentity(in[i])
	}
	return out
}

func cloneIdentity(in Identity) Identity {
	out := in
	if in.present != nil {
		out.present = make(map[string]bool, len(in.present))
		for k, v := range in.present {
			out.present[k] = v
		}
	}
	return out
}

// ClearPresence strips the internal presence map from p and all of its
// identities. Callers persist/compare profiles after merging so the map must
// not leak into memory comparisons or serialized state.
func ClearPresence(p *Profile) {
	clearPresence(p)
}

func clearPresence(p *Profile) {
	if p == nil {
		return
	}
	p.Identity.present = nil
	for i := range p.Identities {
		p.Identities[i].present = nil
	}
	for i := range p.Accounts {
		p.Accounts[i].present = nil
	}
}

// MergeIdentity keeps the old value for fields the fresh payload did not
// provide (absent/null/empty); explicit non-empty/new boolean values win.
func MergeIdentity(old, fresh Identity) Identity {
	out := cloneIdentity(old)
	mergeString := func(dst *string, value string, key string) {
		if value != "" {
			*dst = value
			return
		}
		if fresh.present != nil && fresh.present[key] && *dst == "" {
			*dst = value
		}
	}
	mergeString(&out.UID, fresh.UID, "uid")
	mergeString(&out.Nickname, fresh.Nickname, "nickname")
	mergeString(&out.DisplayName, fresh.DisplayName, "displayName")
	mergeString(&out.EnterpriseUserName, fresh.EnterpriseUserName, "enterpriseUserName")
	mergeString(&out.Type, fresh.Type, "type")
	mergeString(&out.AccountType, fresh.AccountType, "accountType")
	mergeString(&out.EnterpriseID, fresh.EnterpriseID, "enterpriseId")
	mergeString(&out.EnterpriseName, fresh.EnterpriseName, "enterpriseName")
	mergeString(&out.DepartmentFullName, fresh.DepartmentFullName, "departmentFullName")
	mergeString(&out.IDP, fresh.IDP, "idp")
	mergeString(&out.SSODomain, fresh.SSODomain, "ssoDomain")
	mergeString(&out.DeployStatus, fresh.DeployStatus, "deployStatus")
	mergeString(&out.LastLogin, fresh.LastLogin, "lastLogin")
	mergeString(&out.LoginMethod, fresh.LoginMethod, "loginMethod")
	mergeString(&out.WecomStatus, fresh.WecomStatus, "wecomStatus")
	mergeString(&out.PhoneMasked, fresh.PhoneMasked, "phoneNumber")
	mergeString(&out.EmailMasked, fresh.EmailMasked, "email")
	// Explicit empty idp/ssoDomain means the binding was removed; clear the
	// stale value instead of keeping it forever.
	if fresh.present != nil && fresh.present["idp"] && fresh.IDP == "" {
		out.IDP = ""
	}
	if fresh.present != nil && fresh.present["ssoDomain"] && fresh.SSODomain == "" {
		out.SSODomain = ""
	}
	mergeBool := func(dst *bool, value bool, key string) {
		if fresh.present != nil && fresh.present[key] {
			*dst = value
		}
	}
	mergeBool(&out.IsCreator, fresh.IsCreator, "isCreator")
	mergeBool(&out.IsAdmin, fresh.IsAdmin, "isAdmin")
	mergeBool(&out.PluginEnabled, fresh.PluginEnabled, "pluginEnabled")
	mergeBool(&out.AreaInfoComplete, fresh.AreaInfoComplete, "areaInfoComplete")
	mergeBool(&out.IsCurrentOneIDEnterprise, fresh.IsCurrentOneIDEnterprise, "isCurrentOneIdEnterprise")
	mergeBool(&out.IsCurrentOneIDPersonal, fresh.IsCurrentOneIDPersonal, "isCurrentOneIdPersonal")
	mergeBool(&out.IsFirstLogin, fresh.IsFirstLogin, "isFirstLogin")
	mergeBool(&out.LogOutEnable, fresh.LogOutEnable, "logOutEnable")
	mergeBool(&out.HasAvatar, fresh.HasAvatar, "hasAvatar")
	mergeBool(&out.HasWechat, fresh.HasWechat, "wechatOpenId")
	mergeBool(&out.HasMP, fresh.HasMP, "mpOpenId")
	mergeBool(&out.HasOneID, fresh.HasOneID, "oneidAccountId")
	mergeBool(&out.HasSSO, fresh.HasSSO, "ssoDomain")
	mergeBool(&out.HasIDP, fresh.HasIDP, "idp")
	out.IsEnterprise = strings.TrimSpace(out.EnterpriseID) != ""
	out.Current = fresh.Current
	if out.AccountType == "" {
		out.AccountType = out.Type
	}
	if out.Type == "" {
		out.Type = out.AccountType
	}
	if fresh.present != nil {
		out.present = make(map[string]bool, len(fresh.present))
		for k, v := range fresh.present {
			out.present[k] = v
		}
	} else {
		out.present = nil
	}
	return out
}

// MergeProfiles overlays fresh onto old using MergeIdentity (unknown values
// never erase known ones) and preserves old identities' fields for matches.
func MergeProfiles(old *Profile, fresh Profile) Profile {
	fresh = *Normalize(&fresh)
	if old == nil {
		return fresh
	}
	old = Normalize(old)
	out := Profile{FetchedAt: fresh.FetchedAt}
	if out.FetchedAt == 0 {
		out.FetchedAt = old.FetchedAt
	}
	out.Identity = MergeIdentity(old.Identity, fresh.Identity)
	if len(fresh.Identities) > 0 {
		out.Identities = make([]Identity, 0, len(fresh.Identities))
		oldIndex := indexOldIdentities(old.Identities)
		for _, item := range fresh.Identities {
			if prev, ok := findOldIdentityInIndex(oldIndex, item); ok {
				item = MergeIdentity(prev, item)
			}
			out.Identities = append(out.Identities, item)
		}
	} else {
		out.Identities = cloneIdentities(old.Identities)
	}
	out.Accounts = cloneIdentities(out.Identities)
	out.IsEnterprise = strings.TrimSpace(out.EnterpriseID) != ""
	return *Normalize(&out)
}

func findOldIdentity(old []Identity, fresh Identity) (Identity, bool) {
	return findOldIdentityInIndex(indexOldIdentities(old), fresh)
}

func indexOldIdentities(old []Identity) map[string][]Identity {
	index := make(map[string][]Identity, len(old))
	for _, id := range old {
		uid := strings.TrimSpace(id.UID)
		if uid == "" {
			continue
		}
		index[uid] = append(index[uid], id)
	}
	return index
}

func findOldIdentityInIndex(index map[string][]Identity, fresh Identity) (Identity, bool) {
	var best *Identity
	score := -1
	for i := range index[strings.TrimSpace(fresh.UID)] {
		item := &index[strings.TrimSpace(fresh.UID)][i]
		s := 1
		if item.EnterpriseID == fresh.EnterpriseID {
			s++
		}
		if item.AccountType != "" && item.AccountType == fresh.AccountType {
			s++
		}
		if s > score {
			best = item
			score = s
		}
	}
	if best == nil {
		return Identity{}, false
	}
	return *best, true
}

// FetchRequest carries the account context needed to call the WorkBuddy API.
type FetchRequest struct {
	Site                string
	InternetEnvironment string
	BaseURL             string
	APIEndpoint         string
	BearerToken         string
	UserID              string
	EnterpriseID        string
	TenantID            string
	DepartmentFullName  string
	Domain              string
	UserAgent           string
	HTTPClient          *http.Client
	Prior               *Profile
	Now                 func() time.Time
}

// ResolveBaseURL picks the profile API base URL. APIEndpoint/BaseURL/Domain
// from the account win when their host is allowed for the account's site;
// otherwise the CodeBuddy portal default is used (CN=www.codebuddy.cn,
// GL=www.codebuddy.ai). Both CodeBuddy and WorkBuddy hosts are accepted.
func ResolveBaseURL(req FetchRequest) (base string, domestic bool) {
	site := config.NormalizeSite(req.Site)
	domestic = site == "domestic" ||
		strings.EqualFold(strings.TrimSpace(req.InternetEnvironment), "domestic") ||
		strings.EqualFold(strings.TrimSpace(req.InternetEnvironment), "internal") ||
		strings.EqualFold(strings.TrimSpace(req.InternetEnvironment), "cn") ||
		strings.EqualFold(strings.TrimSpace(req.InternetEnvironment), "china")
	if site != "global" && !domestic {
		hint := strings.ToLower(req.BaseURL + " " + req.Domain + " " + req.APIEndpoint)
		if strings.Contains(hint, "codebuddy.cn") || strings.Contains(hint, "workbuddy.cn") ||
			strings.Contains(hint, "copilot.tencent.com") || strings.Contains(hint, "tencentbuddy.com") {
			domestic = true
		}
	}
	defaultBase := "https://www.codebuddy.ai"
	if domestic {
		defaultBase = "https://www.codebuddy.cn"
	}
	if candidate, ok := baseFromEndpoint(req.APIEndpoint, domestic); ok {
		return candidate, domestic
	}
	if candidate, ok := baseFromURL(req.BaseURL, domestic); ok {
		return candidate, domestic
	}
	if candidate, ok := baseFromDomain(req.Domain, domestic); ok {
		return candidate, domestic
	}
	return defaultBase, domestic
}

func allowedSiteHost(host string, domestic bool) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsLoopback() {
		return true
	}
	if domestic {
		return hasAnySuffix(host, ".codebuddy.cn", ".workbuddy.cn", ".tencent.com", ".tencentbuddy.com") ||
			host == "codebuddy.cn" || host == "workbuddy.cn" || host == "tencentbuddy.com" || host == "copilot.tencent.com"
	}
	return hasAnySuffix(host, ".codebuddy.ai", ".workbuddy.ai", ".codebuddy.com", ".workbuddy.com") ||
		host == "codebuddy.ai" || host == "workbuddy.ai" || host == "codebuddy.com" || host == "workbuddy.com"
}

func hasAnySuffix(s string, suffixes ...string) bool {
	for _, suffix := range suffixes {
		if strings.HasSuffix(s, suffix) {
			return true
		}
	}
	return false
}

func parseHTTPURL(raw string, domestic bool) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, false
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return nil, false
	}
	if !allowedSiteHost(u.Hostname(), domestic) {
		return nil, false
	}
	return u, true
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func baseFromEndpoint(raw string, domestic bool) (string, bool) {
	u, ok := parseHTTPURL(strings.TrimRight(raw, "/"), domestic)
	if !ok {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

func baseFromURL(raw string, domestic bool) (string, bool) {
	u, ok := parseHTTPURL(strings.TrimRight(raw, "/"), domestic)
	if !ok {
		return "", false
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"), true
}

func baseFromDomain(raw string, domestic bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, ok := parseHTTPURL(raw, domestic)
	if !ok {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// Fetch calls the WorkBuddy profile API and returns a sanitized profile.
// Primary path is GET /v2/plugin/accounts (multi-identity accounts[]); for
// CN only, a 404/405 or a response structure without accounts falls back to
// the single-object GET /v2/plugin/account endpoint.
func Fetch(ctx context.Context, req FetchRequest) (Profile, error) {
	bearer := strings.TrimSpace(req.BearerToken)
	if bearer == "" {
		return Profile{}, &Error{Code: CodeNoCredentials, HTTPStatus: http.StatusBadRequest, Message: "WorkBuddy account has no bearer token"}
	}
	base, domestic := ResolveBaseURL(req)
	paths := []string{"/v2/plugin/accounts"}
	if domestic {
		paths = []string{"/v2/plugin/accounts", "/v2/plugin/account"}
	}
	client := req.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	// Never follow redirects: profile requests carry bearer/identity headers and
	// a cross-host Location could leak them. Returning ErrUseLastResponse turns
	// any 3xx into a normal non-2xx upstream error.
	clientCopy := *client
	clientCopy.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	client = &clientCopy
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
	}
	for i, path := range paths {
		body, err := fetchOnce(ctx, client, req, base, path, bearer, domestic)
		if err != nil {
			if i == 0 && len(paths) > 1 && isFallbackHTTP(err) {
				continue
			}
			return Profile{}, err
		}
		if err := precheckProfileRows(body); err != nil {
			return Profile{}, err
		}
		root, derr := decodeJSON(body)
		if derr != nil {
			return Profile{}, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile API returned malformed JSON"}
		}
		if i == 0 && len(paths) > 1 && cnNeedsFallbackRoot(root) {
			continue
		}
		parsed, err := parseRoot(root, req, domestic)
		if err != nil {
			return Profile{}, err
		}
		return parsed, nil
	}
	return Profile{}, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile API returned no usable response"}
}

func isFallbackHTTP(err error) bool {
	pe, ok := err.(*Error)
	if !ok || pe.Code != CodeUpstreamHTTP {
		return false
	}
	return pe.HTTPStatus == http.StatusNotFound || pe.HTTPStatus == http.StatusMethodNotAllowed || pe.HTTPStatus == http.StatusNotImplemented
}

// cnNeedsFallback reports whether a successful /v2/plugin/accounts response
// lacks the accounts[] structure and should fall back to /v2/plugin/account.
func cnNeedsFallback(body []byte) bool {
	root, err := decodeJSON(body)
	if err != nil {
		return false
	}
	return cnNeedsFallbackRoot(root)
}

func cnNeedsFallbackRoot(root any) bool {
	m, ok := root.(map[string]any)
	if !ok {
		return false
	}
	if rawCode, ok := m["code"]; ok {
		if code, parsed := intValue(rawCode); parsed && code != 0 {
			return false
		}
	}
	var payload any = m
	if data, ok := m["data"]; ok && data != nil {
		payload = data
	}
	switch p := payload.(type) {
	case map[string]any:
		accounts, hasAccounts := p["accounts"]
		if !hasAccounts {
			return true
		}
		if arr, ok := accounts.([]any); ok {
			return len(arr) == 0
		}
		return true
	case []any:
		return false
	default:
		return true
	}
}

func fetchOnce(ctx context.Context, client *http.Client, req FetchRequest, base, path, bearer string, domestic bool) ([]byte, error) {
	// GET profile lookups are idempotent: retry at most once on 429/5xx or
	// transport errors. Context cancellation/deadline aborts immediately.
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		body, err := fetchOnceAttempt(ctx, client, req, base, path, bearer, domestic)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if attempt == 1 || ctx.Err() != nil || !retryableProfileError(err) {
			return nil, err
		}
		delay := 100*time.Millisecond + time.Duration(time.Now().UnixNano()%int64(100*time.Millisecond))
		if pe, ok := err.(*Error); ok {
			if pe.RetryAfter > maxRetryAfter {
				// Respect a long Retry-After on any retryable status instead of
				// blocking the admin request until its context expires.
				return nil, err
			}
			if pe.RetryAfter > 0 {
				delay = pe.RetryAfter
			}
		}
		if !waitRetry(ctx, delay) {
			return nil, err
		}
	}
	return nil, lastErr
}

func waitRetry(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(raw); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds > 3600 {
			seconds = 3600
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil {
		if d := time.Until(when); d > 0 {
			if d > 3600*time.Second {
				d = 3600 * time.Second
			}
			return d
		}
	}
	return 0
}

func retryableProfileError(err error) bool {
	if err == nil {
		return false
	}
	pe, ok := err.(*Error)
	if !ok {
		return false
	}
	switch pe.Code {
	case CodeUpstreamHTTP:
		switch pe.HTTPStatus {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	case CodeInvalidResponse:
		return strings.Contains(strings.ToLower(pe.Message), "request failed") ||
			strings.Contains(strings.ToLower(pe.Message), "response read failed")
	default:
		return false
	}
}

func fetchOnceAttempt(ctx context.Context, client *http.Client, req FetchRequest, base, path, bearer string, domestic bool) ([]byte, error) {
	endpoint := joinProfileURL(base, path)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &Error{Code: CodeInvalidResponse, Message: "invalid WorkBuddy profile endpoint"}
	}
	// Headers mirror the WorkBuddy desktop framework request shape.
	httpReq.Header.Set("Accept", "application/json, text/plain, */*")
	httpReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	httpReq.Header.Set("X-Request-ID", strutil.RandomHex(16))
	httpReq.Header.Set("X-Product", "SaaS")
	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" {
		ua = fmt.Sprintf("VSCode/%s WorkBuddy/%s", config.DefaultWorkBuddyIDEVersion, config.DefaultWorkBuddyProductVer)
	}
	httpReq.Header.Set("User-Agent", ua)
	httpReq.Header.Set("Authorization", "Bearer "+bearer)
	uid := strings.TrimSpace(req.UserID)
	if uid != "" {
		httpReq.Header.Set("X-User-Id", uid)
	}
	// Enterprise headers go as a triple: X-User-Id + X-Enterprise-Id +
	// X-Tenant-Id (same value); X-Department-Info is only valid with them.
	rawEnt := strings.TrimSpace(req.EnterpriseID)
	ent := NormalizeEnterpriseID(rawEnt)
	if ent == "" && !strings.EqualFold(rawEnt, "personal") {
		ent = NormalizeEnterpriseID(req.TenantID)
	}
	if uid != "" && ent != "" {
		httpReq.Header.Set("X-Enterprise-Id", ent)
		httpReq.Header.Set("X-Tenant-Id", ent)
		if dept := strings.TrimSpace(req.DepartmentFullName); dept != "" {
			httpReq.Header.Set("X-Department-Info", req.DepartmentFullName)
		}
	}
	domain := normalizeHeaderDomain(req.Domain)
	if domain == "" {
		if u, err := url.Parse(endpoint); err == nil {
			domain = u.Hostname()
		}
	}
	if domain == "" {
		if domestic {
			domain = "www.codebuddy.cn"
		} else {
			domain = "www.codebuddy.ai"
		}
	}
	httpReq.Header.Set("X-Domain", domain)
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile request failed"}
	}
	defer resp.Body.Close()
	// Classify non-2xx before reading the body so a hostile/oversized error
	// response cannot consume memory or hide retryable status information.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &Error{
			Code:       CodeUpstreamHTTP,
			HTTPStatus: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			Message:    fmt.Sprintf("WorkBuddy profile API returned HTTP %d", resp.StatusCode),
		}
	}
	limited := io.LimitReader(resp.Body, maxResponseBytes+1)
	body, readErr := io.ReadAll(limited)
	if readErr != nil {
		return nil, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile response read failed"}
	}
	if len(body) > maxResponseBytes {
		return nil, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile response too large"}
	}
	return body, nil
}

func normalizeHeaderDomain(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func joinProfileURL(base, path string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(base, "/v2") && strings.HasPrefix(path, "/v2/") {
		path = strings.TrimPrefix(path, "/v2")
	}
	return base + path
}

func decodeJSON(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	return root, nil
}

func precheckProfileRows(body []byte) error {
	if len(body) < profileScanThreshold {
		return nil
	}
	rows, err := scanProfileRowCount(body, maxProfileRows)
	if err != nil {
		return &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile API returned malformed JSON"}
	}
	if rows > maxProfileRows {
		return &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile response contains too many identities"}
	}
	return nil
}

// scanProfileRowCount streams JSON tokens and counts rows without building the
// full map/slice tree. It returns at most max+1.
func scanProfileRowCount(body []byte, max int) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return 0, nil
	}
	switch d {
	case '[':
		return scanJSONArrayCount(dec, max)
	case '{':
		return scanProfileObjectRowCount(dec, max)
	default:
		return 0, fmt.Errorf("unexpected delimiter")
	}
}

func scanJSONArrayCount(dec *json.Decoder, max int) (int, error) {
	n := 0
	for dec.More() {
		n++
		if n > max {
			return n, nil
		}
		if err := skipJSONValue(dec); err != nil {
			return 0, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return 0, err
	}
	return n, nil
}

func skipDelimitedRest(dec *json.Decoder) error {
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '[', '{':
				depth++
			case ']', '}':
				depth--
			}
		}
	}
	return nil
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); ok && (d == '[' || d == '{') {
		return skipDelimitedRest(dec)
	}
	return nil
}

func scanProfileObjectRowCount(dec *json.Decoder, max int) (int, error) {
	dataRows := -1
	accountsRows := -1
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return 0, err
		}
		key, _ := kt.(string)
		switch key {
		case "data":
			rows, err := scanDataValueRows(dec, max)
			if err != nil {
				return 0, err
			}
			if rows > max {
				return rows, nil
			}
			dataRows = rows
		case "accounts":
			tok, err := dec.Token()
			if err != nil {
				return 0, err
			}
			if d, ok := tok.(json.Delim); ok && d == '[' {
				n, err := scanJSONArrayCount(dec, max)
				if err != nil {
					return 0, err
				}
				if n > max {
					return n, nil
				}
				accountsRows = n
			} else {
				if d, ok := tok.(json.Delim); ok && (d == '{' || d == '[') {
					if err := skipDelimitedRest(dec); err != nil {
						return 0, err
					}
				}
				accountsRows = 1
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return 0, err
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return 0, err
	}
	if dataRows >= 0 {
		return dataRows, nil
	}
	if accountsRows >= 0 {
		return accountsRows, nil
	}
	return 1, nil
}

func scanDataValueRows(dec *json.Decoder, max int) (int, error) {
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return 0, nil
	}
	if d == '[' {
		return scanJSONArrayCount(dec, max)
	}
	if d != '{' {
		return 0, fmt.Errorf("unexpected delimiter")
	}
	rows := -1
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return 0, err
		}
		key, _ := kt.(string)
		if key == "accounts" {
			tok, err := dec.Token()
			if err != nil {
				return 0, err
			}
			if dd, ok := tok.(json.Delim); ok && dd == '[' {
				n, err := scanJSONArrayCount(dec, max)
				if err != nil {
					return 0, err
				}
				if n > max {
					return n, nil
				}
				rows = n
			} else {
				if dd, ok := tok.(json.Delim); ok && (dd == '{' || dd == '[') {
					if err := skipDelimitedRest(dec); err != nil {
						return 0, err
					}
				}
				rows = 1
			}
		} else if err := skipJSONValue(dec); err != nil {
			return 0, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return 0, err
	}
	if rows >= 0 {
		return rows, nil
	}
	return 1, nil
}

// Parse decodes one WorkBuddy profile API response body.
func Parse(body []byte, req FetchRequest, domestic bool) (Profile, error) {
	if err := precheckProfileRows(body); err != nil {
		return Profile{}, err
	}
	root, err := decodeJSON(body)
	if err != nil {
		return Profile{}, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile API returned malformed JSON"}
	}
	return parseRoot(root, req, domestic)
}

func parseRoot(root any, req FetchRequest, domestic bool) (Profile, error) {
	rows, err := extractRows(root)
	if err != nil {
		return Profile{}, err
	}
	if len(rows) > maxProfileRows {
		return Profile{}, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile response contains too many identities"}
	}
	identities := make([]Identity, 0, len(rows))
	seenIdentities := make(map[string]bool, len(rows))
	for _, row := range rows {
		id := parseIdentity(row)
		if id.present == nil {
			id.present = map[string]bool{}
		}
		if skipIdentity(id) {
			continue
		}
		key := identityDedupeKey(id)
		if seenIdentities[key] {
			continue
		}
		seenIdentities[key] = true
		identities = append(identities, id)
		if len(identities) >= maxProfileIdentities {
			break
		}
	}
	if len(identities) == 0 {
		return Profile{}, &Error{Code: CodeProfileEmpty, Message: "WorkBuddy profile API returned no usable identity"}
	}
	sortIdentities(identities)
	prior := req.Prior
	if prior != nil {
		prior = Normalize(prior)
	}
	// The authoritative WorkBuddy uid is the cached Profile.UID when present;
	// otherwise only a UUID-shaped legacy authStatus.UserID is treated as a
	// WorkBuddy uid. Legacy email/phone/login names are not compared.
	authoritativeUID := ""
	if prior != nil {
		authoritativeUID = strings.TrimSpace(prior.UID)
	}
	if authoritativeUID == "" {
		if candidate := strings.TrimSpace(req.UserID); IsWorkBuddyUID(candidate) {
			authoritativeUID = candidate
		}
	}
	oldUID := authoritativeUID
	candidates := identities
	if oldUID != "" {
		candidates = candidates[:0:0]
		for _, id := range identities {
			if strings.TrimSpace(id.UID) == oldUID {
				candidates = append(candidates, id)
			}
		}
		if len(candidates) == 0 {
			return Profile{}, &Error{Code: CodeIdentityMismatch, HTTPStatus: http.StatusConflict, Message: "WorkBuddy profile uid does not match the account identity"}
		}
	}
	oldEnt := NormalizeEnterpriseID(req.EnterpriseID)
	oldType := ""
	if prior != nil {
		if oldEnt == "" {
			oldEnt = NormalizeEnterpriseID(prior.EnterpriseID)
		}
		oldType = strings.ToLower(strings.TrimSpace(firstNonEmpty(prior.AccountType, prior.Type)))
	}
	selected, matched := selectIdentity(candidates, oldType, oldEnt)
	ambiguous := !matched && len(candidates) > 1 && sameUIDRows(candidates)
	if ambiguous {
		if prior != nil && strings.TrimSpace(prior.UID) != "" {
			// Ambiguous same-uid rows: keep the local identity rather than guess
			// which fetched row is current.
			selected = prior.Identity
		} else {
			selected = candidates[0]
		}
		selected.Current = false
	} else {
		selected.Current = true
	}
	selectedIdx := findSelectedIdentityIndex(identities, selected)
	if ambiguous {
		selectedIdx = -1
	}
	mergedTop := selected
	if prior != nil {
		mergedTop = MergeIdentity(prior.Identity, selected)
		mergedTop.Current = selected.Current
	}
	targetUID := strings.TrimSpace(selected.UID)
	if targetUID == "" {
		targetUID = strings.TrimSpace(mergedTop.UID)
	}
	mergedIdentities := make([]Identity, 0, len(identities))
	priorIndex := map[string][]Identity(nil)
	if prior != nil {
		priorIndex = indexOldIdentities(prior.Identities)
	}
	for idx, id := range identities {
		if strings.TrimSpace(id.UID) != targetUID {
			continue
		}
		merged := id
		if prior != nil {
			if prev, ok := findOldIdentityInIndex(priorIndex, id); ok {
				merged = MergeIdentity(prev, id)
			}
		}
		merged.Current = idx == selectedIdx
		if !ambiguous && selectedIdx < 0 && len(mergedIdentities) == 0 &&
			identityKeyMatches(merged, selected) {
			merged.Current = true
		}
		mergedIdentities = append(mergedIdentities, merged)
	}
	fresh := Profile{FetchedAt: nowMillis(req), Identity: mergedTop}
	fresh.Identities = mergedIdentities
	fresh.Accounts = cloneIdentities(mergedIdentities)
	fresh.IsEnterprise = strings.TrimSpace(fresh.EnterpriseID) != ""
	_ = domestic
	return *Normalize(&fresh), nil
}

func sameUIDRows(ids []Identity) bool {
	if len(ids) < 2 {
		return false
	}
	uid := strings.TrimSpace(ids[0].UID)
	for _, id := range ids[1:] {
		if strings.TrimSpace(id.UID) != uid {
			return false
		}
	}
	return true
}

func identityDedupeKey(id Identity) string {
	return strings.TrimSpace(id.UID) + "\x00" + NormalizeEnterpriseID(id.EnterpriseID) + "\x00" +
		strings.ToLower(strings.TrimSpace(firstNonEmpty(id.AccountType, id.Type))) + "\x00" +
		strings.TrimSpace(id.Nickname) + "\x00" + strings.TrimSpace(id.IDP) + "\x00" +
		strings.TrimSpace(id.SSODomain) + "\x00" + strings.TrimSpace(id.DepartmentFullName) + "\x00" +
		strings.TrimSpace(id.LastLogin)
}

func findSelectedIdentityIndex(identities []Identity, selected Identity) int {
	selUID := strings.TrimSpace(selected.UID)
	if selUID == "" {
		return -1
	}
	best, bestScore := -1, -1
	for i, id := range identities {
		if strings.TrimSpace(id.UID) != selUID {
			continue
		}
		score := 1
		if strings.TrimSpace(id.EnterpriseID) == strings.TrimSpace(selected.EnterpriseID) {
			score++
		}
		if strings.EqualFold(strings.TrimSpace(firstNonEmpty(id.AccountType, id.Type)), strings.TrimSpace(firstNonEmpty(selected.AccountType, selected.Type))) {
			score++
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

func identityKeyMatches(a, b Identity) bool {
	return strings.TrimSpace(a.UID) == strings.TrimSpace(b.UID) &&
		strings.TrimSpace(a.EnterpriseID) == strings.TrimSpace(b.EnterpriseID) &&
		strings.EqualFold(strings.TrimSpace(firstNonEmpty(a.AccountType, a.Type)), strings.TrimSpace(firstNonEmpty(b.AccountType, b.Type)))
}

func nowMillis(req FetchRequest) int64 {
	now := time.Now
	if req.Now != nil {
		now = req.Now
	}
	return now().UnixMilli()
}

func extractRows(root any) ([]map[string]any, error) {
	switch v := root.(type) {
	case []any:
		return mapsFromArray(v)
	case map[string]any:
		if rawCode, ok := v["code"]; ok {
			if code, parsed := intValue(rawCode); parsed && code != 0 {
				return nil, &Error{Code: CodeUpstreamError, HTTPStatus: http.StatusOK, Message: fmt.Sprintf("WorkBuddy profile API returned code %d", code)}
			}
		}
		var payload any = v
		if data, ok := v["data"]; ok {
			if data == nil {
				return nil, &Error{Code: CodeProfileEmpty, Message: "WorkBuddy profile API returned an empty profile"}
			}
			payload = data
		}
		switch p := payload.(type) {
		case []any:
			return mapsFromArray(p)
		case map[string]any:
			if accounts, ok := p["accounts"]; ok {
				if arr, ok := accounts.([]any); ok {
					return mapsFromArray(arr)
				}
			}
			return []map[string]any{p}, nil
		default:
			return nil, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile API returned an unexpected payload"}
		}
	default:
		return nil, &Error{Code: CodeInvalidResponse, Message: "WorkBuddy profile API returned an unexpected payload"}
	}
}

func mapsFromArray(arr []any) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, &Error{Code: CodeProfileEmpty, Message: "WorkBuddy profile API returned an empty profile"}
	}
	return out, nil
}

func parseIdentity(row map[string]any) Identity {
	id := Identity{present: map[string]bool{}}
	setText := func(dst *string, key string, paths ...[]string) {
		val, ok := lookup(row, paths...)
		if !ok || val == nil {
			return
		}
		text := strings.TrimSpace(asText(val))
		if text == "" {
			return
		}
		id.present[key] = true
		*dst = truncate(text, 512)
	}
	setText(&id.UID, "uid", []string{"uid"})
	if rawNick, ok := lookup(row, []string{"nickname"}); ok && rawNick != nil {
		if text := strings.TrimSpace(asText(rawNick)); text != "" && !isPIIIdentifier(text) && !containsDisplayControl(text) {
			id.present["nickname"] = true
			id.Nickname = truncate(text, 512)
		}
	}
	safeDisplay := func(v any) string {
		text := strings.TrimSpace(asText(v))
		if text == "" || isPIIIdentifier(text) || containsDisplayControl(text) {
			return ""
		}
		return truncate(text, 100)
	}
	if rawDN, ok := lookup(row, []string{"displayName"}); ok && rawDN != nil {
		if text := safeDisplay(rawDN); text != "" {
			id.present["displayName"] = true
			id.DisplayName = text
		}
	}
	if rawEN, ok := lookup(row, []string{"enterpriseUserName"}); ok && rawEN != nil {
		if text := safeDisplay(rawEN); text != "" {
			id.present["enterpriseUserName"] = true
			id.EnterpriseUserName = text
		}
	}
	if rawAvatar, ok := lookup(row, []string{"avatarUrl"}, []string{"avatar"}); ok && rawAvatar != nil {
		has := strings.TrimSpace(asText(rawAvatar)) != ""
		if !has {
			switch v := rawAvatar.(type) {
			case map[string]any:
				has = len(v) > 0
			case []any:
				has = len(v) > 0
			}
		}
		// Explicit empty avatar (or empty object) unbinds; non-empty sets true.
		id.present["hasAvatar"] = true
		id.HasAvatar = has
	}
	setText(&id.Type, "type", []string{"type"})
	setText(&id.AccountType, "accountType", []string{"accountType"}, []string{"type"})
	id.Type = strings.ToLower(strings.TrimSpace(id.Type))
	id.AccountType = strings.ToLower(strings.TrimSpace(id.AccountType))
	setText(&id.EnterpriseName, "enterpriseName", []string{"enterpriseName"}, []string{"enterprise", "name"})
	if rawEnt, ok := lookup(row, []string{"enterpriseId"}, []string{"enterprise", "id"}); ok && rawEnt != nil {
		ent := NormalizeEnterpriseID(asText(rawEnt))
		if ent != "" {
			id.present["enterpriseId"] = true
			id.EnterpriseID = truncate(ent, 256)
		}
	}
	setText(&id.DepartmentFullName, "departmentFullName", []string{"departmentFullName"})
	if rawOneID, ok := lookup(row, []string{"oneidAccountId"}, []string{"oneIdAccountId"}); ok && rawOneID != nil {
		id.present["oneidAccountId"] = true
		id.HasOneID = strings.TrimSpace(asText(rawOneID)) != ""
	}
	if rawIDP, ok := lookup(row, []string{"idp"}); ok && rawIDP != nil {
		v := strings.TrimSpace(asText(rawIDP))
		id.present["idp"] = true
		if v != "" {
			id.IDP = truncate(v, 256)
			id.HasIDP = true
		} else {
			id.IDP = ""
			id.HasIDP = false
		}
	}
	if rawSSO, ok := lookup(row, []string{"ssoDomain"}, []string{"sso", "domain"}, []string{"sso"}); ok && rawSSO != nil {
		v := strings.TrimSpace(asText(rawSSO))
		id.present["ssoDomain"] = true
		if v != "" {
			id.SSODomain = truncate(v, 256)
			id.HasSSO = true
		} else {
			id.SSODomain = ""
			id.HasSSO = false
		}
	}
	setBool := func(dst *bool, presentKey string, keys ...string) {
		val, ok := lookupKeys(row, keys...)
		if !ok || val == nil {
			return
		}
		if parsed, ok := asBool(val); ok {
			id.present[presentKey] = true
			*dst = parsed
		}
	}
	setBool(&id.IsCreator, "isCreator", "isCreator")
	setBool(&id.IsAdmin, "isAdmin", "isAdmin")
	setBool(&id.PluginEnabled, "pluginEnabled", "pluginEnabled", "pluginEnable")
	setBool(&id.AreaInfoComplete, "areaInfoComplete", "areaInfoComplete")
	setBool(&id.IsCurrentOneIDEnterprise, "isCurrentOneIdEnterprise", "isCurrentOneIdEnterprise", "isCurrentOneidEnterprise")
	setBool(&id.IsCurrentOneIDPersonal, "isCurrentOneIdPersonal", "isCurrentOneIdPersonal", "isCurrentOneidPersonal")
	setBool(&id.IsFirstLogin, "isFirstLogin", "isFirstLogin")
	setBool(&id.LogOutEnable, "logOutEnable", "logOutEnable")
	setText(&id.DeployStatus, "deployStatus", []string{"deployStatus"})
	setText(&id.LastLogin, "lastLogin", []string{"lastLogin"})
	if rawLogin, ok := lookup(row, []string{"loginMethod"}); ok && rawLogin != nil {
		if v := strings.TrimSpace(asText(rawLogin)); v != "" {
			id.present["loginMethod"] = true
			id.LoginMethod = normalizeLoginMethod(v)
		}
	}
	if rawWecom, ok := lookup(row, []string{"wecomStatus"}); ok && rawWecom != nil {
		if v := strings.TrimSpace(asText(rawWecom)); v != "" {
			id.present["wecomStatus"] = true
			id.WecomStatus = normalizeWecomStatus(v)
		}
	}
	if rawPhone, ok := lookup(row, []string{"phoneNumber"}); ok {
		if masked := maskPhone(asText(rawPhone)); masked != "" {
			id.PhoneMasked = masked
			id.present["phoneNumber"] = true
		}
	}
	if rawEmail, ok := lookup(row, []string{"email"}); ok {
		if masked := maskEmail(asText(rawEmail)); masked != "" {
			id.EmailMasked = masked
			id.present["email"] = true
		}
	}
	if rawWechat, ok := lookup(row, []string{"wechatOpenId"}); ok && rawWechat != nil {
		id.present["wechatOpenId"] = true
		id.HasWechat = strings.TrimSpace(asText(rawWechat)) != ""
	}
	if rawMP, ok := lookup(row, []string{"mpOpenId"}); ok && rawMP != nil {
		id.present["mpOpenId"] = true
		id.HasMP = strings.TrimSpace(asText(rawMP)) != ""
	}
	// Raw uin and uniqueUserId are intentionally discarded.
	if id.Type == "" {
		id.Type = id.AccountType
	}
	if id.AccountType == "" {
		id.AccountType = id.Type
	}
	id.IsEnterprise = strings.TrimSpace(id.EnterpriseID) != ""
	return id
}

func lookupKeys(row map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		if v, ok := row[key]; ok {
			return v, true
		}
	}
	return nil, false
}

func lookup(row map[string]any, paths ...[]string) (any, bool) {
	for _, path := range paths {
		var cur any = row
		ok := true
		for _, seg := range path {
			m, isMap := cur.(map[string]any)
			if !isMap {
				ok = false
				break
			}
			cur, ok = m[seg]
			if !ok {
				break
			}
		}
		if ok {
			return cur, true
		}
	}
	return nil, false
}

func skipIdentity(id Identity) bool {
	uid := strings.TrimSpace(id.UID)
	if uid == "" || containsControl(uid) {
		return true
	}
	typeLower := strings.ToLower(strings.TrimSpace(firstNonEmpty(id.AccountType, id.Type)))
	if id.EnterpriseID == "" && (id.IsCurrentOneIDEnterprise || typeLower == "ultimate" || typeLower == "exclusive" || typeLower == "enterprise") {
		return true
	}
	return false
}

func containsControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func sortIdentities(ids []Identity) {
	sort.SliceStable(ids, func(i, j int) bool {
		ci := ids[i].IsCurrentOneIDEnterprise || ids[i].IsCurrentOneIDPersonal
		cj := ids[j].IsCurrentOneIDEnterprise || ids[j].IsCurrentOneIDPersonal
		if ci != cj {
			return ci
		}
		li, lj := lastLoginScore(ids[i].LastLogin), lastLoginScore(ids[j].LastLogin)
		if li != lj {
			return li > lj
		}
		return false
	})
}

func lastLoginScore(value string) float64 {
	v := strings.TrimSpace(value)
	if v == "" || v == "0" || strings.EqualFold(v, "false") || v == "null" {
		return 0
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil {
		return n
	}
	return 1
}

func selectIdentity(candidates []Identity, oldType, oldEnt string) (Identity, bool) {
	if len(candidates) == 0 {
		return Identity{}, false
	}
	if len(candidates) == 1 {
		return candidates[0], true
	}
	oldPersonal := isPersonalEdition(oldEnt, oldType)
	var exact, byEnt, byLast []Identity
	for _, id := range candidates {
		ent := strings.TrimSpace(id.EnterpriseID)
		typ := strings.ToLower(strings.TrimSpace(firstNonEmpty(id.AccountType, id.Type)))
		if (oldType == "" || typ == oldType) && ent == oldEnt {
			exact = append(exact, id)
		}
		if oldEnt != "" && ent == oldEnt {
			byEnt = append(byEnt, id)
		}
		if oldEnt == "" && lastLoginScore(id.LastLogin) > 0 && isPersonalEdition(ent, typ) == oldPersonal {
			byLast = append(byLast, id)
		}
	}
	for _, set := range [][]Identity{exact, byEnt, byLast} {
		if len(set) == 1 {
			return set[0], true
		}
	}
	return candidates[0], false
}

func isPersonalEdition(enterpriseID, accountType string) bool {
	if strings.TrimSpace(enterpriseID) != "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(accountType)) {
	case "ultimate", "exclusive":
		return false
	default:
		return true
	}
}

func normalizeLoginMethod(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "phone":
		return "phone"
	case "wechat":
		return "wechat"
	case "qq":
		return "qq"
	case "email":
		return "email"
	default:
		return "unknown"
	}
}

func normalizeWecomStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "linked", "bound", "1", "true", "yes", "on", "wecom":
		return "linked"
	case "unlinked", "not_bound", "0", "false", "no", "off", "non_wecom":
		return "unlinked"
	default:
		return "unknown"
	}
}

// containsDisplayControl reports whether value contains control or Unicode
// format characters (zero-width/bidi/ANSI) unsuitable for display names.
func containsDisplayControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// isPIIIdentifier reports whether a display value has an email or phone
// shape. Matches the accounts package contract; duplicated here to avoid an
// import cycle (accounts imports profile).
func isPIIIdentifier(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	if !strings.ContainsAny(v, " \t\r\n") {
		if at := strings.LastIndex(v, "@"); at > 0 && at < len(v)-1 {
			local, domain := v[:at], v[at+1:]
			if !strings.Contains(local, "@") && strings.Contains(domain, ".") {
				return true
			}
		}
	}
	plus := strings.HasPrefix(v, "+")
	digits := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		ch := v[i]
		switch {
		case ch >= '0' && ch <= '9':
			digits = append(digits, ch)
		case ch == ' ' || ch == '-':
		case ch == '+' && i == 0:
		default:
			return false
		}
	}
	if plus {
		return len(digits) >= 8 && len(digits) <= 15
	}
	return len(digits) == 11 && digits[0] == '1' && digits[1] >= '3' && digits[1] <= '9'
}

func maskPhone(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	r := []rune(raw)
	if len(r) <= 7 {
		return "***"
	}
	if len(r) == 11 || len(r) > 11 {
		return string(r[:3]) + "****" + string(r[len(r)-4:])
	}
	// 8-10 characters: keep a small head/tail only.
	return string(r[:2]) + "****" + string(r[len(r)-2:])
}

func maskEmail(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	at := strings.LastIndex(raw, "@")
	if at <= 0 || at == len(raw)-1 {
		return "***"
	}
	local := []rune(raw[:at])
	domain := raw[at+1:]
	if len(local) == 0 {
		return "***"
	}
	return string(local[:1]) + "***@" + domain
}

// IsWorkBuddyUID reports whether value has the canonical 36-character UUID
// shape (8-4-4-4-12 hex with hyphens) used by WorkBuddy profile uid values.
func IsWorkBuddyUID(value string) bool {
	v := strings.TrimSpace(value)
	if len(v) != 36 {
		return false
	}
	for i := 0; i < len(v); i++ {
		ch := v[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if ch != '-' {
				return false
			}
			continue
		}
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') && (ch < 'A' || ch > 'F') {
			return false
		}
	}
	return true
}

// NormalizeEnterpriseID trims the value and maps the upstream "personal"
// sentinel to an empty enterprise id.
func NormalizeEnterpriseID(value string) string {
	v := strings.TrimSpace(value)
	if strings.EqualFold(v, "personal") {
		return ""
	}
	return v
}

func asText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		// Maps, slices and null are not scalar values and must not stringify.
		return ""
	}
}

func asBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case json.Number:
		if i, err := strconv.ParseInt(x.String(), 10, 64); err == nil {
			return i != 0, true
		}
		if f, err := strconv.ParseFloat(x.String(), 64); err == nil {
			return f != 0, true
		}
	case float64:
		return x != 0, true
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		if s == "" {
			return false, false
		}
		switch s {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off":
			return false, true
		}
	}
	return false, false
}

func intValue(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		if i, err := strconv.ParseInt(x.String(), 10, 64); err == nil {
			return i, true
		}
		if f, err := strconv.ParseFloat(x.String(), 64); err == nil {
			return int64(f), true
		}
	case float64:
		return int64(x), true
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return i, true
		}
	}
	return 0, false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
