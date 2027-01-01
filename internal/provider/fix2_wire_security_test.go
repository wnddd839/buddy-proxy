package provider

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func TestFix2LateCommitEvictedAttemptUsesOriginalStep(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	base := wireTestOpts(wireStepMessages(0))
	const total = 20
	results := make([]WireIDs, 0, total)
	msgsList := make([][]map[string]any, 0, total)
	for i := 0; i < total; i++ {
		msgs := wireStepMessages(i)
		opts := base
		opts.Messages = msgs
		ids := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs))
		if ids.StepIndex != i {
			t.Fatalf("attempt %d: StepIndex=%d", i, ids.StepIndex)
		}
		if i > 0 && ids.PreviousMessageID != results[i-1].MessageID {
			t.Fatalf("attempt %d: previous=%q want %q", i, ids.PreviousMessageID, results[i-1].MessageID)
		}
		results = append(results, ids)
		msgsList = append(msgsList, msgs)
	}
	uid := strings.TrimSpace(base.UserID)
	key := uid + "\x00" + results[0].ConversationID + "\x00" + results[0].ConversationRequestID
	entry := client.wireState.steps[key]
	if entry == nil || len(entry.Attempts) != wireStepMaxAttempts {
		t.Fatalf("attempt window=%+v", entry)
	}
	for _, a := range entry.Attempts {
		if a.StepIndex == 0 {
			t.Fatalf("step0 attempt should be evicted from window: %+v", entry.Attempts)
		}
	}
	// 迟到的 step0 提交必须保持原始 step0/prev=""，不能变成 step20/prev=step19。
	client.commitWireStep(uid, results[0].ConversationID, results[0].ConversationRequestID,
		wireMessagesFingerprint(msgsList[0]), results[0].MessageID, fixtureNowMs)
	entry = client.wireState.steps[key]
	if entry == nil {
		t.Fatal("entry missing after late commit")
	}
	var found *wireCommittedStep
	for i := range entry.Committed {
		cs := &entry.Committed[i]
		if cs.MessageID == results[0].MessageID {
			found = cs
		}
		if cs.StepIndex >= total {
			t.Fatalf("late commit polluted chain with step %d: %+v", cs.StepIndex, cs)
		}
	}
	if found == nil || found.StepIndex != 0 || found.PreviousMessageID != "" {
		t.Fatalf("late commit record=%+v want step0 prev empty", found)
	}
	if entry.NextStep != total {
		t.Fatalf("NextStep=%d want %d", entry.NextStep, total)
	}
	// 后续新步仍为 step20，previous 指向最新在途 step19，而非被淘汰的旧 step0。
	optsNext := base
	optsNext.Messages = wireStepMessages(total)
	next := client.resolveWireIDs(optsNext, time.UnixMilli(fixtureNowMs))
	if next.StepIndex != total || next.PreviousMessageID != results[total-1].MessageID {
		t.Fatalf("next step=%+v want step=%d prev=%s", next, total, results[total-1].MessageID)
	}
	if next.PreviousMessageID == results[0].MessageID {
		t.Fatal("next step previous points to evicted old attempt")
	}
	// 另一条被淘汰的旧 attempt 迟到提交也保留原始 previous 链。
	client.commitWireStep(uid, results[1].ConversationID, results[1].ConversationRequestID,
		wireMessagesFingerprint(msgsList[1]), results[1].MessageID, fixtureNowMs)
	entry = client.wireState.steps[key]
	var found1 *wireCommittedStep
	for i := range entry.Committed {
		if entry.Committed[i].MessageID == results[1].MessageID {
			found1 = &entry.Committed[i]
		}
	}
	if found1 == nil || found1.StepIndex != 1 || found1.PreviousMessageID != results[0].MessageID {
		t.Fatalf("late step1 record=%+v want step1 prev=%s", found1, results[0].MessageID)
	}
}

