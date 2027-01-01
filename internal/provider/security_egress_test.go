package provider_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

type capturedReq struct {
	host   string
	path   string
	header http.Header
	body   []byte
}

type officialRewriteTransport struct {
	official     *url.URL
	mu           sync.Mutex
	requests     []capturedReq
	otherHits    atomic.Int32
	officialHits atomic.Int32
}

func (t *officialRewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}
	clone := r.Clone(r.Context())
	clone.Body = io.NopCloser(bytes.NewReader(body))
	if r.URL.Scheme == "https" && provider.AllowedUpstreamURL(r.URL.String()) {
		t.officialHits.Add(1)
		t.mu.Lock()
		t.requests = append(t.requests, capturedReq{host: r.URL.Host, path: r.URL.Path, header: r.Header.Clone(), body: body})
		t.mu.Unlock()
		clone.URL.Scheme = t.official.Scheme
		clone.URL.Host = t.official.Host
		clone.Host = t.official.Host
		return http.DefaultTransport.RoundTrip(clone)
	}
	t.otherHits.Add(1)
	return http.DefaultTransport.RoundTrip(clone)
}

func (t *officialRewriteTransport) snapshot() []capturedReq {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]capturedReq(nil), t.requests...)
}

func sseOKBody() string {
	return "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
}

func TestProtocolDirectEndpointRejectsUnsafeAccountURLs(t *testing.T) {
	cases := []struct {
		name string
		opts provider.ChatOptions
		want string
	}{
		{
			name: "global http loopback base and endpoint",
			opts: provider.ChatOptions{Site: "global", BaseURL: "http://127.0.0.1:9999", APIEndpoint: "http://127.0.0.1:9999/v2/chat/completions"},
			want: "https://www.codebuddy.ai/v2/chat/completions",
		},
		{
			name: "global arbitrary host",
			opts: provider.ChatOptions{Site: "global", BaseURL: "https://evil.example", APIEndpoint: "https://evil.example/v2/chat/completions"},
			want: "https://www.codebuddy.ai/v2/chat/completions",
		},
		{
			name: "suffix spoof",
			opts: provider.ChatOptions{Site: "global", BaseURL: "https://www.codebuddy.ai.evil.example", APIEndpoint: "https://www.codebuddy.ai.evil.example/v2/chat/completions"},
			want: "https://www.codebuddy.ai/v2/chat/completions",
		},
		{
			name: "userinfo host",
			opts: provider.ChatOptions{Site: "global", APIEndpoint: "https://www.codebuddy.ai@evil.example/v2/chat/completions"},
			want: "https://www.codebuddy.ai/v2/chat/completions",
		},
		{
			name: "http official host forced https",
			opts: provider.ChatOptions{Site: "global", BaseURL: "http://www.codebuddy.ai", APIEndpoint: "http://www.codebuddy.ai/v2/chat/completions"},
			want: "https://www.codebuddy.ai/v2/chat/completions",
		},
		{
			name: "non-default port",
			opts: provider.ChatOptions{Site: "global", APIEndpoint: "https://www.codebuddy.ai:8443/v2/chat/completions"},
			want: "https://www.codebuddy.ai/v2/chat/completions",
		},
		{
			name: "domestic arbitrary host",
			opts: provider.ChatOptions{Site: "domestic", BaseURL: "http://127.0.0.1:9999", APIEndpoint: "http://127.0.0.1:9999/v2/chat/completions"},
			want: "https://copilot.tencent.com/v2/chat/completions",
		},
		{
			name: "domestic host with global product",
			opts: provider.ChatOptions{Site: "global", Product: "workbuddy", BaseURL: "http://127.0.0.1:9999", APIEndpoint: "http://127.0.0.1:9999/v2/chat/completions"},
			want: "https://www.workbuddy.ai/v2/chat/completions",
		},
		{
			name: "valid official endpoint kept",
			opts: provider.ChatOptions{Site: "global", BaseURL: "https://www.codebuddy.ai", APIEndpoint: "https://www.codebuddy.ai/v2/chat/completions"},
			want: "https://www.codebuddy.ai/v2/chat/completions",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := provider.ResolveProtocolDirectEndpoint(tc.opts); got != tc.want {
				t.Fatalf("endpoint=%q want %q", got, tc.want)
			}
			if provider.AllowedUpstreamURL(tc.want) == false {
				t.Fatalf("want URL must be allowlisted: %s", tc.want)
			}
		})
	}
	if provider.AllowedUpstreamURL("http://www.codebuddy.ai/v2") {
		t.Fatal("http must be rejected")
	}
	if provider.AllowedUpstreamURL("https://127.0.0.1/v2") {
		t.Fatal("loopback must be rejected")
	}
	if provider.AllowedUpstreamURL("https://localhost/v2") {
		t.Fatal("localhost must be rejected")
	}
}

