package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

type profileRoundTrip func(*http.Request) (*http.Response, error)

func (f profileRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func profileResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func doProfileReq(t *testing.T, srv *Server, method, path, body string, auth bool, origin string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "http://127.0.0.1:32126"+path, nil)
	} else {
		req = httptest.NewRequest(method, "http://127.0.0.1:32126"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Host = "127.0.0.1:32126"
	if auth {
		req.SetBasicAuth("admin", "admin-pass")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	return rec
}

func decodeProfileJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON response (%d): %s", rec.Code, rec.Body.String())
	}
	return out
}

func seedProfileServerAccount(t *testing.T, srv *Server) accounts.Account {
	t.Helper()
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "custom", Site: "global", BearerToken: "tok-admin-secret",
		AuthStatus: accounts.AuthStatus{UserID: "u-1"},
	}))
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	return acc
}

const profileSuccessBody = `{"code":0,"msg":"ok","data":{"accounts":[{"uid":"u-1","nickname":"管理员","avatarUrl":"https://cdn.example/avatar.png?token=SIGNED-AVATAR-TOKEN#frag","type":"enterprise","accountType":"enterprise","enterpriseId":"ent-1","enterprise":{"name":"企业一"},"departmentFullName":"研发部","oneidAccountId":"oid-secret","uniqueUserId":"uniq-secret","idp":"wecom","sso":{"domain":"sso.example.com"},"uin":99887766,"isCreator":true,"isAdmin":true,"pluginEnabled":true,"loginMethod":"wechat","wecomStatus":1,"areaInfoComplete":true,"isCurrentOneIdPersonal":true,"isFirstLogin":false,"phoneNumber":"13800130000","email":"alice@example.com","wechatOpenId":"wx-secret","mpOpenId":"mp-secret"}]}}`

func TestAdminProfileGetCachedNeverCallsUpstream(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	upstreamCalls := 0
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		upstreamCalls++
		return profileResponse(200, profileSuccessBody), nil
	})}
	rec := doProfileReq(t, srv, http.MethodGet, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile", "", false, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if upstreamCalls != 0 {
		t.Fatalf("GET profile called upstream %d times", upstreamCalls)
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != true || body["accountId"] != acc.ID {
		t.Fatalf("body=%v", body)
	}
	if v, ok := body["profile"]; !ok || v != nil {
		t.Fatalf("profile should be null when not cached, got %v (present=%v)", v, ok)
	}
}

func TestAdminProfileRefreshSuccessPersistsAndSanitizes(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	var got *http.Request
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		got = r.Clone(r.Context())
		return profileResponse(200, profileSuccessBody), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got == nil || got.URL.Path != "/v2/plugin/accounts" || got.URL.Host != "www.codebuddy.ai" {
		t.Fatalf("upstream request = %v", got)
	}
	if got.Header.Get("Authorization") != "Bearer tok-admin-secret" || got.Header.Get("X-Product") != "SaaS" || got.Header.Get("X-Requested-With") != "XMLHttpRequest" {
		t.Fatalf("upstream headers = %v", got.Header)
	}
	if got.Header.Get("X-User-Id") != "u-1" || got.Header.Get("X-Domain") != "www.codebuddy.ai" || got.Header.Get("X-Request-ID") == "" {
		t.Fatalf("upstream identity headers = %v", got.Header)
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != true {
		t.Fatalf("body=%v", body)
	}
	prof, ok := body["profile"].(map[string]any)
	if !ok {
		t.Fatalf("profile missing: %v", body)
	}
	if prof["uid"] != "u-1" || prof["nickname"] != "管理员" || prof["phoneMasked"] != "138****0000" || prof["emailMasked"] != "a***@example.com" || prof["hasWechat"] != true || prof["hasMP"] != true || prof["hasOneID"] != true || prof["hasSSO"] != true || prof["hasIDP"] != true || prof["isEnterprise"] != true || prof["hasAvatar"] != true {
		t.Fatalf("profile=%v", prof)
	}
	if _, exists := prof["avatarUrl"]; exists {
		t.Fatalf("profile must not expose avatarUrl: %v", prof)
	}
	respText := rec.Body.String()
	for _, secret := range []string{"tok-admin-secret", "13800130000", "alice@example.com", "oid-secret", "uniq-secret", "wx-secret", "mp-secret", "99887766", "uinMasked", "SIGNED-AVATAR-TOKEN"} {
		if strings.Contains(respText, secret) {
			t.Fatalf("response leaked %q: %s", secret, respText)
		}
	}
	for _, key := range []string{"\"uin\"", "\"phoneNumber\"", "\"email\"", "\"wechatOpenId\"", "\"mpOpenId\"", "\"oneidAccountId\"", "\"uniqueUserId\""} {
		if strings.Contains(respText, key) {
			t.Fatalf("response contains forbidden key %s", key)
		}
	}

	// Upstream call count should stay unchanged on cached GET.
	calls := 0
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		return profileResponse(500, `{}`), nil
	})}
	getRec := doProfileReq(t, srv, http.MethodGet, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile", "", false, "")
	if getRec.Code != http.StatusOK || calls != 0 {
		t.Fatalf("cached GET status=%d calls=%d body=%s", getRec.Code, calls, getRec.Body.String())
	}
	if !strings.Contains(getRec.Body.String(), "138****0000") || strings.Contains(getRec.Body.String(), "13800130000") {
		t.Fatalf("cached GET profile=%s", getRec.Body.String())
	}

	// Persisted accounts.json contains only sanitized fields in profile.
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(srv.Svc.Pool.Path()), "accounts.json"))
	if err != nil {
		raw, err = os.ReadFile(srv.Svc.Pool.Path())
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, secret := range []string{"13800130000", "alice@example.com", "oid-secret", "uniq-secret", "wx-secret", "mp-secret", "99887766", "uinMasked", "SIGNED-AVATAR-TOKEN"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("accounts.json leaked %q", secret)
		}
	}
	if !strings.Contains(string(raw), `"profile"`) || !strings.Contains(string(raw), "138****0000") {
		t.Fatalf("accounts.json missing sanitized profile: %s", raw)
	}
}

