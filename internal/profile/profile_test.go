package profile

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func testClient(fn roundTripFunc) *http.Client { return &http.Client{Transport: fn} }

func TestFetchCNPrimaryAccountsMultiIdentityHeadersMaskingAndSanitization(t *testing.T) {
	var got *http.Request
	client := testClient(func(r *http.Request) (*http.Response, error) {
		got = r.Clone(context.Background())
		body := `{
			"code":0,"msg":"ok",
			"data":{"accounts":[
				{
					"uid":"u-1","nickname":"小明","avatarUrl":"https://cdn.example/a.png?token=SIGNED-SECRET#frag",
					"uin":987654321,"type":"enterprise","accountType":"enterprise",
					"enterpriseId":1234567890123456789,"enterprise":{"name":"腾讯"},
					"departmentFullName":"研发部 / 安全","oneidAccountId":"oid-secret",
					"idp":"wecom","sso":{"domain":"sso.example.com"},
					"uniqueUserId":"uniq-secret","isCreator":true,"isAdmin":false,
					"pluginEnabled":1,"deployStatus":2,"areaInfoComplete":"true",
					"isCurrentOneIdEnterprise":false,"isCurrentOneIdPersonal":true,
					"isFirstLogin":false,"lastLogin":1730000000000,"logOutEnable":true,
					"loginMethod":"wechat","wecomStatus":1,
					"phoneNumber":"13800130000","email":"alice@example.com",
					"wechatOpenId":"wx-secret","mpOpenId":"mp-secret"
				},
				{
					"uid":"u-1","nickname":"个人身份","enterpriseId":"personal","type":"personal",
					"lastLogin":100,"phoneNumber":"13900001111","email":"second@example.com"
				}
			]}
		}`
		return response(http.StatusOK, body), nil
	})
	p, err := Fetch(context.Background(), FetchRequest{
		Site: "domestic", BaseURL: "https://www.codebuddy.cn",
		BearerToken: "tok-secret-123", UserID: "u-1",
		EnterpriseID: "1234567890123456789", DepartmentFullName: "研发部 / 安全",
		HTTPClient: client,
		Now:        func() time.Time { return time.UnixMilli(1700000000000) },
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got == nil {
		t.Fatal("no request captured")
	}
	if got.Method != http.MethodGet || got.URL.Scheme != "https" || got.URL.Host != "www.codebuddy.cn" || got.URL.Path != "/v2/plugin/accounts" {
		t.Fatalf("request = %s %s", got.Method, got.URL.String())
	}
	if got.URL.Query().Encode() != "" {
		t.Fatalf("unexpected query: %s", got.URL.RawQuery)
	}
	headers := map[string]string{
		"Authorization":     "Bearer tok-secret-123",
		"Accept":            "application/json, text/plain, */*",
		"X-Requested-With":  "XMLHttpRequest",
		"X-Product":         "SaaS",
		"X-User-Id":         "u-1",
		"X-Domain":          "www.codebuddy.cn",
		"X-Enterprise-Id":   "1234567890123456789",
		"X-Tenant-Id":       "1234567890123456789",
		"X-Department-Info": "研发部 / 安全",
	}
	for name, want := range headers {
		if v := got.Header.Get(name); v != want {
			t.Errorf("header %s = %q want %q", name, v, want)
		}
	}
	if id := got.Header.Get("X-Request-ID"); len(id) != 32 {
		t.Errorf("X-Request-ID = %q want 32 hex chars", id)
	}
	if ua := got.Header.Get("User-Agent"); !strings.Contains(ua, "WorkBuddy/") {
		t.Errorf("User-Agent = %q", ua)
	}
	if got.Header.Get("Content-Type") != "" {
		t.Errorf("GET should not set Content-Type, got %q", got.Header.Get("Content-Type"))
	}
	if p.FetchedAt != 1700000000000 {
		t.Errorf("FetchedAt = %d", p.FetchedAt)
	}
	if p.UID != "u-1" || p.Nickname != "小明" || !p.HasAvatar {
		t.Errorf("identity = %+v", p.Identity)
	}
	if strings.Contains(p.Identities[0].Nickname, "SIGNED-SECRET") || strings.Contains(mustJSON(t, p), "SIGNED-SECRET") || strings.Contains(mustJSON(t, p), "avatarUrl") {
		t.Errorf("profile leaked avatar url: %s", mustJSON(t, p))
	}
	if p.EnterpriseID != "1234567890123456789" || p.EnterpriseName != "腾讯" || !p.IsEnterprise {
		t.Errorf("enterprise fields = id:%q name:%q isEnt:%v", p.EnterpriseID, p.EnterpriseName, p.IsEnterprise)
	}
	if p.Type != "enterprise" || p.AccountType != "enterprise" {
		t.Errorf("type = %q accountType = %q", p.Type, p.AccountType)
	}
	if p.DepartmentFullName != "研发部 / 安全" || p.IDP != "wecom" || p.SSODomain != "sso.example.com" {
		t.Errorf("org fields = %+v", p.Identity)
	}
	if !p.IsCreator || p.IsAdmin || !p.PluginEnabled || !p.AreaInfoComplete || p.IsCurrentOneIDEnterprise || !p.IsCurrentOneIDPersonal || p.IsFirstLogin || !p.LogOutEnable {
		t.Errorf("bool fields wrong: %+v", p.Identity)
	}
	if p.DeployStatus != "2" || p.LastLogin != "1730000000000" || p.LoginMethod != "wechat" || p.WecomStatus != "linked" {
		t.Errorf("misc fields = %q %q %q %q", p.DeployStatus, p.LastLogin, p.LoginMethod, p.WecomStatus)
	}
	if p.PhoneMasked != "138****0000" || p.EmailMasked != "a***@example.com" {
		t.Errorf("masking = phone:%q email:%q", p.PhoneMasked, p.EmailMasked)
	}
	if !p.HasWechat || !p.HasMP || !p.HasOneID || !p.HasSSO || !p.HasIDP {
		t.Errorf("presence flags = %+v", p.Identity)
	}
	if len(p.Identities) != 2 || p.Identities[0].UID != "u-1" || len(p.Accounts) != 2 {
		t.Errorf("identities = %+v accounts=%+v", p.Identities, p.Accounts)
	}
	if p.Identities[1].EnterpriseID != "" || p.Identities[1].Nickname != "个人身份" || p.Identities[1].PhoneMasked != "139****1111" || p.Identities[1].EmailMasked != "s***@example.com" {
		t.Errorf("second identity = %+v", p.Identities[1])
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"tok-secret-123", "987654321", "13800130000", "alice@example.com", "wx-secret", "mp-secret", "oid-secret", "uniq-secret", "SIGNED-SECRET", "13900001111", "second@example.com"} {
		if strings.Contains(text, secret) {
			t.Errorf("marshaled profile leaked %q: %s", secret, text)
		}
	}
	for _, key := range []string{"\"uin\"", "\"uinMasked\"", "\"phoneNumber\"", "\"email\"", "\"wechatOpenId\"", "\"mpOpenId\"", "\"oneidAccountId\"", "\"uniqueUserId\""} {
		if strings.Contains(text, key) {
			t.Errorf("marshaled profile contains forbidden key %s: %s", key, text)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["current"] != true {
		t.Errorf("top-level current = %v want true", decoded["current"])
	}
	idsJSON := decoded["identities"].([]any)
	if idsJSON[0].(map[string]any)["current"] != true || idsJSON[1].(map[string]any)["current"] != false {
		t.Errorf("identities current flags = %v", idsJSON)
	}
}

func TestFetchGLMultiIdentityMatchingSortingAndSkipping(t *testing.T) {
	var got *http.Request
	client := testClient(func(r *http.Request) (*http.Response, error) {
		got = r.Clone(context.Background())
		body := `{
			"code":0,"msg":"ok",
			"data":{"accounts":[
				{"uid":"","nickname":"empty"},
				{"uid":"u-\u0001bad","nickname":"control"},
				{"uid":"u-ent","enterpriseId":"","type":"ultimate","isCurrentOneIdEnterprise":true,"nickname":"bad-ultimate"},
				{"uid":"u-other","enterpriseId":"ent-x","type":"enterprise","nickname":"other"},
				{"uid":"u-ent","enterpriseId":222,"type":"enterprise","nickname":"企业用户","lastLogin":500,"phoneNumber":"13912345678","email":"bob@corp.com"},
				{"uid":"u-ent","enterpriseId":"personal","type":"personal","nickname":"个人用户","isCurrentOneIdPersonal":true,"lastLogin":100},
				{"uid":"u-ent","enterpriseId":"ent-2","type":"enterprise","nickname":"匹配企业","enterprise":{"name":"企业二"},"oneidAccountId":"oid-ent","departmentFullName":"企业部","idp":"sso-idp"}
			]}}`
		return response(http.StatusOK, body), nil
	})
	prior := &Profile{FetchedAt: 1, Identity: Identity{UID: "u-ent", EnterpriseID: "ent-2", AccountType: "enterprise", Type: "enterprise"}}
	p, err := Fetch(context.Background(), FetchRequest{
		Site: "global", BaseURL: "https://www.codebuddy.ai", BearerToken: "tok-gl",
		UserID: "u-ent", EnterpriseID: "ent-2", HTTPClient: client, Prior: prior,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got.URL.Host != "www.codebuddy.ai" || got.URL.Path != "/v2/plugin/accounts" {
		t.Fatalf("GL request = %s", got.URL.String())
	}
	if got.Header.Get("X-Domain") != "www.codebuddy.ai" || got.Header.Get("Authorization") != "Bearer tok-gl" {
		t.Fatalf("headers = domain:%q auth:%q", got.Header.Get("X-Domain"), got.Header.Get("Authorization"))
	}
	if got.Header.Get("X-Enterprise-Id") != "ent-2" || got.Header.Get("X-Tenant-Id") != "ent-2" {
		t.Fatalf("enterprise headers = %q/%q", got.Header.Get("X-Enterprise-Id"), got.Header.Get("X-Tenant-Id"))
	}
	if p.UID != "u-ent" || p.Nickname != "匹配企业" || p.EnterpriseID != "ent-2" || p.EnterpriseName != "企业二" || !p.IsEnterprise {
		t.Fatalf("matched identity = %+v", p.Identity)
	}
	if !p.HasOneID || p.DepartmentFullName != "企业部" || p.IDP != "sso-idp" || !p.HasIDP {
		t.Fatalf("matched fields = %+v", p.Identity)
	}
	if len(p.Identities) != 3 {
		t.Fatalf("identities len=%d: %+v", len(p.Identities), p.Identities)
	}
	order := []string{p.Identities[0].UID + ":" + p.Identities[0].EnterpriseID + ":" + p.Identities[0].Nickname,
		p.Identities[1].UID + ":" + p.Identities[1].EnterpriseID,
		p.Identities[2].UID + ":" + p.Identities[2].EnterpriseID}
	want := []string{"u-ent::个人用户", "u-ent:222", "u-ent:ent-2"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("identities order = %v want %v", order, want)
		}
	}
	if p.Identities[0].EnterpriseID != "" || p.Identities[0].IsEnterprise || !p.Identities[0].IsCurrentOneIDPersonal {
		t.Errorf("personal row = %+v", p.Identities[0])
	}
	if p.Identities[1].EnterpriseID != "222" || p.Identities[1].PhoneMasked != "139****5678" || p.Identities[1].EmailMasked != "b***@corp.com" {
		t.Errorf("enterprise row = %+v", p.Identities[1])
	}
	if !p.Current || !p.Identities[2].Current || p.Identities[0].Current || p.Identities[1].Current {
		t.Errorf("current flags top=%v ids=%v/%v/%v", p.Current, p.Identities[0].Current, p.Identities[1].Current, p.Identities[2].Current)
	}
}

func TestParseFlatAndMergeKeepsUnknownFields(t *testing.T) {
	body1 := `{"uid":"u-1","nickname":"旧昵称","email":"old@example.com","phoneNumber":"13800130000","idp":"wecom","oneidAccountId":"oid1","departmentFullName":"老部门","avatarUrl":"https://cdn/a.png","isAdmin":true}`
	first, err := Parse([]byte(body1), FetchRequest{UserID: "u-1", Now: func() time.Time { return time.UnixMilli(10) }}, false)
	if err != nil {
		t.Fatalf("Parse first: %v", err)
	}
	if first.Nickname != "旧昵称" || first.EmailMasked != "o***@example.com" || first.PhoneMasked != "138****0000" || !first.HasIDP || !first.HasOneID || !first.IsAdmin {
		t.Fatalf("first = %+v", first.Identity)
	}
	body2 := `{"uid":"u-1","nickname":"","email":null,"phoneNumber":"","idp":null,"oneidAccountId":null,"departmentFullName":"","avatarUrl":"javascript:alert(1)","isAdmin":false,"isCreator":true}`
	second, err := Parse([]byte(body2), FetchRequest{UserID: "u-1", Prior: &first, Now: func() time.Time { return time.UnixMilli(20) }}, false)
	if err != nil {
		t.Fatalf("Parse second: %v", err)
	}
	if second.Nickname != "旧昵称" || second.EmailMasked != "o***@example.com" || second.PhoneMasked != "138****0000" {
		t.Errorf("empty/null overwrote old fields: %+v", second.Identity)
	}
	if second.IDP != "wecom" || !second.HasIDP || !second.HasOneID || second.DepartmentFullName != "老部门" || !second.HasAvatar {
		t.Errorf("unknown fields overwrote old: %+v", second.Identity)
	}
	if second.IsAdmin || !second.IsCreator {
		t.Errorf("explicit bool update failed: admin=%v creator=%v", second.IsAdmin, second.IsCreator)
	}
	if second.FetchedAt != 20 {
		t.Errorf("FetchedAt = %d", second.FetchedAt)
	}
}

func TestParseMatchByLastLoginPersonalEdition(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[
		{"uid":"u-p","enterpriseId":"ent-a","type":"enterprise","lastLogin":900,"nickname":"ent"},
		{"uid":"u-p","enterpriseId":"","type":"personal","lastLogin":700,"nickname":"personal-login"},
		{"uid":"u-p","enterpriseId":"","type":"personal","lastLogin":0,"nickname":"personal-zero"}
	]}}`
	prior := &Profile{Identity: Identity{UID: "u-p", AccountType: "personal", Type: "personal"}}
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-p", Prior: prior}, false)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p.Nickname != "personal-login" || p.EnterpriseID != "" {
		t.Fatalf("matched = %+v", p.Identity)
	}
}

func TestParseErrorsAndNoSensitiveLeakInErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"malformed", `not-json`, CodeInvalidResponse},
		{"envelope-code", `{"code":12151,"msg":"secret-msg-body","data":null}`, CodeUpstreamError},
		{"no-identities", `{"code":0,"data":{"accounts":[]}}`, CodeProfileEmpty},
		{"data-null", `{"code":0,"data":null}`, CodeProfileEmpty},
		{"all-skipped", `{"code":0,"data":{"accounts":[{"uid":""},{"uid":"u-1","enterpriseId":"","type":"enterprise"}]}}`, CodeProfileEmpty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.body), FetchRequest{UserID: "u-1"}, false)
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != tc.want {
				t.Fatalf("err = %v want code %s", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret-msg-body") || strings.Contains(err.Error(), "tok-") {
				t.Fatalf("error leaked body/token: %v", err)
			}
		})
	}
	_, err := Parse([]byte(`{"uid":"11111111-2222-3333-4444-555555555555","phoneNumber":"13800130000","email":"a@b.com"}`), FetchRequest{UserID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}, false)
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeIdentityMismatch {
		t.Fatalf("mismatch err = %v", err)
	}
	if strings.Contains(err.Error(), "13800130000") || strings.Contains(err.Error(), "a@b.com") || strings.Contains(err.Error(), "11111111-2222") {
		t.Fatalf("mismatch error leaked pii/uid: %v", err)
	}
}

func TestFetchHTTPErrorAndCNFallback(t *testing.T) {
	client := testClient(func(r *http.Request) (*http.Response, error) {
		return response(http.StatusInternalServerError, `{"secret":"SECRET-BODY","phoneNumber":"13800130000"}`), nil
	})
	_, err := Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok-http", HTTPClient: client})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeUpstreamHTTP || pe.HTTPStatus != http.StatusInternalServerError {
		t.Fatalf("HTTP error = %v", err)
	}
	if strings.Contains(err.Error(), "SECRET-BODY") || strings.Contains(err.Error(), "tok-http") {
		t.Fatalf("HTTP error leaked body/token: %v", err)
	}

	var pathsMu sync.Mutex
	var paths []string
	client2 := testClient(func(r *http.Request) (*http.Response, error) {
		pathsMu.Lock()
		paths = append(paths, r.URL.Path)
		pathsMu.Unlock()
		if r.URL.Path == "/v2/plugin/accounts" {
			return response(http.StatusNotFound, `{"code":404}`), nil
		}
		return response(http.StatusOK, `{"code":0,"data":{"uid":"u-fb","nickname":"fallback"}}`), nil
	})
	p, err := Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-fb", HTTPClient: client2})
	if err != nil {
		t.Fatalf("fallback Fetch: %v", err)
	}
	if p.UID != "u-fb" || p.Nickname != "fallback" {
		t.Fatalf("fallback profile = %+v", p.Identity)
	}
	if len(paths) != 2 || paths[0] != "/v2/plugin/accounts" || paths[1] != "/v2/plugin/account" {
		t.Fatalf("fallback paths = %v", paths)
	}

	// CN primary /accounts returning a single-object shape without accounts[]
	// must fall back to /v2/plugin/account.
	paths = nil
	client3 := testClient(func(r *http.Request) (*http.Response, error) {
		pathsMu.Lock()
		paths = append(paths, r.URL.Path)
		pathsMu.Unlock()
		if r.URL.Path == "/v2/plugin/accounts" {
			return response(http.StatusOK, `{"code":0,"data":{"uid":"u-fb","nickname":"single-struct"}}`), nil
		}
		return response(http.StatusOK, `{"code":0,"data":{"uid":"u-fb","nickname":"fallback-single"}}`), nil
	})
	p2, err := Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-fb", HTTPClient: client3})
	if err != nil {
		t.Fatalf("structure fallback Fetch: %v", err)
	}
	if p2.Nickname != "fallback-single" {
		t.Fatalf("structure fallback profile = %+v", p2.Identity)
	}
	if len(paths) != 2 || paths[0] != "/v2/plugin/accounts" || paths[1] != "/v2/plugin/account" {
		t.Fatalf("structure fallback paths = %v", paths)
	}

	// Empty accounts[] and HTTP 501 also fall back to /v2/plugin/account.
	for _, tc := range []struct {
		name string
		body string
		code int
	}{
		{"empty-accounts", `{"code":0,"data":{"accounts":[]}}`, http.StatusOK},
		{"http-501", `{"code":501}`, http.StatusNotImplemented},
	} {
		t.Run("fallback-"+tc.name, func(t *testing.T) {
			paths = nil
			client := testClient(func(r *http.Request) (*http.Response, error) {
				pathsMu.Lock()
				paths = append(paths, r.URL.Path)
				pathsMu.Unlock()
				if r.URL.Path == "/v2/plugin/accounts" {
					return response(tc.code, tc.body), nil
				}
				return response(http.StatusOK, `{"code":0,"data":{"uid":"u-fb","nickname":"fallback-alt"}}`), nil
			})
			got, err := Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-fb", HTTPClient: client})
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if got.Nickname != "fallback-alt" {
				t.Fatalf("profile = %+v", got.Identity)
			}
			if len(paths) != 2 || paths[0] != "/v2/plugin/accounts" || paths[1] != "/v2/plugin/account" {
				t.Fatalf("paths = %v", paths)
			}
		})
	}
}

func TestResolveBaseURLRules(t *testing.T) {
	cases := []struct {
		name string
		req  FetchRequest
		want string
	}{
		{"cn-default", FetchRequest{Site: "domestic"}, "https://www.codebuddy.cn"},
		{"gl-default", FetchRequest{Site: "global"}, "https://www.codebuddy.ai"},
		{"cn-codebuddy-base", FetchRequest{Site: "domestic", BaseURL: "https://www.codebuddy.cn"}, "https://www.codebuddy.cn"},
		{"gl-codebuddy-base", FetchRequest{Site: "global", BaseURL: "https://www.codebuddy.ai"}, "https://www.codebuddy.ai"},
		{"cn-workbuddy-base", FetchRequest{Site: "domestic", BaseURL: "https://www.workbuddy.cn"}, "https://www.workbuddy.cn"},
		{"gl-workbuddy-base", FetchRequest{Site: "global", BaseURL: "https://www.workbuddy.ai"}, "https://www.workbuddy.ai"},
		{"cn-tencent-base", FetchRequest{Site: "domestic", BaseURL: "https://copilot.tencent.com/v2"}, "https://copilot.tencent.com/v2"},
		{"cn-tencentbuddy-domain-rejected", FetchRequest{Site: "domestic", Domain: "wb.tencentbuddy.com"}, "https://www.codebuddy.cn"},
		{"api-endpoint-host", FetchRequest{Site: "global", APIEndpoint: "https://www.workbuddy.ai/v2/chat/completions"}, "https://www.workbuddy.ai"},
		{"api-endpoint-cn", FetchRequest{Site: "domestic", APIEndpoint: "https://www.workbuddy.cn/v2/chat/completions"}, "https://www.workbuddy.cn"},
		{"api-endpoint-cn-codebuddy", FetchRequest{Site: "domestic", APIEndpoint: "https://www.codebuddy.cn/v2/chat/completions"}, "https://www.codebuddy.cn"},
		{"api-endpoint-priority", FetchRequest{Site: "domestic", APIEndpoint: "https://www.workbuddy.cn/v2/chat/completions", BaseURL: "https://www.codebuddy.cn"}, "https://www.workbuddy.cn"},
		{"base-priority-over-domain", FetchRequest{Site: "global", BaseURL: "https://www.workbuddy.ai", Domain: "www.codebuddy.ai"}, "https://www.workbuddy.ai"},
		{"domain-fallback", FetchRequest{Site: "global", Domain: "www.workbuddy.ai"}, "https://www.workbuddy.ai"},
		{"api-endpoint-wrong-region", FetchRequest{Site: "domestic", APIEndpoint: "https://www.workbuddy.ai/v2/chat/completions"}, "https://www.codebuddy.cn"},
		{"base-wrong-region", FetchRequest{Site: "domestic", BaseURL: "https://www.codebuddy.ai"}, "https://www.codebuddy.cn"},
		{"custom-base", FetchRequest{Site: "global", BaseURL: "http://127.0.0.1:1234"}, "http://127.0.0.1:1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := ResolveBaseURL(tc.req)
			if got != tc.want {
				t.Fatalf("base = %q want %q", got, tc.want)
			}
		})
	}
}

func TestParseAmbiguousSameUIDKeepsLocalIdentity(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[
		{"uid":"u-a","enterpriseId":"","type":"personal","nickname":"row-one"},
		{"uid":"u-a","enterpriseId":"","type":"personal","nickname":"row-two"}
	]}}`
	prior := &Profile{Identity: Identity{UID: "u-a", Nickname: "local-name", Type: "personal", AccountType: "personal"}}
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-a", Prior: prior}, true)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p.Nickname != "local-name" {
		t.Fatalf("ambiguous match should keep local identity, got %+v", p.Identity)
	}
	if len(p.Identities) != 2 {
		t.Fatalf("identities should still be returned: %+v", p.Identities)
	}
	if p.Current {
		t.Fatalf("ambiguous match must not guess top current: %+v", p.Identity)
	}
	for _, id := range p.Identities {
		if id.Current {
			t.Fatalf("ambiguous match must not mark any fetched identity current: %+v", p.Identities)
		}
	}
}

func TestParseNicknamePIIFiltered(t *testing.T) {
	for _, raw := range []string{"alice@example.com", "13800130000", "+86 138-0013-0000", "138 0013 0000", "138-0013-0000", " 138 0013 0000 "} {
		body := `{"uid":"u-1","nickname":` + strconv.Quote(raw) + `,"type":"personal"}`
		p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, false)
		if err != nil {
			t.Fatalf("Parse(%q): %v", raw, err)
		}
		if p.Nickname != "" {
			t.Fatalf("PII nickname %q persisted: %q", raw, p.Nickname)
		}
		if strings.Contains(mustJSON(t, p), raw) {
			t.Fatalf("profile JSON leaked PII nickname %q: %s", raw, mustJSON(t, p))
		}
	}
	// Normal nicknames still pass through.
	p, err := Parse([]byte(`{"uid":"u-1","nickname":"小明"}`), FetchRequest{UserID: "u-1"}, false)
	if err != nil || p.Nickname != "小明" {
		t.Fatalf("normal nickname = %q err=%v", p.Nickname, err)
	}
}

func TestParseExplicitEmptyPresenceFieldsCanUnbind(t *testing.T) {
	prior := &Profile{FetchedAt: 1, Identity: Identity{
		UID: "u-1", Nickname: "old", Type: "personal",
		HasAvatar: true, HasWechat: true, HasMP: true, HasOneID: true, HasSSO: true, HasIDP: true,
		IDP: "wecom", SSODomain: "sso.example.com",
	}}
	// Missing keys are unknown and must keep prior values.
	p, err := Parse([]byte(`{"code":0,"data":{"accounts":[{"uid":"u-1","type":"personal"}]}}`), FetchRequest{UserID: "u-1", Prior: prior}, false)
	if err != nil {
		t.Fatalf("Parse missing fields: %v", err)
	}
	if !p.HasAvatar || !p.HasWechat || !p.HasMP || !p.HasOneID || !p.HasSSO || !p.HasIDP || p.IDP != "wecom" || p.SSODomain != "sso.example.com" {
		t.Fatalf("missing fields erased prior presence: %+v", p.Identity)
	}
	// Explicit empty strings mean unbind and must fall back to false/empty.
	body := `{"code":0,"data":{"accounts":[{"uid":"u-1","type":"personal","avatarUrl":"","wechatOpenId":"","mpOpenId":"","oneidAccountId":"","idp":"","ssoDomain":""}]}}`
	p2, err := Parse([]byte(body), FetchRequest{UserID: "u-1", Prior: prior}, false)
	if err != nil {
		t.Fatalf("Parse explicit empty: %v", err)
	}
	if p2.HasAvatar || p2.HasWechat || p2.HasMP || p2.HasOneID || p2.HasSSO || p2.HasIDP || p2.IDP != "" || p2.SSODomain != "" {
		t.Fatalf("explicit empty did not unbind presence: %+v", p2.Identity)
	}
}

func TestParseNormalizesTypeAndEnums(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[{"uid":"u-1","type":" ENTERPRISE ","accountType":"Enterprise","enterpriseId":"ent-1","loginMethod":"WECHAT","wecomStatus":1}]}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, false)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p.Type != "enterprise" || p.AccountType != "enterprise" || p.LoginMethod != "wechat" || p.WecomStatus != "linked" {
		t.Fatalf("normalized identity = %+v", p.Identity)
	}
	for raw, want := range map[string]string{
		`"phone"`: "phone", `"wechat"`: "wechat", `"qq"`: "qq", `"email"`: "email",
		`"SMS"`: "unknown", `"mystery"`: "unknown",
	} {
		b := `{"uid":"u-1","type":"Personal","loginMethod":` + raw + `}`
		got, err := Parse([]byte(b), FetchRequest{UserID: "u-1"}, false)
		if err != nil {
			t.Fatalf("Parse loginMethod %s: %v", raw, err)
		}
		if got.LoginMethod != want || got.Type != "personal" {
			t.Fatalf("loginMethod %s => %q type=%q want %q", raw, got.LoginMethod, got.Type, want)
		}
	}
	for raw, want := range map[string]string{
		`"linked"`: "linked", `"UNLINKED"`: "unlinked", `1`: "linked", `0`: "unlinked", `"bad"`: "unknown", `true`: "linked", `false`: "unlinked",
	} {
		b := `{"uid":"u-1","wecomStatus":` + raw + `}`
		got, err := Parse([]byte(b), FetchRequest{UserID: "u-1"}, false)
		if err != nil {
			t.Fatalf("Parse wecomStatus %s: %v", raw, err)
		}
		if got.WecomStatus != want {
			t.Fatalf("wecomStatus %s => %q want %q", raw, got.WecomStatus, want)
		}
	}
}

