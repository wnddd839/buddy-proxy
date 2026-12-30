package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/admin"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
)

func testServer(t *testing.T, requireAPIKey bool, adminPassword, apiKey string) *Server {
	t.Helper()
	return testServerCfg(t, config.Config{
		Host:          "127.0.0.1",
		Port:          32126,
		RequireAPIKey: requireAPIKey,
		APIKey:        apiKey,
		AdminPassword: adminPassword,
		AccountsPath:  filepath.Join(t.TempDir(), "accounts.json"),
		Site:          "domestic",
		Transport:     config.DefaultTransport,
	})
}

// isolateEnvFile 把写入目标 .env 指到测试临时目录。
//
// ResolveEnvFilePath 的兜底是 ~/.codebuddy/proxy.env，任何「保存配置」
// 端点（system-prompt / checkin-config / quota-floor / client-config /
// tok-fingerprint）都会写它。不隔离时测试会改掉开发者真实配置
// （2026-11-28 的评审就被 TestAdminCheckinConfigRoundTrip 等写过一次）。
//
// 所有造 Server 的测试助手都必须调用它；测试已显式指定路径时保持不动。
func isolateEnvFile(t *testing.T, dir string) {
	t.Helper()
	// 只有「已经指向测试临时目录」才保持不动（个别测试会直接读那个文件）；
	// 其它任何值（包括开发者 shell 里 export 的真实配置）一律覆盖 ——
	// 否则测试是否污染真实配置取决于调用者的环境变量。
	current := strings.TrimSpace(os.Getenv("CODEBUDDY_PROXY_ENV_FILE"))
	tmpRoot := strings.TrimRight(os.TempDir(), string(os.PathSeparator)) + string(os.PathSeparator)
	if current != "" && strings.HasPrefix(current, tmpRoot) {
		return
	}
	t.Setenv("CODEBUDDY_PROXY_ENV_FILE", filepath.Join(dir, ".env"))
}

// isolateConfigHome 把 config.Load() 的 env 搜索根（cwd / HOME）挪到临时目录。
//
// config.Load 内部会调 LoadDotEnv，候选里固定含 ~/.codebuddy/proxy.env ——
// 只设 CODEBUDDY_PROXY_ENV_FILE 挡不住它（那个变量只是「多一个优先候选」）。
// 不隔离时测试会读进开发者真实的 proxy.env（含 API Key 与各开关），
// 断言随本机文件变化，键还会泄漏到后续测试的进程环境里。
func isolateConfigHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows 上 os.UserHomeDir 用它
	t.Chdir(home)
	return home
}

