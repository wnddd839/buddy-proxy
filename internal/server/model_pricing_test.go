package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

type modelPricingTransport struct {
	catalogs map[string][]map[string]any
}

func (t modelPricingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	rows, ok := t.catalogs[token]
	if !ok {
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Body:       io.NopCloser(strings.NewReader("unknown token")),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}
	body, err := json.Marshal(map[string]any{"models": rows})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Body:       io.NopCloser(bytes.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Request:    req,
	}, nil
}

func newModelPricingTestServer(t *testing.T) *Server {
	t.Helper()
	srv, _, _ := checkinTestServer(t, []accounts.Account{
		{
			ID:          "cn-1",
			Site:        "domestic",
			Enabled:     true,
			BearerToken: "tok-domestic",
			BaseURL:     "https://copilot.tencent.com",
			AuthStatus:  accounts.AuthStatus{UserID: "u-cn"},
		},
		{
			ID:          "intl-1",
			Site:        "global",
			Enabled:     true,
			BearerToken: "tok-global",
			BaseURL:     "https://www.codebuddy.ai",
			AuthStatus:  accounts.AuthStatus{UserID: "u-intl"},
		},
	})
	srv.Svc.Provider.HTTP = &http.Client{Transport: modelPricingTransport{
		catalogs: map[string][]map[string]any{
			"tok-domestic": {
				{"id": "shared-model", "name": "Shared", "credits": "0"},
				{"id": "plain-zero", "name": "Plain Zero", "credits": "x0.00"},
				{"id": "hy4-flash-free", "name": "Suffix Paid", "credits": "x0.29 credits", "tags": []any{"free"}},
				{"id": "auto", "name": "Auto", "credits": "1"},
				{"id": "mystery", "name": "Mystery"},
				{"id": "nan-credits", "name": "NaN credits", "credits": "NaN"},
			},
			"tok-global": {
				{"id": "shared-model", "name": "Shared", "credits": "x0.29 credits"},
				{"id": "kimi-k3.2-flash", "name": "Kimi", "credits": "x0.00 credits"},
				{"id": "global-free-suffix", "name": "Global suffix", "credits": "0.5", "tags": []any{"free"}},
				{"id": "mystery", "name": "Mystery"},
				{"id": "nan-credits", "name": "NaN credits", "credits": "NaN"},
			},
		},
	}}
	return srv
}

func getModelsForSite(t *testing.T, srv *Server, site string) map[string]map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/models?fresh=1", nil)
	req.Header.Set("X-Site", site)
	rec := httptest.NewRecorder()
	srv.HTTP.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models site=%s status=%d body=%s", site, rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /v1/models site=%s: %v body=%s", site, err, rec.Body.String())
	}
	out := make(map[string]map[string]any, len(payload.Data))
	for _, item := range payload.Data {
		id, _ := item["id"].(string)
		out[id] = item
	}
	return out
}

func sortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func TestModelsEndpointFreeClassificationAndUnknownCredits(t *testing.T) {
	srv := newModelPricingTestServer(t)

	domestic := getModelsForSite(t, srv, "domestic")
	global := getModelsForSite(t, srv, "global")
	bySite := map[string]map[string]map[string]any{"domestic": domestic, "global": global}

	assertModelPricing := func(t *testing.T, site, id string, credits any, hasCredits bool, mult any, hasMult bool, free any, hasFree bool) {
		t.Helper()
		item, ok := bySite[site][id]
		if !ok {
			t.Fatalf("%s missing model %q", site, id)
		}
		gotCredits, creditsOK := item["credits"]
		if creditsOK != hasCredits || (hasCredits && gotCredits != credits) {
			t.Fatalf("%s %s credits=(%v,%v) want (%v,%v): %+v", site, id, gotCredits, creditsOK, credits, hasCredits, item)
		}
		gotMult, multOK := item["credit_multiplier"]
		if multOK != hasMult || (hasMult && gotMult != mult) {
			t.Fatalf("%s %s credit_multiplier=(%v,%v) want (%v,%v): %+v", site, id, gotMult, multOK, mult, hasMult, item)
		}
		gotFree, freeOK := item["free"]
		if freeOK != hasFree || (hasFree && gotFree != free) {
			t.Fatalf("%s %s free=(%v,%v) want (%v,%v): %+v", site, id, gotFree, freeOK, free, hasFree, item)
		}
	}

	// 两站同 ID 不同倍率：零倍率权威判定 free，与模型 ID 后缀无关。
	assertModelPricing(t, "domestic", "shared-model", "0", true, float64(0), true, true, true)
	assertModelPricing(t, "global", "shared-model", "x0.29 credits", true, 0.29, true, false, true)
	// 无后缀零倍率免费。
	assertModelPricing(t, "domestic", "plain-zero", "x0.00", true, float64(0), true, true, true)
	assertModelPricing(t, "global", "kimi-k3.2-flash", "x0.00 credits", true, float64(0), true, true, true)
	// -free 后缀 + 正倍率 / tags free 都不是定价依据。
	assertModelPricing(t, "domestic", "hy4-flash-free", "x0.29 credits", true, 0.29, true, false, true)
	assertModelPricing(t, "global", "global-free-suffix", "0.5", true, 0.5, true, false, true)
	// 未知 credits：free 省略（三态中的 unknown），credits 原串保留。
	assertModelPricing(t, "domestic", "mystery", nil, false, nil, false, nil, false)
	assertModelPricing(t, "global", "mystery", nil, false, nil, false, nil, false)
	assertModelPricing(t, "domestic", "nan-credits", "NaN", true, nil, false, nil, false)
	assertModelPricing(t, "global", "nan-credits", "NaN", true, nil, false, nil, false)
}

func TestModelRoutesFreeModelsComputedPerSite(t *testing.T) {
	srv := newModelPricingTestServer(t)
	// 先预热两站模型缓存，模拟真实管理台访问顺序。
	getModelsForSite(t, srv, "domestic")
	getModelsForSite(t, srv, "global")

	rec := doAdminGet(t, srv, "/direct-admin/api/model-routes")
	if rec.Code != http.StatusOK {
		t.Fatalf("model-routes status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		OK         bool                `json:"ok"`
		FreeModels map[string][]string `json:"freeModels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode model-routes: %v body=%s", err, rec.Body.String())
	}
	if !payload.OK {
		t.Fatalf("model-routes not ok: %s", rec.Body.String())
	}
	domestic := sortedStrings(payload.FreeModels["domestic"])
	global := sortedStrings(payload.FreeModels["global"])
	if want := []string{"plain-zero", "shared-model"}; strings.Join(domestic, ",") != strings.Join(want, ",") {
		t.Fatalf("domestic freeModels=%v want %v", payload.FreeModels["domestic"], want)
	}
	if want := []string{"kimi-k3.2-flash"}; strings.Join(global, ",") != strings.Join(want, ",") {
		t.Fatalf("global freeModels=%v want %v", payload.FreeModels["global"], want)
	}
}
