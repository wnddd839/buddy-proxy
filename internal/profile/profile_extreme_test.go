package profile

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func extremeJSONString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func extremeRowsJSON(n int, nickname string) string {
	row := `{"uid":"u-1"}`
	if nickname != "" {
		row = `{"uid":"u-1","nickname":"` + nickname + `"}`
	}
	rows := make([]string, n)
	for i := range rows {
		rows[i] = row
	}
	return "[" + strings.Join(rows, ",") + "]"
}

func padToScanSides(t *testing.T, body string) (below, above []byte) {
	t.Helper()
	if len(body) >= profileScanThreshold {
		t.Fatalf("base body already above threshold: %d", len(body))
	}
	below = []byte(body + strings.Repeat(" ", profileScanThreshold-1-len(body)))
	above = []byte(body + strings.Repeat(" ", profileScanThreshold-len(body)))
	if len(below) >= profileScanThreshold || len(above) < profileScanThreshold {
		t.Fatalf("bad padding: below=%d above=%d", len(below), len(above))
	}
	return below, above
}

func TestParseEmbeddedPIIInDisplayNamesFiltered(t *testing.T) {
	badValues := []string{
		"Alice <alice@example.com>",
		"张三 13800138000",
		"13800138000 (work)",
		"alice@example.com (work)",
		"Name: alice@example.com",
		"call 13800138000",
		"13800138000abc",
		"user@x",
		"１３８００１３８０００",
		"ｕｓｅｒ＠ｅｘａｍｐｌｅ.ｃｏｍ",
		"+86 138-0013-0000",
		"86 138 0013 0000",
		"0086 13800138000",
		"138 0013 0000",
		"138-0013-0000",
		"alice@example.com",
		"13800138000",
	}
	for _, bad := range badValues {
		t.Run("bad-"+bad, func(t *testing.T) {
			quoted := extremeJSONString(bad)
			body := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":` + quoted + `,"displayName":` + quoted + `,"enterpriseUserName":` + quoted + `}]}}`
			p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
			if err != nil {
				t.Fatalf("Parse(%q): %v", bad, err)
			}
			if p.Nickname != "" || p.DisplayName != "" || p.EnterpriseUserName != "" {
				t.Fatalf("embedded PII persisted: nick=%q display=%q entUser=%q", p.Nickname, p.DisplayName, p.EnterpriseUserName)
			}
			if strings.Contains(mustJSON(t, p), bad) {
				t.Fatalf("profile JSON leaked PII value %q", bad)
			}
		})
	}
	goodValues := []string{"Alice", "张三", "研发部 / 安全", "user_1", "v1.2.3", "版本 2.0", "2024年年终奖"}
	for _, good := range goodValues {
		quoted := extremeJSONString(good)
		body := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":` + quoted + `,"displayName":` + quoted + `,"enterpriseUserName":` + quoted + `}]}}`
		p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
		if err != nil {
			t.Fatalf("Parse(%q): %v", good, err)
		}
		if p.Nickname != good || p.DisplayName != good || p.EnterpriseUserName != good {
			t.Fatalf("legal name %q dropped: nick=%q display=%q entUser=%q", good, p.Nickname, p.DisplayName, p.EnterpriseUserName)
		}
	}
}

