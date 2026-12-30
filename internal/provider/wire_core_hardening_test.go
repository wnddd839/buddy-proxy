package provider

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func wireStepMessages(step int) []map[string]any {
	msgs := []map[string]any{{"role": "user", "content": "same-turn-question"}}
	for i := 0; i <= step; i++ {
		msgs = append(msgs,
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": fmt.Sprintf("call_%d", i), "type": "function",
				"function": map[string]any{"name": "read", "arguments": "{}"},
			}}},
			map[string]any{"role": "tool", "tool_call_id": fmt.Sprintf("call_%d", i), "content": fmt.Sprintf("result-%d", i)},
		)
	}
	return msgs
}

func wireTestOpts(msgs []map[string]any) ChatOptions {
	return ChatOptions{
		Model:      "m",
		Product:    "workbuddy",
		Site:       "domestic",
		UserID:     "00000000-0000-4000-8000-000000000001",
		SessionKey: "sess-hardening",
		Messages:   msgs,
	}
}

func TestWorkBuddyCLICommittedStepBeyond64(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	baseOpts := wireTestOpts(wireStepMessages(0))
	msgs := wireStepMessages(0)
	var lastIDs WireIDs
	prev := ""
	seenMsg := map[string]bool{}
	seenIdx := map[int]bool{}
	const steps = 70
	for i := 0; i < steps; i++ {
		// 第 0 步复用基础消息；后续为同轮工具续步。
		if i == 0 {
			msgs = wireStepMessages(0)
		} else {
			msgs = wireStepMessages(i)
		}
		opts := baseOpts
		opts.Messages = msgs
		ids := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs))
		if ids.StepIndex != i {
			t.Fatalf("step %d: StepIndex=%d", i, ids.StepIndex)
		}
		if seenIdx[ids.StepIndex] || seenMsg[ids.MessageID] {
			t.Fatalf("step %d: reuses index/id: %+v", i, ids)
		}
		if ids.PreviousMessageID != prev {
			t.Fatalf("step %d: previous=%q want %q", i, ids.PreviousMessageID, prev)
		}
		if ids.PreviousMessageID == ids.MessageID {
			t.Fatalf("step %d: self-referencing previous id %s", i, ids.MessageID)
		}
		seenIdx[ids.StepIndex] = true
		seenMsg[ids.MessageID] = true
		prev = ids.MessageID
		lastIDs = ids
		client.commitWireStep(strings.TrimSpace(opts.UserID), ids.ConversationID, ids.ConversationRequestID,
			wireMessagesFingerprint(msgs), ids.MessageID, fixtureNowMs)
	}
	if got := len(client.wireState.steps); got != 1 {
		t.Fatalf("steps entries=%d want 1", got)
	}
	// 已提交步数超过 64 后，重试最后一步仍应复用同一 stepIndex/MessageID/previous。
	optsLast := baseOpts
	optsLast.Messages = wireStepMessages(steps - 1)
	retry := client.resolveWireIDs(optsLast, time.UnixMilli(fixtureNowMs))
	if retry.StepIndex != steps-1 || retry.MessageID != lastIDs.MessageID || retry.PreviousMessageID != lastIDs.PreviousMessageID {
		t.Fatalf("retry last committed step changed: %+v want %+v", retry, lastIDs)
	}
	// 第 71 步继续单调递增，不能冻结在 64。
	optsNext := baseOpts
	optsNext.Messages = wireStepMessages(steps)
	next := client.resolveWireIDs(optsNext, time.UnixMilli(fixtureNowMs))
	if next.StepIndex != steps || seenMsg[next.MessageID] || next.PreviousMessageID != lastIDs.MessageID {
		t.Fatalf("step after 70 committed: %+v prev=%s", next, lastIDs.MessageID)
	}
	entry := client.wireState.steps[strings.TrimSpace(baseOpts.UserID)+"\x00"+lastIDs.ConversationID+"\x00"+lastIDs.ConversationRequestID]
	if entry == nil || len(entry.Committed) > wireStepMaxCommitted {
		t.Fatalf("committed window not bounded: %+v", entry)
	}
}

