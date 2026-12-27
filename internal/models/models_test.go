package models

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestMergeModelsByID(t *testing.T) {
	merged := mergeModelsByID(
		[]map[string]any{{"id": "gpt-5.4"}, {"id": "gemini-3.5-flash"}},
		[]map[string]any{{"id": "hy4-preview"}, {"id": "gpt-5.4"}},
	)
	if len(merged) != 3 {
		t.Fatalf("len=%d want 3: %+v", len(merged), merged)
	}
	ids := make([]string, len(merged))
	for i, m := range merged {
		ids[i] = modelRowID(m)
	}
	if ids[0] != "gpt-5.4" || ids[1] != "gemini-3.5-flash" || ids[2] != "hy4-preview" {
		t.Fatalf("order/ids=%v", ids)
	}
}

func TestV3ConfigCandidateBasesGlobalMergesCopilot(t *testing.T) {
	bases := v3ConfigCandidateBases(provider.ChatOptions{
		Site:    "global",
		BaseURL: "https://www.codebuddy.ai",
	})
	if len(bases) != 2 || bases[0] != "https://www.codebuddy.ai" || bases[1] != "https://copilot.tencent.com" {
		t.Fatalf("global bases=%v", bases)
	}
	domestic := v3ConfigCandidateBases(provider.ChatOptions{Site: "domestic"})
	if len(domestic) != 1 || domestic[0] != "https://copilot.tencent.com" {
		t.Fatalf("domestic bases=%v", domestic)
	}
}

func TestV3ConfigCandidateBasesWorkBuddyDoesNotMergeCopilot(t *testing.T) {
	global := v3ConfigCandidateBases(provider.ChatOptions{
		Site:    "global",
		Product: "workbuddy",
		BaseURL: "https://www.workbuddy.ai",
	})
	if len(global) != 1 || global[0] != "https://www.workbuddy.ai" {
		t.Fatalf("workbuddy global bases=%v", global)
	}
	domestic := v3ConfigCandidateBases(provider.ChatOptions{Site: "domestic", Product: "workbuddy"})
	if len(domestic) != 1 || domestic[0] != "https://www.workbuddy.cn" {
		t.Fatalf("workbuddy domestic bases=%v", domestic)
	}
}

func TestToAdminModelsPreservesContextLimits(t *testing.T) {
	out := ToAdminModels([]map[string]any{
		{
			"id":              "deepseek-v4-flash",
			"name":            "DeepSeek V4 Flash",
			"maxInputTokens":  1_000_000,
			"maxOutputTokens": 50_000,
			"maxAllowedSize":  1_000_000,
		},
		{
			"id":              "glm-5.3",
			"name":            "GLM",
			"maxAllowedSize":  float64(1_000_000),
			"maxOutputTokens": json.Number("48000"),
		},
	}, "v3_config")
	if len(out) != 2 {
		t.Fatalf("len=%d", len(out))
	}
	if out[0].MaxInputTokens != 1_000_000 || out[0].MaxOutputTokens != 50_000 || out[0].MaxAllowedSize != 1_000_000 {
		t.Fatalf("deepseek=%+v", out[0])
	}
	if out[0].ContextLength() != 1_000_000 {
		t.Fatalf("deepseek context=%d", out[0].ContextLength())
	}
	if out[1].MaxInputTokens != 0 || out[1].MaxAllowedSize != 1_000_000 || out[1].MaxOutputTokens != 48_000 {
		t.Fatalf("glm=%+v", out[1])
	}
	if out[1].ContextLength() != 1_000_000 {
		t.Fatalf("glm context=%d want maxAllowedSize fallback", out[1].ContextLength())
	}
}

func TestEnrichModelsFillsCLIReasoningFromIDE(t *testing.T) {
	cli := []map[string]any{
		{
			"id":            "deepseek-v4.1-flash",
			"onlyReasoning": true,
			"reasoning":     map[string]any{"effort": "high", "summary": "auto"},
		},
		{
			"id":            "deepseek-v4-flash",
			"onlyReasoning": true,
			"reasoning":     map[string]any{"effort": "high"},
		},
	}
	ide := []map[string]any{
		{
			"id": "deepseek-v4.1-flash",
			"reasoning": map[string]any{
				"canDisableThinking": true,
				"defaultEffort":      "high",
				"supportedEfforts":   []any{"low", "high", "xhigh"},
			},
		},
	}
	out := enrichModelsWithIDEReasoning(cli, ide)
	v41 := out[0]["reasoning"].(map[string]any)
	if v41["canDisableThinking"] != true {
		t.Fatalf("v4.1 canDisableThinking=%v", v41["canDisableThinking"])
	}
	if v41["effort"] != "high" {
		t.Fatalf("v4.1 effort should stay CLI value: %v", v41["effort"])
	}
	efforts, _ := v41["supportedEfforts"].([]any)
	if len(efforts) != 3 {
		t.Fatalf("v4.1 supportedEfforts=%v", v41["supportedEfforts"])
	}
	v4 := out[1]["reasoning"].(map[string]any)
	if v4["canDisableThinking"] != true {
		t.Fatalf("CLI-only flash should still expose canDisableThinking: %v", v4)
	}
}

