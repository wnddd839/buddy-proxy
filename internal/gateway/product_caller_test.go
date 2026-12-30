package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/oauth"
)

type productCaptureRT struct {
	mu   sync.Mutex
	reqs []*http.Request
	body string
}

func (t *productCaptureRT) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.reqs = append(t.reqs, r.Clone(context.Background()))
	body := t.body
	t.mu.Unlock()
	if body == "" {
		body = `{"code":0,"data":{"accounts":[{"uid":"u-product","nickname":"n"}]}}`
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (t *productCaptureRT) last() *http.Request {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.reqs) == 0 {
		return nil
	}
	return t.reqs[len(t.reqs)-1]
}

func TestFetchAccountProfileProductDomainIsolation(t *testing.T) {
	capture := &productCaptureRT{}
	svc := newSecurityTestService(t, config.Config{Site: "global", Product: "codebuddy"})
	svc.Provider.HTTP = &http.Client{Transport: capture}

	p, err := svc.FetchAccountProfile(context.Background(), accounts.Account{
		Site:        "global",
		BaseURL:     "https://www.workbuddy.ai",
		APIEndpoint: "https://www.workbuddy.ai/v2/chat/completions",
		Domain:      "www.workbuddy.ai",
		BearerToken: "tok",
		AuthStatus:  accounts.AuthStatus{UserID: "u-product"},
	})
	if err != nil {
		t.Fatalf("FetchAccountProfile codebuddy: %v", err)
	}
	if p.UID != "u-product" {
		t.Fatalf("profile=%+v", p.Identity)
	}
	req := capture.last()
	if req == nil || req.URL.Host != "www.codebuddy.ai" || req.URL.Path != "/v2/plugin/accounts" {
		t.Fatalf("codebuddy profile request=%v host/domains leaked workbuddy", req)
	}
	if strings.Contains(req.Header.Get("X-Domain"), "workbuddy") {
		t.Fatalf("codebuddy profile X-Domain leaked workbuddy: %q", req.Header.Get("X-Domain"))
	}

	// WorkBuddy account still uses the WorkBuddy official domain.
	wbCapture := &productCaptureRT{}
	wbSvc := newSecurityTestService(t, config.Config{Site: "domestic", Product: "workbuddy"})
	wbSvc.Provider.HTTP = &http.Client{Transport: wbCapture}
	if _, err := wbSvc.FetchAccountProfile(context.Background(), accounts.Account{
		Site:        "domestic",
		BaseURL:     "https://www.workbuddy.cn",
		APIEndpoint: "https://www.workbuddy.cn/v2/chat/completions",
		Domain:      "www.workbuddy.cn",
		BearerToken: "tok",
		AuthStatus:  accounts.AuthStatus{UserID: "u-product"},
	}); err != nil {
		t.Fatalf("FetchAccountProfile workbuddy: %v", err)
	}
	wbReq := wbCapture.last()
	if wbReq == nil || wbReq.URL.Host != "www.workbuddy.cn" || wbReq.Header.Get("X-Domain") != "www.workbuddy.cn" {
		t.Fatalf("workbuddy profile request host=%v headers=%v", wbReq, wbReq.Header)
	}

	// WorkBuddy account with only a CodeBuddy domain falls back to WorkBuddy's
	// own official domain instead of sending its bearer to CodeBuddy.
	wbFallbackCapture := &productCaptureRT{}
	wbSvc.Provider.HTTP = &http.Client{Transport: wbFallbackCapture}
	if _, err := wbSvc.FetchAccountProfile(context.Background(), accounts.Account{
		Site:        "domestic",
		BaseURL:     "https://www.codebuddy.cn",
		APIEndpoint: "https://www.codebuddy.cn/v2/chat/completions",
		Domain:      "www.codebuddy.cn",
		BearerToken: "tok",
		AuthStatus:  accounts.AuthStatus{UserID: "u-product"},
	}); err != nil {
		t.Fatalf("FetchAccountProfile workbuddy fallback: %v", err)
	}
	wbFallbackReq := wbFallbackCapture.last()
	if wbFallbackReq == nil || wbFallbackReq.URL.Host != "www.workbuddy.cn" {
		t.Fatalf("workbuddy fallback profile target=%v", wbFallbackReq)
	}
}

func TestRefreshSelectedProductDomainIsolation(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":1,"msg":"synthetic failure"}`)
	}))
	defer official.Close()
	officialURL, _ := url.Parse(official.URL)

	cases := []struct {
		name     string
		product  string
		baseURL  string
		wantHost string
	}{
		{"codebuddy rejects workbuddy base", "codebuddy", "https://www.workbuddy.ai", "www.codebuddy.ai"},
		{"workbuddy keeps workbuddy base", "workbuddy", "https://www.workbuddy.ai", "www.workbuddy.ai"},
		{"workbuddy rejects codebuddy base", "workbuddy", "https://www.codebuddy.ai", "www.workbuddy.ai"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := &gwRewriteTransport{official: officialURL}
			svc := newSecurityTestService(t, config.Config{Site: "global", Product: tc.product})
			svc.Provider.HTTP = &http.Client{Transport: rt}
			svc.OAuth = oauth.NewClient(&http.Client{Transport: rt})
			svc.OAuth.SetDefaultProductProvider(svc.ActiveProduct)
			_, err := svc.refreshSelected(context.Background(), accounts.Selection{Source: "pool", Account: accounts.Account{
				ID:           "acct-product",
				Site:         "global",
				BaseURL:      tc.baseURL,
				BearerToken:  "at-secret",
				RefreshToken: "rt-secret",
			}}, true)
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
			if reqs[0].host != tc.wantHost || reqs[0].path != "/v2/plugin/auth/token/refresh" {
				t.Fatalf("refresh target=%s%s want %s", reqs[0].host, reqs[0].path, tc.wantHost)
			}
		})
	}
}

func TestServerStyleOAuthRefreshUsesServiceProduct(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":1,"msg":"synthetic failure"}`)
	}))
	defer official.Close()
	officialURL, _ := url.Parse(official.URL)
	rt := &gwRewriteTransport{official: officialURL}
	svc := newSecurityTestService(t, config.Config{Site: "global", Product: "workbuddy"})
	svc.Provider.HTTP = &http.Client{Transport: rt}
	// Simulate the admin refresh handler: calls Service.OAuth.Refresh without
	// an explicit Product field.
	_, err := svc.OAuth.Refresh(context.Background(), oauth.RefreshOptions{
		Site:         "global",
		BaseURL:      "https://www.workbuddy.ai",
		AccessToken:  "at-secret",
		RefreshToken: "rt-secret",
		HTTPClient:   svc.RefreshHTTPFor(accounts.Account{}),
	})
	if err == nil {
		t.Fatal("expected synthetic refresh error")
	}
	if rt.otherHits.Load() != 0 {
		t.Fatalf("illegal host contacted: %d", rt.otherHits.Load())
	}
	reqs := rt.snapshot()
	if len(reqs) != 1 || reqs[0].host != "www.workbuddy.ai" {
		t.Fatalf("server-style refresh target=%v", reqs)
	}
}
