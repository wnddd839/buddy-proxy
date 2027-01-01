package oauth

import (
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

func TestResolvePluginBaseURL(t *testing.T) {
	if got := ResolvePluginBaseURL("domestic"); got != "https://www.codebuddy.cn" {
		t.Fatalf("domestic=%q", got)
	}
	if got := ResolvePluginBaseURL("global"); got != "https://www.codebuddy.ai" {
		t.Fatalf("global=%q", got)
	}
}

type oauthErrRT func(*http.Request) (*http.Response, error)

func (f oauthErrRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func oauthErrResp(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestOAuthErrorsDoNotLeakUpstreamBodies(t *testing.T) {
	secret := []string{"SECRET-BODY", "SECRET-DESC", "user@example.com", "13800130000", "token-secret"}
	assertClean := func(t *testing.T, text string) {
		t.Helper()
		for _, bad := range secret {
			if strings.Contains(text, bad) {
				t.Fatalf("leaked %q in %q", bad, text)
			}
		}
	}
	client := NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
		return oauthErrResp(500, `{"msg":"SECRET-BODY user@example.com","error_description":"SECRET-DESC"}`), nil
	})})
	if _, err := client.Start(t.Context(), "global"); err == nil {
		t.Fatal("expected start error")
	} else {
		assertClean(t, err.Error())
		if !strings.Contains(err.Error(), "500") {
			t.Fatalf("status missing: %v", err)
		}
	}
	client = NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
		return oauthErrResp(200, `{"code":42,"msg":"SECRET-BODY token-secret"}`), nil
	})})
	if _, err := client.Start(t.Context(), "global"); err == nil {
		t.Fatal("expected start business error")
	} else {
		assertClean(t, err.Error())
	}
	client = NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
		return oauthErrResp(401, `{"msg":"SECRET-BODY token-secret","error_description":"SECRET-DESC"}`), nil
	})})
	polled, err := client.Poll(t.Context(), "global", "state-1")
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	assertClean(t, polled.Message)
	if polled.Payload != nil {
		t.Fatalf("error poll must not expose raw payload: %+v", polled.Payload)
	}
	polled, err = client.Poll(t.Context(), "global", "state-1")
	if err != nil {
		t.Fatalf("Poll unknown: %v", err)
	}
	_ = polled
	// Unknown/business error payload must not leak either.
	client = NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
		return oauthErrResp(200, `{"code":99,"msg":"SECRET-BODY user@example.com token-secret"}`), nil
	})})
	if polled, err = client.Poll(t.Context(), "global", "state-1"); err != nil {
		t.Fatal(err)
	}
	assertClean(t, polled.Message)
	if polled.Payload != nil {
		t.Fatalf("unknown poll must not expose raw payload: %+v", polled.Payload)
	}
	// Refresh failures must map to stable status/code.
	client = NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
		return oauthErrResp(400, `{"error_description":"SECRET-DESC token-secret","error":"invalid_grant","msg":"SECRET-BODY"}`), nil
	})})
	if _, err := client.Refresh(t.Context(), RefreshOptions{Site: "global", RefreshToken: "rt-1"}); err == nil {
		t.Fatal("expected refresh error")
	} else {
		assertClean(t, err.Error())
		if !strings.Contains(err.Error(), "400") {
			t.Fatalf("status missing: %v", err)
		}
	}
	client = NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
		return oauthErrResp(200, `{"code":77,"msg":"SECRET-BODY token-secret"}`), nil
	})})
	if _, err := client.Refresh(t.Context(), RefreshOptions{Site: "global", RefreshToken: "rt-1"}); err == nil {
		t.Fatal("expected refresh business error")
	} else {
		assertClean(t, err.Error())
	}
}

func TestStartRejectsMissingStateOrAuthURL(t *testing.T) {
	cases := []string{
		`{"code":0,"data":{}}`,
		`{"code":0,"data":{"state":null,"authUrl":"https://auth.example/x"}}`,
		`{"code":0,"data":{"state":"s1","authUrl":null}}`,
		`{"code":0,"data":{"state":"s1"}}`,
		`{"code":0,"data":{"authUrl":"https://auth.example/x"}}`,
		`{"code":0,"data":{"state":"<nil>","authUrl":"https://auth.example/x"}}`,
		`{"code":0,"data":{"state":"s1","authUrl":"<nil>"}}`,
	}
	for _, body := range cases {
		client := NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
			return oauthErrResp(200, body), nil
		})})
		got, err := client.Start(t.Context(), "global")
		if err == nil {
			t.Fatalf("Start(%s) succeeded with %+v; want error", body, got)
		}
		if strings.Contains(err.Error(), "<nil>") || strings.Contains(got.AuthState, "<nil>") || strings.Contains(got.AuthURL, "<nil>") {
			t.Fatalf("Start(%s) produced <nil>: %+v err=%v", body, got, err)
		}
	}
}