func TestCompleteNeverSendsCredentialsToIllegalHost(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseOKBody())
	}))
	defer official.Close()
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("illegal host received request: %s %s", r.Method, r.URL.Path)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer evil.Close()

	officialURL, _ := url.Parse(official.URL)
	rt := &officialRewriteTransport{official: officialURL}
	client := provider.NewClient(config.Config{})
	client.HTTP = &http.Client{Transport: rt}

	opts := provider.ChatOptions{
		Model:              "auto",
		Messages:           []map[string]any{{"role": "user", "content": "hi"}},
		Site:               "global",
		Product:            "codebuddy",
		BaseURL:            evil.URL,
		APIEndpoint:        evil.URL + "/v2/chat/completions",
		BearerToken:        "synthetic-bearer-secret",
		UserID:             "u-1",
		EnterpriseID:       "ent-1",
		TenantID:           "ent-1",
		DepartmentFullName: "dept-1",
	}
	if _, err := client.Complete(context.Background(), opts); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if rt.otherHits.Load() != 0 {
		t.Fatalf("illegal host transport hits=%d", rt.otherHits.Load())
	}
	reqs := rt.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("official requests=%d want 1", len(reqs))
	}
	req := reqs[0]
	if req.host != "www.codebuddy.ai" {
		t.Fatalf("request host=%q want www.codebuddy.ai", req.host)
	}
	if req.header.Get("Authorization") != "Bearer synthetic-bearer-secret" {
		t.Fatalf("Authorization=%q", req.header.Get("Authorization"))
	}
	if req.header.Get("X-User-Id") != "u-1" || req.header.Get("X-Enterprise-Id") != "ent-1" || req.header.Get("X-Tenant-Id") != "ent-1" || req.header.Get("X-Department-Info") != "dept-1" {
		t.Fatalf("enterprise headers missing: %v", req.header)
	}
}

func TestLegacyExtraHeadersCannotOverrideCriticalOrInjectCRLF(t *testing.T) {
	client := provider.NewClient(config.Config{})
	headers, _ := client.BuildProtocolDirectHeaders(provider.ChatOptions{
		Site:               "global",
		Product:            "codebuddy",
		BearerToken:        "good-token",
		UserID:             "good-user",
		EnterpriseID:       "good-ent",
		TenantID:           "good-tenant",
		DepartmentFullName: "good-dept",
		ExtraHeaders: map[string]string{
			"Authorization":     "Bearer attacker",
			"X-User-Id":         "attacker",
			"X-Enterprise-Id":   "attacker",
			"X-Tenant-Id":       "attacker",
			"X-Department-Info": "attacker",
			"X-Domain":          "evil.example",
			"User-Agent":        "attacker/1.0",
			"Content-Type":      "text/plain",
			"X-Request-ID":      "attacker",
			"X-Custom":          "keep",
			"X-CRLF":            "ok\r\nX-Evil: 1",
			"X-Bad Name":        "drop",
		},
	})
	if headers.Get("Authorization") != "Bearer good-token" {
		t.Fatalf("Authorization overridden: %q", headers.Get("Authorization"))
	}
	if headers.Get("X-User-Id") != "good-user" {
		t.Fatalf("X-User-Id overridden: %q", headers.Get("X-User-Id"))
	}
	if headers.Get("X-Enterprise-Id") != "good-ent" || headers.Get("X-Tenant-Id") != "good-tenant" || headers.Get("X-Department-Info") != "good-dept" {
		t.Fatalf("enterprise headers overridden: %v", headers)
	}
	if headers.Get("X-Domain") != "www.codebuddy.ai" {
		t.Fatalf("X-Domain overridden: %q", headers.Get("X-Domain"))
	}
	if headers.Get("User-Agent") == "attacker/1.0" || headers.Get("Content-Type") == "text/plain" || headers.Get("X-Request-ID") == "attacker" {
		t.Fatalf("critical headers overridden: %v", headers)
	}
	if headers.Get("X-Custom") != "keep" {
		t.Fatalf("harmless extra header lost: %v", headers)
	}
	if headers.Get("X-CRLF") != "" || headers.Get("X-Evil") != "" || headers.Get("X-Bad Name") != "" {
		t.Fatalf("CRLF/invalid header leaked: %v", headers)
	}

	wireClient := provider.NewClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI})
	wireHeaders, _ := wireClient.BuildProtocolDirectHeaders(provider.ChatOptions{
		Site:        "global",
		Product:     "workbuddy",
		BearerToken: "good-token",
		UserID:      "u-1",
		ExtraHeaders: map[string]string{
			"X-Debug":  "ok",
			"X-Inject": "ok\r\nX-Evil: 1",
		},
	})
	if wireHeaders.Get("X-Debug") != "ok" {
		t.Fatalf("wire harmless extra header lost: %v", wireHeaders)
	}
	if wireHeaders.Get("X-Inject") != "" || wireHeaders.Get("X-Evil") != "" {
		t.Fatalf("wire CRLF header leaked: %v", wireHeaders)
	}
}