func TestPublicModelIDStripsCodeBuddyPrefix(t *testing.T) {
	cases := map[string]string{
		"":                          "auto",
		"default":                   "auto",
		"auto":                      "auto",
		"codebuddy/auto":            "auto",
		"codebuddy:auto":            "auto",
		"codebuddy/deepseek-v4-pro": "deepseek-v4-pro",
		"CODEBUDDY/glm-5.3":         "glm-5.3",
		"minimax-m2.5":              "minimax-m2.5",
	}
	for in, want := range cases {
		if got := PublicModelID(in); got != want {
			t.Fatalf("PublicModelID(%q)=%q want %q", in, got, want)
		}
	}
}

func TestDedupeByPublicIDMergesDefaultIntoAuto(t *testing.T) {
	out := mergeModelsByPublicID([]map[string]any{
		{"id": "auto", "credits": "1"},
		{"id": "default", "credits": "1"},
		{"id": "hy4-preview"},
		{"id": "codebuddy/hy4-preview"},
	})
	if len(out) != 2 {
		t.Fatalf("len=%d want 2: %+v", len(out), out)
	}
	if modelRowID(out[0]) != "auto" || modelRowID(out[1]) != "hy4-preview" {
		t.Fatalf("ids=%s,%s", modelRowID(out[0]), modelRowID(out[1]))
	}
}

func TestMergeModelsByPublicIDPrefersAutoOverDefault(t *testing.T) {
	out := mergeModelsByPublicID(
		[]map[string]any{{"id": "default", "credits": "from-default"}},
		[]map[string]any{{"id": "auto", "credits": "from-auto"}},
	)
	if len(out) != 1 || modelRowID(out[0]) != "auto" {
		t.Fatalf("want auto row, got %+v", out)
	}
	if got, _ := out[0]["credits"].(string); got != "from-auto" {
		t.Fatalf("credits=%v", out[0]["credits"])
	}
}

func TestConsoleCatalogKeepsIDEReasoningEnrich(t *testing.T) {
	console := []map[string]any{
		{
			"id":        "deepseek-v4.1-flash",
			"reasoning": map[string]any{"effort": "high"},
		},
	}
	ide := []map[string]any{
		{
			"id": "deepseek-v4.1-flash",
			"reasoning": map[string]any{
				"canDisableThinking": true,
				"supportedEfforts":   []any{"low", "high"},
			},
		},
	}
	out := enrichModelsWithIDEReasoning(console, ide)
	got := out[0]["reasoning"].(map[string]any)
	if got["canDisableThinking"] != true {
		t.Fatalf("console path must still receive IDE reasoning: %+v", got)
	}
}

func TestToAdminModelsConsoleSourceIsVerified(t *testing.T) {
	out := ToAdminModels([]map[string]any{{"id": "glm-5.3", "name": "GLM"}}, "console")
	if len(out) != 1 || !out[0].Verified {
		t.Fatalf("console models should be verified: %+v", out)
	}
}

func TestToAdminModelsKeepsTextToImageTag(t *testing.T) {
	out := ToAdminModels([]map[string]any{{
		"id":   "hunyuan-image-alpha",
		"name": "Hunyuan Image Alpha",
		"tags": []any{"text-to-image"},
	}}, "console")
	if len(out) != 1 || !IsImageModel(out[0].Tags) {
		t.Fatalf("tags=%v", out)
	}
}

func TestWithCLIIdentityDoesNotMutateCallerHeaders(t *testing.T) {
	orig := map[string]string{"X-Product-Version": "keep-me", "X-IDE-Type": "VSCode"}
	in := provider.ChatOptions{ExtraHeaders: orig}
	out := withCLIIdentity(in)
	if orig["X-IDE-Type"] != "VSCode" {
		t.Fatal("caller ExtraHeaders mutated")
	}
	if out.ExtraHeaders["X-IDE-Type"] != "CLI" {
		t.Fatalf("cli type=%q", out.ExtraHeaders["X-IDE-Type"])
	}
	if _, ok := out.ExtraHeaders["X-Product-Version"]; ok {
		t.Fatal("CLI identity should drop WorkBuddy product header")
	}
}

