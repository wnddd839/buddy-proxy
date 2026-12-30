package profile

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestPIIBypassAndFalsePositivesRound2(t *testing.T) {
	bad := []string{
		"alice!@example.com",
		"a&@example.com",
		"x$@example.com",
		"user+tag@example.com",
		"work · alice!@example.com",
		"研发 alice&@example.com",
		"138\u20150013\u20158000",
		"015800138000",
		"tel:015800138000",
		"电话015800138000",
		"138·0013·8000",
		"138\u00a00013\u00a08000",
		"\uff11\uff13\uff18\u2015\uff10\uff10\uff11\uff13\u2015\uff18\uff10\uff10\uff10",
		"0138-0013-8000",
		"0158 0013 8000",
	}
	for _, in := range bad {
		if !isPIIIdentifier(in) {
			t.Errorf("isPIIIdentifier(%q) = false, want true", in)
		}
		body := `{"uid":"u-1","nickname":` + extremeJSONString(in) + `,"displayName":` + extremeJSONString(in) + `,"enterpriseUserName":` + extremeJSONString(in) + `}`
		p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		if p.Nickname != "" || p.DisplayName != "" || p.EnterpriseUserName != "" {
			t.Fatalf("PII %q kept: %+v", in, p.Identity)
		}
		uidBody := `{"uid":` + extremeJSONString(in) + `,"nickname":"n"}`
		if _, err := Parse([]byte(uidBody), FetchRequest{UserID: "u-1"}, true); err == nil {
			t.Fatalf("PII-shaped uid %q accepted", in)
		}
	}
	good := []string{
		"研发@腾讯",
		"release-1.3.8.0.0.1.3.8.0.0.0",
		"v1.2.3",
		"版本 2.0",
		"研发部 / 安全",
		"2024年年终奖",
		"user@x", // ASCII single-label domain is still treated as raw PII
	}
	for i, in := range good {
		wantPII := i == len(good)-1
		if got := isPIIIdentifier(in); got != wantPII {
			t.Errorf("isPIIIdentifier(%q) = %v, want %v", in, got, wantPII)
		}
	}
	for _, in := range good[:len(good)-1] {
		body := `{"uid":"u-1","nickname":` + extremeJSONString(in) + `,"displayName":` + extremeJSONString(in) + `,"enterpriseUserName":` + extremeJSONString(in) + `}`
		p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		if p.Nickname != in || p.DisplayName != in || p.EnterpriseUserName != in {
			t.Fatalf("legal name %q dropped: %+v", in, p.Identity)
		}
	}
}

func TestUnmarshalAndNormalizeSanitizesLegacyPII(t *testing.T) {
	raw := `{
		"uid":"alice!@example.com",
		"nickname":"Alice <alice!@example.com>",
		"displayName":"张三 13800138000",
		"enterpriseUserName":"015800138000",
		"enterpriseId":"ent-1",
		"identities":[
			{"uid":"13800138000","nickname":"a&@example.com","displayName":"研发","enterpriseUserName":"x$@example.com"},
			{"uid":"u-safe","nickname":"研发@腾讯","displayName":"release-1.3.8.0.0.1.3.8.0.0.0","enterpriseUserName":"正常企业名"}
		]
	}`
	var p Profile
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if p.UID != "" || p.Nickname != "" || p.DisplayName != "" || p.EnterpriseUserName != "" {
		t.Fatalf("legacy top-level PII kept: %+v", p.Identity)
	}
	if len(p.Identities) != 2 {
		t.Fatalf("identities len=%d", len(p.Identities))
	}
	if p.Identities[0].UID != "" || p.Identities[0].Nickname != "" || p.Identities[0].DisplayName != "研发" || p.Identities[0].EnterpriseUserName != "" {
		t.Fatalf("legacy nested PII kept: %+v", p.Identities[0])
	}
	if p.Identities[1].UID != "u-safe" || p.Identities[1].Nickname != "研发@腾讯" || p.Identities[1].DisplayName != "release-1.3.8.0.0.1.3.8.0.0.0" || p.Identities[1].EnterpriseUserName != "正常企业名" {
		t.Fatalf("legal legacy names dropped: %+v", p.Identities[1])
	}
	// Legacy accounts[] mirror must be sanitized too.
	var pa Profile
	if err := json.Unmarshal([]byte(`{"accounts":[{"uid":"015800138000","nickname":"alice!@example.com","displayName":"研发@腾讯"}]}`), &pa); err != nil {
		t.Fatalf("Unmarshal accounts: %v", err)
	}
	if len(pa.Accounts) != 1 || pa.Accounts[0].UID != "" || pa.Accounts[0].Nickname != "" || pa.Accounts[0].DisplayName != "研发@腾讯" {
		t.Fatalf("legacy accounts PII kept: %+v", pa.Accounts)
	}
	if strings.Contains(mustJSON(t, pa), "015800138000") || strings.Contains(mustJSON(t, pa), "alice!@example.com") {
		t.Fatalf("legacy accounts PII leaked: %s", mustJSON(t, pa))
	}
	if strings.Contains(mustJSON(t, p), "alice!@example.com") || strings.Contains(mustJSON(t, p), "13800138000") || strings.Contains(mustJSON(t, p), "015800138000") {
		t.Fatalf("legacy PII leaked in JSON: %s", mustJSON(t, p))
	}

	orig := &Profile{
		Identity:   Identity{UID: "x$@example.com", Nickname: "138\u20150013\u20158000", DisplayName: "Alice <alice!@example.com>", EnterpriseUserName: "a&@example.com"},
		Identities: []Identity{{UID: "u-safe", Nickname: "研发@腾讯", DisplayName: "release-1.3.8.0.0.1.3.8.0.0.0"}},
	}
	n := Normalize(orig)
	if n.UID != "" || n.Nickname != "" || n.DisplayName != "" || n.EnterpriseUserName != "" {
		t.Fatalf("Normalize kept PII: %+v", n.Identity)
	}
	if len(n.Identities) != 1 || n.Identities[0].UID != "u-safe" || n.Identities[0].Nickname != "研发@腾讯" || n.Identities[0].DisplayName != "release-1.3.8.0.0.1.3.8.0.0.0" {
		t.Fatalf("Normalize changed legal identity: %+v", n.Identities)
	}
	if orig.UID != "x$@example.com" || orig.Nickname != "138\u20150013\u20158000" {
		t.Fatalf("Normalize mutated caller input: %+v", orig.Identity)
	}
}

