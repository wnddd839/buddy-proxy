package httputil

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminMutationAllowed(t *testing.T) {
	get := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/status", nil)
	if !AdminMutationAllowed(get) {
		t.Fatal("GET should always be allowed")
	}

	postCLI := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", nil)
	if !AdminMutationAllowed(postCLI) {
		t.Fatal("CLI POST without Origin/Referer should be allowed")
	}

	postOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", nil)
	postOK.Host = "127.0.0.1:32126"
	postOK.Header.Set("Origin", "http://127.0.0.1:32126")
	if !AdminMutationAllowed(postOK) {
		t.Fatal("same-origin Origin should be allowed")
	}

	postBad := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", nil)
	postBad.Host = "127.0.0.1:32126"
	postBad.Header.Set("Origin", "https://evil.example")
	if AdminMutationAllowed(postBad) {
		t.Fatal("cross-origin Origin must be blocked")
	}

	postRefOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", nil)
	postRefOK.Host = "127.0.0.1:32126"
	postRefOK.Header.Set("Referer", "http://127.0.0.1:32126/direct-admin/")
	if !AdminMutationAllowed(postRefOK) {
		t.Fatal("same-origin Referer should be allowed")
	}
}

func TestAdminMutationRejectsMissingProvenanceOnPublicHost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		basic  bool
		bearer bool
	}{
		{name: "no auth"},
		{name: "basic auth", basic: true},
		{name: "bearer auth", bearer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "https://proxy.example.com/direct-admin/api/pool-site", nil)
			req.Host = "proxy.example.com"
			if tc.basic {
				req.SetBasicAuth("admin", "secret")
			}
			if tc.bearer {
				req.Header.Set("Authorization", "Bearer admin-secret")
			}
			want := tc.bearer
			if got := AdminMutationAllowed(req); got != want {
				t.Fatalf("missing Origin/Referer on public host: got=%v want=%v", got, want)
			}
		})
	}
}

func TestAdminMutationDoesNotTrustForwardedHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", nil)
	req.Host = "127.0.0.1:32126"
	req.Header.Set("X-Forwarded-Host", "evil.example")
	req.Header.Set("Origin", "https://evil.example")
	if AdminMutationAllowed(req) {
		t.Fatal("X-Forwarded-Host must not expand the CSRF allowlist")
	}
}

func TestAdminMutationChecksSecFetchSite(t *testing.T) {
	cases := []struct {
		site string
		want bool
	}{
		{"cross-site", false},
		{"same-site", false},
		{"none", false},
		{"same-origin", true},
	}
	for _, tc := range cases {
		t.Run(tc.site, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "https://proxy.example.com/direct-admin/api/pool-site", nil)
			req.Host = "proxy.example.com"
			req.Header.Set("Origin", "https://proxy.example.com")
			req.Header.Set("Sec-Fetch-Site", tc.site)
			if got := AdminMutationAllowed(req); got != tc.want {
				t.Fatalf("Sec-Fetch-Site=%q got=%v want=%v", tc.site, got, tc.want)
			}
		})
	}

	// Modern browsers send Sec-Fetch-Site: same-origin on same-origin fetches.
	req := httptest.NewRequest(http.MethodPost, "https://proxy.example.com/direct-admin/api/pool-site", nil)
	req.Host = "proxy.example.com"
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if !AdminMutationAllowed(req) {
		t.Fatal("same-origin Sec-Fetch-Site without Origin/Referer should be allowed")
	}
}

func TestAdminMutationRejectsNullOrigin(t *testing.T) {
	for _, host := range []string{"127.0.0.1:32126", "proxy.example.com"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/direct-admin/api/pool-site", nil)
		req.Host = host
		req.Header.Set("Origin", "null")
		if AdminMutationAllowed(req) {
			t.Fatalf("Origin:null must be rejected for host %s", host)
		}
	}
}

func TestAdminMutationAllowsLoopbackCLIWithoutProvenance(t *testing.T) {
	for _, host := range []string{"127.0.0.1:32126", "localhost:32126", "[::1]:32126"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/direct-admin/api/pool-site", nil)
		req.Host = host
		req.SetBasicAuth("admin", "secret")
		if !AdminMutationAllowed(req) {
			t.Fatalf("local CLI on %s should be allowed", host)
		}
	}
}

func TestAdminMutationAllowsConfiguredPublicOrigin(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/direct-admin/api/pool-site", nil)
	req.Host = "127.0.0.1:32126"
	req.Header.Set("Origin", "https://workbuddy.sepic.space")
	if AdminMutationAllowedFor(req, "https://workbuddy.sepic.space") == false {
		t.Fatal("configured public origin should be allowed behind a host-rewriting proxy")
	}
	if AdminMutationAllowed(req) {
		t.Fatal("unconfigured foreign origin must not be allowed")
	}
}

func TestReadJSONRejectsOversizedBody(t *testing.T) {
	raw := `{"model":"` + strings.Repeat("a", 200) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(raw))
	var dst map[string]any
	err := ReadJSONLimited(req, &dst, 64)
	if !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("err=%v want ErrBodyTooLarge", err)
	}
}

func TestReadJSONAcceptsSmallBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"auto"}`))
	var dst map[string]any
	if err := ReadJSONLimited(req, &dst, 64); err != nil {
		t.Fatal(err)
	}
	if dst["model"] != "auto" {
		t.Fatalf("dst=%v", dst)
	}
}

func TestAdminMutationAllowsBasicJSONCliWithoutProvenance(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://proxy.example.com/direct-admin/api/quota-floor", strings.NewReader(`{"quotaFloor":1}`))
	req.Host = "proxy.example.com"
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.SetBasicAuth("admin", "secret")
	if !AdminMutationAllowed(req) {
		t.Fatal("Basic JSON CLI should be allowed")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if AdminMutationAllowed(req) {
		t.Fatal("Basic form body must remain blocked without provenance")
	}
}

func TestAdminSideEffectGETRequiresProvenance(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://proxy.example.com/direct-admin/api/status?fresh=1", nil)
	req.Host = "proxy.example.com"
	if AdminSideEffectAllowed(req) {
		t.Fatal("cross-site style GET without provenance must be denied")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if !AdminSideEffectAllowed(req) {
		t.Fatal("same-origin browser GET should be allowed")
	}
	req2 := httptest.NewRequest(http.MethodGet, "https://proxy.example.com/direct-admin/api/status?fresh=1", nil)
	req2.Host = "proxy.example.com"
	req2.Header.Set("Authorization", "Bearer admin-pass")
	if !AdminSideEffectAllowed(req2) {
		t.Fatal("Bearer CLI GET should be allowed")
	}
}