func TestFetchConsoleDualHostMergesIDs(t *testing.T) {
	primary := httptest.NewServer(consoleCatalogHandler(http.StatusOK, "gpt-5.4", "auto"))
	defer primary.Close()
	secondary := httptest.NewServer(consoleCatalogHandler(http.StatusOK, "hy4-preview", "default"))
	defer secondary.Close()

	got := listConsoleViaHosts(t, primary, secondary)
	if got.ModelsSource != "console" {
		t.Fatalf("modelsSource=%q want console; message=%q", got.ModelsSource, got.Message)
	}
	ids := modelIDSet(got)
	if _, ok := ids["gpt-5.4"]; !ok {
		t.Fatalf("missing gpt-5.4: %v", ids)
	}
	if _, ok := ids["hy4-preview"]; !ok {
		t.Fatalf("missing hy4-preview: %v", ids)
	}
	if _, ok := ids["auto"]; !ok {
		t.Fatalf("missing auto (default should merge): %v", ids)
	}
	if _, ok := ids["default"]; ok {
		t.Fatalf("default should not appear as a public id: %v", ids)
	}
	if len(ids) != 3 {
		t.Fatalf("id set=%v want 3", ids)
	}
	if strings.Contains(got.Message, "Partial console host errors") {
		t.Fatalf("both hosts succeeded, unexpected note: %q", got.Message)
	}
}

func TestFetchConsoleDualHostPartialFailureInMessage(t *testing.T) {
	primary := httptest.NewServer(consoleCatalogHandler(http.StatusInternalServerError))
	defer primary.Close()
	secondary := httptest.NewServer(consoleCatalogHandler(http.StatusOK, "hy4-preview", "glm-5.3"))
	defer secondary.Close()

	got := listConsoleViaHosts(t, primary, secondary)
	if got.ModelsSource != "console" {
		t.Fatalf("modelsSource=%q want console; message=%q", got.ModelsSource, got.Message)
	}
	ids := modelIDSet(got)
	if _, ok := ids["hy4-preview"]; !ok {
		t.Fatalf("missing hy4-preview: %v", ids)
	}
	if _, ok := ids["glm-5.3"]; !ok {
		t.Fatalf("missing glm-5.3: %v", ids)
	}
	if !strings.Contains(got.Message, "Partial console host errors") {
		t.Fatalf("want partial host errors in Message, got %q", got.Message)
	}
	if !strings.Contains(got.Message, "www.codebuddy.ai") || !strings.Contains(got.Message, "HTTP 500") {
		t.Fatalf("want failed host + status in Message, got %q", got.Message)
	}
}

