package accountimport

import (
	"strings"
	"testing"
)

func TestImportProductDomainIsolation(t *testing.T) {
	// Default product is codebuddy: WorkBuddy domains must never be persisted
	// on a CodeBuddy account, even when supplied through native fields.
	workbuddyNative := `{"version":1,"provider":"codebuddy","accounts":[{"id":"a1","site":"global","bearerToken":"tok","baseUrl":"https://www.workbuddy.ai","apiEndpoint":"https://www.workbuddy.ai/v2/chat/completions","domain":"www.workbuddy.ai","authStatus":{"userName":"u"}}]}`
	got, err := Parse([]byte(workbuddyNative), Options{})
	if err != nil {
		t.Fatalf("Parse codebuddy default: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 account, got %d", len(got))
	}
	acc := got[0]
	if strings.Contains(acc.BaseURL, "workbuddy") {
		t.Fatalf("codebuddy account kept workbuddy baseUrl: %q", acc.BaseURL)
	}
	if acc.BaseURL != "https://www.codebuddy.ai" {
		t.Fatalf("codebuddy account fallback baseUrl=%q", acc.BaseURL)
	}
	if acc.APIEndpoint != "" {
		t.Fatalf("codebuddy account kept workbuddy apiEndpoint: %q", acc.APIEndpoint)
	}
	if acc.Domain != "" {
		t.Fatalf("codebuddy account kept workbuddy domain: %q", acc.Domain)
	}

	// Explicit codebuddy option behaves the same.
	gotCode, err := Parse([]byte(workbuddyNative), Options{Product: "codebuddy"})
	if err != nil {
		t.Fatalf("Parse explicit codebuddy: %v", err)
	}
	if strings.Contains(gotCode[0].BaseURL+gotCode[0].APIEndpoint+gotCode[0].Domain, "workbuddy") {
		t.Fatalf("explicit codebuddy kept workbuddy domain: %+v", gotCode[0].Account)
	}

	// WorkBuddy product preserves matching official WorkBuddy fields.
	workbuddy, err := Parse([]byte(workbuddyNative), Options{Product: "workbuddy"})
	if err != nil {
		t.Fatalf("Parse workbuddy: %v", err)
	}
	if workbuddy[0].BaseURL != "https://www.workbuddy.ai" ||
		workbuddy[0].APIEndpoint != "https://www.workbuddy.ai/v2/chat/completions" ||
		workbuddy[0].Domain != "www.workbuddy.ai" {
		t.Fatalf("workbuddy official fields lost: base=%q endpoint=%q domain=%q", workbuddy[0].BaseURL, workbuddy[0].APIEndpoint, workbuddy[0].Domain)
	}

	// Non-native credential snapshot carrying a WorkBuddy domain.
	nonNative := `[{"uid":"u1","nickname":"n","domain":"www.workbuddy.ai","access_token":"tok"}]`
	gotNonNative, err := Parse([]byte(nonNative), Options{})
	if err != nil {
		t.Fatalf("Parse non-native codebuddy: %v", err)
	}
	if gotNonNative[0].Domain != "" || strings.Contains(gotNonNative[0].BaseURL, "workbuddy") {
		t.Fatalf("non-native codebuddy kept workbuddy domain: base=%q domain=%q", gotNonNative[0].BaseURL, gotNonNative[0].Domain)
	}
	gotWorkbuddy, err := Parse([]byte(nonNative), Options{Product: "workbuddy"})
	if err != nil {
		t.Fatalf("Parse non-native workbuddy: %v", err)
	}
	if gotWorkbuddy[0].Domain != "www.workbuddy.ai" || gotWorkbuddy[0].Site != "global" {
		t.Fatalf("non-native workbuddy domain/site lost: domain=%q site=%q", gotWorkbuddy[0].Domain, gotWorkbuddy[0].Site)
	}

	// Cross-product domains are rejected in both directions.
	codeNative := `{"version":1,"provider":"codebuddy","accounts":[{"id":"a2","site":"global","bearerToken":"tok","baseUrl":"https://www.codebuddy.ai","apiEndpoint":"https://www.codebuddy.ai/v2/chat/completions","domain":"www.codebuddy.ai","authStatus":{"userName":"u"}}]}`
	gotCross, err := Parse([]byte(codeNative), Options{Product: "workbuddy"})
	if err != nil {
		t.Fatalf("Parse workbuddy with codebuddy fields: %v", err)
	}
	if strings.Contains(gotCross[0].BaseURL+gotCross[0].APIEndpoint+gotCross[0].Domain, "codebuddy") {
		t.Fatalf("workbuddy account kept codebuddy domain: base=%q endpoint=%q domain=%q", gotCross[0].BaseURL, gotCross[0].APIEndpoint, gotCross[0].Domain)
	}
}