func TestFix2ConcurrentEvictedAttemptCommitChain(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	base := wireTestOpts(wireStepMessages(0))
	const total = 20
	results := make([]WireIDs, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			opts := base
			opts.Messages = wireStepMessages(idx)
			results[idx] = client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs))
		}(i)
	}
	wg.Wait()
	byStep := make(map[int]WireIDs, total)
	seenMsg := make(map[string]bool, total)
	for _, ids := range results {
		if _, dup := byStep[ids.StepIndex]; dup {
			t.Fatalf("duplicate stepIndex %d", ids.StepIndex)
		}
		if seenMsg[ids.MessageID] {
			t.Fatalf("duplicate MessageID %s", ids.MessageID)
		}
		byStep[ids.StepIndex] = ids
		seenMsg[ids.MessageID] = true
	}
	for i := 0; i < total; i++ {
		if _, ok := byStep[i]; !ok {
			t.Fatalf("missing step %d", i)
		}
	}
	uid := strings.TrimSpace(base.UserID)
	key := uid + "\x00" + byStep[0].ConversationID + "\x00" + byStep[0].ConversationRequestID
	client.wireState.mu.Lock()
	entry := client.wireState.steps[key]
	inWindow := map[int]bool{}
	if entry != nil {
		for _, a := range entry.Attempts {
			inWindow[a.StepIndex] = true
		}
	}
	client.wireState.mu.Unlock()
	if entry == nil || len(inWindow) != wireStepMaxAttempts {
		t.Fatalf("window=%v", inWindow)
	}
	evictedStep := -1
	for i := 0; i < total; i++ {
		if !inWindow[i] {
			evictedStep = i
			break
		}
	}
	if evictedStep < 0 {
		t.Fatal("expected an evicted attempt")
	}
	ev := byStep[evictedStep]
	client.commitWireStep(uid, ev.ConversationID, ev.ConversationRequestID,
		wireMessagesFingerprint(wireStepMessages(evictedStep)), ev.MessageID, fixtureNowMs)
	// 并发提交其余在途尝试也不应竞争出重复/错序记录。
	var cwg sync.WaitGroup
	for step, ids := range byStep {
		if step == evictedStep {
			continue
		}
		cwg.Add(1)
		go func(step int, ids WireIDs) {
			defer cwg.Done()
			client.commitWireStep(uid, ids.ConversationID, ids.ConversationRequestID,
				wireMessagesFingerprint(wireStepMessages(step)), ids.MessageID, fixtureNowMs)
		}(step, ids)
	}
	cwg.Wait()
	entry = client.wireState.steps[key]
	if entry == nil {
		t.Fatal("entry missing")
	}
	seenCommit := map[string]bool{}
	for _, cs := range entry.Committed {
		if seenCommit[cs.MessageID] {
			t.Fatalf("duplicate committed message %s", cs.MessageID)
		}
		seenCommit[cs.MessageID] = true
		if cs.StepIndex < 0 || cs.StepIndex >= total {
			t.Fatalf("committed step out of range: %+v", cs)
		}
	}
	// 后续新步 step=total，previous 必须是最高实际步的 messageID。
	optsNext := base
	optsNext.Messages = wireStepMessages(total)
	next := client.resolveWireIDs(optsNext, time.UnixMilli(fixtureNowMs))
	if next.StepIndex != total {
		t.Fatalf("next StepIndex=%d want %d", next.StepIndex, total)
	}
	wantPrev := byStep[total-1].MessageID
	if next.PreviousMessageID != wantPrev {
		t.Fatalf("next previous=%q want latest %q", next.PreviousMessageID, wantPrev)
	}
}

func TestFix2EmptyArrayContentDoesNotPolluteState(t *testing.T) {
	emptyContents := []any{
		[]any{map[string]any{"type": "text", "text": "   "}},
		[]map[string]any{{"type": "text", "text": "\t\n "}},
		[]any{},
	}
	for i, content := range emptyContents {
		if !messageContentEmpty(content) {
			t.Fatalf("case %d: messageContentEmpty(%#v)=false", i, content)
		}
		if !wireMessagesDefinitelyEmpty([]map[string]any{{"role": "user", "content": content}}) {
			t.Fatalf("case %d: wireMessagesDefinitelyEmpty=false", i)
		}
		cap := &wireCapture{}
		client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
		opts := ChatOptions{
			Model: "m", Product: "workbuddy", Site: "domestic",
			UserID: "u-empty-array", SessionKey: "sess-empty-array",
			Messages: []map[string]any{{"role": "user", "content": content}},
		}
		if _, err := client.Complete(context.Background(), opts); err == nil {
			t.Fatalf("case %d: Complete should reject empty normalized content", i)
		}
		client.wireState.mu.Lock()
		steps, sends := len(client.wireState.steps), len(client.wireState.sendTimes)
		client.wireState.mu.Unlock()
		if steps != 0 || sends != 0 {
			t.Fatalf("case %d: empty array request polluted state: steps=%d sendTimes=%d", i, steps, sends)
		}
		if len(cap.snapshot()) != 0 {
			t.Fatalf("case %d: empty array request was sent upstream", i)
		}
	}
	// 非空数组/图片内容不得误判为空。
	nonEmpty := []any{map[string]any{"type": "text", "text": "hello"}}
	if messageContentEmpty(nonEmpty) || wireMessagesDefinitelyEmpty([]map[string]any{{"role": "user", "content": nonEmpty}}) {
		t.Fatal("non-empty text array must not be treated as empty")
	}
	image := []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}}}
	if messageContentEmpty(image) || wireMessagesDefinitelyEmpty([]map[string]any{{"role": "user", "content": image}}) {
		t.Fatal("image array must not be treated as empty")
	}
	// 真实请求在空数组请求之后仍从 step0 开始。
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	real := ChatOptions{
		Model: "m", Product: "workbuddy", Site: "domestic",
		UserID: "u-empty-array", SessionKey: "sess-empty-array",
		Messages: []map[string]any{{"role": "user", "content": "hello"}},
	}
	ids := client.resolveWireIDs(real, time.UnixMilli(fixtureNowMs))
	if ids.StepIndex != 0 || ids.PreviousMessageID != "" {
		t.Fatalf("real request after empty array polluted: %+v", ids)
	}
}

