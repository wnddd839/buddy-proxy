package accountimport

import (
	"testing"
)

func TestImportDisplayNameFields(t *testing.T) {
	text := `{"account":{"uid":"u-1","nickname":"昵称","displayName":" 张三 ","enterpriseUserName":"企业名"},"auth":{"accessToken":"tok","domain":"www.codebuddy.cn"}}`
	got, err := Parse([]byte(text), Options{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 1 || got[0].DisplayName != "张三" || got[0].EnterpriseUserName != "企业名" {
		t.Fatalf("display fields = %+v", got)
	}
	pii := `{"account":{"uid":"u-2","nickname":"nick","displayName":"alice@example.com","enterpriseUserName":"13800130000"},"auth":{"accessToken":"tok","domain":"www.codebuddy.cn"}}`
	got2, err := Parse([]byte(pii), Options{})
	if err != nil {
		t.Fatalf("parse pii: %v", err)
	}
	if len(got2) != 1 || got2[0].DisplayName != "" || got2[0].EnterpriseUserName != "" {
		t.Fatalf("PII display fields leaked: %+v", got2)
	}
}