func TestExtraFieldsCannotBypassPromptCacheKeyPolicy(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseOKBody())
	}))
	defer official.Close()
	officialURL, _ := url.Parse(official.URL)

	run := func(cfg config.Config, opts provider.ChatOptions) map[string]any {
		t.Helper()
		rt := &officialRewriteTransport{official: officialURL}
		client := provider.NewClient(cfg)
		client.HTTP = &http.Client{Transport: rt}
		if _, err := client.Complete(context.Background(), opts); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		reqs := rt.snapshot()
		if len(reqs) != 1 {
			t.Fatalf("requests=%d", len(reqs))
		}
		rawBody := reqs[0].body
		if reqs[0].header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(bytes.NewReader(rawBody))
			if err != nil {
				t.Fatalf("gzip body: %v", err)
			}
			rawBody, err = io.ReadAll(gz)
			_ = gz.Close()
			if err != nil {
				t.Fatalf("gunzip body: %v", err)
			}
		}
		var body map[string]any
		if err := json.Unmarshal(rawBody, &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		return body
	}
	base := provider.ChatOptions{
		Model:       "deepseek-v4.1-flash",
		Product:     "workbuddy",
		Site:        "domestic",
		UserID:      "00000000-0000-4000-8000-000000000001",
		BearerToken: "tok",
		Messages:    []map[string]any{{"role": "user", "content": "hi"}},
		ExtraFields: map[string]any{"prompt_cache_key": "attacker-raw-key", "custom_field": "kept"},
	}
	body := run(config.Config{WireProfile: config.WireProfileWorkBuddyCLI}, base)
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("default policy leaked prompt_cache_key: %v", body["prompt_cache_key"])
	}
	if body["custom_field"] != "kept" {
		t.Fatalf("custom extra field lost: %v", body["custom_field"])
	}

	opts2 := base
	opts2.PromptCacheKey = "client-sess-1"
	opts2.ExtraFields = map[string]any{"prompt_cache_key": "attacker-raw-key"}
	body2 := run(config.Config{WireProfile: config.WireProfileWorkBuddyCLI, WirePromptCacheKeyPassthrough: true}, opts2)
	key, _ := body2["prompt_cache_key"].(string)
	if key == "" || key == "attacker-raw-key" || key == "client-sess-1" {
		t.Fatalf("prompt_cache_key must be isolated derivation, got %q", key)
	}
}

func TestProviderErrorsRedactPIIAndBoundSize(t *testing.T) {
	const (
		email = "audit.uid@example.invalid"
		phone = "13800138000"
		uin   = "1234567890123"
		ent   = "ent-secret-987"
		ten   = "tenant-secret-555"
		dept  = "研发一部"
	)
	handlerBody := func(status int, big int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(status)
			msg := "failed for " + email + " phone " + phone + " uin: " + uin + " enterpriseId=" + ent + " tenantId=" + ten + " departmentFullName=" + dept + " " + strings.Repeat("x", big)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg, "code": 11128}})
		}
	}
	for _, tc := range []struct {
		name string
		body int
	}{
		{"small", 10},
		{"huge", 200000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(handlerBody(http.StatusBadRequest, tc.body))
			defer server.Close()
			officialURL, _ := url.Parse(server.URL)
			rt := &officialRewriteTransport{official: officialURL}
			client := provider.NewClient(config.Config{})
			client.HTTP = &http.Client{Transport: rt}
			var logBuf bytes.Buffer
			client.Log = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
			_, err := client.Complete(context.Background(), provider.ChatOptions{
				Model:       "auto",
				Messages:    []map[string]any{{"role": "user", "content": "hi"}},
				Site:        "global",
				BearerToken: "tok",
			})
			if err == nil {
				t.Fatal("expected error")
			}
			chatErr, ok := err.(*provider.ChatError)
			if !ok {
				t.Fatalf("error type=%T: %v", err, err)
			}
			if chatErr.Status != http.StatusBadRequest || chatErr.RetryAfterHeader() != "7" {
				t.Fatalf("status=%d retryAfter=%q", chatErr.Status, chatErr.RetryAfterHeader())
			}
			text := err.Error()
			if len(text) > provider.MaxErrorBytes {
				t.Fatalf("error length=%d exceeds %d", len(text), provider.MaxErrorBytes)
			}
			if !strings.Contains(text, "400") {
				t.Fatalf("status contract lost: %q", text)
			}
			for _, bad := range []string{email, phone, uin, ent, ten, dept} {
				if strings.Contains(text, bad) {
					t.Fatalf("PII leaked in error: %q", bad)
				}
				if strings.Contains(logBuf.String(), bad) {
					t.Fatalf("PII leaked in log: %q", bad)
				}
			}
			if strings.Contains(logBuf.String(), strings.Repeat("x", 400)) {
				t.Fatal("huge filler leaked into log")
			}
		})
	}
}

