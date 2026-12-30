package provider

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestLogUpstreamFailureRedactsPromptAndToolArguments(t *testing.T) {
	const (
		userPrompt = "TOP_SECRET_USER_PROMPT_12345"
		toolArgs   = `{"cmd":"TOP_SECRET_TOOL_ARGS_67890"}`
		toolOutput = "TOP_SECRET_TOOL_OUTPUT_abcde"
		toolDesc   = "TOP_SECRET_TOOL_DESCRIPTION"
	)
	body := map[string]any{
		"model": "hy4-preview",
		"messages": []map[string]any{
			{"role": "user", "content": userPrompt},
			{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": "call_1", "type": "function",
				"function": map[string]any{"name": "bash", "arguments": toolArgs},
			}}},
			{"role": "tool", "tool_call_id": "call_1", "content": toolOutput},
		},
		"tools": []any{map[string]any{
			"type":     "function",
			"function": map[string]any{"name": "bash", "description": toolDesc},
		}},
	}
	var buf bytes.Buffer
	c := &Client{Log: slog.New(slog.NewTextHandler(&buf, nil))}
	c.logUpstreamFailure("invalid function call parameters", 400, body, ChatOptions{Site: "domestic"}, "/v2/chat/completions", "www.codebuddy.cn", "domestic", "hy4-preview")
	logged := buf.String()
	for _, secret := range []string{userPrompt, toolArgs, toolOutput, toolDesc, "preview:"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("default failure log leaked %q: %s", secret, logged)
		}
	}
	if !strings.Contains(logged, "contentLen") || !strings.Contains(logged, "toolCallNames") {
		t.Fatalf("diagnostic metadata missing from log: %s", logged)
	}
}

func TestFailureDumpRemainsExplicitOptIn(t *testing.T) {
	const secret = "TOP_SECRET_PROMPT_FOR_EXPLICIT_DUMP"
	body := map[string]any{
		"model":    "hy4-preview",
		"messages": []map[string]any{{"role": "user", "content": secret}},
	}
	dir := t.TempDir()
	c := &Client{
		Log:            slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		FailureDumpDir: dir,
	}
	c.logUpstreamFailure("bad request", 400, body, ChatOptions{Site: "domestic"}, "/v2/chat/completions", "www.codebuddy.cn", "domestic", "hy4-preview")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".request.json") {
			continue
		}
		found = true
		raw, err := os.ReadFile(dir + "/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), secret) {
			t.Fatalf("explicit failure dump must keep full request body: %s", raw)
		}
	}
	if !found {
		t.Fatal("FailureDumpDir set but no request dump was written")
	}
}