func TestWorkBuddyCLIAttemptsBeyond16(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	baseOpts := wireTestOpts(wireStepMessages(0))
	msgs := wireStepMessages(0)
	const attempts = 18
	results := make([]WireIDs, 0, attempts)
	seenMsg := map[string]bool{}
	prev := ""
	for i := 0; i < attempts; i++ {
		if i > 0 {
			msgs = wireStepMessages(i)
		}
		opts := baseOpts
		opts.Messages = msgs
		ids := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs))
		if ids.StepIndex != i {
			t.Fatalf("attempt %d: StepIndex=%d", i, ids.StepIndex)
		}
		if seenMsg[ids.MessageID] {
			t.Fatalf("attempt %d: duplicate MessageID %s", i, ids.MessageID)
		}
		if ids.PreviousMessageID != prev {
			t.Fatalf("attempt %d: previous=%q want %q", i, ids.PreviousMessageID, prev)
		}
		if ids.PreviousMessageID == ids.MessageID {
			t.Fatalf("attempt %d: self-referencing previous id %s", i, ids.MessageID)
		}
		seenMsg[ids.MessageID] = true
		prev = ids.MessageID
		results = append(results, ids)
	}
	// 滑窗保留最近 16 个 attempt，且它们必须保留各自唯一 stepIndex。
	entry := client.wireState.steps[strings.TrimSpace(baseOpts.UserID)+"\x00"+results[0].ConversationID+"\x00"+results[0].ConversationRequestID]
	if entry == nil || len(entry.Attempts) != wireStepMaxAttempts {
		t.Fatalf("attempt window=%+v", entry)
	}
	seenIdx := map[int]bool{}
	for _, a := range entry.Attempts {
		if seenIdx[a.StepIndex] || a.StepIndex > 17 {
			t.Fatalf("attempt window index collision/overflow: %+v", entry.Attempts)
		}
		seenIdx[a.StepIndex] = true
	}
	// 仍在窗口内的指纹命中同一尝试。
	optsRetained := baseOpts
	optsRetained.Messages = wireStepMessages(10)
	again := client.resolveWireIDs(optsRetained, time.UnixMilli(fixtureNowMs))
	if again.StepIndex != results[10].StepIndex || again.MessageID != results[10].MessageID || again.PreviousMessageID != results[10].PreviousMessageID {
		t.Fatalf("retained attempt changed: %+v want %+v", again, results[10])
	}
	// 已被滑窗淘汰的旧指纹重新分配新步序/新 MessageID，且 previous 不自引用。
	optsDropped := baseOpts
	optsDropped.Messages = wireStepMessages(0)
	dropped := client.resolveWireIDs(optsDropped, time.UnixMilli(fixtureNowMs))
	if dropped.StepIndex != attempts || seenMsg[dropped.MessageID] || dropped.MessageID == dropped.PreviousMessageID {
		t.Fatalf("dropped fingerprint new allocation: %+v", dropped)
	}
}

func TestWorkBuddyCLIEmptyRequestDoesNotPolluteState(t *testing.T) {
	cap := &wireCapture{}
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
	empty := ChatOptions{Model: "m", Product: "workbuddy", Site: "domestic", UserID: "u-empty", SessionKey: "sess-empty"}
	if _, err := client.Complete(context.Background(), empty); err == nil {
		t.Fatal("empty request should fail")
	}
	blank := empty
	blank.Messages = []map[string]any{{"role": "user", "content": "   "}, {"role": "system", "content": ""}}
	if _, err := client.Complete(context.Background(), blank); err == nil {
		t.Fatal("blank request should fail after normalization")
	}
	client.wireState.mu.Lock()
	stepCount := len(client.wireState.steps)
	sendCount := len(client.wireState.sendTimes)
	client.wireState.mu.Unlock()
	if stepCount != 0 || sendCount != 0 {
		t.Fatalf("empty requests polluted state: steps=%d sendTimes=%d", stepCount, sendCount)
	}
	// 随后的真实请求仍从 step0 开始。
	real := blank
	real.Messages = []map[string]any{{"role": "user", "content": "hello"}}
	ids := client.resolveWireIDs(real, time.UnixMilli(fixtureNowMs))
	if ids.StepIndex != 0 || ids.PreviousMessageID != "" || ids.MessageID == "" {
		t.Fatalf("real request after empty polluted: %+v", ids)
	}
}