func testServerCfg(t *testing.T, cfg config.Config) *Server {
	t.Helper()
	isolateEnvFile(t, t.TempDir())
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port == 0 {
		cfg.Port = 32126
	}
	if cfg.AccountsPath == "" {
		cfg.AccountsPath = filepath.Join(t.TempDir(), "accounts.json")
	}
	if cfg.Transport == "" {
		cfg.Transport = config.DefaultTransport
	}
	svc := gateway.New(cfg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	svc.Provider.HTTP = &http.Client{Transport: stubProbeTransport{status: http.StatusUnauthorized, body: "Authorization Required"}}
	t.Cleanup(func() { _ = svc.Close() })
	return New(cfg, svc)
}

func TestResponsesEmptyBodyReturnsResponsesError(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/v1/responses", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer secret-key")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Responses API 已实现：空 body 返回 Responses 形态错误 {error:{code,message}}。
	if !strings.Contains(rec.Body.String(), `"error"`) || !strings.Contains(rec.Body.String(), `"code"`) {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestResponsesBackgroundRejected(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","background":true}`))
	req.Header.Set("Authorization", "Bearer secret-key")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "unsupported_parameter") || !strings.Contains(rec.Body.String(), "background") {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestResolveRequestSite(t *testing.T) {
	cases := []struct {
		model, header, key, want string
	}{
		{"global", "cn", "domestic", "global"},
		{"", "cn", "global", "domestic"},
		{"", "", "cn", "domestic"},
		{"", "", "", ""},
	}
	for _, tc := range cases {
		got := resolveRequestSite(tc.model, tc.header, tc.key)
		if got != tc.want {
			t.Fatalf("resolveRequestSite(%q,%q,%q)=%q want %q", tc.model, tc.header, tc.key, got, tc.want)
		}
	}
}

func TestAuthorizeAPIKeyRequired(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/v1/models", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/v1/models", nil)
	req.Header.Set("Authorization", "Bearer secret-key")
	rec = httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with key status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthorizeMappedAPIKeys(t *testing.T) {
	srv := testServerCfg(t, config.Config{
		RequireAPIKey: true,
		APIKey:        "cbp_primary",
		APIKeys:       config.ParseAPIKeys("cbp_cn:domestic,cbp_global:global"),
		Site:          "domestic",
	})

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/v1/models", nil)
	req.Header.Set("Authorization", "Bearer cbp_cn")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mapped key status=%d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/v1/models", nil)
	req.Header.Set("Authorization", "Bearer cbp_unknown")
	rec = httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown key status=%d", rec.Code)
	}
}

func TestModelsCatalogFollowsXSite(t *testing.T) {
	srv := testServer(t, false, "", "")
	seedBothSites(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: catalogByHostTransport{}}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/v1/models", nil)
	req.Header.Set("X-Site", "global")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	ids := modelIDsFromList(t, rec.Body.Bytes())
	if !containsID(ids, "gpt-5") || containsID(ids, "glm-5.3-flash") {
		t.Fatalf("X-Site=global catalog=%v", ids)
	}
	for _, id := range ids {
		if strings.Contains(id, ":") {
			t.Fatalf("aliased id %q in %v", id, ids)
		}
	}
}

func TestModelsCatalogFollowsAPIKeySite(t *testing.T) {
	srv := testServerCfg(t, config.Config{
		RequireAPIKey: true,
		APIKey:        "cbp_primary",
		APIKeys:       config.ParseAPIKeys("cbp_cn:domestic,cbp_global:global"),
		Site:          "global",
		Product:       "codebuddy",
	})
	seedBothSites(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: catalogByHostTransport{}}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/v1/models", nil)
	req.Header.Set("Authorization", "Bearer cbp_cn")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	ids := modelIDsFromList(t, rec.Body.Bytes())
	if !containsID(ids, "glm-5.3-flash") || containsID(ids, "gpt-5") {
		t.Fatalf("domestic key catalog=%v", ids)
	}
}

func TestChatFollowsAPIKeySiteUnlessModelPrefix(t *testing.T) {
	srv := testServerCfg(t, config.Config{
		RequireAPIKey: true,
		APIKey:        "cbp_primary",
		APIKeys:       config.ParseAPIKeys("cbp_cn:domestic,cbp_global:global"),
		Site:          "domestic",
		Product:       "codebuddy",
	})
	seedBothSites(t, srv)
	transport := &recordingUpstreamTransport{}
	srv.Svc.Provider.HTTP = &http.Client{Transport: transport}

	post := func(key, model string) {
		t.Helper()
		body := `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("key=%s model=%s status=%d body=%s", key, model, rec.Code, rec.Body.String())
		}
	}

	post("cbp_global", "auto")
	post("cbp_global", "cn:auto")
	got := transport.chatTokens()
	if len(got) < 2 {
		t.Fatalf("chat tokens=%v", got)
	}
	if got[0] != "token-global" {
		t.Fatalf("unprefixed model with global key used %q want token-global", got[0])
	}
	if got[1] != "token-domestic" {
		t.Fatalf("cn: prefix must override key site, used %q want token-domestic", got[1])
	}
}

func TestModelInfoAliasRoute(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	for _, path := range []string{"/v1/model/info", "/model/info"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126"+path, nil)
		req.Header.Set("Authorization", "Bearer secret-key")
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Fatalf("path %s returned 404", path)
		}
		if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
			t.Fatalf("path %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminOpenWithoutPassword(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin status=%d", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), "CodeBuddy") {
		t.Fatalf("unexpected admin body")
	}
}

func TestAdminChatTestRoutes(t *testing.T) {
	srv := testServer(t, false, "", "")
	acc, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "probe", Site: "domestic", BearerToken: "token-probe", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "u-probe"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	srv.Svc.Provider.HTTP = &http.Client{Transport: roundTripOKChat{}}

	t.Run("batch empty-ish ok with model", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/codebuddy/test", strings.NewReader(`{"model":"auto"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:32126")
		req.Host = "127.0.0.1:32126"
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			OK       bool   `json:"ok"`
			PoolSite string `json:"poolSite"`
			Model    string `json:"model"`
			Summary  struct {
				Total  int `json:"total"`
				Passed int `json:"passed"`
			} `json:"summary"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if !payload.OK || payload.PoolSite != "domestic" || payload.Model != "auto" || payload.Summary.Total != 1 || payload.Summary.Passed != 1 {
			t.Fatalf("payload=%s", rec.Body.String())
		}
	})

	t.Run("single account", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/codebuddy/accounts/"+acc.ID+"/test", strings.NewReader(`{"model":"auto"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:32126")
		req.Host = "127.0.0.1:32126"
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			OK        bool   `json:"ok"`
			AccountID string `json:"accountId"`
			Model     string `json:"model"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if !payload.OK || payload.AccountID != acc.ID || payload.Model != "auto" {
			t.Fatalf("payload=%s", rec.Body.String())
		}
	})

	t.Run("batch path not swallowed by accounts prefix", func(t *testing.T) {
		// POST /codebuddy/test must not be treated as accounts/{id}=test.
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/codebuddy/test", strings.NewReader(`{"model":"auto","site":"global"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:32126")
		req.Host = "127.0.0.1:32126"
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			PoolSite string `json:"poolSite"`
			Summary  struct {
				Total int `json:"total"`
			} `json:"summary"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.PoolSite != "global" || payload.Summary.Total != 0 {
			t.Fatalf("payload=%s", rec.Body.String())
		}
	})
}

type roundTripOKChat struct{}

func (roundTripOKChat) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "text/event-stream")
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     http.StatusText(http.StatusOK),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestAdminCheckinRouteUsesActivePoolSiteByDefault(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantSite string
	}{
		{"empty body falls back to active pool", `{}`, "domestic"},
		{"explicit global overrides", `{"site":"global"}`, "global"},
		{"alias normalizes to domestic", `{"site":"cn"}`, "domestic"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := testServer(t, false, "", "")
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/codebuddy/checkin", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://127.0.0.1:32126")
			req.Host = "127.0.0.1:32126"
			rec := httptest.NewRecorder()
			srv.HTTP.Handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var payload struct {
				OK       bool   `json:"ok"`
				PoolSite string `json:"poolSite"`
				Summary  struct {
					Total int `json:"total"`
				} `json:"summary"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.PoolSite != tc.wantSite {
				t.Fatalf("poolSite=%q want=%q", payload.PoolSite, tc.wantSite)
			}
			// Empty pool: no upstream calls, but the batch must still report cleanly.
			if !payload.OK || payload.Summary.Total != 0 {
				t.Fatalf("payload=%s", rec.Body.String())
			}
		})
	}
	t.Run("invalid json rejected", func(t *testing.T) {
		srv := testServer(t, false, "", "")
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/codebuddy/checkin", strings.NewReader(`not-json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:32126")
		req.Host = "127.0.0.1:32126"
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid json should be 400, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestAdminCSRFBlocksCrossOriginMutation(t *testing.T) {
	srv := testServer(t, false, "", "")
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", strings.NewReader(`{"site":"global"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.Host = "127.0.0.1:32126"
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("csrf status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["ok"] != false {
		t.Fatalf("payload=%v", payload)
	}
}

func TestAdminCSRFAllowsSameOriginMutation(t *testing.T) {
	srv := testServer(t, false, "", "")
	t.Setenv("CODEBUDDY_PROXY_ENV_FILE", filepath.Join(t.TempDir(), ".env"))
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", strings.NewReader(`{"site":"domestic"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:32126")
	req.Host = "127.0.0.1:32126"
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminProductSwitchSameOrigin(t *testing.T) {
	srv := testServer(t, false, "", "")
	t.Setenv("CODEBUDDY_PROXY_ENV_FILE", filepath.Join(t.TempDir(), ".env"))
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-product", strings.NewReader(`{"product":"workbuddy"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:32126")
	req.Host = "127.0.0.1:32126"
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("product switch status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["ok"] != true {
		t.Fatalf("payload=%v", payload)
	}
	product, _ := payload["product"].(string)
	poolProduct, _ := payload["poolProduct"].(string)
	if product != "workbuddy" && poolProduct != "workbuddy" {
		t.Fatalf("payload product missing: %v", payload)
	}
}

func TestGatewayAPIKeyDoesNotGrantAdminAccess(t *testing.T) {
	srv := testServer(t, true, "admin-pass", "cbp_client_key")
	for _, path := range []string{
		"/direct-admin/api/status",
		"/direct-admin/api/client-config",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer cbp_client_key")
		rec := httptest.NewRecorder()
		srv.handleAdminAPI(rec, req, path)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: gateway API key granted admin access: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminPasswordRequiredWhenConfigured(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
	req.SetBasicAuth("admin", "admin-pass")
	rec = httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authed status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Bearer admin password also works.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
	req.Header.Set("Authorization", "Bearer admin-pass")
	rec = httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminRejectsPasswordQueryParam(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status?password=admin-pass", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("query password must be rejected, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminUsageAPI(t *testing.T) {
	srv := testServer(t, false, "", "")
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/usage?range=day&limit=5", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["ok"] != true {
		t.Fatalf("payload=%v", payload)
	}
	if _, ok := payload["summary"]; !ok {
		t.Fatalf("missing summary: %v", payload)
	}
}

func TestHealth(t *testing.T) {
	srv := testServer(t, false, "", "")
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/health", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health=%d", rec.Code)
	}
}

type stubProbeTransport struct {
	status int
	body   string
}

func (t stubProbeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "text/plain")
	return &http.Response{
		StatusCode: t.status,
		Status:     http.StatusText(t.status),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(t.body)),
		Request:    req,
	}, nil
}

func TestReadyzAndDeepHealthFollowUpstream(t *testing.T) {
	srv := testServer(t, false, "", "")
	srv.Svc.Provider.HTTP = &http.Client{Transport: stubProbeTransport{status: http.StatusBadGateway, body: "<html>openresty"}}

	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/health?deep=1", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("deep health=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("liveness health should stay 200, got %d", rec.Code)
	}
}

func TestReadyzOKWhenAuthLayerAnswers(t *testing.T) {
	srv := testServer(t, false, "", "")
	srv.Svc.Provider.HTTP = &http.Client{Transport: stubProbeTransport{status: http.StatusUnauthorized, body: "Authorization Required"}}
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestResolveIncludeUsage(t *testing.T) {
	if !resolveIncludeUsage(nil) {
		t.Fatal("nil stream_options should default to include usage")
	}
	if !resolveIncludeUsage(&streamOptions{}) {
		t.Fatal("absent include_usage should default to true")
	}
	yes, no := true, false
	if !resolveIncludeUsage(&streamOptions{IncludeUsage: &yes}) {
		t.Fatal("explicit true")
	}
	if resolveIncludeUsage(&streamOptions{IncludeUsage: &no}) {
		t.Fatal("explicit false must skip usage trailer")
	}
}

func seedBothSites(t *testing.T, srv *Server) {
	t.Helper()
	if _, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "global", Site: "global", BearerToken: "token-global", Enabled: true,
	})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "domestic", Site: "domestic", BearerToken: "token-domestic", Enabled: true,
	})); err != nil {
		t.Fatal(err)
	}
}