func TestResolveBaseURLRejectsPlainHTTPForNonLoopback(t *testing.T) {
	for _, base := range []string{"http://evil.example", "http://www.codebuddy.ai", "http://10.0.0.1"} {
		got, _ := ResolveBaseURL(FetchRequest{Site: "global", BaseURL: base})
		if got != "https://www.codebuddy.ai" {
			t.Fatalf("ResolveBaseURL(%q)=%q want https default", base, got)
		}
	}
	if got, _ := ResolveBaseURL(FetchRequest{Site: "global", BaseURL: "http://127.0.0.1:1234"}); got != "http://127.0.0.1:1234" {
		t.Fatalf("loopback http rejected: %q", got)
	}
}

func TestFetchRefusesRedirects(t *testing.T) {
	calls := 0
	client := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://evil.example/steal"}},
			Body:       io.NopCloser(strings.NewReader("redirect body SECRET-BODY")),
		}, nil
	})
	_, err := Fetch(context.Background(), FetchRequest{Site: "global", BearerToken: "tok-redirect", UserID: "u-1", HTTPClient: client})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeUpstreamHTTP || pe.HTTPStatus != http.StatusFound {
		t.Fatalf("redirect err = %v want upstream_http_error 302", err)
	}
	if calls != 1 {
		t.Fatalf("redirect was followed: calls=%d", calls)
	}
	if strings.Contains(err.Error(), "SECRET-BODY") || strings.Contains(err.Error(), "tok-redirect") {
		t.Fatalf("redirect error leaked: %v", err)
	}
}

