package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/oauth"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

type gwCapturedReq struct {
	host, path string
	header     http.Header
}

type gwRewriteTransport struct {
	official     *url.URL
	mu           sync.Mutex
	requests     []gwCapturedReq
	officialHits atomic.Int32
	otherHits    atomic.Int32
}

func (t *gwRewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if r.URL.Scheme == "https" && provider.AllowedUpstreamURL(r.URL.String()) {
		t.officialHits.Add(1)
		t.mu.Lock()
		t.requests = append(t.requests, gwCapturedReq{host: r.URL.Host, path: r.URL.Path, header: r.Header.Clone()})
		t.mu.Unlock()
		clone.URL.Scheme = t.official.Scheme
		clone.URL.Host = t.official.Host
		clone.Host = t.official.Host
		return http.DefaultTransport.RoundTrip(clone)
	}
	t.otherHits.Add(1)
	return http.DefaultTransport.RoundTrip(clone)
}

func (t *gwRewriteTransport) snapshot() []gwCapturedReq {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]gwCapturedReq(nil), t.requests...)
}

func newSecurityTestService(t *testing.T, cfg config.Config) *Service {
	t.Helper()
	if cfg.AccountsPath == "" {
		cfg.AccountsPath = filepath.Join(t.TempDir(), "accounts.json")
	}
	svc := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func TestChatOptionsFromAccountSanitizesUnsafeURLs(t *testing.T) {
	svc := newSecurityTestService(t, config.Config{Site: "global", Product: "codebuddy"})
	opts := svc.chatOptionsFromAccount(accounts.Account{
		Site:        "global",
		BaseURL:     "http://127.0.0.1:18080",
		APIEndpoint: "http://127.0.0.1:18080/v2/chat/completions",
		BearerToken: "tok",
	}, CompleteOptions{Model: "auto"})
	if opts.BaseURL != "https://www.codebuddy.ai" {
		t.Fatalf("BaseURL=%q", opts.BaseURL)
	}
	if opts.APIEndpoint != "" {
		t.Fatalf("APIEndpoint=%q", opts.APIEndpoint)
	}
	if got := provider.ResolveProtocolDirectEndpoint(opts); got != "https://www.codebuddy.ai/v2/chat/completions" {
		t.Fatalf("endpoint=%q", got)
	}
}

func TestRefreshSelectedUsesValidatedRefreshBase(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":1,"msg":"synthetic failure"}`)
	}))
	defer official.Close()
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("evil host received refresh request: %s", r.URL.Path)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer evil.Close()
	officialURL, _ := url.Parse(official.URL)
	rt := &gwRewriteTransport{official: officialURL}
	svc := newSecurityTestService(t, config.Config{Site: "global", Product: "codebuddy"})
	svc.Provider.HTTP = &http.Client{Transport: rt}
	svc.OAuth = oauth.NewClient(&http.Client{Transport: rt})
	acc := accounts.Account{
		ID:           "acct-1",
		Site:         "global",
		BaseURL:      evil.URL,
		BearerToken:  "at-secret",
		RefreshToken: "rt-secret",
	}
	_, err := svc.refreshSelected(context.Background(), accounts.Selection{Source: "pool", Account: acc}, true)
	if err == nil {
		t.Fatal("expected refresh error from synthetic 400")
	}
	if rt.otherHits.Load() != 0 {
		t.Fatalf("illegal host contacted: %d", rt.otherHits.Load())
	}
	reqs := rt.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("refresh requests=%d want 1", len(reqs))
	}
	if reqs[0].host != "www.codebuddy.ai" || reqs[0].path != "/v2/plugin/auth/token/refresh" {
		t.Fatalf("refresh target=%s%s", reqs[0].host, reqs[0].path)
	}
	if reqs[0].header.Get("X-Refresh-Token") != "rt-secret" || reqs[0].header.Get("Authorization") != "Bearer at-secret" {
		t.Fatalf("refresh headers=%v", reqs[0].header)
	}
}

func TestFetchAccountProfileSanitizesUnsafeURLs(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"accounts":[{"uid":"u-safe","nickname":"safe"}]}}`)
	}))
	defer official.Close()
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("evil host received profile request: %s", r.URL.Path)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer evil.Close()
	officialURL, _ := url.Parse(official.URL)
	rt := &gwRewriteTransport{official: officialURL}
	svc := newSecurityTestService(t, config.Config{Site: "global", Product: "codebuddy"})
	svc.Provider.HTTP = &http.Client{Transport: rt}
	acc := accounts.Account{
		Site:         "global",
		BaseURL:      evil.URL,
		APIEndpoint:  evil.URL + "/v2/chat/completions",
		Domain:       "evil.example",
		BearerToken:  "synthetic-bearer-secret",
		EnterpriseID: "ent-1",
		AuthStatus:   accounts.AuthStatus{UserID: "u-safe"},
	}
	p, err := svc.FetchAccountProfile(context.Background(), acc)
	if err != nil {
		t.Fatalf("FetchAccountProfile: %v", err)
	}
	if p.UID != "u-safe" {
		t.Fatalf("profile=%+v", p.Identity)
	}
	if rt.otherHits.Load() != 0 {
		t.Fatalf("illegal host contacted: %d", rt.otherHits.Load())
	}
	reqs := rt.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("profile requests=%d want 1", len(reqs))
	}
	if reqs[0].host != "www.codebuddy.ai" || reqs[0].path != "/v2/plugin/accounts" {
		t.Fatalf("profile target=%s%s", reqs[0].host, reqs[0].path)
	}
	if reqs[0].header.Get("Authorization") != "Bearer synthetic-bearer-secret" {
		t.Fatalf("Authorization=%q", reqs[0].header.Get("Authorization"))
	}
	if reqs[0].header.Get("X-Enterprise-Id") != "ent-1" || reqs[0].header.Get("X-Tenant-Id") != "ent-1" {
		t.Fatalf("enterprise headers=%v", reqs[0].header)
	}
}