func modelIDsFromList(t *testing.T, raw []byte) []string {
	t.Helper()
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode models: %v body=%s", err, raw)
	}
	ids := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		ids = append(ids, item.ID)
	}
	return ids
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func TestImageGenerationReturnsURL(t *testing.T) {
	srv := testServer(t, true, "", "cbp_test")
	seedBothSites(t, srv)
	upstream := &imageUpstream{status: http.StatusOK, body: `{"code":0,"msg":"OK","data":{"created":11,"data":[{"url":"https://example.test/a.png"}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`}
	srv.Svc.Provider.HTTP = &http.Client{Transport: upstream}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"a red circle"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("cors=%q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	var payload struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 1 || payload.Data[0].URL != "https://example.test/a.png" {
		t.Fatalf("payload=%s", rec.Body.String())
	}
	if !strings.HasSuffix(upstream.lastPath(), "/v2/images/generations") {
		t.Fatalf("path=%s", upstream.lastPath())
	}
	if strings.Contains(upstream.lastBody(), "image_url") || strings.Contains(upstream.lastBody(), "image_data") {
		t.Fatalf("generate body=%s", upstream.lastBody())
	}
}

func TestImageGenerationAliasAndRejectsInput(t *testing.T) {
	srv := testServer(t, true, "", "cbp_test")
	seedBothSites(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: &imageUpstream{status: http.StatusOK, body: `{"code":0,"data":{"created":1,"data":[{"url":"https://example.test/a.png"}]}}`}}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/images/generations", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"a red circle"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("alias status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"x","image":"https://example.test/in.png"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("image on generate status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"x","n":2}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("n=2 status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"x","response_format":"b64_json"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("b64_json status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestImageEditRequiresInput(t *testing.T) {
	srv := testServer(t, true, "", "cbp_test")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"make it blue"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestImageEditRoutesURLAndBase64(t *testing.T) {
	srv := testServer(t, true, "", "cbp_test")
	seedBothSites(t, srv)
	upstream := &imageUpstream{status: http.StatusOK, body: `{"code":0,"msg":"OK","data":{"created":11,"data":[{"url":"https://example.test/out.png"}]}}`}
	srv.Svc.Provider.HTTP = &http.Client{Transport: upstream}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"make it blue","image":"https://example.test/in.png"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("url edit status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.HasSuffix(upstream.lastPath(), "/v2/images/edits") {
		t.Fatalf("path=%s", upstream.lastPath())
	}
	if !strings.Contains(upstream.lastBody(), `"image_url"`) || strings.Contains(upstream.lastBody(), `"image_data"`) {
		t.Fatalf("url edit body=%s", upstream.lastBody())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"make it blue","image":"data:image/png;base64,abcd"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("b64 edit status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(upstream.lastBody(), `"image_data"`) || !strings.Contains(upstream.lastBody(), `"abcd"`) {
		t.Fatalf("b64 edit body=%s", upstream.lastBody())
	}
}

func TestImageGenerationMaps14401(t *testing.T) {
	srv := testServer(t, true, "", "cbp_test")
	seedBothSites(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: &imageUpstream{status: http.StatusOK, body: `{"code":14401,"msg":"route config not found"}`}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"hunyuan-image-alpha","prompt":"x"}`))
	req.Header.Set("Authorization", "Bearer cbp_test")
	req.Header.Set("Content-Type", "application/json")
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "14401") {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestModelsCatalogMarksImageGeneration(t *testing.T) {
	srv := testServer(t, false, "", "")
	seedBothSites(t, srv)
	srv.Svc.Provider.HTTP = &http.Client{Transport: catalogWithImageTransport{}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []struct {
			ID   string   `json:"id"`
			Mode string   `json:"mode"`
			Tags []string `json:"tags"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range payload.Data {
		if item.ID == "hunyuan-image-alpha" {
			found = true
			if item.Mode != "image_generation" {
				t.Fatalf("mode=%q tags=%v", item.Mode, item.Tags)
			}
		}
	}
	if !found {
		t.Fatalf("missing hunyuan-image-alpha in %s", rec.Body.String())
	}
}

type imageUpstream struct {
	mu     sync.Mutex
	status int
	body   string
	paths  []string
	bodies []string
}

func (t *imageUpstream) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet || req.Body == nil {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Status:     http.StatusText(http.StatusNotFound),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":"not found"}`)),
			Request:    req,
		}, nil
	}
	raw, _ := io.ReadAll(req.Body)
	t.mu.Lock()
	t.paths = append(t.paths, req.URL.Path)
	t.bodies = append(t.bodies, string(raw))
	t.mu.Unlock()
	header := make(http.Header)
	header.Set("Content-Type", "text/event-stream")
	return &http.Response{
		StatusCode: t.status,
		Status:     http.StatusText(t.status),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(t.body)),
		Request:    req,
	}, nil
}

func (t *imageUpstream) lastPath() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.paths) == 0 {
		return ""
	}
	return t.paths[len(t.paths)-1]
}