func TestAdminProfileRefreshUpstreamErrorReturnsCachedAndExplicitError(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, profileSuccessBody), nil
	})}
	if rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, ""); rec.Code != http.StatusOK {
		t.Fatalf("seed refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(500, `{"secret":"SECRET-UPSTREAM-BODY","phoneNumber":"13800130000"}`), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != false || body["code"] != profile.CodeUpstreamHTTP || body["warning"] == nil {
		t.Fatalf("body=%v", body)
	}
	if body["upstreamStatus"] != float64(500) {
		t.Fatalf("upstreamStatus=%v", body["upstreamStatus"])
	}
	prof, ok := body["profile"].(map[string]any)
	if !ok || prof["uid"] != "u-1" || prof["nickname"] != "管理员" {
		t.Fatalf("cached profile missing: %v", body["profile"])
	}
	respText := rec.Body.String()
	for _, forbidden := range []string{"SECRET-UPSTREAM-BODY", "13800130000", "tok-admin-secret"} {
		if strings.Contains(respText, forbidden) {
			t.Fatalf("error response leaked %q: %s", forbidden, respText)
		}
	}
}

func TestAdminProfileRefreshIdentityMismatchDoesNotOverwrite(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, profileSuccessBody), nil
	})}
	if rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, ""); rec.Code != http.StatusOK {
		t.Fatalf("seed refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, `{"code":0,"data":{"accounts":[{"uid":"u-other","nickname":"evil","phoneNumber":"13900001111"}]}}`), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != false || body["code"] != profile.CodeIdentityMismatch {
		t.Fatalf("body=%v", body)
	}
	if fields, ok := body["fields"].([]any); !ok || len(fields) != 1 || fields[0] != "identity" {
		t.Fatalf("uid mismatch should report generic identity field without a fetched profile: %v", body["fields"])
	}
	prof, ok := body["profile"].(map[string]any)
	if !ok || prof["uid"] != "u-1" || prof["nickname"] != "管理员" {
		t.Fatalf("cached profile should remain: %v", body["profile"])
	}
	if strings.Contains(rec.Body.String(), "evil") || strings.Contains(rec.Body.String(), "13900001111") {
		t.Fatalf("mismatch response leaked upstream: %s", rec.Body.String())
	}
	store, err := srv.Svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if store.Accounts[0].AuthStatus.UserID != "u-1" || store.Accounts[0].Profile == nil || store.Accounts[0].Profile.UID != "u-1" || store.Accounts[0].Profile.Nickname != "管理员" {
		t.Fatalf("account overwritten: %+v", store.Accounts[0])
	}
}