func TestFetchConsoleMergesCLIV3Supplement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case consoleModelsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
				{"id": "auto", "name": "Auto", "credits": "1"},
				{"id": "hunyuan-2.0-thinking", "name": "HY2", "credits": "1"},
			}})
		case upstreamConfigPath:
			if r.Header.Get("X-IDE-Type") == "VSCode" {
				_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
					{"id": "codewise-default-model-v2", "name": "codewise"},
					{"id": "hunyuan-2.0-thinking", "name": "HY2-ide"},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
				{"id": "glm-5.0-turbo", "name": "GLM 5.0 Turbo"},
				{"id": "minimax-m2.7", "name": "MiniMax M2.7"},
				{"id": "hunyuan-image-alpha-edit", "name": "Hunyuan Edit", "tags": []any{"text-to-image"}},
				{"id": "auto", "name": "Auto-v3"},
				{"id": "hunyuan-2.0-thinking", "name": "HY2-v3", "credits": "9"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	got := listDomesticViaHost(t, srv)
	if got.ModelsSource != "console" {
		t.Fatalf("modelsSource=%q want console; message=%q", got.ModelsSource, got.Message)
	}
	ids := modelIDSet(got)
	for _, id := range []string{"auto", "hunyuan-2.0-thinking", "glm-5.0-turbo", "minimax-m2.7", "hunyuan-image-alpha-edit"} {
		if _, ok := ids[id]; !ok {
			t.Fatalf("missing %s: %v", id, ids)
		}
	}
	if _, ok := ids["codewise-default-model-v2"]; ok {
		t.Fatalf("IDE-only codewise leaked into catalog: %v", ids)
	}
	if len(ids) != 5 {
		t.Fatalf("id set=%v want 5", ids)
	}
	var hy2, edit Model
	for _, m := range got.Models {
		switch m.ID {
		case "hunyuan-2.0-thinking":
			hy2 = m
		case "hunyuan-image-alpha-edit":
			edit = m
		}
	}
	if hy2.Name != "HY2" {
		t.Fatalf("console metadata should win, name=%q", hy2.Name)
	}
	if hy2.Credits != "1" {
		t.Fatalf("console credits should win, credits=%q", hy2.Credits)
	}
	if !IsImageModel(edit.Tags) {
		t.Fatalf("edit tags=%v", edit.Tags)
	}
}

// 回归：console 目录里 default 与 CLI /v3/config 的 auto 是同一个 public id。
// 合并必须保留 console 那一整行（credits 只存在于 console），不能被 CLI 行覆盖。
func TestFetchConsoleCLIV3SupplementDoesNotOverrideConsoleRow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case consoleModelsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
				{"id": "default", "name": "Auto", "credits": "1"},
				{"id": "hy4-preview", "name": "HY4", "credits": "2"},
			}})
		case upstreamConfigPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
				{"id": "auto", "name": "Auto-v3"},
				{"id": "hy4-preview", "name": "HY4-v3", "credits": "9"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	got := listDomesticViaHost(t, srv)
	if got.ModelsSource != "console" {
		t.Fatalf("modelsSource=%q want console; message=%q", got.ModelsSource, got.Message)
	}
	var auto Model
	for _, m := range got.Models {
		if m.ID == "auto" {
			auto = m
		}
		if m.ID == "hy4-preview" && m.Credits != "2" {
			t.Fatalf("console credits must win for hy4-preview, got %q", m.Credits)
		}
	}
	if auto.Credits != "1" {
		t.Fatalf("console default row must keep credits, got %q (model=%+v)", auto.Credits, auto)
	}
	if auto.Name != "Auto" {
		t.Fatalf("console default row must win, name=%q", auto.Name)
	}
}

func TestFetchConsoleIgnoresCLIV3Failure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != consoleModelsPath {
			http.Error(w, "v3 down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
			{"id": "hy4-preview", "name": "HY4"},
		}})
	}))
	defer srv.Close()

	got := listDomesticViaHost(t, srv)
	if !got.OK || got.ModelsSource != "console" {
		t.Fatalf("v3 failure should be best-effort, got source=%q ok=%v message=%q", got.ModelsSource, got.OK, got.Message)
	}
	ids := modelIDSet(got)
	if _, ok := ids["hy4-preview"]; !ok {
		t.Fatalf("missing hy4-preview: %v", ids)
	}
}