func (t *imageUpstream) lastBody() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.bodies) == 0 {
		return ""
	}
	return t.bodies[len(t.bodies)-1]
}

type catalogWithImageTransport struct{}

func (catalogWithImageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	rows := []map[string]any{
		{"id": "deepseek-v4.1-flash", "name": "flash"},
		{"id": "hunyuan-image-alpha", "name": "Hunyuan", "tags": []any{"text-to-image"}},
	}
	body, _ := json.Marshal(map[string]any{"models": rows})
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     http.StatusText(http.StatusOK),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(string(body))),
		Request:    req,
	}, nil
}

type recordingUpstreamTransport struct {
	mu    sync.Mutex
	chats []string
}

func (t *recordingUpstreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if strings.Contains(req.URL.Path, "chat") {
		t.mu.Lock()
		t.chats = append(t.chats, token)
		t.mu.Unlock()
		header.Set("Content-Type", "text/event-stream")
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     header,
			Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")),
			Request:    req,
		}, nil
	}
	header.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     http.StatusText(http.StatusOK),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{}}`)),
		Request:    req,
	}, nil
}

func (t *recordingUpstreamTransport) chatTokens() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string{}, t.chats...)
}

type catalogByHostTransport struct{}

func (catalogByHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	ids := []string{"deepseek-v4.1-flash", "gpt-5"}
	if token == "token-domestic" || strings.Contains(req.URL.Host, ".cn") {
		ids = []string{"deepseek-v4.1-flash", "glm-5.3-flash"}
	}
	rows := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, map[string]any{"id": id, "name": id})
	}
	body, _ := json.Marshal(map[string]any{"models": rows})
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     http.StatusText(http.StatusOK),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(string(body))),
		Request:    req,
	}, nil
}

func TestClientConfigIncludesBoundAPIKeys(t *testing.T) {
	srv := testServerCfg(t, config.Config{
		APIKey:        "cbp_primary",
		RequireAPIKey: true,
		APIKeys:       config.ParseAPIKeys("cbp_aaa:global,cbp_bbb:domestic"),
	})
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/client-config", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		OK               bool   `json:"ok"`
		APIKey           string `json:"apiKey"`
		APIKeyPreview    string `json:"apiKeyPreview"`
		APIKeyConfigured bool   `json:"apiKeyConfigured"`
		APIKeys          []struct {
			Site       string `json:"site"`
			Preview    string `json:"preview"`
			Configured bool   `json:"configured"`
			Key        string `json:"key"`
		} `json:"apiKeys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.APIKey != "cbp_primary" || !payload.APIKeyConfigured || payload.APIKeyPreview == "" {
		t.Fatalf("primary apiKey shape changed: %+v", payload)
	}
	if len(payload.APIKeys) != 2 {
		t.Fatalf("apiKeys=%d want 2 body=%s", len(payload.APIKeys), rec.Body.String())
	}
	byKey := map[string]string{}
	for _, item := range payload.APIKeys {
		if !item.Configured || item.Preview == "" || item.Key == "" {
			t.Fatalf("bound key incomplete: %+v", item)
		}
		byKey[item.Key] = item.Site
	}
	if byKey["cbp_aaa"] != "global" || byKey["cbp_bbb"] != "domestic" {
		t.Fatalf("apiKeys=%v", byKey)
	}
}