func TestSSEUpstreamErrorRedacted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"error\":{\"message\":\"auth failed for user@example.invalid phone 13800138000 uin=987654321\"}}\n\n")
	}))
	defer server.Close()
	officialURL, _ := url.Parse(server.URL)
	rt := &officialRewriteTransport{official: officialURL}
	client := provider.NewClient(config.Config{})
	client.HTTP = &http.Client{Transport: rt}
	client.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	result, err := client.Complete(context.Background(), provider.ChatOptions{
		Model:    "auto",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
		Site:     "global",
	})
	if err == nil {
		t.Fatal("expected SSE error")
	}
	for _, bad := range []string{"user@example.invalid", "13800138000", "987654321"} {
		if strings.Contains(err.Error(), bad) {
			t.Fatalf("PII leaked in sse error: %q", bad)
		}
		for _, e := range result.Turn.Errors {
			if strings.Contains(e, bad) {
				t.Fatalf("PII leaked in Turn.Errors: %q", bad)
			}
		}
	}
}

func outboundHeaderLookupFold(h http.Header, name string) (string, bool) {
	for k, vals := range h {
		if !strings.EqualFold(k, name) {
			continue
		}
		if len(vals) == 0 {
			return "", true
		}
		return vals[0], true
	}
	return "", false
}

func outboundHeaderCountFold(h http.Header, name string) int {
	n := 0
	for k := range h {
		if strings.EqualFold(k, name) {
			n++
		}
	}
	return n
}