func TestParseSkipsEnterpriseTypeWithoutEnterpriseID(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[
		{"uid":"u-e","enterpriseId":"","type":"exclusive","nickname":"bad-exclusive"},
		{"uid":"u-e","enterpriseId":"","type":"enterprise","nickname":"bad-enterprise"},
		{"uid":"u-e","enterpriseId":"ent-ok","type":"enterprise","nickname":"good"}
	]}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-e"}, true)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p.Nickname != "good" || len(p.Identities) != 1 || p.Identities[0].EnterpriseID != "ent-ok" {
		t.Fatalf("filtered identities = %+v top=%+v", p.Identities, p.Identity)
	}
}
func TestFetchEnterpriseHeadersTripleAndDepartmentRules(t *testing.T) {
	okBody := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":"n"}]}}`
	cases := []struct {
		name       string
		req        FetchRequest
		wantEnt    string
		wantDept   string
		wantUserID string
	}{
		{
			name: "missing-uid-enterprise",
			req:  FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "", EnterpriseID: "ent-1", TenantID: "tenant-1", DepartmentFullName: "研发部"},
		},
		{
			name:       "personal-legacy-department",
			req:        FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-1", EnterpriseID: "personal", TenantID: " personal ", DepartmentFullName: "遗留部门"},
			wantUserID: "u-1",
		},
		{
			name:       "personal-blocks-tenant-fallback",
			req:        FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-1", EnterpriseID: "personal", TenantID: "tenant-9", DepartmentFullName: "研发部"},
			wantUserID: "u-1",
		},
		{
			name:       "personal-uppercase-blocks-tenant-and-department",
			req:        FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-1", EnterpriseID: " PERSONAL ", TenantID: "tenant-9", DepartmentFullName: "研发部"},
			wantUserID: "u-1",
		},
		{
			name:       "tenant-fallback-when-enterprise-empty",
			req:        FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-1", EnterpriseID: "", TenantID: "tenant-9", DepartmentFullName: "研发部"},
			wantEnt:    "tenant-9",
			wantDept:   "研发部",
			wantUserID: "u-1",
		},
		{
			name:       "enterprise-wins-over-tenant",
			req:        FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-1", EnterpriseID: " ent-7 ", TenantID: "tenant-9", DepartmentFullName: "研发部"},
			wantEnt:    "ent-7",
			wantDept:   "研发部",
			wantUserID: "u-1",
		},
		{
			name:       "personal-no-department",
			req:        FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-1", EnterpriseID: "personal", DepartmentFullName: "研发部"},
			wantUserID: "u-1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got *http.Request
			client := testClient(func(r *http.Request) (*http.Response, error) {
				got = r.Clone(context.Background())
				return response(http.StatusOK, okBody), nil
			})
			tc.req.HTTPClient = client
			if _, err := Fetch(context.Background(), tc.req); err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if got.Header.Get("X-User-Id") != tc.wantUserID {
				t.Errorf("X-User-Id = %q want %q", got.Header.Get("X-User-Id"), tc.wantUserID)
			}
			if got.Header.Get("X-Enterprise-Id") != tc.wantEnt || got.Header.Get("X-Tenant-Id") != tc.wantEnt {
				t.Errorf("enterprise headers = %q/%q want %q", got.Header.Get("X-Enterprise-Id"), got.Header.Get("X-Tenant-Id"), tc.wantEnt)
			}
			if got.Header.Get("X-Department-Info") != tc.wantDept {
				t.Errorf("X-Department-Info = %q want %q", got.Header.Get("X-Department-Info"), tc.wantDept)
			}
		})
	}
}