func TestWorkBuddyCLIWireStateTTLAndGeneration(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	opts := wireTestOpts(wireStepMessages(0))
	T := time.UnixMilli(fixtureNowMs)
	first := client.resolveWireIDs(opts, T)
	client.commitWireStep(strings.TrimSpace(opts.UserID), first.ConversationID, first.ConversationRequestID,
		wireMessagesFingerprint(opts.Messages), first.MessageID, fixtureNowMs)

	// TTL 内重试保持同一 ID。
	within := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs+wireStepTTLMs-1))
	if within.StepIndex != 0 || within.MessageID != first.MessageID || within.PreviousMessageID != "" {
		t.Fatalf("within TTL changed: %+v vs %+v", within, first)
	}
	// TTL 是滑动空闲期（上面的重试刷新了 UpdatedAt）；空闲超过 2h 后旧状态被
	// 清理，重新从 step0 开始；generation 递增使 MessageID 不复用。
	expiredAt := fixtureNowMs + wireStepTTLMs - 1 + wireStepTTLMs + 1
	expired := client.resolveWireIDs(opts, time.UnixMilli(expiredAt))
	if expired.StepIndex != 0 || expired.PreviousMessageID != "" {
		t.Fatalf("expired state not reset: %+v", expired)
	}
	if expired.MessageID == first.MessageID {
		t.Fatalf("expired step0 reused MessageID %s", first.MessageID)
	}
	entry := client.wireState.steps[strings.TrimSpace(opts.UserID)+"\x00"+first.ConversationID+"\x00"+first.ConversationRequestID]
	if entry == nil || entry.Generation != 1 || len(entry.Committed) != 0 || len(entry.Attempts) != 1 {
		t.Fatalf("expired entry not reset with generation 1: %+v", entry)
	}
	// 新 generation 内重试保持稳定。
	stable := client.resolveWireIDs(opts, time.UnixMilli(expiredAt+1))
	if stable.MessageID != expired.MessageID || stable.StepIndex != 0 {
		t.Fatalf("generation 1 not stable: %+v vs %+v", stable, expired)
	}
}

func TestWorkBuddyCLIWireStateFullTableEviction(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	client.wireState.steps = make(map[string]*wireStepEntry, wireStepMaxEntries)
	for i := 0; i < wireStepMaxEntries; i++ {
		key := fmt.Sprintf("prefill-%05d", i)
		client.wireState.steps[key] = &wireStepEntry{
			UpdatedAt: fixtureNowMs + int64(i),
			Attempts:  []wireStepAttempt{{Fingerprint: key, MessageID: key, StepIndex: 0}},
		}
	}
	opts := wireTestOpts(wireStepMessages(0))
	ids := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs+int64(wireStepMaxEntries)+100))
	if ids.StepIndex != 0 || ids.MessageID == "" {
		t.Fatalf("resolve on full table: %+v", ids)
	}
	if got := len(client.wireState.steps); got > wireStepMaxEntries {
		t.Fatalf("table exceeded max: %d", got)
	}
	// 最老条目被逐出，较新条目保留。
	if _, ok := client.wireState.steps["prefill-00000"]; ok {
		t.Fatal("oldest entry should be evicted")
	}
	if _, ok := client.wireState.steps[fmt.Sprintf("prefill-%05d", wireStepMaxEntries-1)]; !ok {
		t.Fatal("newest prefilled entry should remain")
	}
	// 满表重复 resolve 重试保持稳定。
	again := client.resolveWireIDs(opts, time.UnixMilli(fixtureNowMs+int64(wireStepMaxEntries)+101))
	if again != ids {
		t.Fatalf("retry on full table changed: %+v vs %+v", again, ids)
	}
}