// TestOutboundExtraHeadersProtectionMatrix 覆盖 legacy / workbuddy-cli 两种 client
// 与 ExtraHeaders（未信任）/ TrustedExtraHeaders（受信任）两种来源的四种组合。
// 逐跳/凭据/转发头与前缀保留头在四种组合中都不得注入；生成的身份头不得被未信任
// ExtraHeaders 覆盖，受信任来源仅可覆盖 wireTrustedOverrideHeaders 白名单。
func TestOutboundExtraHeadersProtectionMatrix(t *testing.T) {
	clients := []struct {
		name         string
		wireProfile  string
		product      string
		userID       string
		generatedIDE string
	}{
		{name: "legacy", wireProfile: config.WireProfileLegacy, product: "codebuddy", userID: "good-user", generatedIDE: "CLI"},
		{name: "workbuddy-cli", wireProfile: config.WireProfileWorkBuddyCLI, product: "workbuddy", userID: "u-1", generatedIDE: "WorkBuddy"},
	}
	forbidden := []string{
		"Cookie", "Set-Cookie", "Proxy-Authorization", "Host", "Connection",
		"Content-Length", "Transfer-Encoding", "Upgrade", "TE", "Trailer",
		"Keep-Alive", "Proxy-Connection", "X-Forwarded-For", "X-Api-Key",
		"X-No-Inject", "X-Wb-Inject", "X-Stainless-Inject", "X-Expert-Inject",
		"X-CRLF", "X-Evil", "X-Bad Name",
	}
	for _, cc := range clients {
		for _, trusted := range []bool{false, true} {
			label := cc.name + "/untrusted"
			if trusted {
				label = cc.name + "/trusted"
			}
			t.Run(label, func(t *testing.T) {
				extra := map[string]string{
					"Cookie":              "session=attacker",
					"Set-Cookie":          "attacker=1",
					"Proxy-Authorization": "Basic attacker",
					"Host":                "evil.example",
					"Connection":          "close, X-Evil",
					"Content-Length":      "999",
					"Transfer-Encoding":   "chunked",
					"Upgrade":             "websocket",
					"TE":                  "trailers",
					"Trailer":             "X-Trailer",
					"Keep-Alive":          "timeout=5",
					"Proxy-Connection":    "keep-alive",
					"Authorization":       "Bearer attacker",
					"X-User-Id":           "attacker",
					"X-Forwarded-For":     "1.2.3.4",
					"X-Api-Key":           "attacker-key",
					"X-No-Inject":         "blocked",
					"X-Wb-Inject":         "blocked",
					"X-Stainless-Inject":  "blocked",
					"X-Expert-Inject":     "blocked",
					"X-CRLF":              "ok\r\nX-Evil: 1",
					"X-Bad Name":          "drop",
					"X-Debug":             "keep",
					"X-Custom":            "keep-custom",
					"X-IDE-Name":          "VSCode",
					"x-raw-cli":           "keep-raw",
				}
				// 排序后应用：小写键排在后面并确定胜出（受信任与未信任路径一致）。
				extra["X-Case-Dedup"] = "upper"
				extra["x-case-dedup"] = "lower"
				// trim 后同名键也必须确定胜出（空白前缀键先于正常键排序）。
				extra[" X-Case-Trim"] = "padded"
				extra["X-Case-Trim"] = "plain"
				opts := provider.ChatOptions{
					Site:        "global",
					Product:     cc.product,
					BearerToken: "good-token",
					UserID:      cc.userID,
				}
				if trusted {
					opts.TrustedExtraHeaders = extra
				} else {
					opts.ExtraHeaders = extra
				}
				client := provider.NewClient(config.Config{WireProfile: cc.wireProfile})
				h, _ := client.BuildProtocolDirectHeaders(opts)
				for _, name := range forbidden {
					if v, ok := outboundHeaderLookupFold(h, name); ok {
						t.Fatalf("forbidden header %s leaked: %q (headers=%v)", name, v, h)
					}
				}
				if got := h.Get("Authorization"); got != "Bearer good-token" {
					t.Fatalf("Authorization=%q want generated Bearer good-token", got)
				}
				if got, ok := outboundHeaderLookupFold(h, "X-User-Id"); !ok || got != cc.userID {
					t.Fatalf("X-User-Id=%q ok=%v want generated %q", got, ok, cc.userID)
				}
				wantIDE := cc.generatedIDE
				if trusted {
					wantIDE = "VSCode"
				}
				if got, ok := outboundHeaderLookupFold(h, "X-IDE-Name"); !ok || got != wantIDE {
					t.Fatalf("X-IDE-Name=%q ok=%v want %q", got, ok, wantIDE)
				}
				if n := outboundHeaderCountFold(h, "X-IDE-Name"); n != 1 {
					t.Fatalf("X-IDE-Name case-variant count=%d want 1 (headers=%v)", n, h)
				}
				for name, want := range map[string]string{"X-Debug": "keep", "X-Custom": "keep-custom", "x-raw-cli": "keep-raw"} {
					if got, ok := outboundHeaderLookupFold(h, name); !ok || got != want {
						t.Fatalf("allowed header %s=%q ok=%v want %q", name, got, ok, want)
					}
				}
				if !trusted && cc.name == "workbuddy-cli" {
					if _, ok := h["x-raw-cli"]; !ok {
						t.Fatalf("CLI raw ExtraHeaders casing not preserved: %v", h)
					}
				}
				if n := outboundHeaderCountFold(h, "X-Case-Dedup"); n != 1 {
					t.Fatalf("X-Case-Dedup case-variant count=%d want 1 (headers=%v)", n, h)
				}
				if got, ok := outboundHeaderLookupFold(h, "X-Case-Dedup"); !ok || got != "lower" {
					t.Fatalf("X-Case-Dedup=%q ok=%v want deterministic lowercase winner", got, ok)
				}
				if n := outboundHeaderCountFold(h, "X-Case-Trim"); n != 1 {
					t.Fatalf("X-Case-Trim case-variant count=%d want 1 (headers=%v)", n, h)
				}
				if got, ok := outboundHeaderLookupFold(h, "X-Case-Trim"); !ok || got != "plain" {
					t.Fatalf("X-Case-Trim=%q ok=%v want deterministic plain winner", got, ok)
				}
			})
		}
	}
}
