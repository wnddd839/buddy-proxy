package provider

import (
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func TestFix3RedactSensitiveErrorTextShapes(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig_abc-123"
	cases := []struct {
		name     string
		in       string
		mustHave []string
		mustNot  []string
	}{
		{"quoted local", `mail "alice"@example.com failed`, []string{"[redacted-email]"}, []string{"alice", "example.com"}},
		{"quoted local with space", `mail "alice smith"@example.com failed`, []string{"[redacted-email]"}, []string{"alice smith", "example.com"}},
		{"single label domain", "user@x blocked", []string{"[redacted-email]"}, []string{"user@x"}},
		{"punycode tld", "user@example.xn--p1ai blocked", []string{"[redacted-email]"}, []string{"user@example", "xn--p1ai"}},
		{"ip literal", "user@[192.168.1.1] blocked", []string{"[redacted-email]"}, []string{"192.168.1.1"}},
		{"ipv6 literal", "user@[IPv6:2001:db8::1] blocked", []string{"[redacted-email]"}, []string{"2001:db8"}},
		{"chinese period", "user@example。com blocked", []string{"[redacted-email]"}, []string{"user@example", "example。com"}},
		{"dotted phone", "mobile 138.0013.8000 leaked", []string{"[redacted-phone]"}, []string{"138.0013.8000"}},
		{"slash phone", "mobile 138/0013/8000 leaked", []string{"[redacted-phone]"}, []string{"138/0013/8000"}},
		{"underscore phone", "mobile 138_0013_8000 leaked", []string{"[redacted-phone]"}, []string{"138_0013_8000"}},
		{"colon phone", "mobile 138:0013:8000 leaked", []string{"[redacted-phone]"}, []string{"138:0013:8000"}},
		{"paren phone", "mobile (138)0013-8000 leaked", []string{"[redacted-phone]"}, []string{"138", "0013-8000"}},
		{"en dash phone", "mobile 138\u20130013\u20138000 leaked", []string{"[redacted-phone]"}, []string{"138\u2013", "8000"}},
		{"em dash phone", "mobile 138\u20140013\u20148000 leaked", []string{"[redacted-phone]"}, []string{"138\u2014", "8000"}},
		{"horizontal bar phone", "mobile 138\u20150013\u20158000 leaked", []string{"[redacted-phone]"}, []string{"138\u2015", "8000"}},
		{"minus phone", "mobile 138\u22120013\u22128000 leaked", []string{"[redacted-phone]"}, []string{"138\u2212", "8000"}},
		{"nbsp phone", "mobile 138\u00a00013\u00a08000 leaked", []string{"[redacted-phone]"}, []string{"138\u00a0", "8000"}},
		{"zero width phone", "mobile 138\u200b0013\u200b8000 leaked", []string{"[redacted-phone]"}, []string{"138\u200b", "8000"}},
		{"jwt non eyj header", "leak abcDEF123.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig_abc-123 context", []string{"[redacted-jwt]"}, []string{"abcDEF123", "sig_abc"}},
		{"jwt two segment", "leak abc123.def456 context", []string{"[redacted-jwt]"}, []string{"abc123", "def456"}},
		{"bearer two segment", "Authorization: Bearer abc123.def456 rejected", []string{"Bearer [redacted-jwt]"}, []string{"abc123", "def456"}},
		{"bearer non eyj", "Authorization: Bearer abcDEF123.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig_abc-123 rejected", []string{"Bearer [redacted-jwt]"}, []string{"abcDEF123", "sig_abc"}},
		{"long digits not phone", "order 138001380001", []string{"order 138001380001"}, []string{"[redacted-phone]"}},
		{"dotted version not phone", "version v1.38.0013.8000", []string{"version v1.38.0013.8000"}, []string{"[redacted-phone]", "[redacted-jwt]"}},
		{"existing jwt", "leak " + jwt + " context", []string{"[redacted-jwt]"}, []string{"eyJhbGciOiJIUzI1NiJ9", "sig_abc"}},
		{"harmless model", "model gpt-4o upstream timeout", []string{"model gpt-4o upstream timeout"}, []string{"[redacted"}},
		{"already redacted", "uin=[redacted] phone=[redacted-phone] mail=[redacted-email] token=[redacted-jwt]", []string{"uin=[redacted]", "phone=[redacted-phone]", "mail=[redacted-email]", "token=[redacted-jwt]"}, []string{"[redacted]]"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactSensitiveErrorText(tc.in)
			for _, want := range tc.mustHave {
				if !strings.Contains(got, want) {
					t.Fatalf("got=%q missing %q", got, want)
				}
			}
			for _, bad := range tc.mustNot {
				if strings.Contains(got, bad) {
					t.Fatalf("got=%q leaked %q", got, bad)
				}
			}
			again := RedactSensitiveErrorText(got)
			if again != got {
				t.Fatalf("not idempotent: once=%q twice=%q", got, again)
			}
			if strings.Contains(again, "[redacted]]") {
				t.Fatalf("double redaction bracket: %q", again)
			}
		})
	}
}

func TestFix3TrustedExtraHeadersCaseDedupAndForwardReject(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	opts := wireTestOpts(wireStepMessages(0))
	opts.TrustedExtraHeaders = map[string]string{
		"x-ide-name":        "lower-name",
		"X-IDE-Name":        "upper-name",
		"x-debug":           "lower-debug",
		"X-Debug":           "upper-debug",
		"User-Agent":        "VSCode/1.119.0 CodeBuddy/4.9.29177644",
		"x-ide-type":        "VSCode",
		"X-Api-Key":         "attacker-key",
		"x-api-key":         "attacker-key-2",
		"X-Forwarded-For":   "1.2.3.4",
		"x-forwarded-host":  "evil.example",
		"X-Forwarded-Proto": "https",
		"Forwarded":         "for=1.2.3.4",
		"X-Real-IP":         "1.2.3.4",
	}
	h, _ := client.BuildProtocolDirectHeaders(opts)
	countFold := func(name string) int {
		n := 0
		for k := range h {
			if strings.EqualFold(k, name) {
				n++
			}
		}
		return n
	}
	for _, name := range []string{"X-IDE-Name", "X-IDE-Type", "X-Debug"} {
		if got := countFold(name); got != 1 {
			t.Fatalf("header %s case-variant count=%d want 1 (headers=%v)", name, got, h)
		}
	}
	getFold := func(name string) string {
		for k, v := range h {
			if strings.EqualFold(k, name) && len(v) > 0 {
				return v[0]
			}
		}
		return ""
	}
	// Deterministic sorted application: uppercase raw key sorts before lowercase.
	if got := getFold("X-IDE-Name"); got != "lower-name" {
		t.Fatalf("X-IDE-Name=%q want deterministic lowercase winner", got)
	}
	if got := getFold("X-Debug"); got != "lower-debug" {
		t.Fatalf("X-Debug=%q want deterministic lowercase winner", got)
	}
	if got := getFold("X-IDE-Type"); got != "VSCode" {
		t.Fatalf("X-IDE-Type=%q", got)
	}
	if got := getFold("User-Agent"); got != "VSCode/1.119.0 CodeBuddy/4.9.29177644" {
		t.Fatalf("User-Agent=%q", got)
	}
	for _, name := range []string{"X-Api-Key", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded", "X-Real-IP"} {
		for k := range h {
			if strings.EqualFold(k, name) {
				t.Fatalf("sensitive header %s leaked: %v", name, h)
			}
		}
	}
	// Legacy direct path also rejects sensitive trusted forward headers.
	legacy := NewClient(config.Config{})
	lh, _ := legacy.BuildProtocolDirectHeaders(ChatOptions{
		Site: "global", Product: "codebuddy", UserID: "u-1", BearerToken: "good-token",
		TrustedExtraHeaders: map[string]string{
			"X-Api-Key":       "secret",
			"X-Forwarded-For": "1.2.3.4",
			"Forwarded":       "for=1.2.3.4",
			"X-Real-IP":       "1.2.3.4",
			"X-IDE-Name":      "VSCode",
		},
	})
	for _, name := range []string{"X-Api-Key", "X-Forwarded-For", "Forwarded", "X-Real-IP"} {
		if lh.Get(name) != "" {
			t.Fatalf("legacy trusted sensitive header %s leaked: %q", name, lh.Get(name))
		}
	}
	if lh.Get("X-IDE-Name") != "VSCode" {
		t.Fatalf("legacy trusted X-IDE-Name=%q", lh.Get("X-IDE-Name"))
	}
}

func TestFix3LateCommitOldFingerprintKeepsNewAttempt(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	base := wireTestOpts(wireStepMessages(0))
	const fill = 17 // evict step0 from the 16-attempt window
	results := make([]WireIDs, 0, fill+2)
	for i := 0; i < fill; i++ {
		opts := base
		opts.Messages = wireStepMessages(i)
		ids := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs))
		if ids.StepIndex != i {
			t.Fatalf("attempt %d: StepIndex=%d", i, ids.StepIndex)
		}
		results = append(results, ids)
	}
	oldFP := wireMessagesFingerprint(wireStepMessages(0))
	uid := strings.TrimSpace(base.UserID)
	key := uid + "\x00" + results[0].ConversationID + "\x00" + results[0].ConversationRequestID
	entry := client.wireState.steps[key]
	if entry == nil {
		t.Fatal("entry missing")
	}
	for _, a := range entry.Attempts {
		if a.StepIndex == 0 {
			t.Fatalf("step0 should be evicted from attempt window: %+v", entry.Attempts)
		}
	}
	// Retrying the old fingerprint now allocates a brand-new attempt/messageID.
	retryOpts := base
	retryOpts.Messages = wireStepMessages(0)
	retry := client.resolveWireIDs(retryOpts, time.UnixMilli(fixtureNowMs))
	if retry.StepIndex != fill || retry.MessageID == results[0].MessageID || retry.MessageID == "" {
		t.Fatalf("retry attempt=%+v want step %d with new messageID", retry, fill)
	}
	results = append(results, retry)
	// Late commit of the old messageID/fingerprint must not delete the new attempt.
	client.commitWireStep(uid, results[0].ConversationID, results[0].ConversationRequestID, oldFP, results[0].MessageID, fixtureNowMs)
	entry = client.wireState.steps[key]
	foundNew := false
	for _, a := range entry.Attempts {
		if a.MessageID == retry.MessageID && a.StepIndex == fill && a.Fingerprint == oldFP {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("late commit deleted new attempt: %+v", entry.Attempts)
	}
	var oldCommit *wireCommittedStep
	for i := range entry.Committed {
		if entry.Committed[i].MessageID == results[0].MessageID {
			oldCommit = &entry.Committed[i]
		}
	}
	if oldCommit == nil || oldCommit.StepIndex != 0 || oldCommit.PreviousMessageID != "" {
		t.Fatalf("old late commit=%+v want step0 prev empty", oldCommit)
	}
	// The new attempt still commits with its own step/previous, and a following
	// step links to the latest attempt (new step fill), not the stale step0.
	client.commitWireStep(uid, retry.ConversationID, retry.ConversationRequestID, oldFP, retry.MessageID, fixtureNowMs)
	entry = client.wireState.steps[key]
	var newCommit *wireCommittedStep
	for i := range entry.Committed {
		if entry.Committed[i].MessageID == retry.MessageID {
			newCommit = &entry.Committed[i]
		}
	}
	if newCommit == nil || newCommit.StepIndex != fill || newCommit.PreviousMessageID != results[fill-1].MessageID {
		t.Fatalf("new attempt commit=%+v want step=%d prev=%s", newCommit, fill, results[fill-1].MessageID)
	}
	nextOpts := base
	nextOpts.Messages = wireStepMessages(fill + 1)
	next := client.resolveWireIDs(nextOpts, time.UnixMilli(fixtureNowMs))
	if next.StepIndex != fill+1 || next.PreviousMessageID != retry.MessageID {
		t.Fatalf("next step=%+v want step=%d prev=%s", next, fill+1, retry.MessageID)
	}
}

func TestFix3IssuedWindowBounded(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	base := wireTestOpts(wireStepMessages(0))
	const total = wireStepMaxIssued + 8
	var last WireIDs
	for i := 0; i < total; i++ {
		opts := base
		opts.Messages = wireStepMessages(i)
		last = client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs))
	}
	uid := strings.TrimSpace(base.UserID)
	key := uid + "\x00" + last.ConversationID + "\x00" + last.ConversationRequestID
	entry := client.wireState.steps[key]
	if entry == nil {
		t.Fatal("entry missing")
	}
	if len(entry.Issued) != wireStepMaxIssued {
		t.Fatalf("Issued len=%d want %d", len(entry.Issued), wireStepMaxIssued)
	}
	if wireStepMaxIssued > 64 {
		t.Fatalf("wireStepMaxIssued=%d not tightened", wireStepMaxIssued)
	}
}