func TestFix2GzipCooldownSparseTraffic(t *testing.T) {
	T0 := fixtureNowMs
	opts := wireTestOpts(wireStepMessages(0))

	// 稀疏流量：T0 禁用，中间没有任何请求，T0+cooldown+1 的第一次请求就应重试 gzip。
	sparse := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	sparse.markGzipDisabled(T0)
	sparse.resolveWireIDs(opts, time.UnixMilli(T0+wireGzipRetryCooldownMs+1))
	if sparse.gzipDisabled.Load() {
		t.Fatal("first request after cooldown must immediately re-enable gzip (sparse traffic)")
	}
	// 冷却未到期仍保持禁用。
	pending := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	pending.markGzipDisabled(T0)
	pending.resolveWireIDs(opts, time.UnixMilli(T0+wireGzipRetryCooldownMs-1))
	if !pending.gzipDisabled.Load() {
		t.Fatal("gzip re-enabled before cooldown elapsed")
	}
	if pending.gzipDisabledAt(T0 + wireGzipRetryCooldownMs) {
		t.Fatal("gzipDisabledAt should clear at exact cooldown boundary")
	}
	if pending.gzipDisabled.Load() {
		t.Fatal("gzipDisabled flag not cleared at boundary")
	}

	// Complete 实际命中 gzip 失败时记录禁用时间点，而不是等下次请求才起算。
	calls := 0
	cap := &wireCapture{}
	cap.respond = func(req *http.Request, body []byte) (*http.Response, error) {
		calls++
		if req.Header.Get("Content-Encoding") == "gzip" {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Status:     "400 Bad Request",
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader("{\"code\":11101,\"message\":\"gzip parse failed\"}")),
				Request:    req,
			}, nil
		}
		return sseOK(req), nil
	}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	completeOpts := ChatOptions{
		Model: "m", Product: "workbuddy", Site: "domestic", UserID: "u-gzip",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	}
	if _, err := client.Complete(context.Background(), completeOpts); err != nil {
		t.Fatalf("first Complete should fallback: %v", err)
	}
	if calls != 2 || !client.gzipDisabled.Load() {
		t.Fatalf("gzip fallback calls=%d disabled=%v", calls, client.gzipDisabled.Load())
	}
	client.wireState.mu.Lock()
	a := client.wireAuxLocked(time.Now().UnixMilli())
	since := a.gzipDisabledSinceMs
	client.wireState.mu.Unlock()
	if since == 0 {
		t.Fatal("gzip disable timestamp not recorded at failure time")
	}
	// 模拟时间已过冷却期：下一次 Complete 必须直接重新尝试 gzip（不依赖第二次请求）。
	client.wireState.mu.Lock()
	a = client.wireAuxLocked(time.Now().UnixMilli())
	a.gzipDisabledSinceMs = time.Now().Add(-time.Duration(wireGzipRetryCooldownMs+1000) * time.Millisecond).UnixMilli()
	client.wireState.mu.Unlock()
	if _, err := client.Complete(context.Background(), completeOpts); err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	reqs := cap.snapshot()
	if len(reqs) < 3 || reqs[2].header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("request after cooldown did not retry gzip: len=%d headers=%v", len(reqs), reqs[len(reqs)-1].header)
	}
}