func TestGenerateAndDeleteBoundAPIKey(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), "proxy.env")
	t.Setenv("CODEBUDDY_PROXY_ENV_FILE", envPath)
	srv := testServerCfg(t, config.Config{
		APIKey:  "cbp_primary",
		APIKeys: config.ParseAPIKeys("cbp_old:global"),
	})

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/client-config/bound-keys", strings.NewReader(`{"site":"domestic"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("generate status=%d body=%s", rec.Code, rec.Body.String())
	}
	var generated struct {
		OK      bool   `json:"ok"`
		APIKey  string `json:"apiKey"`
		APIKeys []struct {
			Site string `json:"site"`
			Key  string `json:"key"`
		} `json:"apiKeys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &generated); err != nil {
		t.Fatal(err)
	}
	if generated.APIKey != "cbp_primary" {
		t.Fatalf("primary apiKey mutated: %q", generated.APIKey)
	}
	newKey := ""
	for _, item := range generated.APIKeys {
		if item.Key != "cbp_old" {
			newKey = item.Key
		}
	}
	if newKey == "" || !strings.HasPrefix(newKey, "cbp_") {
		t.Fatalf("missing generated bound key: %+v", generated.APIKeys)
	}

	envRaw, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	envText := string(envRaw)
	if !strings.Contains(envText, "CODEBUDDY_PROXY_API_KEYS=") {
		t.Fatalf("env missing CODEBUDDY_PROXY_API_KEYS: %s", envText)
	}
	parsed := config.ParseAPIKeys(envAPIKeysValue(envText))
	gotKeys := map[string]string{}
	for _, b := range parsed {
		gotKeys[b.Key] = b.Site
	}
	if gotKeys["cbp_old"] != "global" || gotKeys[newKey] != "domestic" {
		t.Fatalf("env bindings=%v", gotKeys)
	}

	cfg := srv.Svc.Config()
	if ok, site := cfg.LookupAPIKey("cbp_old"); !ok || site != "global" {
		t.Fatalf("old key lookup=(%v,%q)", ok, site)
	}
	if ok, site := cfg.LookupAPIKey(newKey); !ok || site != "domestic" {
		t.Fatalf("new key lookup=(%v,%q)", ok, site)
	}
	if ok, _ := cfg.LookupAPIKey("cbp_primary"); !ok {
		t.Fatal("primary key should still authenticate")
	}

	del := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:32126/direct-admin/api/client-config/bound-keys", strings.NewReader(`{"key":"`+newKey+`"}`))
	del.Header.Set("Content-Type", "application/json")
	delRec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(delRec, del)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	cfg = srv.Svc.Config()
	if ok, _ := cfg.LookupAPIKey(newKey); ok {
		t.Fatal("deleted bound key still authenticates")
	}
	if ok, site := cfg.LookupAPIKey("cbp_old"); !ok || site != "global" {
		t.Fatalf("remaining bound key lookup=(%v,%q)", ok, site)
	}
	if ok, _ := cfg.LookupAPIKey("cbp_primary"); !ok {
		t.Fatal("primary key must not be deleted by bound-key list")
	}
	envRaw, err = os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(envRaw), newKey) {
		t.Fatalf("deleted key still in env: %s", envRaw)
	}
}

func TestAdminStatusDoesNotHitBillingByDefault(t *testing.T) {
	srv := testServer(t, false, "", "")
	seedBothSites(t, srv)
	transport := &adminCreditsTransport{}
	srv.Svc.Provider.HTTP = &http.Client{Transport: transport}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if n := transport.billingCount(); n != 0 {
		t.Fatalf("plain status must not hit billing, got %d calls", n)
	}
	if strings.Contains(rec.Body.String(), `"creditsRefreshed":true`) {
		t.Fatalf("plain status must not claim credits refreshed: %s", rec.Body.String())
	}
}

func TestAdminStatusFreshRefreshesCreditsFromUpstream(t *testing.T) {
	srv := testServer(t, false, "", "")
	seedBothSites(t, srv)
	transport := &adminCreditsTransport{remaining: 88}
	srv.Svc.Provider.HTTP = &http.Client{Transport: transport}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status?fresh=1", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if n := transport.billingCount(); n == 0 {
		t.Fatal("fresh=1 must hit upstream billing")
	}
	var payload struct {
		CreditsRefreshed bool `json:"creditsRefreshed"`
		AccountUsages    []struct {
			OK        bool   `json:"ok"`
			AccountID string `json:"accountId"`
			Credits   *struct {
				Remaining *float64 `json:"remaining"`
			} `json:"credits"`
		} `json:"accountUsages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if !payload.CreditsRefreshed {
		t.Fatalf("creditsRefreshed missing: %s", rec.Body.String())
	}
	found := false
	for _, item := range payload.AccountUsages {
		if item.OK && item.Credits != nil && item.Credits.Remaining != nil && *item.Credits.Remaining == 88 {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("fresh status missing live credits: %s", rec.Body.String())
	}
}

func TestAdminPageRefreshButtonRequestsFreshCredits(t *testing.T) {
	html := admin.PageHTML()
	if !strings.Contains(html, "/direct-admin/api/status") {
		t.Fatal("admin page must query /direct-admin/api/status")
	}
	if !strings.Contains(html, "?fresh=1") {
		t.Fatal("refresh button must be able to request status?fresh=1")
	}
	if strings.Contains(html, "setInterval(function(){ refreshStatus(true)") {
		t.Fatal("15s poll must not pass fresh=true")
	}
}

func TestAdminPageStatusPillsDoNotWrapInternally(t *testing.T) {
	html := admin.PageHTML()
	if !strings.Contains(html, ".pill{") || !strings.Contains(html, "white-space:nowrap") {
		t.Fatal("status pills must keep white-space:nowrap so long health text cannot break each label")
	}
	if !strings.Contains(html, "flex-shrink:0") && !strings.Contains(html, "flex:0 0 auto") {
		t.Fatal("pillrow/pills must not shrink into per-character wrapping")
	}
	if !strings.Contains(html, `content="`+admin.UIRevision+`"`) {
		t.Fatalf("cbp-ui-revision meta must match UIRevision %q", admin.UIRevision)
	}
	if admin.UIRevision == "2026.09.22-chat-test" {
		t.Fatal("UIRevision must bump when status-bar CSS changes")
	}
}

type adminCreditsTransport struct {
	mu        sync.Mutex
	billing   int
	remaining float64
}

func (t *adminCreditsTransport) billingCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.billing
}

func (t *adminCreditsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	if strings.Contains(req.URL.Path, "get-user-resource") {
		t.mu.Lock()
		t.billing++
		remain := t.remaining
		t.mu.Unlock()
		body := fmt.Sprintf(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CapacityRemain":%g,"CapacitySize":1000,"CapacityUsed":0,"CapacityType":1}]}}}}`, remain)
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	if strings.Contains(req.URL.Path, "get-dosage-notify") {
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"dosageNotifyCode":0}}`)), Request: req}, nil
	}
	header.Set("Content-Type", "text/plain")
	return &http.Response{StatusCode: http.StatusUnauthorized, Header: header, Body: io.NopCloser(strings.NewReader("Authorization Required")), Request: req}, nil
}

func envAPIKeysValue(envText string) string {
	for _, line := range strings.Split(envText, "\n") {
		line = strings.TrimSpace(line)
		if key, val, ok := strings.Cut(line, "="); ok && strings.TrimSpace(key) == "CODEBUDDY_PROXY_API_KEYS" {
			return strings.Trim(strings.TrimSpace(val), `"'`)
		}
	}
	return ""
}