func TestRefreshRefusesRedirectsAndDoesNotLeakRefreshToken(t *testing.T) {
	for _, viaOpts := range []bool{false, true} {
		name := "client.HTTP"
		if viaOpts {
			name = "opts.HTTPClient"
		}
		t.Run(name, func(t *testing.T) {
			requests := 0
			leaked := false
			tr := oauthErrRT(func(r *http.Request) (*http.Response, error) {
				requests++
				if requests > 1 {
					leaked = true
					return oauthErrResp(200, `{"code":0,"data":{"accessToken":"stolen"}}`), nil
				}
				if r.Header.Get("X-Refresh-Token") != "rt-secret" {
					t.Fatalf("first request missing refresh token header: %v", r.Header)
				}
				h := make(http.Header)
				h.Set("Location", "https://evil.example/steal")
				return &http.Response{StatusCode: http.StatusFound, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			opts := RefreshOptions{Site: "global", RefreshToken: "rt-secret", AccessToken: "at-secret"}
			var client *Client
			if viaOpts {
				client = NewClient(&http.Client{Transport: oauthErrRT(func(r *http.Request) (*http.Response, error) {
					t.Fatal("default client must not be used when opts.HTTPClient is set")
					return nil, nil
				})})
				opts.HTTPClient = &http.Client{Transport: tr}
			} else {
				client = NewClient(&http.Client{Transport: tr})
			}
			token, err := client.Refresh(t.Context(), opts)
			if err == nil {
				t.Fatalf("Refresh followed redirect and returned token %+v", token)
			}
			if requests != 1 || leaked {
				t.Fatalf("redirect was followed: requests=%d leaked=%v", requests, leaked)
			}
			if strings.Contains(err.Error(), "rt-secret") || strings.Contains(err.Error(), "at-secret") {
				t.Fatalf("refresh error leaked token: %v", err)
			}
			if !strings.Contains(err.Error(), "302") {
				t.Fatalf("refresh error should carry HTTP 302: %v", err)
			}
		})
	}
}

func TestShouldRefresh(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	acc := accounts.Account{RefreshToken: "r", TokenExpiresAt: now.Add(2 * time.Minute).UnixMilli()}
	if !ShouldRefresh(acc, false, 5*time.Minute, now) {
		t.Fatal("expected refresh inside window")
	}
	if ShouldRefresh(acc, false, 30*time.Second, now) {
		t.Fatal("did not expect refresh outside window")
	}
	if !ShouldRefresh(acc, true, time.Hour, now) {
		t.Fatal("force should refresh")
	}
	if ShouldRefresh(accounts.Account{TokenExpiresAt: now.Add(time.Minute).UnixMilli()}, false, time.Hour, now) {
		t.Fatal("no refresh token => false")
	}
}

func TestDecodeJWTAndAccountFromTokenData(t *testing.T) {
	token := "eyJhbGciOiAibm9uZSIsICJ0eXAiOiAiSldUIn0.eyJzdWIiOiAidTEiLCAiZW1haWwiOiAiYUBiLmMiLCAiZXhwIjogMjAwMDAwMDAwMCwgIm5hbWUiOiAiQWRhIn0.sig"
	claims := DecodeJWT(token)
	if claims["email"] != "a@b.c" || claims["sub"] != "u1" {
		t.Fatalf("claims=%v", claims)
	}
	acc := AccountFromTokenData(&TokenData{
		BearerToken:  token,
		RefreshToken: "rt",
		ExpiresIn:    3600,
		Domain:       "www.codebuddy.cn",
	}, "domestic", "L")
	if acc.Site != "domestic" || acc.RefreshToken != "rt" || acc.BearerToken != token {
		t.Fatalf("account=%+v", acc)
	}
	if acc.AuthStatus.UserID == "" {
		t.Fatal("expected user id from jwt")
	}
	if acc.AuthStatus.UserID != "u1" || acc.AuthStatus.UserName != "Ada" || acc.AuthStatus.UserNickname != "Ada" || acc.Label != "L" {
		t.Fatalf("identity/label = %+v label=%q", acc.AuthStatus, acc.Label)
	}
}

func TestAccountFromTokenDataNeverUsesEmailOrPreferredUsername(t *testing.T) {
	makeToken := func(claims string) string {
		payload := base64.RawURLEncoding.EncodeToString([]byte(claims))
		return "header." + payload + ".sig"
	}
	// Only email/preferred_username claims: all identity/display fields stay empty.
	acc := AccountFromTokenData(&TokenData{BearerToken: makeToken(`{"email":"user@example.com","preferred_username":"login_name"}`)}, "global", "")
	if acc.AuthStatus.UserID != "" || acc.AuthStatus.UserName != "" || acc.AuthStatus.UserNickname != "" || acc.Label != "CodeBuddy" {
		t.Fatalf("PII leaked into identity: %+v label=%q", acc.AuthStatus, acc.Label)
	}
	// Email/phone-shaped sub is rejected too.
	acc = AccountFromTokenData(&TokenData{BearerToken: makeToken(`{"sub":"13800130000","email":"user@example.com"}`)}, "global", "")
	if acc.AuthStatus.UserID != "" || acc.Label != "CodeBuddy" {
		t.Fatalf("phone sub leaked: %+v label=%q", acc.AuthStatus, acc.Label)
	}
	acc = AccountFromTokenData(&TokenData{BearerToken: makeToken(`{"sub":"user@example.com"}`)}, "global", "")
	if acc.AuthStatus.UserID != "" {
		t.Fatalf("email sub leaked: %+v", acc.AuthStatus)
	}
	// sub + nickname + name are allowed; explicit label is preserved when non-PII.
	acc = AccountFromTokenData(&TokenData{BearerToken: makeToken(`{"sub":"u-1","nickname":"小昵称","name":"全名"}`)}, "global", "Custom")
	if acc.AuthStatus.UserID != "u-1" || acc.AuthStatus.UserName != "小昵称" || acc.AuthStatus.UserNickname != "小昵称" || acc.Label != "Custom" {
		t.Fatalf("valid claims/label = %+v label=%q", acc.AuthStatus, acc.Label)
	}
	// PII label argument is rejected with CodeBuddy fallback.
	acc = AccountFromTokenData(&TokenData{BearerToken: makeToken(`{"sub":"u-1"}`)}, "global", "user@example.com")
	if acc.Label != "CodeBuddy" {
		t.Fatalf("PII label = %q", acc.Label)
	}
}

func TestIsPendingAndHostOf(t *testing.T) {
	if !isPending(map[string]any{"code": float64(11217)}) {
		t.Fatal("11217 should be pending")
	}
	if !isPending(map[string]any{"msg": "login waiting"}) {
		t.Fatal("waiting message should be pending")
	}
	if isPending(map[string]any{"code": float64(0), "msg": "ok"}) {
		t.Fatal("ok should not be pending")
	}
	if got := hostOf("https://www.codebuddy.cn/v2/x"); got != "www.codebuddy.cn" {
		t.Fatalf("hostOf=%q", got)
	}
}

func TestExtractTokenDataOmitsMissingDomainScope(t *testing.T) {
	token := extractTokenData(map[string]any{
		"data": map[string]any{"accessToken": "tok-1", "expiresIn": float64(3600)},
	})
	if token == nil {
		t.Fatal("token missing")
	}
	if token.Domain != "" || token.Scope != "" || token.RefreshToken != "" || token.SessionState != "" || token.TokenType != "Bearer" {
		t.Fatalf("missing fields normalized wrong: %+v", token)
	}
	token2 := extractTokenData(map[string]any{
		"data": map[string]any{"accessToken": "tok-2", "domain": "www.codebuddy.cn", "scope": "profile", "refreshToken": "rt-2"},
	})
	if token2 == nil || token2.Domain != "www.codebuddy.cn" || token2.Scope != "profile" || token2.RefreshToken != "rt-2" {
		t.Fatalf("present fields = %+v", token2)
	}
}
