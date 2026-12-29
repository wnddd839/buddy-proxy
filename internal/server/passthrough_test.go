package server

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func TestExtractPassthroughFields(t *testing.T) {
	raw := []byte(`{"model":"auto","messages":[],"extra_vars":{"callerKey":"kept","initiator":"user"},"prompt_cache_key":"  sess-1  ","custom_field":{"n":1},"tools":[]}`)
	vars, fields, key := extractPassthroughFields(raw, chatBodyKnownKeys)
	if key != "sess-1" {
		t.Fatalf("prompt_cache_key=%q", key)
	}
	if vars["callerKey"] != "kept" || vars["initiator"] != "user" {
		t.Fatalf("extra_vars=%v", vars)
	}
	if fields["custom_field"] == nil || fields["model"] != nil || fields["messages"] != nil || fields["extra_vars"] != nil || fields["prompt_cache_key"] != nil {
		t.Fatalf("extra_fields=%v", fields)
	}
	// Invalid / non-object shapes are ignored without failing.
	vars, fields, key = extractPassthroughFields([]byte(`{"extra_vars":"x","prompt_cache_key":123,"custom":"y"}`), chatBodyKnownKeys)
	if vars != nil || key != "" || fields["custom"] != "y" {
		t.Fatalf("invalid shape vars=%v fields=%v key=%q", vars, fields, key)
	}
	// Responses request unknown fields and known-field filtering.
	vars, fields, key = extractPassthroughFields([]byte(`{"model":"auto","input":"hi","extra_vars":{"a":1},"prompt_cache_key":"p1","service_tier":"default","custom_resp_field":true}`), responsesBodyKnownKeys)
	if vars == nil || key != "p1" || fields["custom_resp_field"] != true || fields["service_tier"] != nil || fields["input"] != nil {
		t.Fatalf("responses passthrough vars=%v fields=%v key=%q", vars, fields, key)
	}
}

type wirePassthroughCapture struct {
	mu     sync.Mutex
	header http.Header
	body   map[string]any
}

func (c *wirePassthroughCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.header = req.Header.Clone()
	raw, _ := io.ReadAll(req.Body)
	if strings.EqualFold(req.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(strings.NewReader(string(raw)))
		if err == nil {
			raw, _ = io.ReadAll(gz)
			_ = gz.Close()
		}
	}
	_ = json.Unmarshal(raw, &c.body)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")),
		Request:    req,
	}, nil
}

func TestChatPassthroughToProviderWireProfile(t *testing.T) {
	srv := testServerCfg(t, config.Config{RequireAPIKey: true, Site: "global", Product: "workbuddy", WireProfile: config.WireProfileWorkBuddyCLI})
	cap := &wirePassthroughCapture{}
	srv.Svc.Provider.HTTP = &http.Client{Transport: cap}
	account, _, err := srv.Svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{Site: "global", BearerToken: "fixture", Enabled: true}))
	if err != nil {
		t.Fatal(err)
	}
	srv.Svc.SetAPIKeys([]config.APIKeyBinding{{Key: "fixture-key", AccountID: account.ID}})
	body := `{"model":"auto","stream":false,"messages":[{"role":"user","content":"hi"}],"extra_vars":{"callerKey":"kept"},"custom_field":"kept","prompt_cache_key":"client-sess-1","reasoning_effort":"high"}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:32126/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer fixture-key")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	cap.mu.Lock()
	defer cap.mu.Unlock()
	if cap.body == nil {
		t.Fatal("upstream body not captured")
	}
	if cap.body["custom_field"] != "kept" {
		t.Fatalf("custom_field lost: %v", cap.body["custom_field"])
	}
	extra, _ := cap.body["extra_vars"].(map[string]any)
	if extra == nil || extra["callerKey"] != "kept" || extra["initiator"] != "user" || extra["interactionType"] != "prompt" || extra["harnessMetadata"] == nil {
		t.Fatalf("extra_vars=%v", cap.body["extra_vars"])
	}
	if _, ok := cap.body["prompt_cache_key"]; ok {
		t.Fatalf("default policy must not pass prompt_cache_key: %v", cap.body["prompt_cache_key"])
	}
	if cap.header.Get("User-Agent") != "WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0" {
		t.Fatalf("UA=%q", cap.header.Get("User-Agent"))
	}
}
