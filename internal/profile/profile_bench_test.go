package profile

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func benchProfileX(identities int) Profile {
	ids := make([]Identity, identities)
	for i := range ids {
		ids[i] = Identity{
			UID: "u-1", Nickname: fmt.Sprintf("nick-%d", i), Type: "enterprise",
			AccountType: "enterprise", EnterpriseID: fmt.Sprintf("ent-%d", i%3),
			EnterpriseName: "Example Enterprise", DepartmentFullName: "Engineering / Platform",
			IDP: "wecom", SSODomain: "sso.example.com", HasSSO: true, HasIDP: true,
			LastLogin: "1730000000000", IsCurrentOneIDEnterprise: i == 0,
		}
	}
	return Profile{FetchedAt: 1730000000000, Identity: ids[0], Identities: ids, Accounts: ids}
}

func BenchmarkProfileParse20(b *testing.B) {
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, fmt.Sprintf(`{"uid":"u-1","nickname":"nick-%d","type":"enterprise","enterpriseId":"ent-%d","enterpriseName":"Example Enterprise","departmentFullName":"Engineering","idp":"wecom","sso":{"domain":"sso.example.com"},"lastLogin":1730000000000,"phoneNumber":"13800130000","email":"alice@example.com","wechatOpenId":"wx","mpOpenId":"mp","uin":99887766,"uniqueUserId":"uniq"}`, i, i%3))
	}
	body := []byte(`{"code":0,"data":{"accounts":[` + strings.Join(rows, ",") + `]}}`)
	req := FetchRequest{Now: func() time.Time { return time.Unix(1730000000, 0) }}
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for i := 0; i < b.N; i++ {
		if _, err := Parse(body, req, true); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkProfileParse64WithPrior mirrors the reported worst case: a 64-row
// /v2/plugin/accounts response parsed against a cached 64-identity profile.
func BenchmarkProfileParse64WithPrior(b *testing.B) {
	var rows []string
	for i := 0; i < 64; i++ {
		rows = append(rows, fmt.Sprintf(`{"uid":"u-1","nickname":"nick-%d","type":"enterprise","enterpriseId":"ent-%d","enterpriseName":"Example Enterprise","departmentFullName":"Engineering / Platform","idp":"wecom","sso":{"domain":"sso.example.com"},"lastLogin":1730000000000,"phoneNumber":"13800130000","email":"alice@example.com","wechatOpenId":"wx","mpOpenId":"mp","uin":99887766,"uniqueUserId":"uniq"}`, i, i%3))
	}
	body := []byte(`{"code":0,"data":{"accounts":[` + strings.Join(rows, ",") + `]}}`)
	prior := benchProfileX(64)
	req := FetchRequest{Prior: &prior, Now: func() time.Time { return time.Unix(1730000000, 0) }}
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for i := 0; i < b.N; i++ {
		if _, err := Parse(body, req, true); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProfileMerge100(b *testing.B) {
	old := benchProfileX(100)
	fresh := benchProfileX(100)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = MergeProfiles(&old, fresh)
	}
}

func BenchmarkProfileNormalize100(b *testing.B) {
	p := benchProfileX(100)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = Normalize(&p)
	}
}