// 国际站必须用桌面身份读 /v3/config，并让桌面行的 credits 覆盖 console 行；
// 这正是 Kimi K3.2 Flash 国际限免 x0.00 能进入 freeModels 的前提。
func TestGlobalCatalogDesktopIdentityOverridesConsoleCredits(t *testing.T) {
	var desktopCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case consoleModelsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
				{"id": "kimi-k3.2-flash", "name": "Kimi", "credits": "x0.10", "maxAllowedSize": 1000000},
				{"id": "console-only", "name": "Console Only", "credits": "x0.10"},
			}})
		case upstreamConfigPath:
			ua := r.Header.Get("User-Agent")
			switch {
			case strings.Contains(ua, "WorkBuddy/") && strings.Contains(ua, "workbuddy-ai/"):
				desktopCalls.Add(1)
				if got := r.Header.Get("X-IDE-Type"); got != "WorkBuddy" {
					t.Errorf("desktop /v3/config X-IDE-Type=%q want WorkBuddy", got)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"models": []map[string]any{
					{"id": "kimi-k3.2-flash", "name": "Kimi", "credits": "x0.00", "maxAllowedSize": 1000000},
					{"id": "kimi-k3.2-flash-paid", "name": "Kimi Paid", "credits": "x0.10", "maxAllowedSize": 1000000},
					{"id": "desktop-only", "name": "Desktop Only", "credits": "x0.20"},
				}}})
			case strings.HasPrefix(ua, "CLI/"):
				_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
					{"id": "kimi-k3.2-flash", "credits": "x0.10"},
					{"id": "cli-only", "credits": "x0.10"},
				}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{
					{"id": "kimi-k3.2-flash", "reasoning": map[string]any{"supportedEfforts": []any{"high"}}},
				}})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &provider.Client{
		HTTP: &http.Client{Transport: rewriteHostsTransport{
			hosts: map[string]*httptest.Server{
				"www.codebuddy.ai":    srv,
				"copilot.tencent.com": srv,
			},
		}},
	}
	got := NewLister().List(context.Background(), client, ListOptions{
		BearerToken: "test-token",
		Site:        "global",
		BaseURL:     "https://www.codebuddy.ai",
	})
	if desktopCalls.Load() == 0 {
		t.Fatal("global catalog never requested /v3/config with WorkBuddy desktop identity")
	}
	var kimiFree, kimiPaid *Model
	ids := map[string]bool{}
	for i := range got.Models {
		ids[got.Models[i].ID] = true
		switch got.Models[i].ID {
		case "kimi-k3.2-flash-free":
			kimiFree = &got.Models[i]
		case "kimi-k3.2-flash":
			kimiPaid = &got.Models[i]
		}
	}
	if kimiFree == nil || kimiPaid == nil {
		t.Fatalf("missing canonical kimi pair in catalog: %v", ids)
	}
	if kimiFree.Credits != "x0.00" || kimiFree.UpstreamID != "kimi-k3.2-flash" || kimiFree.CreditMultiplier == nil || *kimiFree.CreditMultiplier != 0 || kimiFree.Free == nil || !*kimiFree.Free {
		t.Fatalf("kimi free variant should come from desktop x0.00 row: %+v", *kimiFree)
	}
	if kimiPaid.Credits != "x0.10" || kimiPaid.UpstreamID != "kimi-k3.2-flash-paid" || kimiPaid.Free == nil || *kimiPaid.Free {
		t.Fatalf("normal kimi variant should map to raw -paid paid row: %+v", *kimiPaid)
	}
	for _, id := range []string{"console-only", "cli-only", "desktop-only"} {
		if !ids[id] {
			t.Fatalf("missing %s in merged catalog: %v", id, ids)
		}
	}
	if ids["kimi-k3.2-flash-paid"] {
		t.Fatalf("raw -paid variant must not be exposed: %v", ids)
	}
}

func listDomesticViaHost(t *testing.T, srv *httptest.Server) ListResult {
	t.Helper()
	client := &provider.Client{
		HTTP: &http.Client{Transport: rewriteHostsTransport{
			hosts: map[string]*httptest.Server{
				"copilot.tencent.com": srv,
			},
		}},
	}
	return NewLister().List(context.Background(), client, ListOptions{
		BearerToken: "test-token",
		Site:        "domestic",
		BaseURL:     "https://copilot.tencent.com",
	})
}

func listConsoleViaHosts(t *testing.T, primary, secondary *httptest.Server) ListResult {
	t.Helper()
	client := &provider.Client{
		HTTP: &http.Client{Transport: rewriteHostsTransport{
			hosts: map[string]*httptest.Server{
				"www.codebuddy.ai":    primary,
				"copilot.tencent.com": secondary,
			},
		}},
	}
	return NewLister().List(context.Background(), client, ListOptions{
		BearerToken: "test-token",
		Site:        "global",
		BaseURL:     "https://www.codebuddy.ai",
	})
}

func modelIDSet(got ListResult) map[string]struct{} {
	ids := make(map[string]struct{}, len(got.Models))
	for _, m := range got.Models {
		ids[m.ID] = struct{}{}
	}
	return ids
}

func consoleCatalogHandler(status int, ids ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != consoleModelsPath {
			http.NotFound(w, r)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		rows := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			rows = append(rows, map[string]any{"id": id, "name": id})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"models": rows})
	}
}

type rewriteHostsTransport struct {
	hosts map[string]*httptest.Server
}

func (t rewriteHostsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if srv, ok := t.hosts[req.URL.Host]; ok {
		target, err := url.Parse(srv.URL)
		if err != nil {
			return nil, err
		}
		clone.URL.Scheme = target.Scheme
		clone.URL.Host = target.Host
		clone.Host = target.Host
	} else {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(strings.NewReader("no mock for " + req.URL.Host)),
			Header:     make(http.Header),
			Request:    clone,
		}, nil
	}
	return http.DefaultTransport.RoundTrip(clone)
}

