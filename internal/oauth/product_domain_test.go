package oauth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestRefreshProductDomainIsolation(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"accessToken":"new-access","refreshToken":"new-refresh","domain":"www.workbuddy.ai"}}`)
	}))
	defer official.Close()
	officialURL, _ := url.Parse(official.URL)

	cases := []struct {
		name       string
		opts       RefreshOptions
		wantHost   string
		wantPath   string
		wantDomain string
	}{
		{
			name:       "codebuddy default rejects workbuddy base",
			opts:       RefreshOptions{Site: "global", BaseURL: "https://www.workbuddy.ai", RefreshEndpoint: "https://www.workbuddy.ai/v2/plugin/auth/token/refresh", RefreshToken: "rt"},
			wantHost:   "www.codebuddy.ai",
			wantPath:   "/v2/plugin/auth/token/refresh",
			wantDomain: "",
		},
		{
			name:       "explicit codebuddy rejects workbuddy refresh endpoint",
			opts:       RefreshOptions{Site: "global", Product: "codebuddy", BaseURL: "https://www.workbuddy.ai", RefreshEndpoint: "https://www.workbuddy.ai/v2/plugin/auth/token/refresh", RefreshToken: "rt"},
			wantHost:   "www.codebuddy.ai",
			wantPath:   "/v2/plugin/auth/token/refresh",
			wantDomain: "",
		},
		{
			name:       "workbuddy accepts workbuddy base and domain",
			opts:       RefreshOptions{Site: "global", Product: "workbuddy", BaseURL: "https://www.workbuddy.ai", RefreshEndpoint: "https://www.workbuddy.ai/v2/plugin/auth/token/refresh", RefreshToken: "rt"},
			wantHost:   "www.workbuddy.ai",
			wantPath:   "/v2/plugin/auth/token/refresh",
			wantDomain: "www.workbuddy.ai",
		},
		{
			name:       "workbuddy rejects codebuddy base and endpoint",
			opts:       RefreshOptions{Site: "global", Product: "workbuddy", BaseURL: "https://www.codebuddy.ai", RefreshEndpoint: "https://www.codebuddy.ai/v2/plugin/auth/token/refresh", RefreshToken: "rt"},
			wantHost:   "www.workbuddy.ai",
			wantPath:   "/v2/plugin/auth/token/refresh",
			wantDomain: "www.workbuddy.ai",
		},
		{
			name:       "workbuddy domestic default",
			opts:       RefreshOptions{Site: "domestic", Product: "workbuddy", RefreshToken: "rt"},
			wantHost:   "www.workbuddy.cn",
			wantPath:   "/v2/plugin/auth/token/refresh",
			wantDomain: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := &oauthRewriteTransport{official: officialURL}
			client := NewClient(&http.Client{Transport: rt})
			token, err := client.Refresh(t.Context(), tc.opts)
			if err != nil {
				t.Fatalf("Refresh: %v", err)
			}
			if rt.otherHits.Load() != 0 {
				t.Fatalf("unexpected non-official hits: %d", rt.otherHits.Load())
			}
			reqs := rt.snapshot()
			if len(reqs) != 1 {
				t.Fatalf("requests=%d want 1", len(reqs))
			}
			if reqs[0].host != tc.wantHost || reqs[0].path != tc.wantPath {
				t.Fatalf("target=%s%s want %s%s", reqs[0].host, reqs[0].path, tc.wantHost, tc.wantPath)
			}
			if token.Domain != tc.wantDomain {
				t.Fatalf("token domain=%q want %q", token.Domain, tc.wantDomain)
			}
		})
	}
}

func TestRefreshDefaultProductProvider(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"accessToken":"new-access","refreshToken":"new-refresh"}}`)
	}))
	defer official.Close()
	officialURL, _ := url.Parse(official.URL)
	rt := &oauthRewriteTransport{official: officialURL}
	client := NewClient(&http.Client{Transport: rt})
	client.SetDefaultProductProvider(func() string { return "workbuddy" })
	if _, err := client.Refresh(t.Context(), RefreshOptions{
		Site:            "global",
		BaseURL:         "https://www.workbuddy.ai",
		RefreshEndpoint: "https://www.workbuddy.ai/v2/plugin/auth/token/refresh",
		RefreshToken:    "rt",
	}); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	reqs := rt.snapshot()
	if len(reqs) != 1 || reqs[0].host != "www.workbuddy.ai" {
		t.Fatalf("default product provider target=%v", reqs)
	}
}