func TestParseUIDRejectsPIIAndIllegalCharacters(t *testing.T) {
	badUIDs := []string{
		"Alice <alice@example.com>",
		"张三 13800138000",
		"13800138000 (work)",
		"call 13800138000",
		"13800138000abc",
		"user@x",
		"audit.uid@example.invalid",
		"１３８００１３８０００",
		"ｕｓｅｒ＠ｅｘａｍｐｌｅ.ｃｏｍ",
		"+86 138-0013-0000",
		"u-13800138000",
		"u-\u200b1",
		"u-\u0001bad",
		"u 1",
		"u/1",
		"u:1",
		"<u-1>",
	}
	for _, bad := range badUIDs {
		t.Run("bad-"+bad, func(t *testing.T) {
			body := `{"code":0,"data":{"accounts":[{"uid":` + extremeJSONString(bad) + `,"nickname":"n"}]}}`
			_, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != CodeProfileEmpty {
				t.Fatalf("bad uid %q err = %v want profile_empty", bad, err)
			}
		})
	}
	for _, good := range []string{"u-1", "u-ent", "explicit-uid", "u_1", "11111111-2222-3333-4444-555555555555"} {
		body := `{"code":0,"data":{"accounts":[{"uid":` + extremeJSONString(good) + `,"nickname":"n"}]}}`
		p, err := Parse([]byte(body), FetchRequest{UserID: good}, true)
		if err != nil || p.UID != good {
			t.Fatalf("legal uid %q rejected: p.UID=%q err=%v", good, p.UID, err)
		}
	}
}

func TestScanProfileRowCountMatchesExtractRowsSemantics(t *testing.T) {
	few := `[{"uid":"u-1"}]`
	many := extremeRowsJSON(maxProfileRows+44, "")
	cases := []struct {
		name string
		body string
		want int
	}{
		{"data-wins-over-root-accounts", `{"data":{"accounts":` + few + `},"accounts":` + many + `}`, 1},
		{"root-accounts-only", `{"accounts":` + few + `}`, 1},
		{"root-accounts-object-is-one-row", `{"accounts":{"accounts":` + many + `}}`, 1},
		{"data-null-ignores-root-accounts", `{"data":null,"accounts":` + many + `}`, 0},
		{"data-empty-array", `{"data":[]}`, 0},
		{"data-empty-accounts", `{"data":{"accounts":[]}}`, 0},
		{"duplicate-data-last-wins", `{"data":{"accounts":` + many + `},"data":{"accounts":` + few + `}}`, 1},
		{"duplicate-data-final-many", `{"data":{"accounts":` + few + `},"data":{"accounts":` + many + `}}`, maxProfileRows + 1},
		{"duplicate-root-accounts-last-wins", `{"accounts":` + many + `,"accounts":` + few + `}`, 1},
		{"duplicate-inner-accounts-last-wins", `{"data":{"accounts":` + many + `,"accounts":` + few + `}}`, 1},
		{"array-skips-non-objects", `[1,2,{"uid":"u-1"},3,{"uid":"u-2"}]`, 2},
		{"single-object", `{"uid":"u-1"}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := scanProfileRowCount([]byte(tc.body), maxProfileRows)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if got != tc.want {
				t.Fatalf("rows=%d want %d", got, tc.want)
			}
		})
	}
}

func TestParsePrecheckAndDecodeAgreeAcrossThreshold(t *testing.T) {
	few := `[{"uid":"u-1","nickname":"ok"}]`
	many := extremeRowsJSON(maxProfileRows+44, "")
	cases := []struct {
		name     string
		body     string
		wantCode string
		wantNick string
	}{
		{"duplicate-data-final-few", `{"data":{"accounts":` + many + `},"data":{"accounts":` + few + `}}`, "", "ok"},
		{"data-wins-over-root-accounts", `{"data":{"accounts":` + few + `},"accounts":` + many + `}`, "", "ok"},
		{"duplicate-data-final-many", `{"data":{"accounts":` + few + `},"data":{"accounts":` + many + `}}`, CodeInvalidResponse, ""},
		{"data-null-ignores-root-accounts", `{"data":null,"accounts":` + many + `}`, CodeProfileEmpty, ""},
		{"data-empty-array-ignores-root-accounts", `{"data":[],"accounts":` + many + `}`, CodeProfileEmpty, ""},
		{"root-accounts-many", `{"accounts":` + many + `}`, CodeInvalidResponse, ""},
	}
	for _, tc := range cases {
		below, above := padToScanSides(t, tc.body)
		for _, side := range []struct {
			name string
			body []byte
		}{{"below-threshold", below}, {"above-threshold", above}} {
			t.Run(tc.name+"/"+side.name, func(t *testing.T) {
				p, err := Parse(side.body, FetchRequest{UserID: "u-1"}, true)
				if tc.wantCode == "" {
					if err != nil {
						t.Fatalf("Parse: %v", err)
					}
					if p.Nickname != tc.wantNick {
						t.Fatalf("nickname=%q want %q", p.Nickname, tc.wantNick)
					}
					return
				}
				var pe *Error
				if !errors.As(err, &pe) || pe.Code != tc.wantCode {
					t.Fatalf("err=%v want code %s", err, tc.wantCode)
				}
			})
		}
	}
}

func TestParseRejectsTrailingJSONAndMultiDocument(t *testing.T) {
	valid := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":"ok"}]}}`
	if p, err := Parse([]byte(valid+" \n\t "), FetchRequest{UserID: "u-1"}, true); err != nil || p.Nickname != "ok" {
		t.Fatalf("trailing whitespace rejected: p=%+v err=%v", p.Identity, err)
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"trailing-garbage", valid + ` garbage`},
		{"second-document", valid + valid},
		{"nul-suffix", valid + "\x00"},
		{"extra-brace", valid + "}"},
		{"trailing-comma", valid + ","},
		{"trailing-array", valid + ` []`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeJSON([]byte(tc.body)); err == nil {
				t.Fatalf("decodeJSON accepted %s", tc.name)
			}
			_, err := Parse([]byte(tc.body), FetchRequest{UserID: "u-1"}, true)
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != CodeInvalidResponse {
				t.Fatalf("Parse err=%v want invalid_response", err)
			}
			if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "ok") {
				t.Fatalf("error leaked body: %v", err)
			}
		})
	}
}

