package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestPromotionWholeDayFreeAndNightlyIgnored(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.FixedZone("CST", 8*3600))
	rows := []map[string]any{
		{"id": "kimi-k3.2-flash", "credits": "x0.10", "maxInputTokens": 1000000},
		{"id": "kimi-k3.2-flash-paid", "credits": "x0.10"},
		{"id": "night-model", "credits": "x0.10"},
		{"id": "expired-model", "credits": "x0.10"},
		{"id": "disabled-model", "credits": "x0.10"},
	}
	dims := desktopDimensions{ModelPromotions: []modelPromotion{
		{Enabled: boolPtr(true), Priority: 100, Kind: "discount", ModelIDs: []string{"kimi-k3.2-flash"},
			Discount: &promoDiscount{DiscountedCredits: "0x", Factor: floatPtr(0)},
			Schedule: &promoSchedule{ValidFrom: "2026-12-23T00:00:00+08:00", ValidUntil: "2026-12-27T00:00:00+08:00"}},
		{Enabled: boolPtr(true), Kind: "discount", ModelIDs: []string{"night-model"},
			Discount: &promoDiscount{DiscountedCredits: "0x", Factor: floatPtr(0)},
			Schedule: &promoSchedule{Daily: []promoDailyWindow{{Start: "23:00", End: "08:00"}}}},
		{Enabled: boolPtr(true), Kind: "discount", ModelIDs: []string{"expired-model"},
			Discount: &promoDiscount{Factor: floatPtr(0)},
			Schedule: &promoSchedule{ValidUntil: "2026-12-23T00:00:00+08:00"}},
		{Enabled: boolPtr(false), Kind: "discount", ModelIDs: []string{"disabled-model"},
			Discount: &promoDiscount{Factor: floatPtr(0)}},
	}}
	out := applyDesktopDimensions(rows, dims, now)
	if got := out[0]["credits"]; got != "x0.00" {
		t.Fatalf("active whole-day promo should mark kimi free, got %v", got)
	}
	for _, i := range []int{1, 2, 3, 4} {
		if out[i]["credits"] != "x0.10" {
			t.Fatalf("row %d should remain paid, got %v", i, out[i]["credits"])
		}
	}
	canon := CanonicalizeModels(ToAdminModels(out, "v3_config"))
	byID := map[string]Model{}
	for _, m := range canon {
		byID[m.ID] = m
	}
	free, ok := byID["kimi-k3.2-flash-free"]
	if !ok || free.UpstreamID != "kimi-k3.2-flash" || free.Free == nil || !*free.Free {
		t.Fatalf("promotion should expose kimi-k3.2-flash-free mapped to raw kimi-k3.2-flash: %+v", free)
	}
	paid, ok := byID["kimi-k3.2-flash"]
	if !ok || paid.UpstreamID != "kimi-k3.2-flash-paid" || paid.Free == nil || *paid.Free {
		t.Fatalf("promotion must not erase paid variant: %+v", paid)
	}
	if _, ok := byID["night-model-free"]; ok {
		t.Fatal("nightly promo must not be exposed as free")
	}
}

func TestDesktopDimensionsTrialBannerAndEmbeddedGenerationModel(t *testing.T) {
	rows := []map[string]any{{"id": "hy4-preview", "name": "Hy4 preview", "credits": "x0.29", "supportsImages": true}}
	dims := desktopDimensions{}
	dims.ProductFeaturesConfig.ModelTrialBanner.Banners = []trialBanner{{ModelID: "hy4-preview-f", TargetModelID: "hy4-preview"}}
	dims.ModelPromotions = []modelPromotion{{ID: "hy-image-test", Name: "Hy Image", Tags: []string{"text-to-image"}}}
	out := applyDesktopDimensions(rows, dims, time.Now())
	byID := map[string]map[string]any{}
	for _, r := range out {
		byID[modelRowID(r)] = r
	}
	trial, ok := byID["hy4-preview-f"]
	if !ok {
		t.Fatalf("trial banner model missing: %v", byID)
	}
	if _, hasCredits := trial["credits"]; hasCredits {
		t.Fatalf("trial model pricing must stay unknown: %v", trial)
	}
	if !truthy(trial["supportsImages"]) {
		t.Fatalf("trial model should inherit capabilities: %v", trial)
	}
	if _, ok := byID["hy-image-test"]; !ok {
		t.Fatalf("promotion-embedded generation model missing: %v", byID)
	}
}

func TestGlobalCatalogPromotionDimensionThroughFetch(t *testing.T) {
	// Keep the fixture active relative to the request time so the test does not
	// expire as a calendar date passes.
	now := time.Now()
	validFrom := now.Add(-time.Hour).Format(time.RFC3339)
	validUntil := now.Add(24 * time.Hour).Format(time.RFC3339)
	var desktopCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case consoleModelsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{{"id": "kimi-k3.2-flash", "credits": "x0.10"}}})
		case upstreamConfigPath:
			ua := r.Header.Get("User-Agent")
			if strings.Contains(ua, "WorkBuddy/") && strings.Contains(ua, "workbuddy-ai/") {
				desktopCalled = true
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"models": []map[string]any{{"id": "kimi-k3.2-flash", "credits": "x0.10"}, {"id": "kimi-k3.2-flash-paid", "credits": "x0.10"}},
					"modelPromotions": []map[string]any{{
						"enabled": true, "kind": "discount", "priority": 100, "modelIds": []string{"kimi-k3.2-flash"},
						"discount": map[string]any{"discountedCredits": "0x", "factor": 0},
						"schedule": map[string]any{"validFrom": validFrom, "validUntil": validUntil},
					}},
					"productFeaturesConfig": map[string]any{"ModelTrialBanner": map[string]any{"banners": []map[string]any{{"modelId": "hy4-preview-f", "targetModelId": "kimi-k3.2-flash"}}}},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := &provider.Client{HTTP: &http.Client{Transport: rewriteHostsTransport{hosts: map[string]*httptest.Server{
		"www.codebuddy.ai": srv, "copilot.tencent.com": srv,
	}}}}
	got := NewLister().List(context.Background(), client, ListOptions{BearerToken: "tok", Site: "global", BaseURL: "https://www.codebuddy.ai"})
	if !desktopCalled {
		t.Fatal("desktop /v3/config was not called")
	}
	ids := map[string]Model{}
	for _, m := range got.Models {
		ids[m.ID] = m
	}
	if m, ok := ids["kimi-k3.2-flash-free"]; !ok || m.Free == nil || !*m.Free || m.UpstreamID != "kimi-k3.2-flash" {
		t.Fatalf("Kimi promotion free model missing/wrong: %+v ids=%v", m, ids)
	}
	if _, ok := ids["kimi-k3.2-flash"]; !ok {
		t.Fatalf("Kimi paid variant missing: %v", ids)
	}
	if _, ok := ids["hy4-preview-f"]; !ok {
		t.Fatalf("trial banner model missing: %v", ids)
	}
}

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }
