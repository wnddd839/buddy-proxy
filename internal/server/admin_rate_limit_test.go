package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func adminAuthRequest(t *testing.T, srv *Server, method, path, ip, pass string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if method == http.MethodGet && path == "/direct-admin/" {
		req = httptest.NewRequest(method, "http://127.0.0.1:32126/direct-admin/", nil)
	} else {
		req = httptest.NewRequest(method, "http://127.0.0.1:32126"+path, nil)
	}
	req.RemoteAddr = ip + ":43210"
	if pass != "" {
		req.SetBasicAuth("admin", pass)
	}
	addSameOriginAdminHeaders(req)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	return rec
}

func TestAdminAuthRateLimitBlocksWrongPasswordsPerIP(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	now := time.Unix(1_800_000_000, 0)
	srv.adminAuth.now = func() time.Time { return now }

	paths := []string{"/direct-admin/api/status", "/direct-admin/"}
	for i := 0; i < 5; i++ {
		rec := adminAuthRequest(t, srv, http.MethodGet, paths[i%len(paths)], "203.0.113.5", "wrong-pass")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status=%d body=%s", i+1, rec.Code, rec.Body.String())
		}
	}
	// 锁定期内即使密码正确也必须拒绝，且不得继续校验密码。
	rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "admin-pass")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked status=%d want 429 body=%s", rec.Code, rec.Body.String())
	}
	secs, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || secs < 1 {
		t.Fatalf("Retry-After=%q err=%v", rec.Header().Get("Retry-After"), err)
	}
	if !strings.Contains(rec.Body.String(), "too many") {
		t.Fatalf("429 body=%s", rec.Body.String())
	}
	// 同一 IP 访问页面也被同一限速覆盖。
	if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/", "203.0.113.5", "admin-pass"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked page status=%d want 429", rec.Code)
	}
	// 其他来源 IP 不受影响。
	if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.6", "admin-pass"); rec.Code != http.StatusOK {
		t.Fatalf("other ip status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 冷却过去后正确密码恢复，成功认证重置计数。
	now = now.Add(3 * time.Second)
	if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "admin-pass"); rec.Code != http.StatusOK {
		t.Fatalf("after cooldown status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "wrong-pass"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("post-reset failure status=%d want 401", rec.Code)
	}
	// 再累计到 5 次失败触发 2s 冷却；冷却后继续失败，退避加倍到 4s。
	for i := 0; i < 3; i++ {
		if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "wrong-pass"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d after reset status=%d", i+2, rec.Code)
		}
	}
	rec = adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "wrong-pass")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("5th failure after reset status=%d", rec.Code)
	}
	rec = adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "wrong-pass")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("first cooldown status=%d want 429", rec.Code)
	}
	now = now.Add(3 * time.Second)
	if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "wrong-pass"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("post-cooldown failure status=%d want 401", rec.Code)
	}
	rec = adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "203.0.113.5", "wrong-pass")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("backoff status=%d want 429", rec.Code)
	}
	secs, err = strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || secs < 4 {
		t.Fatalf("growing Retry-After=%q err=%v", rec.Header().Get("Retry-After"), err)
	}
}

func TestAdminAuthRateLimitCoversLoopback(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	for i := 0; i < 5; i++ {
		if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "127.0.0.1", "nope-pass"+fmt.Sprint(i)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("loopback attempt %d status=%d", i+1, rec.Code)
		}
	}
	if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "127.0.0.1", "admin-pass"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("loopback brute force not limited: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminAuthSuccessResetsFailureBudget(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	for round := 0; round < 3; round++ {
		for i := 0; i < 4; i++ {
			if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "198.51.100.10", "wrong-pass"); rec.Code != http.StatusUnauthorized {
				t.Fatalf("round %d failure %d status=%d", round, i+1, rec.Code)
			}
		}
		if rec := adminAuthRequest(t, srv, http.MethodGet, "/direct-admin/api/status", "198.51.100.10", "admin-pass"); rec.Code != http.StatusOK {
			t.Fatalf("round %d normal admin auth blocked: status=%d body=%s", round, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminPasswordRejectsShortAndWeakPasswords(t *testing.T) {
	isolateAdminPasswordConfig(t)
	srv := testServerCfg(t, config.Load())
	// 先设置一个合法密码，确保后续修改走认证路径。
	if rec := doAdminRequestAuth(t, srv, http.MethodPost, adminPasswordPath, `{"password":"strong-pass-1"}`, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("setup status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, pw := range []string{"short", "1234567", "aaaaaaaa", "password", "PASSWORD", "12345678", "qwertyuiop", "admin123"} {
		body := fmt.Sprintf(`{"password":%q}`, pw)
		rec := doAdminRequestAuth(t, srv, http.MethodPost, adminPasswordPath, body, "admin", "strong-pass-1")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("weak password %q accepted: status=%d body=%s", pw, rec.Code, rec.Body.String())
		}
	}
	if live := srv.Svc.Config().AdminPassword; live != "strong-pass-1" {
		t.Fatalf("weak password changed live password to %q", live)
	}
}

func TestAdminClientIPTrustsProxyHeadersOnlyFromLoopback(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	if got := adminClientIP(req); got != "127.0.0.1" {
		t.Fatalf("loopback default got=%q", got)
	}
	req.Header.Set("X-Real-IP", "203.0.113.77")
	if got := adminClientIP(req); got != "203.0.113.77" {
		t.Fatalf("X-Real-IP got=%q", got)
	}
	req.Header.Del("X-Real-IP")
	req.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.78")
	if got := adminClientIP(req); got != "203.0.113.78" {
		t.Fatalf("XFF rightmost got=%q", got)
	}
	req.RemoteAddr = "198.51.100.9:1111"
	if got := adminClientIP(req); got != "198.51.100.9" {
		t.Fatalf("public remote must ignore proxy headers, got=%q", got)
	}
}

func TestAdminAuthRateLimitIsolatesRealClientIPBehindProxy(t *testing.T) {
	srv := testServer(t, false, "admin-pass", "")
	attackerReq := func(pass string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("X-Real-IP", "203.0.113.50")
		req.SetBasicAuth("admin", pass)
		addSameOriginAdminHeaders(req)
		rec := httptest.NewRecorder()
		srv.HTTP.Handler.ServeHTTP(rec, req)
		return rec
	}
	for i := 0; i < 5; i++ {
		if rec := attackerReq("wrong-pass"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d", i+1, rec.Code)
		}
	}
	if rec := attackerReq("admin-pass"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attacker should be rate limited, status=%d", rec.Code)
	}
	adminReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
	adminReq.RemoteAddr = "127.0.0.1:43210"
	adminReq.Header.Set("X-Real-IP", "198.51.100.99")
	adminReq.SetBasicAuth("admin", "admin-pass")
	addSameOriginAdminHeaders(adminReq)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, adminReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin behind same proxy must not be locked out: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