func TestParseLegacyUIDRules(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	body := `{"code":0,"data":{"accounts":[{"uid":"` + uid + `","nickname":"uuid-user","type":"personal"}]}}`
	for _, legacy := range []string{"user@example.com", "13800130000", "user@example.com-length22", "legacy-name"} {
		t.Run("legacy-"+legacy, func(t *testing.T) {
			p, err := Parse([]byte(body), FetchRequest{UserID: legacy}, false)
			if err != nil {
				t.Fatalf("legacy uid should not block first fetch: %v", err)
			}
			if p.UID != uid || p.Nickname != "uuid-user" {
				t.Fatalf("profile = %+v", p.Identity)
			}
		})
	}
	t.Run("uuid-shaped-mismatch", func(t *testing.T) {
		_, err := Parse([]byte(body), FetchRequest{UserID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}, false)
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != CodeIdentityMismatch {
			t.Fatalf("err = %v want identity_mismatch", err)
		}
	})
	t.Run("existing-profile-uid-mismatch", func(t *testing.T) {
		prior := &Profile{Identity: Identity{UID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}
		_, err := Parse([]byte(body), FetchRequest{UserID: "legacy@example.com", Prior: prior}, false)
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != CodeIdentityMismatch {
			t.Fatalf("err = %v want identity_mismatch", err)
		}
	})
	t.Run("legacy-email-ignored-and-other-uid-filtered", func(t *testing.T) {
		multi := `{"code":0,"data":{"accounts":[{"uid":"u-other","nickname":"other"},{"uid":"11111111-2222-3333-4444-555555555555","nickname":"right"}]}}`
		p, err := Parse([]byte(multi), FetchRequest{UserID: "user@example.com"}, false)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if p.Nickname != "other" && p.Nickname != "right" {
			t.Fatalf("unexpected profile %+v", p.Identity)
		}
		if len(p.Identities) != 1 || p.Identities[0].UID != p.UID || !p.Identities[0].Current {
			t.Fatalf("identities should contain only selected uid: top=%q ids=%+v", p.UID, p.Identities)
		}
	})
}

func TestAsTextScalarOnlyAndInvalidStructuredFields(t *testing.T) {
	if got := asText(map[string]any{"x": "y"}); got != "" {
		t.Fatalf("asText(map) = %q want empty", got)
	}
	if got := asText([]any{"a"}); got != "" {
		t.Fatalf("asText(slice) = %q want empty", got)
	}
	if got := asText(json.Number("1234567890123456789")); got != "1234567890123456789" {
		t.Fatalf("asText(number) = %q", got)
	}
	body := `{"uid":"u-1","nickname":{"x":"y"},"email":["a@b.com"],"phoneNumber":{"n":"13800130000"},"enterpriseId":{"id":"ent"},"idp":["idp"],"lastLogin":{"v":1},"oneidAccountId":{"v":"x"},"wechatOpenId":["wx"],"mpOpenId":{"v":"mp"}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, false)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p.Nickname != "" || p.EmailMasked != "" || p.PhoneMasked != "" || p.EnterpriseID != "" || p.IDP != "" || p.LastLogin != "" {
		t.Fatalf("structured fields stringified: %+v", p.Identity)
	}
	if p.HasOneID || p.HasWechat || p.HasMP || p.HasIDP {
		t.Fatalf("structured presence flags should be false: %+v", p.Identity)
	}
}

func TestMaskPhoneLengths(t *testing.T) {
	cases := map[string]string{
		"":            "",
		"1234567":     "***",
		"12345":       "***",
		"12345678":    "12****78",
		"1234567890":  "12****90",
		"13800130000": "138****0000",
	}
	for in, want := range cases {
		if got := maskPhone(in); got != want {
			t.Errorf("maskPhone(%q) = %q want %q", in, got, want)
		}
	}
}

func TestAvatarPresenceOnlyAndLegacyJSONTolerated(t *testing.T) {
	for _, raw := range []string{"https://cdn.example/a.png", "https://cdn.example/a.png?token=SIGNED#frag", "//cdn.example/a", "x"} {
		p, err := Parse([]byte(`{"uid":"u-1","avatarUrl":`+strconv.Quote(raw)+`}`), FetchRequest{UserID: "u-1"}, false)
		if err != nil {
			t.Fatalf("Parse avatar %q: %v", raw, err)
		}
		if !p.HasAvatar {
			t.Errorf("non-empty raw avatar %q should set HasAvatar", raw)
		}
		if strings.Contains(mustJSON(t, p), "avatarUrl") {
			t.Errorf("avatar URL must not be persisted/returned: %s", mustJSON(t, p))
		}
	}
	p, err := Parse([]byte(`{"uid":"u-1","avatarUrl":""}`), FetchRequest{UserID: "u-1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.HasAvatar {
		t.Errorf("empty avatar should not set HasAvatar")
	}
	// Legacy persisted JSON with avatarUrl still decodes and derives presence only.
	var legacy Profile
	if err := json.Unmarshal([]byte(`{"uid":"u-1","avatarUrl":"https://cdn.example/old.png?token=OLD"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if !legacy.HasAvatar || strings.Contains(mustJSON(t, legacy), "avatarUrl") || strings.Contains(mustJSON(t, legacy), "OLD") {
		t.Fatalf("legacy profile avatar handling = %+v", legacy.Identity)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFetchRetriesOnceOnRetryableGETFailures(t *testing.T) {
	valid := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":"重试成功"}]}}`
	for _, tc := range []struct {
		name      string
		first     func() (*http.Response, error)
		site      string
		wantCalls int
		wantErr   bool
	}{
		{"429-then-ok", func() (*http.Response, error) { return response(429, `{}`), nil }, "global", 2, false},
		{"503-then-ok", func() (*http.Response, error) { return response(503, `{}`), nil }, "global", 2, false},
		{"timeout-then-ok", func() (*http.Response, error) { return nil, errors.New("request timeout") }, "global", 2, false},
		{"500-twice", func() (*http.Response, error) { return response(500, `{}`), nil }, "global", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := testClient(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 || tc.wantErr {
					return tc.first()
				}
				return response(200, valid), nil
			})
			p, err := Fetch(context.Background(), FetchRequest{Site: tc.site, BearerToken: "tok", UserID: "u-1", HTTPClient: client})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if calls != tc.wantCalls {
				t.Fatalf("calls=%d want %d", calls, tc.wantCalls)
			}
			if !tc.wantErr && p.Nickname != "重试成功" {
				t.Fatalf("profile=%+v", p.Identity)
			}
		})
	}
}
