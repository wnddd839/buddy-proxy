package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestWireProfileDiagnosticEndpoint(t *testing.T) {
	cfg := config.Config{
		Host: "127.0.0.1", Port: 32126,
		AccountsPath: t.TempDir() + "/accounts.json",
		Site:         "domestic",
		Transport:    config.DefaultTransport,
		APIKey:       "secret-api-key",
		WireProfile:  config.WireProfileWorkBuddyCLI,
	}
	srv := testServerCfg(t, cfg)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/wire-profile", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		OK          bool     `json:"ok"`
		WireProfile string   `json:"wireProfile"`
		HeaderNames []string `json:"headerNames"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.OK || payload.WireProfile != config.WireProfileWorkBuddyCLI {
		t.Fatalf("payload=%+v", payload)
	}
	if !reflect.DeepEqual(payload.HeaderNames, provider.WireHeaderNames(config.WireProfileWorkBuddyCLI)) {
		t.Fatalf("headerNames=%v", payload.HeaderNames)
	}
	// 只读诊断绝不泄漏配置值/凭据。
	for _, secret := range []string{"secret-api-key", "Bearer", "REDACTED"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("diagnostic endpoint leaked sensitive value %q: %s", secret, rec.Body.String())
		}
	}
}

func TestWireProfileDiagnosticEndpointDefaultsLegacy(t *testing.T) {
	cfg := config.Config{
		Host: "127.0.0.1", Port: 32126,
		AccountsPath: t.TempDir() + "/accounts.json",
		Site:         "domestic",
		Transport:    config.DefaultTransport,
	}
	srv := testServerCfg(t, cfg)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/wire-profile", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["wireProfile"] != config.WireProfileLegacy {
		t.Fatalf("wireProfile=%v", payload["wireProfile"])
	}
}
