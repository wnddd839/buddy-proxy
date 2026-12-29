package oauth

import (
	"encoding/base64"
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
