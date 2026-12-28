package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/oauth"
)

type oauthSessionView struct {
	ID          string `json:"id"`
	Token       string `json:"token"`
	Status      string `json:"status"`
	AuthState   string `json:"authState"`
	CallbackURL string `json:"callbackUrl"`
}

type oauthSessionResponse struct {
	OK      bool             `json:"ok"`
	Session oauthSessionView `json:"session"`
}

type oauthFakeTransport struct {
	mu          sync.Mutex
	states      int
	blockState  string
	pollStarted chan struct{}
	pollRelease chan struct{}
	once        sync.Once
}

func (f *oauthFakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := func(status int, raw string) *http.Response {
		return &http.Response{StatusCode: status, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(raw))}
	}
	switch {
	case strings.HasSuffix(req.URL.Path, "/v2/plugin/auth/state"):
		f.mu.Lock()
		f.states++
		n := f.states
		f.mu.Unlock()
		return body(200, fmt.Sprintf(`{"code":0,"data":{"state":"state-%d","authUrl":"https://login.example/state-%d"}}`, n, n)), nil
	case strings.Contains(req.URL.Path, "/v2/plugin/auth/token"):
		state := req.URL.Query().Get("state")
		if state == f.blockState {
			f.once.Do(func() { close(f.pollStarted) })
			<-f.pollRelease
			return body(200, `{"code":0,"data":{"accessToken":"token-old","refreshToken":"refresh-old"}}`), nil
		}
		return body(200, `{"code":11217,"msg":"waiting for login"}`), nil
	default:
		return body(404, "{}"), nil
	}
}

func startOAuthForTest(t *testing.T, srv *Server, body string) oauthSessionResponse {
	t.Helper()
	rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/oauth/start", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("oauth start status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out oauthSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func currentOAuthForTest(t *testing.T, srv *Server) oauthSessionView {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:32126/direct-admin/api/codebuddy/oauth/session", nil)
	addSameOriginAdminHeaders(req)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("oauth session status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out oauthSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Session
}

// 旧会话的在途 poll 在新 start 之后返回时，绝不能把新会话改成 success / 清掉新 state。
func TestOAuthStalePollCannotPolluteNewSession(t *testing.T) {
	srv := testServer(t, false, "", "")
	ft := &oauthFakeTransport{
		blockState:  "state-1",
		pollStarted: make(chan struct{}),
		pollRelease: make(chan struct{}),
	}
	srv.Svc.OAuth = oauth.NewClient(&http.Client{Transport: ft})

	first := startOAuthForTest(t, srv, `{"site":"domestic","label":"first"}`)
	if first.Session.Status != "waiting" || first.Session.AuthState != "state-1" {
		t.Fatalf("first start=%+v", first)
	}

	pollDone := make(chan int, 1)
	go func() {
		rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/oauth/poll", "")
		pollDone <- rec.Code
	}()
	select {
	case <-ft.pollStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("old poll never reached upstream")
	}

	secondDone := make(chan oauthSessionResponse, 1)
	go func() {
		rec := doAdminPostFull(t, srv, http.MethodPost, "/direct-admin/api/codebuddy/oauth/start", `{"site":"domestic","label":"second"}`)
		var out oauthSessionResponse
		if rec.Code == http.StatusOK {
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
		}
		secondDone <- out
	}()
	// 旧实现会让第二个 start 在旧 poll 返回前就完成并重置会话。
	select {
	case <-secondDone:
		t.Fatal("new OAuth start proceeded while old poll was still in flight")
	case <-time.After(200 * time.Millisecond):
	}
	close(ft.pollRelease)
	select {
	case code := <-pollDone:
		if code != http.StatusOK {
			t.Fatalf("old poll status=%d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("old poll did not finish")
	}
	var second oauthSessionResponse
	select {
	case second = <-secondDone:
	case <-time.After(5 * time.Second):
		t.Fatal("new start did not finish after old poll completed")
	}
	if second.Session.Status != "waiting" || second.Session.AuthState != "state-2" || second.Session.ID == first.Session.ID {
		t.Fatalf("second start session=%+v (first=%+v)", second.Session, first.Session)
	}
	live := currentOAuthForTest(t, srv)
	if live.ID != second.Session.ID || live.Status != "waiting" || live.AuthState != "state-2" {
		t.Fatalf("old poll polluted new session: live=%+v want id=%s state-2 waiting", live, second.Session.ID)
	}
}

func TestOAuthStaleCallbackRejectedAfterNewSession(t *testing.T) {
	srv := testServer(t, false, "", "")
	ft := &oauthFakeTransport{blockState: "state-never", pollStarted: make(chan struct{}), pollRelease: make(chan struct{})}
	srv.Svc.OAuth = oauth.NewClient(&http.Client{Transport: ft})

	first := startOAuthForTest(t, srv, `{"site":"domestic","label":"first"}`)
	if first.Session.CallbackURL == "" {
		t.Fatalf("missing callback url: %+v", first.Session)
	}
	second := startOAuthForTest(t, srv, `{"site":"domestic","label":"second"}`)
	// 用 DEBUG=1 时受 protected 路由；旧回调应被 403 拒绝且不触发新会话轮询。
	sep := "?"
	if strings.Contains(first.Session.CallbackURL, "?") {
		sep = "&"
	}
	url := first.Session.CallbackURL + sep + "debug=1"
	req := httptest.NewRequest(http.MethodGet, url, nil)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stale callback status=%d body=%s", rec.Code, rec.Body.String())
	}
	live := currentOAuthForTest(t, srv)
	if live.ID != second.Session.ID || live.Status != "waiting" || live.AuthState != "state-2" {
		t.Fatalf("stale callback changed live session: %+v", live)
	}
}

func TestSafeOAuthCookieToken(t *testing.T) {
	for _, ok := range []string{"abc", "tok-1_2.3~4", "A1b2C3"} {
		if !safeOAuthCookieToken(ok) {
			t.Fatalf("valid token rejected: %q", ok)
		}
	}
	for _, bad := range []string{"", "a;b", "a b", "a\r\nb", "a=b", "a,b", "a/b", "a\"b", strings.Repeat("a", 257)} {
		if safeOAuthCookieToken(bad) {
			t.Fatalf("unsafe token accepted: %q", bad)
		}
	}
}