func TestAdminProfileRefreshMalformedResponse(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, "not-json"), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != false || body["code"] != profile.CodeInvalidResponse {
		t.Fatalf("body=%v", body)
	}
	if v, ok := body["profile"]; !ok || v != nil {
		t.Fatalf("profile should be null for never-cached account: %v", v)
	}
}

func TestAdminProfileRefreshNotFound(t *testing.T) {
	srv := testServer(t, false, "", "")
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/missing/profile/refresh", "", false, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doProfileReq(t, srv, http.MethodGet, "/direct-admin/api/codebuddy/accounts/missing/profile", "", false, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET missing status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminProfileRefreshAcceptsLegacyEmailAndPhoneAccountIDs(t *testing.T) {
	for _, legacy := range []string{"user@example.com", "13800130000"} {
		t.Run(legacy, func(t *testing.T) {
			srv := testServer(t, false, "", "")
			acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
				Label: "custom-label", Site: "global", BearerToken: "tok-legacy-profile",
				AuthStatus: accounts.AuthStatus{UserID: legacy, UserName: "legacy-username"},
			}))
			if err != nil {
				t.Fatal(err)
			}
			uid := "11111111-2222-3333-4444-555555555555"
			srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
				return profileResponse(200, `{"code":0,"data":{"accounts":[{"uid":"`+uid+`","nickname":"UUID 用户","type":"personal"}]}}`), nil
			})}
			rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			body := decodeProfileJSON(t, rec)
			prof, ok := body["profile"].(map[string]any)
			if !ok || prof["uid"] != uid || prof["nickname"] != "UUID 用户" {
				t.Fatalf("profile=%v", body["profile"])
			}
			store, err := srv.Svc.Pool.Read()
			if err != nil {
				t.Fatal(err)
			}
			if store.Accounts[0].AuthStatus.UserID != legacy || store.Accounts[0].AuthStatus.UserName != "legacy-username" || store.Accounts[0].Label != "custom-label" || store.Accounts[0].Profile == nil || store.Accounts[0].Profile.UID != uid {
				t.Fatalf("legacy identity overwritten: %+v", store.Accounts[0])
			}
		})
	}
}