// 回归：所有造 Server 的测试助手都必须隔离 .env。
//
// 背景：2026-11-28 的评审跑测试时，checkin / tok 两个助手把配置写进了
// /home/ova/.codebuddy/proxy.env（ResolveEnvFilePath 的兜底路径）。
// 这条测试逐个构造助手，确认写入目标已不在真实 HOME 下 —— 新增助手
// 忘了调 isolateEnvFile 时，这里会直接红。
func TestTestHelpersIsolateEnvFile(t *testing.T) {
	// 模拟开发者 shell 里 export 了真实配置路径：助手必须覆盖它。
	realish := "/home/ova/.codebuddy/proxy.env"
	t.Setenv("CODEBUDDY_PROXY_ENV_FILE", realish)
	if srv := testServer(t, false, "", ""); srv == nil {
		t.Fatal("server 为 nil")
	}
	got := config.ResolveEnvFilePath()
	if got == realish {
		t.Fatalf("测试仍然指向真实 .env：%s（会污染开发者配置）", got)
	}
	tmpRoot := strings.TrimRight(os.TempDir(), string(os.PathSeparator)) + string(os.PathSeparator)
	if !strings.HasPrefix(got, tmpRoot) {
		t.Fatalf("测试 .env 不在临时目录：%s", got)
	}
}
