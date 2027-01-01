package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpdateManagementAuthorization(t *testing.T) {
	for _, path := range []string{"update", "update/check", "update/install", "update/cancel"} {
		t.Run(path, func(t *testing.T) {
			s := testServer(t, false, "synthetic-admin", "")
			method := "POST"
			if path == "update" {
				method = "GET"
			}
			run := func(auth, foreign bool) int {
				r := httptest.NewRequest(method, "http://localhost/direct-admin/api/"+path, nil)
				if auth {
					r.SetBasicAuth("admin", "synthetic-admin")
				}
				if foreign {
					r.Header.Set("Origin", "https://evil.invalid")
				}
				w := httptest.NewRecorder()
				s.HTTP.Handler.ServeHTTP(w, r)
				return w.Code
			}
			if code := run(false, false); code != 401 {
				t.Fatalf("anonymous %d", code)
			}
			if method == "POST" && run(true, true) != 403 {
				t.Fatal("cross origin mutation accepted")
			}
			if code := run(true, false); code == 404 || code == 401 {
				t.Fatalf("missing authorized route %d", code)
			}
		})
	}
}

func TestUpdateOpenAdminAndNoClientInput(t *testing.T) {
	s := testServer(t, false, "", "")
	r := httptest.NewRequest("GET", "/direct-admin/api/update", nil)
	w := httptest.NewRecorder()
	s.HTTP.Handler.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("open admin status %d", w.Code)
	}
	r = httptest.NewRequest("POST", "/direct-admin/api/update/install", strings.NewReader(`{"url":"http://evil.invalid","path":"other","command":"evil"}`))
	addSameOriginAdminHeaders(r)
	w = httptest.NewRecorder()
	s.HTTP.Handler.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatalf("client input must be rejected: %d", w.Code)
	}
}

func TestUpdateDockerModeHTTPGuidesHostCommand(t *testing.T) {
	t.Setenv("CODEBUDDY_PROXY_CONTAINER", "1")
	s := testServer(t, false, "synthetic-admin", "")
	r := httptest.NewRequest("GET", "/direct-admin/api/update", nil)
	r.SetBasicAuth("admin", "synthetic-admin")
	w := httptest.NewRecorder()
	s.HTTP.Handler.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("docker update status %d", w.Code)
	}
	var got struct {
		Mode    string `json:"mode"`
		Command string `json:"command"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("docker update status json: %v (%s)", err, w.Body.String())
	}
	if got.Mode != "docker" || got.Command != "docker compose pull && docker compose up -d --no-build" {
		t.Fatalf("docker update status = %+v", got)
	}
	r = httptest.NewRequest("POST", "/direct-admin/api/update/install", nil)
	r.SetBasicAuth("admin", "synthetic-admin")
	addSameOriginAdminHeaders(r)
	w = httptest.NewRecorder()
	s.HTTP.Handler.ServeHTTP(w, r)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "docker compose pull") || !strings.Contains(w.Body.String(), "\"mode\":\"docker\"") {
		t.Fatalf("docker self-install response = %d %s", w.Code, w.Body.String())
	}
}
