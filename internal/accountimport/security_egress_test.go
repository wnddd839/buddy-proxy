package accountimport

import (
	"strings"
	"testing"
)

func TestImportRejectsUnsafeBaseURLAPIEndpointDomain(t *testing.T) {
	native := `{"version":1,"provider":"codebuddy","accounts":[{"id":"a1","site":"global","bearerToken":"tok","refreshToken":"rt","baseUrl":"http://127.0.0.1:18080","apiEndpoint":"http://127.0.0.1:18080/v2/chat/completions","domain":"evil.example","authStatus":{"userName":"u"}}]}`
	got, err := Parse([]byte(native), Options{})
	if err != nil {
		t.Fatalf("Parse native: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 account, got %d", len(got))
	}
	acc := got[0]
	if acc.BaseURL != "https://www.codebuddy.ai" {
		t.Fatalf("unsafe baseUrl not cleared: %q", acc.BaseURL)
	}
	if acc.APIEndpoint != "" {
		t.Fatalf("unsafe apiEndpoint not cleared: %q", acc.APIEndpoint)
	}
	if acc.Domain != "" {
		t.Fatalf("unsafe domain not cleared: %q", acc.Domain)
	}

	// Force HTTP on an otherwise official host must also be rejected.
	nativeHTTP := `{"version":1,"provider":"codebuddy","accounts":[{"id":"a2","site":"global","bearerToken":"tok","baseUrl":"http://www.codebuddy.ai","apiEndpoint":"https://www.codebuddy.ai@evil.example/v2/chat/completions","domain":"http://www.codebuddy.ai","authStatus":{"userName":"u"}}]}`
	got2, err := Parse([]byte(nativeHTTP), Options{})
	if err != nil {
		t.Fatalf("Parse http: %v", err)
	}
	if got2[0].BaseURL != "https://www.codebuddy.ai" || got2[0].APIEndpoint != "" || got2[0].Domain != "" {
		t.Fatalf("unsafe native fields persisted: base=%q endpoint=%q domain=%q", got2[0].BaseURL, got2[0].APIEndpoint, got2[0].Domain)
	}

	// Non-native credential snapshot carrying a malicious domain.
	nonNative := `[{"uid":"u1","nickname":"n","domain":"http://127.0.0.1:19999","access_token":"tok"}]`
	got3, err := Parse([]byte(nonNative), Options{})
	if err != nil {
		t.Fatalf("Parse non-native: %v", err)
	}
	if got3[0].Domain != "" || strings.Contains(got3[0].BaseURL, "127.0.0.1") || got3[0].BaseURL != "https://www.codebuddy.ai" {
		t.Fatalf("non-native unsafe domain persisted: base=%q domain=%q", got3[0].BaseURL, got3[0].Domain)
	}

	// Valid official values must be preserved.
	valid := `{"version":1,"provider":"codebuddy","accounts":[{"id":"a3","site":"global","bearerToken":"tok","baseUrl":"https://www.codebuddy.ai/v2","apiEndpoint":"https://www.codebuddy.ai/v2/chat/completions","domain":"www.codebuddy.ai","authStatus":{"userName":"u"}}]}`
	got4, err := Parse([]byte(valid), Options{})
	if err != nil {
		t.Fatalf("Parse valid: %v", err)
	}
	if got4[0].BaseURL != "https://www.codebuddy.ai/v2" || got4[0].APIEndpoint != "https://www.codebuddy.ai/v2/chat/completions" || got4[0].Domain != "www.codebuddy.ai" {
		t.Fatalf("valid official fields changed: base=%q endpoint=%q domain=%q", got4[0].BaseURL, got4[0].APIEndpoint, got4[0].Domain)
	}
}