func TestParseEnvelopeCodeRequiresStrictIntegerZero(t *testing.T) {
	row := `{"uid":"u-1","nickname":"ok"}`
	cases := []struct {
		name     string
		code     string
		wantCode string
	}{
		{"zero", "0", ""},
		{"negative-zero", "-0", ""},
		{"nonzero-integer", "12151", CodeUpstreamError},
		{"float-positive", "0.9", CodeInvalidResponse},
		{"float-negative", "-0.9", CodeInvalidResponse},
		{"float-zero", "0.0", CodeInvalidResponse},
		{"exponent", "0e0", CodeInvalidResponse},
		{"huge-exponent", "1e1000", CodeInvalidResponse},
		{"string-zero", `"0"`, CodeInvalidResponse},
		{"string-nonzero", `"12151"`, CodeInvalidResponse},
		{"bool-false", "false", CodeInvalidResponse},
		{"bool-true", "true", CodeInvalidResponse},
		{"null", "null", CodeInvalidResponse},
		{"array", "[0]", CodeInvalidResponse},
		{"object", `{"code":0}`, CodeInvalidResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"code":` + tc.code + `,"msg":"SECRET-BODY","data":{"accounts":[` + row + `]}}`
			p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
			if tc.wantCode == "" {
				if err != nil || p.Nickname != "ok" {
					t.Fatalf("parse: p=%+v err=%v", p.Identity, err)
				}
				return
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != tc.wantCode {
				t.Fatalf("err=%v want code %s", err, tc.wantCode)
			}
			if strings.Contains(err.Error(), "SECRET-BODY") || strings.Contains(err.Error(), "12151") && tc.name != "nonzero-integer" && tc.name != "string-nonzero" {
				t.Fatalf("error leaked body: %v", err)
			}
		})
	}
	// Invalid/nonzero code wins over the row-count precheck even for a large body.
	many := extremeRowsJSON(maxProfileRows+44, "")
	for _, tc := range []struct {
		name     string
		body     string
		wantCode string
	}{
		{"nonzero-integer-with-many-rows", `{"code":1,"msg":"SECRET-BODY","data":{"accounts":` + many + `}}`, CodeUpstreamError},
		{"invalid-code-with-many-rows", `{"code":"0","msg":"SECRET-BODY","data":{"accounts":` + many + `}}`, CodeInvalidResponse},
		{"zero-code-still-rejects-many-rows", `{"code":0,"data":{"accounts":` + many + `}}`, CodeInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, above := padToScanSides(t, tc.body)
			_, err := Parse(above, FetchRequest{UserID: "u-1"}, true)
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != tc.wantCode {
				t.Fatalf("err=%v want code %s", err, tc.wantCode)
			}
			if strings.Contains(err.Error(), "SECRET-BODY") {
				t.Fatalf("error leaked body: %v", err)
			}
		})
	}
}

func TestFetchCNFallbackOnEmptyDataShapes(t *testing.T) {
	for _, shape := range []string{
		`{"code":0,"data":[]}`,
		`{"code":0,"data":null}`,
		`{"code":0,"data":{}}`,
		`{"code":0,"data":{"accounts":[]}}`,
	} {
		t.Run(shape, func(t *testing.T) {
			var paths []string
			client := testClient(func(r *http.Request) (*http.Response, error) {
				paths = append(paths, r.URL.Path)
				if r.URL.Path == "/v2/plugin/accounts" {
					return response(http.StatusOK, shape), nil
				}
				return response(http.StatusOK, `{"code":0,"data":{"uid":"u-fb","nickname":"fallback"}}`), nil
			})
			p, err := Fetch(context.Background(), FetchRequest{Site: "domestic", BearerToken: "tok", UserID: "u-fb", HTTPClient: client})
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if p.Nickname != "fallback" {
				t.Fatalf("profile=%+v", p.Identity)
			}
			if len(paths) != 2 || paths[0] != "/v2/plugin/accounts" || paths[1] != "/v2/plugin/account" {
				t.Fatalf("fallback paths=%v", paths)
			}
		})
	}
}

func TestIdentityDedupeKeyIncludesDisplayNameAndEnterpriseUserName(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[
		{"uid":"u-1","enterpriseId":"ent-1","type":"enterprise","nickname":"n","displayName":"A","enterpriseUserName":"E1"},
		{"uid":"u-1","enterpriseId":"ent-1","type":"enterprise","nickname":"n","displayName":"B","enterpriseUserName":"E1"},
		{"uid":"u-1","enterpriseId":"ent-1","type":"enterprise","nickname":"n","displayName":"A","enterpriseUserName":"E2"},
		{"uid":"u-1","enterpriseId":"ent-1","type":"enterprise","nickname":"n","displayName":"A","enterpriseUserName":"E1"}
	]}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(p.Identities) != 3 {
		t.Fatalf("dedupe dropped distinct display rows: len=%d %+v", len(p.Identities), p.Identities)
	}
	seen := map[string]bool{}
	for _, id := range p.Identities {
		key := id.DisplayName + "/" + id.EnterpriseUserName
		if seen[key] {
			t.Fatalf("duplicate display row kept: %v", p.Identities)
		}
		seen[key] = true
	}
}

func TestParseControlAndCfInMetadataFieldsRejected(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[
		{"uid":"u-1","enterpriseId":"ent-1","type":"enterprise","nickname":"ok",
		 "enterpriseName":"Acme\u200b","departmentFullName":"研发\n部","idp":"we\u200bcom",
		 "ssoDomain":"sso\u0000.example","deployStatus":"2\u0007","lastLogin":"1\u200b23",
		 "displayName":"x\u202e","enterpriseUserName":"y\u0007","loginMethod":"we\u200bchat"},
		{"uid":"u-1","enterpriseId":"ent-1","type":"enterprise","nickname":"ok2",
		 "enterpriseName":"Acme","departmentFullName":"研发部","idp":"wecom",
		 "ssoDomain":"sso.example.com","deployStatus":"2","lastLogin":"123",
		 "displayName":"合法","enterpriseUserName":"合法企业名","loginMethod":"wechat"}
	]}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for name, val := range map[string]string{
		"enterpriseName": p.EnterpriseName, "departmentFullName": p.DepartmentFullName,
		"idp": p.IDP, "ssoDomain": p.SSODomain, "deployStatus": p.DeployStatus,
		"lastLogin": p.LastLogin, "displayName": p.DisplayName,
		"enterpriseUserName": p.EnterpriseUserName, "loginMethod": p.LoginMethod,
	} {
		if containsDisplayControl(val) {
			t.Fatalf("%s kept control/Cf: %q", name, val)
		}
	}
	// Legal metadata still parses when it is the only row.
	legal := `{"code":0,"data":{"accounts":[{"uid":"u-1","enterpriseId":"ent-1","type":"enterprise","enterpriseName":"Acme","departmentFullName":"研发部 / 安全","idp":"wecom","ssoDomain":"sso.example.com","displayName":"合法","enterpriseUserName":"合法企业名"}]}}`
	lp, err := Parse([]byte(legal), FetchRequest{UserID: "u-1"}, true)
	if err != nil {
		t.Fatalf("Parse legal: %v", err)
	}
	if lp.EnterpriseName != "Acme" || lp.DepartmentFullName != "研发部 / 安全" || lp.IDP != "wecom" || lp.SSODomain != "sso.example.com" || lp.DisplayName != "合法" || lp.EnterpriseUserName != "合法企业名" {
		t.Fatalf("legal metadata changed: %+v", lp.Identity)
	}
	// Control/Cf in enterpriseId is cleaned, and UID with Cf is skipped.
	cleanEnt := `{"code":0,"data":{"accounts":[{"uid":"u-1","enterpriseId":"ent\u200b-1","type":"enterprise","nickname":"ok"}]}}`
	cp, err := Parse([]byte(cleanEnt), FetchRequest{UserID: "u-1"}, true)
	if err != nil {
		t.Fatalf("Parse cleaned enterprise id: %v", err)
	}
	if cp.EnterpriseID != "ent-1" {
		t.Fatalf("enterpriseId cleanup = %q want ent-1", cp.EnterpriseID)
	}
	skipBadUID := `{"code":0,"data":{"accounts":[{"uid":"u-\u200b1","nickname":"bad"},{"uid":"u-2","nickname":"good"}]}}`
	sp, err := Parse([]byte(skipBadUID), FetchRequest{UserID: "u-2"}, true)
	if err != nil {
		t.Fatalf("Parse skip bad uid: %v", err)
	}
	if sp.UID != "u-2" || sp.Nickname != "good" || len(sp.Identities) != 1 {
		t.Fatalf("bad uid row not skipped: %+v", sp.Identity)
	}
}

func TestNormalizeEnterpriseIDPersonalVariants(t *testing.T) {
	for _, in := range []string{
		"personal", " PERSONAL ", "personal\u200b", "per\u200bsonal", "personal\u0000",
		"ＰＥＲＳＯＮＡＬ", "ｐｅｒｓｏｎａｌ", "personal　", "　personal\u200b\u0000",
		"personal\n", "per sonal",
	} {
		if got := NormalizeEnterpriseID(in); got != "" {
			t.Errorf("NormalizeEnterpriseID(%q) = %q want empty", in, got)
		}
	}
	for in, want := range map[string]string{
		"ent-1": "ent-1", " personal-corp ": "personal-corp", "ENT-9": "ENT-9", "": "",
	} {
		if got := NormalizeEnterpriseID(in); got != want {
			t.Errorf("NormalizeEnterpriseID(%q) = %q want %q", in, got, want)
		}
	}
	// Enterprise type with a personal sentinel variant must not produce an enterprise identity.
	for _, variant := range []string{"personal\u200b", "personal\u0000", "ＰＥＲＳＯＮＡＬ", "personal　"} {
		body := `{"code":0,"data":{"accounts":[{"uid":"u-1","enterpriseId":` + extremeJSONString(variant) + `,"type":"enterprise","nickname":"n"}]}}`
		_, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != CodeProfileEmpty {
			t.Fatalf("personal variant %q err=%v want profile_empty", variant, err)
		}
	}
}

func TestFetchPersonalVariantsDoNotSendEnterpriseHeaders(t *testing.T) {
	okBody := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":"n"}]}}`
	for _, variant := range []string{"personal\u200b", "personal\u0000", "ＰＥＲＳＯＮＡＬ", "personal　", "ｐｅｒｓｏｎａｌ"} {
		t.Run(variant, func(t *testing.T) {
			var got *http.Request
			client := testClient(func(r *http.Request) (*http.Response, error) {
				got = r.Clone(context.Background())
				return response(http.StatusOK, okBody), nil
			})
			_, err := Fetch(context.Background(), FetchRequest{
				Site: "domestic", BearerToken: "tok", UserID: "u-1",
				EnterpriseID: variant, TenantID: "tenant-9", DepartmentFullName: "研发部", HTTPClient: client,
			})
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			for _, h := range []string{"X-Enterprise-Id", "X-Tenant-Id", "X-Department-Info"} {
				if v := got.Header.Get(h); v != "" {
					t.Errorf("personal variant sent %s=%q", h, v)
				}
			}
			if got.Header.Get("X-User-Id") != "u-1" {
				t.Errorf("X-User-Id=%q", got.Header.Get("X-User-Id"))
			}
		})
	}
	t.Run("tenant-personal-variant", func(t *testing.T) {
		var got *http.Request
		client := testClient(func(r *http.Request) (*http.Response, error) {
			got = r.Clone(context.Background())
			return response(http.StatusOK, okBody), nil
		})
		_, err := Fetch(context.Background(), FetchRequest{
			Site: "domestic", BearerToken: "tok", UserID: "u-1",
			EnterpriseID: "", TenantID: "personal\u200b", DepartmentFullName: "研发部", HTTPClient: client,
		})
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		for _, h := range []string{"X-Enterprise-Id", "X-Tenant-Id", "X-Department-Info"} {
			if v := got.Header.Get(h); v != "" {
				t.Errorf("tenant personal variant sent %s=%q", h, v)
			}
		}
	})
}

func TestUnmarshalProfileSanitizesPersistedIdentityFields(t *testing.T) {
	raw := `{
		"uid":"u-1",
		"nickname":"小明",
		"displayName":"小明",
		"enterpriseUserName":"企业名",
		"enterpriseId":"ent\u200b-1",
		"enterpriseName":"Acme\u200b",
		"departmentFullName":"研发\n部",
		"idp":"we\u200bcom",
		"ssoDomain":"sso\u0000.example",
		"identities":[{"uid":"u-2","nickname":"nested\u200b"}]
	}`
	var p Profile
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if p.Nickname != "小明" || p.DisplayName != "小明" || p.EnterpriseUserName != "企业名" {
		t.Fatalf("legal persisted display names changed: %+v", p.Identity)
	}
	if p.EnterpriseID != "ent-1" || p.EnterpriseName != "" || p.DepartmentFullName != "" || p.IDP != "" || p.SSODomain != "" {
		t.Fatalf("persisted control/Cf fields kept: %+v", p.Identity)
	}
	if len(p.Identities) != 1 || p.Identities[0].Nickname != "" {
		t.Fatalf("persisted nested identity not sanitized: %+v", p.Identities)
	}
	legal := `{"uid":"u-1","nickname":"小明","enterpriseId":"ent-1","enterpriseName":"Acme","departmentFullName":"研发部","idp":"wecom","ssoDomain":"sso.example.com"}`
	var lp Profile
	if err := json.Unmarshal([]byte(legal), &lp); err != nil {
		t.Fatalf("Unmarshal legal: %v", err)
	}
	if lp.Nickname != "小明" || lp.EnterpriseID != "ent-1" || lp.EnterpriseName != "Acme" || lp.DepartmentFullName != "研发部" || lp.IDP != "wecom" || lp.SSODomain != "sso.example.com" {
		t.Fatalf("legal persisted profile changed: %+v", lp.Identity)
	}
}
