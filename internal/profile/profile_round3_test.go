package profile

import (
	"encoding/json"
	"testing"
)

func TestRound3PIIBypassAndVersionFalsePositives(t *testing.T) {
	badPII := []string{
		"alice!@example.com",
		"a&@example.com",
		"x$@example.com",
		"用户@example.com",
		"user@x",
		"user@xn--bcher-kva.de",
		"user@example.xn--p1ai",
		"user@[192.0.2.1]",
		"user@[IPv6:2001:db8::1]",
		"alice@127.0.0.1",
		"user@example。com",
		"用户@例子。公司",
		"\"alice\"@example.com",
		"\"alice smith\"@example.com",
		"138.0013.8000",
		"138/0013/8000",
		"138_0013_8000",
		"138:0013:8000",
		"(138)0013-8000",
		"138\u20130013\u20138000",
		"138\u20140013\u20148000",
		"138\u20150013\u20158000",
		"138\u22120013\u22128000",
		"138\u00a00013\u00a08000",
		"138\u200b0013\u200b8000",
		"015800138000",
		"0138-0013-8000",
		"\uff11\uff13\uff18\u2015\uff10\uff10\uff11\uff13\u2015\uff18\uff10\uff10\uff10",
	}
	for _, in := range badPII {
		if !isPIIIdentifier(in) {
			t.Errorf("isPIIIdentifier(%q) = false, want true", in)
		}
	}
	good := []string{
		"研发@腾讯",
		"138001380001",
		"order 138001380001",
		"v1.38.0013.8000",
		"1.38.0013.8000",
		"版本 v1.38.0013.8000",
		"release-1.3.8.0.0.1.3.8.0.0.0",
		"v1.2.3",
		"版本 2.0",
		"研发部 / 安全",
		"2024年年终奖",
	}
	for _, in := range good {
		if isPIIIdentifier(in) {
			t.Errorf("isPIIIdentifier(%q) = true, want false", in)
		}
	}
	// Display fields keep good values and drop bypass shapes.
	for _, in := range good {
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

func TestRound3LegacyMetadataRawPIISanitized(t *testing.T) {
	raw := `{
		"uid":"u-1",
		"enterpriseId":"ent-1",
		"enterpriseName":"Alice <alice@example.com>",
		"departmentFullName":"张三 13800138000",
		"ssoDomain":"user@example.com",
		"phoneMasked":"13800138000",
		"emailMasked":"alice@example.com",
		"identities":[
			{"uid":"u-2","enterpriseId":"ent-2","enterpriseName":"研发@腾讯","departmentFullName":"研发部 / 安全","ssoDomain":"sso.example.com","phoneMasked":"138****8000","emailMasked":"a***@example.com"},
			{"uid":"u-3","enterpriseName":"x$@example.com","departmentFullName":"015800138000","ssoDomain":"alice!@example.com","phoneMasked":"13800138000","emailMasked":"bob@example.com"}
		]
	}`
	var p Profile
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if p.EnterpriseName != "" || p.DepartmentFullName != "" || p.SSODomain != "" || p.PhoneMasked != "" || p.EmailMasked != "" {
		t.Fatalf("legacy raw PII metadata kept: %+v", p.Identity)
	}
	if len(p.Identities) != 2 {
		t.Fatalf("identities len=%d", len(p.Identities))
	}
	legal := p.Identities[0]
	if legal.EnterpriseName != "研发@腾讯" || legal.DepartmentFullName != "研发部 / 安全" || legal.SSODomain != "sso.example.com" || legal.PhoneMasked != "138****8000" || legal.EmailMasked != "a***@example.com" {
		t.Fatalf("legal legacy metadata dropped: %+v", legal)
	}
	bad := p.Identities[1]
	if bad.EnterpriseName != "" || bad.DepartmentFullName != "" || bad.SSODomain != "" || bad.PhoneMasked != "" || bad.EmailMasked != "" {
		t.Fatalf("legacy raw PII metadata kept in nested identity: %+v", bad)
	}
	// Normalize must apply the same filtering to in-memory legacy profiles.
	orig := &Profile{Identity: Identity{
		EnterpriseName: "张三 13800138000", DepartmentFullName: "a&@example.com",
		SSODomain: "user@example.com", PhoneMasked: "13800138000", EmailMasked: "alice@example.com",
	}}
	n := Normalize(orig)
	if n.EnterpriseName != "" || n.DepartmentFullName != "" || n.SSODomain != "" || n.PhoneMasked != "" || n.EmailMasked != "" {
		t.Fatalf("Normalize kept legacy raw PII metadata: %+v", n.Identity)
	}
	if orig.EnterpriseName != "张三 13800138000" {
		t.Fatalf("Normalize mutated caller input: %+v", orig.Identity)
	}
}

func TestRound3FetchHostPolicy(t *testing.T) {
	SetAllowInsecureTestEndpointsForTests(false)
	defer SetAllowInsecureTestEndpointsForTests(true)

	cases := []struct {
		name string
		req  FetchRequest
		want string
	}{
		{"loopback-http", FetchRequest{Site: "global", BaseURL: "http://127.0.0.1:1234"}, "https://www.codebuddy.ai"},
		{"loopback-https", FetchRequest{Site: "global", BaseURL: "https://127.0.0.1:1234"}, "https://www.codebuddy.ai"},
		{"localhost", FetchRequest{Site: "domestic", BaseURL: "http://localhost:8080"}, "https://www.codebuddy.cn"},
		{"plain-http-official", FetchRequest{Site: "global", BaseURL: "http://www.codebuddy.ai"}, "https://www.codebuddy.ai"},
		{"ip-literal", FetchRequest{Site: "global", BaseURL: "https://1.2.3.4"}, "https://www.codebuddy.ai"},
		{"non-default-port", FetchRequest{Site: "global", BaseURL: "https://www.codebuddy.ai:8443"}, "https://www.codebuddy.ai"},
		{"userinfo", FetchRequest{Site: "global", BaseURL: "https://user@www.codebuddy.ai"}, "https://www.codebuddy.ai"},
		{"arbitrary-tencent", FetchRequest{Site: "domestic", BaseURL: "https://evil.tencent.com"}, "https://www.codebuddy.cn"},
		{"tencent-suffix-trick", FetchRequest{Site: "domestic", BaseURL: "https://copilot.tencent.com.evil.example"}, "https://www.codebuddy.cn"},
		{"tencentbuddy-rejected", FetchRequest{Site: "domestic", BaseURL: "https://wb.tencentbuddy.com"}, "https://www.codebuddy.cn"},
		{"site-mismatch-cn-in-global", FetchRequest{Site: "global", BaseURL: "https://www.codebuddy.cn"}, "https://www.codebuddy.ai"},
		{"site-mismatch-ai-in-domestic", FetchRequest{Site: "domestic", BaseURL: "https://www.codebuddy.ai"}, "https://www.codebuddy.cn"},
		{"copilot-cn-allowed", FetchRequest{Site: "domestic", BaseURL: "https://copilot.tencent.com/v2"}, "https://copilot.tencent.com/v2"},
		{"copilot-in-global-rejected", FetchRequest{Site: "global", BaseURL: "https://copilot.tencent.com"}, "https://www.codebuddy.ai"},
		{"codebuddy-alias-cn-subdomain", FetchRequest{Site: "domestic", BaseURL: "https://api.workbuddy.cn/v2"}, "https://api.workbuddy.cn/v2"},
		{"official-global-subdomain", FetchRequest{Site: "global", BaseURL: "https://api.codebuddy.ai/v2"}, "https://api.codebuddy.ai/v2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := ResolveBaseURL(tc.req); got != tc.want {
				t.Fatalf("ResolveBaseURL = %q want %q", got, tc.want)
			}
		})
	}
	// The test-only hook restores loopback httptest access.
	SetAllowInsecureTestEndpointsForTests(true)
	if got, _ := ResolveBaseURL(FetchRequest{Site: "global", BaseURL: "http://127.0.0.1:1234"}); got != "http://127.0.0.1:1234" {
		t.Fatalf("test hook did not allow loopback: %q", got)
	}
}