func TestClientSendTimesFloodAndTTL(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	base := fixtureNowMs
	const hotConv = "conv-hot"
	hotFirst := client.clientSendTimeMs("u", hotConv, "turn", base)
	for i := 0; i < wireSendTimeMaxEntries-1; i++ {
		client.clientSendTimeMs("u", fmt.Sprintf("conv-%05d", i), "turn", base+int64(i))
	}
	// 活跃重试命中会把 hot 移到 LRU 队尾且保留首次发送时间。
	if got := client.clientSendTimeMs("u", hotConv, "turn", base+5000); got != hotFirst {
		t.Fatalf("hot send time changed: %d want %d", got, hotFirst)
	}
	for i := 0; i < 10; i++ {
		client.clientSendTimeMs("u", fmt.Sprintf("new-%05d", i), "turn", base+6000+int64(i))
	}
	if got := client.clientSendTimeMs("u", hotConv, "turn", base+7000); got != hotFirst {
		t.Fatalf("flood evicted active hot entry: %d want %d", got, hotFirst)
	}
	client.wireState.mu.Lock()
	n := len(client.wireState.sendTimes)
	client.wireState.mu.Unlock()
	if n > wireSendTimeMaxEntries {
		t.Fatalf("sendTimes exceeded max: %d", n)
	}
	// TTL 过期后重新计首次发送时间。
	expClient := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	t0 := expClient.clientSendTimeMs("u", "c", "t", base)
	if t0 != base {
		t.Fatalf("initial send time=%d", t0)
	}
	if same := expClient.clientSendTimeMs("u", "c", "t", base+wireStepTTLMs-1); same != base {
		t.Fatalf("within TTL send time=%d", same)
	}
	expired := expClient.clientSendTimeMs("u", "c", "t", base+wireStepTTLMs+1)
	if expired != base+wireStepTTLMs+1 {
		t.Fatalf("expired send time not renewed: %d", expired)
	}
}

func TestWorkBuddyCLIGzipDisabledCooldown(t *testing.T) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	opts := wireTestOpts(wireStepMessages(0))
	client.gzipDisabled.Store(true)
	T := fixtureNowMs
	client.resolveWireIDs(opts, time.UnixMilli(T))
	if !client.gzipDisabled.Load() {
		t.Fatal("cooldown should keep gzip disabled initially")
	}
	client.resolveWireIDs(opts, time.UnixMilli(T+wireGzipRetryCooldownMs-1))
	if !client.gzipDisabled.Load() {
		t.Fatal("gzip re-enabled before cooldown elapsed")
	}
	client.resolveWireIDs(opts, time.UnixMilli(T+wireGzipRetryCooldownMs))
	if client.gzipDisabled.Load() {
		t.Fatal("gzip should be re-enabled after cooldown")
	}
	// 再次失败后重新进入冷却期。
	client.gzipDisabled.Store(true)
	T2 := T + wireGzipRetryCooldownMs + 10
	client.resolveWireIDs(opts, time.UnixMilli(T2))
	if !client.gzipDisabled.Load() {
		t.Fatal("second disable should start new cooldown")
	}
	client.resolveWireIDs(opts, time.UnixMilli(T2+wireGzipRetryCooldownMs))
	if client.gzipDisabled.Load() {
		t.Fatal("second cooldown should elapse")
	}
}

