package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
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
	addSameOriginAdminHeaders(req)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	return rec
}

const adminPasswordPath = "/direct-admin/api/admin-password"
const adminPasswordKey = "CODEBUDDY_PROXY_ADMIN_PASSWORD"

func isolateAdminPasswordConfig(t *testing.T) string {
	t.Helper()
	envPath := filepath.Join(isolateConfigHome(t), "primary.env")
	t.Setenv("CODEBUDDY_PROXY_ENV_FILE", envPath)
	t.Setenv(adminPasswordKey, "")
	t.Setenv("CURSOR_DIRECT_ADMIN_PASSWORD", "")
	t.Setenv("CURSOR_GATEWAY_ADMIN_PASSWORD", "")
	return envPath
}

// 全流程：免密 → 设置 → 认证 → 拒绝非法请求 → 关闭，重启读取的密码始终一致。
func TestAdminPasswordLifecycle(t *testing.T) {
	isolateAdminPasswordConfig(t)
	srv := testServerCfg(t, config.Load())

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
	if config.Load().AdminPassword != "s3cret-pass" || os.Getenv(adminPasswordKey) != "" {
		t.Fatal("重启必须从 .env 读取新密码，而不是从进程环境继承")
	}

	for _, body := range []string{`{}`, `null`, `{"password":null}`, `{"password":123}`, `{"password":""} invalid`,
		`{"password":"   "}`, `{"password":" edge"}`, `{"password":"edge "}`, `{"password":"a\nb"}`, `{"password":"` + strings.Repeat("x", 1025) + `"}`} {
		rec = doAdminRequestAuth(t, srv, http.MethodPost, adminPasswordPath, body, "admin", "s3cret-pass")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("非法请求应返回 400，实际 %d: %s", rec.Code, rec.Body.String())
		}
	}
	if live, disk := srv.Svc.Config().AdminPassword, config.Load().AdminPassword; live != "s3cret-pass" || disk != live {
		t.Fatal("拒绝请求不应改变运行时或落盘密码")
	}

	// 带认证关闭密码 → 200 enabled=false；未认证请求恢复 200。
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
	if got.Enabled || config.Load().AdminPassword != "" {
		t.Fatal("关闭后必须保持免密，重启不能恢复密码")
	}
}

func TestAdminPasswordRejectsEnvironmentConflicts(t *testing.T) {
	for _, tc := range []struct {
		name, key, path string
		requests        []string
	}{
		{"进程主变量", adminPasswordKey, "", []string{`{"password":""}`, `{"password":"new-pass"}`}},
		{"进程旧变量", "CURSOR_DIRECT_ADMIN_PASSWORD", "", []string{`{"password":""}`}},
		{"备用 env 主变量", adminPasswordKey, ".env", []string{`{"password":""}`}},
		{"备用 env 旧变量", "CURSOR_GATEWAY_ADMIN_PASSWORD", ".env", []string{`{"password":""}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := isolateAdminPasswordConfig(t)
			if tc.path == "" {
				t.Setenv(tc.key, "original-pass")
			} else if err := os.WriteFile(tc.path, []byte("export "+tc.key+" = \"original-pass\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			srv := testServerCfg(t, config.Load())
			for _, body := range tc.requests {
				rec := doAdminRequestAuth(t, srv, http.MethodPost, adminPasswordPath, body, "admin", "original-pass")
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), tc.key) {
					t.Fatalf("应返回 409 并点名冲突变量，实际 %d: %s", rec.Code, rec.Body.String())
				}
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatalf("冲突不应写入目标 env，stat: %v", err)
			}
			if srv.Svc.Config().AdminPassword != "original-pass" {
				t.Fatal("冲突不应改变运行时密码")
			}
			if tc.path != "" {
				if err := os.Remove(tc.path); err != nil {
					t.Fatal(err)
				}
				rec := doAdminRequestAuth(t, srv, http.MethodPost, adminPasswordPath, `{"password":""}`, "admin", "original-pass")
				if rec.Code != http.StatusOK || config.Load().AdminPassword != "" {
					t.Fatalf("移除备用配置后应能持久关闭，实际 %d: %s", rec.Code, rec.Body.String())
				}
			}
		})
	}
}

func TestAdminPasswordConcurrentRotation(t *testing.T) {
	envPath := isolateAdminPasswordConfig(t)
	if err := os.WriteFile(envPath, []byte(adminPasswordKey+"=original-pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := testServerCfg(t, config.Load())
	// 先让两个请求都通过初次认证并开始读 body，再依次交付完整请求。
	var writers [2]*io.PipeWriter
	var results [2]chan int
	for i := range writers {
		body, writer := io.Pipe()
		t.Cleanup(func() { _ = writer.Close() })
		writers[i] = writer
		result := make(chan int, 1)
		results[i] = result
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, adminPasswordPath, body)
		req.SetBasicAuth("admin", "original-pass")
		addSameOriginAdminHeaders(req)
		go func() {
			defer body.Close()
			rec := httptest.NewRecorder()
			srv.HTTP.Handler.ServeHTTP(rec, req)
			result <- rec.Code
		}()
		if _, err := io.WriteString(writer, "{"); err != nil {
			t.Fatal(err)
		}
	}
	for i, tail := range []string{`"password":"first-pass"}`, `"password":"stale-pass"}`} {
		if _, err := io.WriteString(writers[i], tail); err != nil {
			t.Fatal(err)
		}
		_ = writers[i].Close()
		if got, want := <-results[i], []int{http.StatusOK, http.StatusUnauthorized}[i]; got != want {
			t.Fatalf("请求 %d 状态码 %d，预期 %d", i+1, got, want)
		}
	}
	if live, disk := srv.Svc.Config().AdminPassword, config.Load().AdminPassword; live != "first-pass" || disk != live {
		t.Fatal("运行时和落盘密码必须与唯一成功的请求一致")
	}
}
