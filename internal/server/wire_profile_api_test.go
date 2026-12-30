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

func wireProfileDiagnosticGet(t *testing.T, cfg config.Config) (int, map[string]any, string) {
	t.Helper()
	srv := testServerCfg(t, cfg)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/wire-profile", nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode body: %v body=%s", err, rec.Body.String())
	}
	return rec.Code, payload, rec.Body.String()
}

func TestWireProfileDiagnosticEndpoint(t *testing.T) {
	code, payload, raw := wireProfileDiagnosticGet(t, config.Config{
		Host: "127.0.0.1", Port: 32126,
		AccountsPath: t.TempDir() + "/accounts.json",
		Site:         "domestic",
		Transport:    config.DefaultTransport,
		APIKey:       "secret-api-key",
		Product:      "workbuddy",
		WireProfile:  config.WireProfileWorkBuddyCLI,
	})
	if code != http.StatusOK {
		t.Fatalf("status=%d body=%s", code, raw)
	}
	if payload["ok"] != true {
		t.Fatalf("payload=%v", payload)
	}
	if payload["effectiveProfile"] != config.WireProfileWorkBuddyCLI || payload["wireProfile"] != config.WireProfileWorkBuddyCLI {
		t.Fatalf("effective profile mismatch: %v", payload)
	}
	if payload["configuredProfile"] != config.WireProfileWorkBuddyCLI {
		t.Fatalf("configured profile mismatch: %v", payload)
	}
	if _, ok := payload["protoStats"].(map[string]any); !ok {
		t.Fatalf("protoStats missing/invalid: %v", payload["protoStats"])
	}
	var headerNames []string
	if rawNames, ok := payload["headerNames"].([]any); ok {
		for _, v := range rawNames {
			headerNames = append(headerNames, v.(string))
		}
	}
	if !reflect.DeepEqual(headerNames, provider.WireHeaderNames(config.WireProfileWorkBuddyCLI)) {
		t.Fatalf("headerNames=%v", payload["headerNames"])
	}
	// 只读诊断绝不泄漏配置值/凭据。
	for _, secret := range []string{"secret-api-key", "Bearer", "REDACTED"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("diagnostic endpoint leaked sensitive value %q: %s", secret, raw)
		}
	}
}

func TestWireProfileDiagnosticCodebuddyProductEffectiveLegacy(t *testing.T) {
	// P3-2：product!=workbuddy 时即使配置 workbuddy-cli，effective 也必须是 legacy。
	code, payload, raw := wireProfileDiagnosticGet(t, config.Config{
		Host: "127.0.0.1", Port: 32126,
		AccountsPath: t.TempDir() + "/accounts.json",
		Site:         "domestic",
		Transport:    config.DefaultTransport,
		Product:      "codebuddy",
		WireProfile:  config.WireProfileWorkBuddyCLI,
	})
	if code != http.StatusOK {
		t.Fatalf("status=%d body=%s", code, raw)
	}
	if payload["effectiveProfile"] != config.WireProfileLegacy || payload["wireProfile"] != config.WireProfileLegacy {
		t.Fatalf("codebuddy must be effective legacy: %v", payload)
	}
	if payload["configuredProfile"] != config.WireProfileWorkBuddyCLI {
		t.Fatalf("configured profile must stay workbuddy-cli: %v", payload)
	}
	var headerNames []string
	if rawNames, ok := payload["headerNames"].([]any); ok {
		for _, v := range rawNames {
			headerNames = append(headerNames, v.(string))
		}
	}
	if !reflect.DeepEqual(headerNames, provider.WireHeaderNames(config.WireProfileLegacy)) {
		t.Fatalf("headerNames must follow effective legacy: %v", headerNames)
	}
}

func TestWireProfileDiagnosticEndpointDefaultsLegacy(t *testing.T) {
	code, payload, raw := wireProfileDiagnosticGet(t, config.Config{
		Host: "127.0.0.1", Port: 32126,
		AccountsPath: t.TempDir() + "/accounts.json",
		Site:         "domestic",
		Transport:    config.DefaultTransport,
	})
	if code != http.StatusOK {
		t.Fatalf("status=%d body=%s", code, raw)
	}
	if payload["effectiveProfile"] != config.WireProfileLegacy || payload["configuredProfile"] != config.WireProfileLegacy || payload["wireProfile"] != config.WireProfileLegacy {
		t.Fatalf("default payload=%v", payload)
	}
}
