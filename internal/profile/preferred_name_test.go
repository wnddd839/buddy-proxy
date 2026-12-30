package profile

import (
	"testing"
)

func TestParseDisplayNameFieldsAndPIIFiltering(t *testing.T) {
	body := `{"code":0,"data":{"accounts":[{"uid":"u-1","nickname":"昵称","displayName":" 张三 ","enterpriseUserName":"企业显示名"}]}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.DisplayName != "张三" || p.EnterpriseUserName != "企业显示名" {
		t.Fatalf("display fields = %q/%q", p.DisplayName, p.EnterpriseUserName)
	}
	if !p.present["displayName"] || !p.present["enterpriseUserName"] {
		t.Fatalf("presence missing: %+v", p.present)
	}
	bad := `{"code":0,"data":{"accounts":[{"uid":"u-2","nickname":"nick","displayName":"alice@example.com","enterpriseUserName":"138 0013 0000"}]}}`
	p2, err := Parse([]byte(bad), FetchRequest{UserID: "u-2"}, true)
	if err != nil {
		t.Fatalf("parse pii: %v", err)
	}
	if p2.DisplayName != "" || p2.EnterpriseUserName != "" {
		t.Fatalf("PII display names must be dropped: %q/%q", p2.DisplayName, p2.EnterpriseUserName)
	}
	merged := MergeProfiles(&p, Profile{Identity: Identity{DisplayName: "新名字", present: map[string]bool{"displayName": true}}})
	if merged.DisplayName != "新名字" || merged.EnterpriseUserName != "企业显示名" {
		t.Fatalf("merged display fields = %q/%q", merged.DisplayName, merged.EnterpriseUserName)
	}
}