func TestFix2RedactSensitiveErrorTextExtended(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig_abc-123"
	cases := []struct {
		name     string
		in       string
		mustHave []string
		mustNot  []string
	}{
		{"fullwidth email", "联系 ｕｓｅｒ＠ｅｘａｍｐｌｅ．ｃｏｍ 失败", []string{"[redacted-email]"}, []string{"ｕｓｅｒ", "ｅｘａｍｐｌｅ"}},
		{"mixed fullwidth email", "用户 user＠example．com 失败", []string{"用户 [redacted-email]"}, []string{"user", "example"}},
		{"fullwidth dotted local", "mail ｕｓｅｒ．ｎａｍｅ＠ｅｘａｍｐｌｅ．ｃｏｍ", []string{"[redacted-email]"}, []string{"ｕｓｅｒ", "ｅｘａｍｐｌｅ"}},
		{"cjk domain email", "联系 ｕｓｅｒ＠例子．公司 失败", []string{"[redacted-email]"}, []string{"ｕｓｅｒ", "例子"}},
		{"fullwidth phone", "电话：１３８００１３８０００ 不可用", []string{"[redacted-phone]"}, []string{"１３８００１３８０００"}},
		{"dashed phone", "mobile 138-0013-8000 leaked", []string{"[redacted-phone]"}, []string{"138-0013-8000"}},
		{"spaced phone", "mobile 138 0013 8000 leaked", []string{"[redacted-phone]"}, []string{"138 0013 8000"}},
		{"intl phone", "phone +86-138-0013-8000 leaked", []string{"[redacted-phone]"}, []string{"138-0013-8000"}},
		{"bearer jwt", "Authorization: Bearer " + jwt + " rejected", []string{"Bearer [redacted-jwt]"}, []string{"eyJhbGciOiJIUzI1NiJ9", "sig_abc"}},
		{"bare jwt", "leak " + jwt + " context", []string{"[redacted-jwt]"}, []string{"eyJhbGciOiJIUzI1NiJ9", "sig_abc"}},
		{"labeled pii", "uin=123456 email=alice@example.com refresh_token=abc123", []string{"uin=[redacted]", "[redacted-email]", "refresh_token=[redacted]"}, []string{"123456", "alice@example.com", "abc123"}},
		{"quoted labeled", "{\"phone\":\"13800138000\",\"uid\":\"9988\"}", []string{"[redacted-phone]", "\"uid\":[redacted]"}, []string{"13800138000", "9988"}},
		{"not phone in long digits", "order 138001380001", []string{"order 138001380001"}, nil},
		{"harmless text", "model gpt-4o upstream timeout", []string{"model gpt-4o upstream timeout"}, []string{"[redacted"}},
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
			// 幂等：二次处理必须逐字节一致，且不能产生 [redacted]]。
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

func TestFix2TrustedExtraHeadersWorkBuddyCLI(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	opts := wireTestOpts(wireStepMessages(0))
	opts.BearerToken = "good-token"
	opts.DeviceToken = "real-device-token"
	opts.ExtraHeaders = map[string]string{
		"Authorization":     "Bearer attacker",
		"User-Agent":        "attacker/1.0",
		"X-IDE-Type":        "AttackerIDE",
		"X-IDE-Name":        "AttackerIDE",
		"X-IDE-Version":     "0.0.0",
		"X-Request-ID":      "attacker-req",
		"X-Conversation-ID": "attacker-conv",
		"X-Device-Token":    "attacker-device",
		"X-CRLF":            "ok\r\nX-Evil: 1",
		"X-Debug":           "keep",
		"X-Forwarded-For":   "1.2.3.4",
		"X-Api-Key":         "attacker-key",
	}
	opts.TrustedExtraHeaders = map[string]string{
		"X-IDE-Type":        "VSCode",
		"X-IDE-Name":        "VSCode",
		"X-IDE-Version":     "1.119.0",
		"User-Agent":        "VSCode/1.119.0 CodeBuddy/4.9.29177644",
		"X-Product-Version": "4.9.29177644",
		"X-Env-ID":          "production",
		"X-Domain":          "www.codebuddy.cn",
		"Authorization":     "Bearer trusted-should-not-override",
		"X-CRLF":            "ok\r\nX-Evil: 2",
	}
	h, _ := client.BuildProtocolDirectHeaders(opts)
	checks := map[string]string{
		"X-IDE-Type":        "VSCode",
		"X-IDE-Name":        "VSCode",
		"X-IDE-Version":     "1.119.0",
		"User-Agent":        "VSCode/1.119.0 CodeBuddy/4.9.29177644",
		"X-Product-Version": "4.9.29177644",
		"X-Env-ID":          "production",
		"X-Domain":          "www.codebuddy.cn",
		"Authorization":     "Bearer good-token",
		"X-Device-Token":    "real-device-token",
		"X-Debug":           "keep",
	}
	get := func(h http.Header, name string) string {
		if v, ok := headerValueExact(h, name); ok {
			return v
		}
		return h.Get(name)
	}
	for k, want := range checks {
		if got := get(h, k); got != want {
			t.Fatalf("header %s=%q want %q (headers=%v)", k, got, want, h)
		}
	}
	if get(h, "X-Request-ID") == "attacker-req" || get(h, "X-Conversation-ID") == "attacker-conv" {
		t.Fatalf("untrusted ExtraHeaders overrode protected headers: %v", h)
	}
	for _, k := range []string{"X-CRLF", "X-Evil", "X-Forwarded-For", "X-Api-Key"} {
		if got := get(h, k); got != "" {
			t.Fatalf("forbidden header %s leaked: %q", k, got)
		}
	}
	// CLI 身份模拟同样在 workbuddy-cli 下生效。
	cliOpts := wireTestOpts(wireStepMessages(0))
	cliOpts.TrustedExtraHeaders = map[string]string{
		"X-IDE-Type":    "CLI",
		"X-IDE-Name":    "CLI",
		"X-IDE-Version": config.DefaultIDEVersion,
		"User-Agent":    "CLI/" + config.DefaultIDEVersion + " CodeBuddy/" + config.DefaultIDEVersion,
	}
	ch, _ := client.BuildProtocolDirectHeaders(cliOpts)
	if get(ch, "X-IDE-Type") != "CLI" || get(ch, "X-IDE-Name") != "CLI" || get(ch, "X-IDE-Version") != config.DefaultIDEVersion ||
		get(ch, "User-Agent") != "CLI/"+config.DefaultIDEVersion+" CodeBuddy/"+config.DefaultIDEVersion {
		t.Fatalf("CLI identity not applied under workbuddy-cli: %v", ch)
	}
}

func TestFix2LegacyExtraHeadersRejectSensitiveForwardHeaders(t *testing.T) {
	client := NewClient(config.Config{})
	h, _ := client.BuildProtocolDirectHeaders(ChatOptions{
		Site: "global", Product: "codebuddy", UserID: "u-1", BearerToken: "good-token",
		ExtraHeaders: map[string]string{
			"X-Api-Key":                "secret",
			"API-Key":                  "secret2",
			"X-Forwarded-For":          "1.2.3.4",
			"x-forwarded-host":         "evil.example",
			"X-Forwarded-Proto":        "https",
			"Forwarded":                "for=1.2.3.4",
			"X-Real-IP":                "1.2.3.4",
			"X-Original-Forwarded-For": "1.2.3.4",
			"X-Client-IP":              "1.2.3.4",
			"X-Correlation-Id":         "keep-me",
			"X-Custom":                 "keep-custom",
		},
	})
	for _, k := range []string{"X-Api-Key", "API-Key", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded", "X-Real-IP", "X-Original-Forwarded-For", "X-Client-IP"} {
		if got := h.Get(k); got != "" {
			t.Fatalf("sensitive forwarding header %s leaked: %q", k, got)
		}
	}
	if h.Get("X-Correlation-Id") != "keep-me" || h.Get("X-Custom") != "keep-custom" {
		t.Fatalf("legit custom headers lost: %v", h)
	}
	// workbuddy-cli 路径同样拒绝未信任的敏感转发头。
	wc := NewClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI})
	wh, _ := wc.BuildProtocolDirectHeaders(wireTestOptsWithHeaders(map[string]string{
		"X-Api-Key":       "secret",
		"X-Forwarded-For": "1.2.3.4",
		"Forwarded":       "for=1.2.3.4",
		"X-Real-IP":       "1.2.3.4",
		"X-Custom":        "keep-custom",
	}))
	for _, k := range []string{"X-Api-Key", "X-Forwarded-For", "Forwarded", "X-Real-IP"} {
		if got := wh.Get(k); got != "" {
			t.Fatalf("wire sensitive forwarding header %s leaked: %q", k, got)
		}
	}
	if wh.Get("X-Custom") != "keep-custom" {
		t.Fatalf("wire legit custom header lost: %v", wh)
	}
}

func wireTestOptsWithHeaders(headers map[string]string) ChatOptions {
	opts := wireTestOpts(wireStepMessages(0))
	opts.ExtraHeaders = headers
	return opts
}