func TestGzipCompressPooledDeterministicAndConcurrent(t *testing.T) {
	payloads := [][]byte{
		{},
		[]byte("small payload <>& 中文"),
		bytes.Repeat([]byte("compress-me-"), 500),
		make([]byte, 64<<10),
	}
	for i := range payloads[3] {
		payloads[3][i] = byte(i * 31)
	}
	for i, payload := range payloads {
		got, err := gzipCompress(payload)
		if err != nil {
			t.Fatalf("payload %d gzipCompress: %v", i, err)
		}
		// 与一次性新建 writer 的输出逐字节一致（Reset 不会污染 header/校验位）。
		var fresh bytes.Buffer
		zw := gzip.NewWriter(&fresh)
		if _, err := zw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, fresh.Bytes()) {
			t.Fatalf("payload %d pooled gzip differs from fresh writer", i)
		}
		zr, err := gzip.NewReader(bytes.NewReader(got))
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := io.ReadAll(zr)
		_ = zr.Close()
		if err != nil || !bytes.Equal(decoded, payload) {
			t.Fatalf("payload %d roundtrip err=%v", i, err)
		}
	}
	// 并发使用池：输出独立且可正确解压。
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				payload := bytes.Repeat([]byte(fmt.Sprintf("worker-%d-iter-%d-", id, j)), 20)
				got, err := gzipCompress(payload)
				if err != nil {
					errCh <- err
					return
				}
				zr, err := gzip.NewReader(bytes.NewReader(got))
				if err != nil {
					errCh <- err
					return
				}
				decoded, err := io.ReadAll(zr)
				_ = zr.Close()
				if err != nil || !bytes.Equal(decoded, payload) {
					errCh <- fmt.Errorf("worker %d iter %d mismatch", id, j)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestWorkBuddyCLIGzipFallbackPlaintextBytesIdentical(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"400 gzip parse", http.StatusBadRequest, "{\"code\":11101,\"message\":\"gzip parse failed\"}"},
		{"415 content-encoding", http.StatusUnsupportedMediaType, "content-encoding gzip not supported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cap := &wireCapture{}
			cap.respond = func(req *http.Request, body []byte) (*http.Response, error) {
				if req.Header.Get("Content-Encoding") == "gzip" {
					return &http.Response{
						StatusCode: tc.status,
						Status:     fmt.Sprintf("%d", tc.status),
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(tc.body)),
						Request:    req,
					}, nil
				}
				return sseOK(req), nil
			}
			client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, cap)
			opts := ChatOptions{
				Model: "m", Product: "workbuddy", Site: "domestic", UserID: "u1",
				Messages: []map[string]any{{"role": "user", "content": "hello"}},
			}
			if _, err := client.Complete(context.Background(), opts); err != nil {
				t.Fatalf("Complete fallback: %v", err)
			}
			reqs := cap.snapshot()
			if len(reqs) != 2 {
				t.Fatalf("requests=%d want 2", len(reqs))
			}
			if reqs[0].header.Get("Content-Encoding") != "gzip" || reqs[1].header.Get("Content-Encoding") != "" {
				t.Fatalf("encoding headers wrong: %v / %v", reqs[0].header, reqs[1].header)
			}
			_, rawGzip := decodeRequestPayload(t, reqs[0])
			_, rawPlain := decodeRequestPayload(t, reqs[1])
			if !bytes.Equal(rawGzip, rawPlain) {
				t.Fatalf("fallback plaintext bytes differ from decompressed gzip payload")
			}
			// gzip 载荷必须可被标准解压器读取且摘要一致。
			zr, err := gzip.NewReader(bytes.NewReader(reqs[0].body))
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := io.ReadAll(zr)
			_ = zr.Close()
			if err != nil || sha256.Sum256(decoded) != sha256.Sum256(rawPlain) {
				t.Fatalf("gzip request body inconsistent: err=%v", err)
			}
		})
	}
}

func BenchmarkGzipCompressSmall(b *testing.B) {
	payload := bytes.Repeat([]byte("{\"role\":\"user\",\"content\":\"hello world\"},"), 32)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := gzipCompress(payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkResolveWireIDsFullTable(b *testing.B) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	client.wireState.steps = make(map[string]*wireStepEntry, wireStepMaxEntries)
	for i := 0; i < wireStepMaxEntries; i++ {
		key := fmt.Sprintf("prefill-%05d", i)
		client.wireState.steps[key] = &wireStepEntry{
			UpdatedAt: fixtureNowMs,
			Attempts:  []wireStepAttempt{{Fingerprint: key, MessageID: key}},
		}
	}
	opts := wireTestOpts(wireStepMessages(0))
	now := time.UnixMilli(fixtureNowMs + 1)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = client.resolveWireIDs(opts, now)
	}
}

func BenchmarkResolveWireIDsHot(b *testing.B) {
	client := newWireTestClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, &wireCapture{})
	opts := wireTestOpts(wireStepMessages(0))
	now := time.UnixMilli(fixtureNowMs + 1)
	_ = client.resolveWireIDs(opts, now)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = client.resolveWireIDs(opts, now)
	}
}
