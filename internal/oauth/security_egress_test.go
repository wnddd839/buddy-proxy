package oauth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type oauthCaptured struct {
	host, path string
	header     http.Header
}

type oauthRewriteTransport struct {
	official     *url.URL
	mu           sync.Mutex
	requests     []oauthCaptured
	officialHits atomic.Int32
	otherHits    atomic.Int32
}

func (t *oauthRewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if r.URL.Scheme == "https" && (r.URL.Host == "www.codebuddy.ai" || r.URL.Host == "www.codebuddy.cn" || r.URL.Host == "www.workbuddy.ai" || r.URL.Host == "www.workbuddy.cn") {
		t.officialHits.Add(1)
		t.mu.Lock()
		t.requests = append(t.requests, oauthCaptured{host: r.URL.Host, path: r.URL.Path, header: r.Header.Clone()})
		t.mu.Unlock()
		clone.URL.Scheme = t.official.Scheme
		clone.URL.Host = t.official.Host
		clone.Host = t.official.Host
		return http.DefaultTransport.RoundTrip(clone)
	}
	t.otherHits.Add(1)
	return http.DefaultTransport.RoundTrip(clone)
}

func (t *oauthRewriteTransport) snapshot() []oauthCaptured {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]oauthCaptured(nil), t.requests...)
}

func TestRefreshRejectsUnsafeBaseURLAndEndpoint(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"accessToken":"new-access","refreshToken":"new-refresh"}}`)
	}))
	defer official.Close()
	evilHits := atomic.Int32{}
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		t.Errorf("evil host received request: %s %s", r.Method, r.URL.Path)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer evil.Close()
	officialURL, _ := url.Parse(official.URL)
	rt := &oauthRewriteTransport{official: officialURL}
	client := NewClient(&http.Client{Transport: rt})
	token, err := client.Refresh(t.Context(), RefreshOptions{
		Site:            "global",
		BaseURL:         evil.URL,
		RefreshEndpoint: evil.URL + "/v2/plugin/auth/token/refresh",
		AccessToken:     "at-secret",
		RefreshToken:    "rt-secret",
	})
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if token == nil || token.BearerToken != "new-access" || token.RefreshToken != "new-refresh" {
		t.Fatalf("token=%+v", token)
	}
	if evilHits.Load() != 0 || rt.otherHits.Load() != 0 {
		t.Fatalf("illegal host contacted: evil=%d other=%d", evilHits.Load(), rt.otherHits.Load())
	}
	reqs := rt.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests=%d want 1", len(reqs))
	}
	if reqs[0].host != "www.codebuddy.ai" || reqs[0].path != "/v2/plugin/auth/token/refresh" {
		t.Fatalf("refresh target=%s%s", reqs[0].host, reqs[0].path)
	}
	if reqs[0].header.Get("X-Refresh-Token") != "rt-secret" || reqs[0].header.Get("Authorization") != "Bearer at-secret" {
		t.Fatalf("refresh auth headers=%v", reqs[0].header)
	}
}

func TestOAuthStartAndPollRejectRedirects(t *testing.T) {
	evilHits := atomic.Int32{}
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		_, _ = io.WriteString(w, `{"code":0,"data":{"state":"stolen","authUrl":"https://evil.example","accessToken":"stolen"}}`)
	}))
	defer evil.Close()
	location := evil.URL + "/steal"
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	defer official.Close()
	officialURL, _ := url.Parse(official.URL)
	rt := &oauthRewriteTransport{official: officialURL}
	client := NewClient(&http.Client{Transport: rt})

	if _, err := client.Start(t.Context(), "global"); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("Start redirect error=%v", err)
	}
	if evilHits.Load() != 0 || rt.otherHits.Load() != 0 {
		t.Fatalf("Start followed redirect: evil=%d other=%d", evilHits.Load(), rt.otherHits.Load())
	}
	polled, err := client.Poll(t.Context(), "global", "state-1")
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if polled.Status != "error" || !strings.Contains(polled.Message, "302") {
		t.Fatalf("Poll result=%+v", polled)
	}
	if polled.TokenData != nil {
		t.Fatalf("Poll returned token after redirect: %+v", polled.TokenData)
	}
	if evilHits.Load() != 0 || rt.otherHits.Load() != 0 {
		t.Fatalf("Poll followed redirect: evil=%d other=%d", evilHits.Load(), rt.otherHits.Load())
	}
}
