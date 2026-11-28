package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// 与 doAdminRequest 相同，但可带 Basic Auth（密码端点本身就是改鉴权状态的，
// 设置密码之后的每个请求都必须显式带/不带凭证来验证 401 行为）。
func doAdminRequestAuth(t *testing.T, srv *Server, method, path, body, user, pass string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" || pass != "" {
		req.SetBasicAuth(user, pass)
	}
	rec := httptest.NewRecorder()
	srv.handleAdminAPIEntry(rec, req)
	return rec
}

// 全流程：免密 → 设置密码 → 401/200 鉴权行为 → 控制字符拒绝 → 关闭密码 → 旧版别名冲突。
func TestAdminPasswordLifecycle(t *testing.T) {
	// 开发者机器上若真设了旧版别名，关闭密码这步会被 409 挡住 —— 显式清空保证确定性。
	t.Setenv("CURSOR_DIRECT_ADMIN_PASSWORD", "")
	t.Setenv("CURSOR_GATEWAY_ADMIN_PASSWORD", "")
	srv := testServer(t, false, "", "")
	envPath := os.Getenv("CODEBUDDY_PROXY_ENV_FILE")
	if envPath == "" {
		t.Fatal("testServer 必须隔离 .env 路径")
	}

	// 1. 免密状态下设置密码。
	rec := doAdminRequestAuth(t, srv, http.MethodPost, "/direct-admin/api/admin-password", `{"password":"s3cret-pass"}`, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("设置密码状态码 %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "s3cret-pass") {
		t.Fatalf("响应绝不可回显密码: %s", rec.Body.String())
	}

	// 未认证 → 401；正确 Basic Auth → 200 enabled=true。
	rec = doAdminRequestAuth(t, srv, http.MethodGet, "/direct-admin/api/admin-password", "", "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未认证应 401，实际 %d", rec.Code)
	}
	rec = doAdminRequestAuth(t, srv, http.MethodGet, "/direct-admin/api/admin-password", "", "admin", "s3cret-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("带密码应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		OK      bool   `json:"ok"`
		Enabled bool   `json:"enabled"`
		Note    string `json:"note"`
		EnvFile string `json:"envFile"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Enabled {
		t.Fatal("设置密码后 enabled 应为 true")
	}
	if strings.Contains(rec.Body.String(), "s3cret-pass") {
		t.Fatalf("GET 响应绝不可包含密码: %s", rec.Body.String())
	}
	// .env 必须落盘，重启后仍生效。
	raw, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "CODEBUDDY_PROXY_ADMIN_PASSWORD=") {
		t.Fatalf(".env 未持久化密码键：%s", raw)
	}

	// 3. 控制字符必须 400，且密码保持不变（未认证依然 401）。
	rec = doAdminRequestAuth(t, srv, http.MethodPost, "/direct-admin/api/admin-password", `{"password":"a\nb"}`, "admin", "s3cret-pass")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("含换行应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	rec = doAdminRequestAuth(t, srv, http.MethodGet, "/direct-admin/api/admin-password", "", "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("400 后密码不应被改动，未认证仍应 401，实际 %d", rec.Code)
	}

	// 2. 带认证关闭密码 → 200 enabled=false；未认证请求恢复 200。
	rec = doAdminRequestAuth(t, srv, http.MethodPost, "/direct-admin/api/admin-password", `{"password":""}`, "admin", "s3cret-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("关闭密码状态码 %d: %s", rec.Code, rec.Body.String())
	}
	rec = doAdminRequestAuth(t, srv, http.MethodGet, "/direct-admin/api/admin-password", "", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("关闭后未认证应 200，实际 %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Enabled {
		t.Fatal("关闭后 enabled 应为 false")
	}
}

// 旧版环境变量别名仍有效时，清空密码必须 409 —— 否则重启后旧变量悄悄复活密码。
func TestAdminPasswordDisableBlockedByLegacyAlias(t *testing.T) {
	t.Setenv("CURSOR_GATEWAY_ADMIN_PASSWORD", "")
	t.Setenv("CURSOR_DIRECT_ADMIN_PASSWORD", "legacy-pw")
	srv := testServer(t, false, "", "")
	rec := doAdminRequestAuth(t, srv, http.MethodPost, "/direct-admin/api/admin-password", `{"password":""}`, "", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("旧别名存在时关闭密码应 409，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "CURSOR_DIRECT_ADMIN_PASSWORD") {
		t.Fatalf("409 响应应点名旧变量：%s", rec.Body.String())
	}
}
