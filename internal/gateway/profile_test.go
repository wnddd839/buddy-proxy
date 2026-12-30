package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
)

type profileFetchRT func(*http.Request) (*http.Response, error)

func (f profileFetchRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchAccountProfilePassesAccountHostAndHeaders(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{Site: "domestic", AccountsPath: filepath.Join(dir, "accounts.json"), Transport: config.DefaultTransport}
	svc := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = svc.Close() })
	var got *http.Request
	svc.Provider.HTTP = &http.Client{Transport: profileFetchRT(func(r *http.Request) (*http.Response, error) {
		got = r.Clone(context.Background())
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"accounts":[{"uid":"u-g","nickname":"网关"}]}}`))}, nil
	})}
	acc := accounts.Account{
		Site: "domestic", BearerToken: "tok-g",
		BaseURL:      "https://www.codebuddy.cn",
		APIEndpoint:  "https://www.workbuddy.cn/v2/chat/completions",
		Domain:       "www.codebuddy.cn",
		EnterpriseID: "ent-g", DepartmentFullName: "研发部",
		AuthStatus: accounts.AuthStatus{UserID: "u-g"},
	}
	p, err := svc.FetchAccountProfile(context.Background(), acc)
	if err != nil {
		t.Fatalf("FetchAccountProfile: %v", err)
	}
	if p.UID != "u-g" || p.Nickname != "网关" {
		t.Fatalf("profile = %+v", p.Identity)
	}
	if got == nil || got.URL.Host != "www.workbuddy.cn" || got.URL.Path != "/v2/plugin/accounts" {
		t.Fatalf("request = %v", got)
	}
	if got.Header.Get("X-Domain") != "www.codebuddy.cn" {
		t.Fatalf("X-Domain = %q want account domain", got.Header.Get("X-Domain"))
	}
	if got.Header.Get("X-Enterprise-Id") != "ent-g" || got.Header.Get("X-Tenant-Id") != "ent-g" || got.Header.Get("X-Department-Info") != "研发部" {
		t.Fatalf("account headers = %v", got.Header)
	}

	// CodeBuddy host base is preserved when no APIEndpoint overrides it.
	got = nil
	acc2 := accounts.Account{Site: "global", BearerToken: "tok-g2", BaseURL: "https://www.codebuddy.ai", AuthStatus: accounts.AuthStatus{UserID: "u-g"}}
	if _, err := svc.FetchAccountProfile(context.Background(), acc2); err != nil {
		t.Fatalf("FetchAccountProfile global: %v", err)
	}
	if got == nil || got.URL.Host != "www.codebuddy.ai" || got.Header.Get("X-Domain") != "www.codebuddy.ai" {
		t.Fatalf("global request host=%v headers=%v", got, got.Header)
	}

	// Existing Profile.UID wins over legacy authStatus.UserID for X-User-Id
	// and profile matching.
	uid := "11111111-2222-3333-4444-555555555555"
	got = nil
	svc.Provider.HTTP = &http.Client{Transport: profileFetchRT(func(r *http.Request) (*http.Response, error) {
		got = r.Clone(context.Background())
		body := `{"code":0,"data":{"accounts":[{"uid":"` + uid + `","nickname":"UUID 网关"}]}}`
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	acc3 := accounts.Account{
		Site: "global", BearerToken: "tok-g3", BaseURL: "https://www.codebuddy.ai",
		AuthStatus: accounts.AuthStatus{UserID: "user@example.com"},
		Profile:    &profile.Profile{FetchedAt: 1, Identity: profile.Identity{UID: uid}},
	}
	p3, err := svc.FetchAccountProfile(context.Background(), acc3)
	if err != nil {
		t.Fatalf("FetchAccountProfile with existing profile uid: %v", err)
	}
	if p3.UID != uid {
		t.Fatalf("profile uid = %q want %q", p3.UID, uid)
	}
	if got == nil || got.Header.Get("X-User-Id") != uid {
		t.Fatalf("X-User-Id = %v want Profile.UID", got)
	}
}