func TestFetchCNFallbackOnCode12151(t *testing.T) {
	var paths []string
	client := testClient(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/v2/plugin/accounts" {
			return response(http.StatusOK, `{"code":12151,"msg":"not choose login account","data":null}`), nil
		}
		return response(http.StatusOK, `{"code":0,"data":{"uid":"u-fb","nickname":"fallback"}}`), nil
	})
	p, err := Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-fb", HTTPClient: client})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if p.Nickname != "fallback" {
		t.Fatalf("profile = %+v", p.Identity)
	}
	if len(paths) != 2 || paths[0] != "/v2/plugin/accounts" || paths[1] != "/v2/plugin/account" {
		t.Fatalf("paths = %v", paths)
	}

	// Successive 12151 from the fallback endpoint is still an upstream error.
	client2 := testClient(func(r *http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"code":12151,"msg":"not choose login account","data":null}`), nil
	})
	_, err = Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", HTTPClient: client2})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeUpstreamError || pe.HTTPStatus != http.StatusOK {
		t.Fatalf("12151 fallback error = %v", err)
	}

	// Other business codes must not trigger the fallback.
	calls := 0
	client3 := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		return response(http.StatusOK, `{"code":1,"msg":"other","data":null}`), nil
	})
	_, err = Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", HTTPClient: client3})
	if !errors.As(err, &pe) || pe.Code != CodeUpstreamError {
		t.Fatalf("other code error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("other code called %d times, want 1", calls)
	}

	// Global /accounts 12151 does not fall back to a CN-only endpoint.
	calls = 0
	client4 := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		return response(http.StatusOK, `{"code":12151,"msg":"not choose login account","data":null}`), nil
	})
	_, err = Fetch(context.Background(), FetchRequest{Site: "global", BearerToken: "tok", HTTPClient: client4})
	if !errors.As(err, &pe) || pe.Code != CodeUpstreamError {
		t.Fatalf("global 12151 error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("global calls=%d want 1", calls)
	}

	// Non-integer "12151" remains an invalid response code, not a fallback trigger.
	calls = 0
	client5 := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		return response(http.StatusOK, `{"code":"12151","msg":"type","data":null}`), nil
	})
	_, err = Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", HTTPClient: client5})
	if !errors.As(err, &pe) || pe.Code != CodeInvalidResponse {
		t.Fatalf("string 12151 error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("string 12151 calls=%d want 1", calls)
	}
}

func TestParse12151InsideDataStillFails(t *testing.T) {
	// 12151 only triggers fallback at the envelope level; nested data codes keep
	// their normal error behavior.
	client := testClient(func(r *http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"code":0,"data":{"code":12151,"accounts":[{"uid":"u-1"}]}}`), nil
	})
	p, err := Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-1", HTTPClient: client})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if p.UID != "u-1" {
		t.Fatalf("profile=%+v", p.Identity)
	}
}