func TestAdminProfileRefreshUnknownErrorUsesFixedMessage(t *testing.T) {
	var s Server
	rec := httptest.NewRecorder()
	s.writeProfileRefreshError(rec, accounts.Account{ID: "acct-1"}, errors.New("secret internal path /tmp/secret-token"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["error"] != "WorkBuddy profile refresh failed" {
		t.Fatalf("error=%v", body["error"])
	}
	if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "/tmp/") {
		t.Fatalf("unknown error leaked: %s", rec.Body.String())
	}
}

func TestWriteProfileRefreshErrorIdentityMismatchUsesGenericIdentityMessage(t *testing.T) {
	var s Server
	rec := httptest.NewRecorder()
	err := errors.Join(accounts.ErrProfileIdentityMismatch, errors.New("uid detail"))
	s.writeProfileRefreshError(rec, accounts.Account{ID: "acct-1"}, err)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["code"] != profile.CodeIdentityMismatch {
		t.Fatalf("code=%v", body["code"])
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, "identity") || strings.Contains(strings.ToLower(msg), "uid") {
		t.Fatalf("error message should be generic identity: %q", msg)
	}
}
func TestAdminProfileAuthAndCSRF(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	acc := seedProfileServerAccount(t, srv)
	upstreamCalls := 0
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		upstreamCalls++
		return profileResponse(200, profileSuccessBody), nil
	})}
	getPath := "/direct-admin/api/codebuddy/accounts/" + acc.ID + "/profile"
	postPath := getPath + "/refresh"

	if rec := doProfileReq(t, srv, http.MethodGet, getPath, "", false, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doProfileReq(t, srv, http.MethodPost, postPath, "", false, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	if upstreamCalls != 0 {
		t.Fatalf("unauthorized requests reached upstream: %d", upstreamCalls)
	}
	if rec := doProfileReq(t, srv, http.MethodPost, postPath, "", true, "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	if upstreamCalls != 0 {
		t.Fatalf("cross-origin POST reached upstream: %d", upstreamCalls)
	}
	if rec := doProfileReq(t, srv, http.MethodGet, getPath, "", true, ""); rec.Code != http.StatusOK {
		t.Fatalf("auth GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doProfileReq(t, srv, http.MethodPost, postPath, "", true, ""); rec.Code != http.StatusOK {
		t.Fatalf("auth POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	if upstreamCalls != 1 {
		t.Fatalf("upstream calls = %d want 1", upstreamCalls)
	}
}

func TestAdminProfileRefreshCNEndpointAndMultiIdentity(t *testing.T) {
	srv := testServerCfg(t, config.Config{Site: "domestic", Product: "workbuddy"})
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "cn", Site: "domestic", BearerToken: "tok-cn",
		AuthStatus: accounts.AuthStatus{UserID: "u-cn"}, EnterpriseID: "ent-cn",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	var mu sync.Mutex
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Host != "www.workbuddy.cn" || r.Header.Get("X-Enterprise-Id") != "ent-cn" || r.Header.Get("X-Tenant-Id") != "ent-cn" || r.Header.Get("X-Domain") != "www.workbuddy.cn" {
			t.Errorf("CN request host=%s headers=%v", r.URL.Host, r.Header)
		}
		return profileResponse(200, `{"code":0,"data":{"accounts":[{"uid":"u-cn","nickname":"国内","avatarUrl":"https://cdn.example/cn.png?token=CN-AVATAR-TOKEN","enterpriseId":"ent-cn","enterprise":{"name":"国内企业"},"type":"enterprise","phoneNumber":"13800130000"},{"uid":"u-cn","nickname":"国内个人","enterpriseId":"personal","type":"personal","lastLogin":5}]}}`), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(paths) != 1 || paths[0] != "/v2/plugin/accounts" {
		t.Fatalf("CN paths = %v", paths)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	cnProf := body["profile"].(map[string]any)
	if cnProf["uid"] != "u-cn" || cnProf["nickname"] != "国内" || cnProf["enterpriseName"] != "国内企业" || cnProf["hasAvatar"] != true || cnProf["current"] != true {
		t.Fatalf("body=%v", body)
	}
	cnIDs, ok := cnProf["identities"].([]any)
	if !ok || len(cnIDs) != 2 {
		t.Fatalf("CN identities = %v", cnProf["identities"])
	}
	currentCount := 0
	for _, raw := range cnIDs {
		item := raw.(map[string]any)
		if item["current"] == true {
			currentCount++
			if item["enterpriseId"] != "ent-cn" {
				t.Fatalf("selected identity current wrong: %v", item)
			}
		}
	}
	if currentCount != 1 {
		t.Fatalf("CN identities/current count=%d ids=%v", currentCount, cnIDs)
	}
	if strings.Contains(rec.Body.String(), "13800130000") || strings.Contains(rec.Body.String(), "CN-AVATAR-TOKEN") {
		t.Fatalf("CN response leaked sensitive field: %s", rec.Body.String())
	}
	// Account list summary exposes profile metadata for the UI.
	listRec := doProfileReq(t, srv, http.MethodGet, "/direct-admin/api/codebuddy/accounts", "", false, "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status=%d", listRec.Code)
	}
	listText := listRec.Body.String()
	for _, want := range []string{"profileFetchedAt", "accountType", "enterpriseName", "hasAvatar", "identityDrift", "identityVerifiedAt"} {
		if !strings.Contains(listText, want) {
			t.Errorf("accounts summary missing %s: %s", want, listText)
		}
	}
}

func TestAdminProfileRefreshSameUIDIdentityDriftReturns409(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, profileSuccessBody), nil
	})}
	if rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, ""); rec.Code != http.StatusOK {
		t.Fatalf("seed refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	driftBody := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":"evil-nick","type":"personal","accountType":"personal","enterpriseId":"ent-2","enterprise":{"name":"新企业"},"departmentFullName":"新部门","idp":"okta","phoneNumber":"13900001111"}]}}`
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		return profileResponse(200, driftBody), nil
	})}
	rec := doProfileReq(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/accounts/"+acc.ID+"/profile/refresh", "", false, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	if body["ok"] != false || body["code"] != profile.CodeIdentityMismatch {
		t.Fatalf("body=%v", body)
	}
	gotFields := map[string]bool{}
	if raw, ok := body["fields"].([]any); ok {
		for _, f := range raw {
			if s, ok := f.(string); ok {
				gotFields[s] = true
			}
		}
	}
	for _, want := range []string{"type", "enterpriseId", "departmentFullName", "idp"} {
		if !gotFields[want] {
			t.Fatalf("fields=%v missing %s", body["fields"], want)
		}
	}
	sum, ok := body["account"].(map[string]any)
	if !ok || sum["id"] != acc.ID || sum["identityDrift"] != true {
		t.Fatalf("account summary missing drift marker: %v", body["account"])
	}
	for _, forbidden := range []string{"evil-nick", "13900001111", "新部门", "okta", "ent-2"} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatalf("drift response leaked %q: %s", forbidden, rec.Body.String())
		}
	}
	store, err := srv.Svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	got := store.Accounts[0]
	if got.Profile == nil || got.Profile.Nickname != "管理员" || got.Profile.Type != "enterprise" || got.Profile.EnterpriseID != "ent-1" || got.Profile.DepartmentFullName != "研发部" || got.Profile.IDP != "wecom" || got.Profile.FetchedAt == 0 {
		t.Fatalf("drift overwrote cached profile: %+v", got.Profile)
	}
	if got.EnterpriseID != "ent-1" || got.TenantID != "ent-1" || got.EnterpriseID != got.Profile.EnterpriseID {
		t.Fatalf("account/profile enterprise diverged: account=%q tenant=%q profile=%q", got.EnterpriseID, got.TenantID, got.Profile.EnterpriseID)
	}
	if got.IdentityGuard.DriftAt == 0 || len(got.IdentityGuard.DriftFields) != 4 {
		t.Fatalf("guard=%+v", got.IdentityGuard)
	}
}

func TestAdminProfileRefreshSecondRefreshAppliesBoolFlipAndUnbind(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc := seedProfileServerAccount(t, srv)
	first := profileSuccessBody
	second := `{"code":0,"msg":"ok","data":{"accounts":[{"uid":"u-1","nickname":"管理员","avatarUrl":"","type":"enterprise","accountType":"enterprise","enterpriseId":"ent-1","enterprise":{"name":"企业一"},"departmentFullName":"研发部","oneidAccountId":"","idp":"","ssoDomain":"","isCreator":true,"isAdmin":false,"pluginEnabled":false,"loginMethod":"wechat","wecomStatus":1,"areaInfoComplete":true,"isCurrentOneIdPersonal":true,"isFirstLogin":false,"wechatOpenId":"","mpOpenId":""}]}}`
	calls := 0
	srv.Svc.Provider.HTTP = &http.Client{Transport: profileRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return profileResponse(200, first), nil
		}
		return profileResponse(200, second), nil
	})}
	path := "/direct-admin/api/codebuddy/accounts/" + acc.ID + "/profile/refresh"
	if rec := doProfileReq(t, srv, http.MethodPost, path, "", false, ""); rec.Code != http.StatusOK {
		t.Fatalf("first refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec := doProfileReq(t, srv, http.MethodPost, path, "", false, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeProfileJSON(t, rec)
	prof, ok := body["profile"].(map[string]any)
	if !ok {
		t.Fatalf("profile missing: %v", body)
	}
	if prof["isAdmin"] != false || prof["hasIDP"] != false || prof["hasSSO"] != false || prof["hasAvatar"] != false || prof["hasWechat"] != false || prof["hasMP"] != false || prof["hasOneID"] != false {
		t.Fatalf("second refresh did not apply bool flip/explicit unbind: %v", prof)
	}
	if s, _ := prof["idp"].(string); s != "" {
		t.Fatalf("second refresh kept idp: %v", prof)
	}
	if s, _ := prof["ssoDomain"].(string); s != "" {
		t.Fatalf("second refresh kept ssoDomain: %v", prof)
	}
	store, err := srv.Svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if store.Accounts[0].Profile == nil || store.Accounts[0].Profile.IsAdmin || store.Accounts[0].Profile.IDP != "" || store.Accounts[0].Profile.HasWechat || store.Accounts[0].Profile.HasMP || store.Accounts[0].Profile.HasOneID || store.Accounts[0].Profile.HasAvatar {
		t.Fatalf("stored profile retained old presence: %+v", store.Accounts[0].Profile)
	}
	raw, err := os.ReadFile(srv.Svc.Pool.Path())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"idp":"wecom"`) || strings.Contains(string(raw), `"isAdmin":true`) {
		t.Fatalf("persisted file retained old presence: %s", raw)
	}
}