func TestMergeSupplementByPublicIDKeepsBaseRow(t *testing.T) {
	// CLI auto 行不能顶掉 console default 行（丢 credits）。
	out := mergeSupplementByPublicID(
		[]map[string]any{{"id": "default", "credits": "1"}},
		[]map[string]any{{"id": "auto", "name": "Auto-v3"}},
	)
	if len(out) != 1 {
		t.Fatalf("supplement must not add duplicate public id: %+v", out)
	}
	if modelRowID(out[0]) != "default" {
		t.Fatalf("base row replaced: %+v", out[0])
	}
	if got, _ := out[0]["credits"].(string); got != "1" {
		t.Fatalf("credits=%v", out[0]["credits"])
	}

	// 新 id 仍然补进来。
	out = mergeSupplementByPublicID(
		[]map[string]any{{"id": "auto", "credits": "1"}},
		[]map[string]any{{"id": "glm-5.0-turbo", "name": "GLM"}},
	)
	if len(out) != 2 || modelRowID(out[1]) != "glm-5.0-turbo" {
		t.Fatalf("want glm appended: %+v", out)
	}
}

func TestToAdminModelsClassifiesFreeFromCreditsOnly(t *testing.T) {
	out := ToAdminModels([]map[string]any{
		{"id": "plain-zero", "credits": "0"},
		{"id": "x-zero-credits", "credits": "x0.00 credits"},
		{"id": "tricky-free", "credits": "x0.29 credits", "tags": []any{"free"}},
		{"id": "no-credits-free", "tags": []any{"free"}},
		{"id": "bad-credits", "credits": "Inf"},
	}, "console")
	byID := map[string]Model{}
	for _, m := range out {
		byID[m.ID] = m
	}
	free := byID["plain-zero"]
	if free.CreditMultiplier == nil || *free.CreditMultiplier != 0 || free.Free == nil || !*free.Free {
		t.Fatalf("no-suffix zero must be free: %+v", free)
	}
	xfree := byID["x-zero-credits"]
	if xfree.Credits != "x0.00 credits" || xfree.Free == nil || !*xfree.Free || xfree.CreditMultiplier == nil || *xfree.CreditMultiplier != 0 {
		t.Fatalf("x0.00 credits must be free: %+v", xfree)
	}
	tricky := byID["tricky-free"]
	if tricky.Free == nil || *tricky.Free || tricky.CreditMultiplier == nil || *tricky.CreditMultiplier != 0.29 {
		t.Fatalf("-free suffix with positive credits must be paid: %+v", tricky)
	}
	unknown := byID["no-credits-free"]
	if unknown.Credits != "" || unknown.CreditMultiplier != nil || unknown.Free != nil {
		t.Fatalf("missing credits must stay unknown: %+v", unknown)
	}
	bad := byID["bad-credits"]
	if bad.Credits != "Inf" || bad.CreditMultiplier != nil || bad.Free != nil {
		t.Fatalf("invalid credits must stay unknown while preserving raw credits: %+v", bad)
	}
	ids := FreeModelIDs(out)
	if !slicesEqual(ids, []string{"plain-zero", "x-zero-credits"}) {
		t.Fatalf("FreeModelIDs=%v want [plain-zero x-zero-credits]", ids)
	}
}

func TestModelIsFreeAndFreeModelIDs(t *testing.T) {
	trueVal := true
	falseVal := false
	zero := 0.0
	paid := 0.29
	tests := []struct {
		name string
		m    Model
		want bool
	}{
		{name: "explicit free", m: Model{Free: &trueVal}, want: true},
		{name: "explicit paid", m: Model{Free: &falseVal, CreditMultiplier: &paid}, want: false},
		{name: "zero multiplier fallback", m: Model{CreditMultiplier: &zero}, want: true},
		{name: "positive multiplier fallback", m: Model{CreditMultiplier: &paid}, want: false},
		{name: "unknown", m: Model{}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.m.IsFree(); got != tt.want {
				t.Fatalf("IsFree()=%v want %v", got, tt.want)
			}
		})
	}
	ids := FreeModelIDs([]Model{
		{ID: "by-id", CreditMultiplier: &zero},
		{ID: "paid-upstream", ModelID: "paid-upstream", CreditMultiplier: &paid},
		{ID: "upstream-free", ModelID: "upstream-free", CreditMultiplier: &zero},
	})
	if !slicesEqual(ids, []string{"by-id", "upstream-free"}) {
		t.Fatalf("FreeModelIDs=%v want [by-id upstream-free]", ids)
	}
	if empty := FreeModelIDs(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("FreeModelIDs(nil)=%#v want non-nil empty slice", empty)
	}
}

func slicesEqual(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
