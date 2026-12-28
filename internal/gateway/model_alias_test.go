package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/modelroute"
	"github.com/wnddd839/codebuddy-proxy/internal/models"
)

func TestModelMismatchAcceptsCatalogAliasEcho(t *testing.T) {
	cases := []struct {
		name              string
		requested, routed string
		upstream          string
		want              bool
	}{
		{"public echo after alias", "hy4.1-flash-free", "hy4.1-flash", "hy4.1-flash-free", false},
		{"raw echo after alias", "hy4.1-flash-free", "hy4.1-flash", "hy4.1-flash", false},
		{"suffix alias public echo", "hy4-flash", "hy4-flash-free", "hy4-flash", false},
		{"real replacement", "hy4.1-flash-free", "hy4.1-flash", "glm-5.3-flash", true},
		// 模型路由/标题改写真的换了模型：上游若回显的是原请求模型，不能被
		// 「公开名回显」兼容逻辑误判成一致。
		{"route original echo is mismatch", "hy4std", "glm-5.3-flash", "hy4std", true},
		{"title original echo is mismatch", "deepseek-v4.1-flash", "hy4flash-free", "deepseek-v4.1-flash", true},
		{"no route plain", "deepseek-v4.1-flash", "", "deepseek-v4.1-flash", false},
		{"no route changed", "deepseek-v4.1-flash", "", "glm-5.3-flash", true},
		{"auto exempt", "auto", "", "glm-5.3-flash", false},
	}
	for _, c := range cases {
		if got := modelMismatch(c.requested, c.routed, c.upstream); got != c.want {
			t.Fatalf("%s: modelMismatch(%q,%q,%q)=%v want %v", c.name, c.requested, c.routed, c.upstream, got, c.want)
		}
	}
}

func TestIsFreeModelFromCatalog(t *testing.T) {
	svc := &Service{}
	yes, no := true, false
	svc.storeModelAliases("domestic", []models.Model{
		{ID: "foo-free", ModelID: "foo-free", UpstreamID: "foo", Free: &yes},
		{ID: "foo", ModelID: "foo", UpstreamID: "foo-paid", Free: &no},
		{ID: "unknown", ModelID: "unknown", UpstreamID: "unknown"},
	})
	if !svc.isFreeModel("domestic", "foo-free") {
		t.Fatal("foo-free should be free")
	}
	if svc.isFreeModel("domestic", "foo") || svc.isFreeModel("domestic", "unknown") {
		t.Fatal("paid/unknown must not be free")
	}
	if svc.isFreeModel("global", "foo-free") {
		t.Fatal("free map must be site isolated")
	}
}

func TestCompleteFromPoolFreeModelBypassesQuotaFloor(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "domestic", AccountsPath: dir + "/accounts.json"}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })
	now := time.Now().UnixMilli()
	rem := 5.0
	if _, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{Label: "low", Site: "domestic", BearerToken: "token-a", Enabled: true, QuotaRemaining: &rem, QuotaCheckedAt: now, QuotaResetAt: now + 3600_000})); err != nil {
		t.Fatal(err)
	}
	svc.Pool.SetQuotaFloor(20)
	transport := &scriptedChatTransport{byAuth: map[string]int{"token-a": http.StatusOK}}
	svc.Provider.HTTP = &http.Client{Transport: transport}
	yes, no := true, false
	svc.storeModelAliases("domestic", []models.Model{
		{ID: "foo-free", ModelID: "foo-free", UpstreamID: "foo-free-up", Free: &yes},
		{ID: "foo", ModelID: "foo", UpstreamID: "foo-up", Free: &no},
	})
	if !svc.siteHasUsableAccount("domestic", "foo-free") {
		t.Fatal("free model should see below-floor account as usable")
	}
	if svc.siteHasUsableAccount("domestic", "foo") {
		t.Fatal("paid model should still treat below-floor account as unusable")
	}
	if _, err := svc.CompleteFromPool(context.Background(), CompleteOptions{Model: "foo", Messages: []map[string]any{{"role": "user", "content": "hi"}}}); err == nil {
		t.Fatal("paid model should be blocked by quota floor")
	}
	if _, err := svc.CompleteFromPool(context.Background(), CompleteOptions{Model: "foo-free", Messages: []map[string]any{{"role": "user", "content": "hi"}}}); err != nil {
		t.Fatalf("free model should bypass quota floor: %v", err)
	}
	if got := transport.snapshotBodies(); len(got) != 1 {
		t.Fatalf("want 1 chat request, got %d", len(got))
	}
}

func TestModelAliasStoreAndResolvePerSite(t *testing.T) {
	svc := &Service{}
	svc.storeModelAliases("domestic", []models.Model{
		{ID: "hy4.1-flash-free", ModelID: "hy4.1-flash-free", UpstreamID: "hy4.1-flash"},
		{ID: "hy4.1-flash", ModelID: "hy4.1-flash", UpstreamID: "hy4.1-flash-paid"},
	})
	svc.storeModelAliases("global", []models.Model{
		{ID: "deepseek-v4.1-flash", ModelID: "deepseek-v4.1-flash", UpstreamID: "deepseek-v4.1-flash-sg"},
	})
	cases := []struct{ site, in, want string }{
		{"domestic", "hy4.1-flash-free", "hy4.1-flash"},
		{"domestic", "hy4.1-flash", "hy4.1-flash-paid"},
		{"global", "deepseek-v4.1-flash", "deepseek-v4.1-flash-sg"},
		{"global", "hy4.1-flash", "hy4.1-flash"}, // 站点隔离：未命中原样透传
		{"domestic", "raw-variant-paid", "raw-variant-paid"},
		{"", "hy4.1-flash-free", "hy4.1-flash-free"},
	}
	for _, tc := range cases {
		if got := svc.resolveUpstreamModel(tc.site, tc.in); got != tc.want {
			t.Fatalf("resolveUpstreamModel(%q,%q)=%q want %q", tc.site, tc.in, got, tc.want)
		}
	}
}

func TestRoutedModelForAliasTranslation(t *testing.T) {
	if got := routedModelFor(CompleteOptions{Model: "hy4.1-flash-free", UpstreamModel: "hy4.1-flash"}); got != "hy4.1-flash" {
		t.Fatalf("alias translation must be recorded as routed model, got %q", got)
	}
	if got := routedModelFor(CompleteOptions{Model: "hy4.1-flash-free", UpstreamModel: "hy4.1-flash-free"}); got != "" {
		t.Fatalf("identity must keep routed empty, got %q", got)
	}
	if got := routedModelFor(CompleteOptions{Model: "target", UpstreamModel: "target-raw", RoutedFrom: "orig"}); got != "target-raw" {
		t.Fatalf("route + alias must record actual sent upstream model, got %q", got)
	}
}

type aliasCatalogTransport struct {
	mu         sync.Mutex
	chatBodies []string
}

func (t *aliasCatalogTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "chat/completions") {
		if req.Body != nil {
			raw, _ := io.ReadAll(req.Body)
			t.mu.Lock()
			t.chatBodies = append(t.chatBodies, string(raw))
			t.mu.Unlock()
		}
		head := http.Header{"Content-Type": []string{"text/event-stream"}}
		return &http.Response{StatusCode: http.StatusOK, Header: head, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")), Request: req}, nil
	}
	body := `{"models":[
		{"id":"hy4.1-flash","name":"Hy4.1","credits":"x0.00"},
		{"id":"hy4.1-flash-paid","name":"Hy4.1","credits":"x0.03"},
		{"id":"hy4flash","name":"Hy4","credits":"x0.03"},
		{"id":"hy4flash-free","name":"Hy4","credits":"x0.00"}
	]}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestListModelsPopulatesAliasesFromCanonicalCatalog(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "domestic", AccountsPath: dir + "/accounts.json"}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })
	if _, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{Label: "a", Site: "domestic", BearerToken: "tok", Enabled: true})); err != nil {
		t.Fatal(err)
	}
	transport := &aliasCatalogTransport{}
	svc.Provider.HTTP = &http.Client{Transport: transport}
	listed, err := svc.ListModelsForSite(context.Background(), "domestic", true)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, m := range listed.Models {
		ids[m.ID] = m.UpstreamID
	}
	if len(ids) != 4 || ids["hy4.1-flash-free"] != "hy4.1-flash" || ids["hy4.1-flash"] != "hy4.1-flash-paid" || ids["hy4flash"] != "hy4flash" || ids["hy4flash-free"] != "hy4flash-free" {
		t.Fatalf("canonical catalog mapping wrong: %+v all=%+v", ids, listed.Models)
	}
	if got := svc.resolveUpstreamModel("domestic", "hy4.1-flash-free"); got != "hy4.1-flash" {
		t.Fatalf("alias not populated from catalog: %q", got)
	}
	if got := svc.resolveUpstreamModel("domestic", "hy4.1-flash"); got != "hy4.1-flash-paid" {
		t.Fatalf("normal alias not populated from catalog: %q", got)
	}
	if _, err := svc.CompleteFromPool(context.Background(), CompleteOptions{Model: "hy4.1-flash-free", Messages: []map[string]any{{"role": "user", "content": "hi"}}}); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	bodies := append([]string(nil), transport.chatBodies...)
	transport.mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("want 1 chat request, got %d", len(bodies))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "hy4.1-flash" {
		t.Fatalf("request after list must translate alias, sent model=%v", body["model"])
	}
}

func TestCompleteFromPoolSendsResolvedUpstreamModel(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "domestic", AccountsPath: dir + "/accounts.json"}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })
	if _, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{Label: "a", Site: "domestic", BearerToken: "token-a", Enabled: true})); err != nil {
		t.Fatal(err)
	}
	transport := &scriptedChatTransport{byAuth: map[string]int{"token-a": http.StatusOK}}
	svc.Provider.HTTP = &http.Client{Transport: transport}
	svc.storeModelAliases("domestic", []models.Model{
		{ID: "hy4.1-flash-free", ModelID: "hy4.1-flash-free", UpstreamID: "hy4.1-flash"},
		{ID: "hy4.1-flash", ModelID: "hy4.1-flash", UpstreamID: "hy4.1-flash-paid"},
	})
	for _, tc := range []struct{ requested, upstream string }{
		{"hy4.1-flash-free", "hy4.1-flash"},
		{"hy4.1-flash", "hy4.1-flash-paid"},
		{"hy4.1-flash-paid", "hy4.1-flash-paid"},
	} {
		transport.mu.Lock()
		transport.chatBodies = nil
		transport.mu.Unlock()
		res, err := svc.CompleteFromPool(context.Background(), CompleteOptions{
			Model: tc.requested, Messages: []map[string]any{{"role": "user", "content": "hi"}},
		})
		if err != nil {
			t.Fatalf("CompleteFromPool(%q): %v", tc.requested, err)
		}
		bodies := transport.snapshotBodies()
		if len(bodies) != 1 {
			t.Fatalf("request %q: chat bodies=%d", tc.requested, len(bodies))
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(bodies[0]), &body); err != nil {
			t.Fatal(err)
		}
		if got := body["model"]; got != tc.upstream {
			t.Fatalf("requested %q sent upstream model=%v want %q", tc.requested, got, tc.upstream)
		}
		wantRouted := ""
		if tc.requested != tc.upstream {
			wantRouted = tc.upstream
		}
		if res.RoutedModel != wantRouted {
			t.Fatalf("requested %q RoutedModel=%q want %q", tc.requested, res.RoutedModel, wantRouted)
		}
	}
}

// 模型路由的目标是公开别名时，实际发往上游的必须是翻译后的真实 ID，
// routedModel 也要记真实发送名。
func TestModelRouteTargetUsesAliasTranslation(t *testing.T) {
	svc := routeFixture(t, []modelroute.Rule{
		{FromSite: "domestic", Match: "hy4std", Site: "global", Target: "hy4.1-flash-free"},
	})
	svc.storeModelAliases("global", []models.Model{
		{ID: "hy4.1-flash-free", ModelID: "hy4.1-flash-free", UpstreamID: "hy4.1-flash"},
	})
	res, err := svc.CompleteFromPool(context.Background(), CompleteOptions{
		Model:    "hy4std",
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tr := svc.Provider.HTTP.Transport.(*scriptedChatTransport)
	bodies := tr.snapshotBodies()
	if len(bodies) != 1 {
		t.Fatalf("want 1 body, got %d", len(bodies))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "hy4.1-flash" {
		t.Fatalf("routed target must be alias-translated, sent model=%v", body["model"])
	}
	if res.RoutedModel != "hy4.1-flash" {
		t.Fatalf("RoutedModel=%q want hy4.1-flash", res.RoutedModel)
	}
}

// 标题改写的目标同样是公开别名时必须翻译；否则会把公开名直接发给上游。
func TestTitleRouteTargetUsesAliasTranslation(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "domestic", AccountsPath: filepath.Join(dir, "accounts.json")},
		slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })
	if _, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "d1", Site: "domestic", BearerToken: "token-d1", Enabled: true,
	})); err != nil {
		t.Fatal(err)
	}
	routes := modelroute.Open(filepath.Join(dir, "routes.json"))
	if err := routes.Write(modelroute.Store{TitleRoute: &modelroute.TitleRoute{Enabled: true, Domestic: "hy4.1-flash-free"}}); err != nil {
		t.Fatal(err)
	}
	svc.ModelRoutes = routes
	svc.Provider.HTTP = &http.Client{Transport: &scriptedChatTransport{byAuth: map[string]int{"token-d1": http.StatusOK}}}
	svc.storeModelAliases("domestic", []models.Model{
		{ID: "hy4.1-flash-free", ModelID: "hy4.1-flash-free", UpstreamID: "hy4.1-flash"},
	})
	res, err := svc.CompleteFromPool(context.Background(), CompleteOptions{
		Model:    "deepseek-v4.1-flash",
		Messages: []map[string]any{{"role": "user", "content": modelroute.SessionTitlePrefix + ` [{"role":"user","content":"hi"}]`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tr := svc.Provider.HTTP.Transport.(*scriptedChatTransport)
	bodies := tr.snapshotBodies()
	if len(bodies) != 1 {
		t.Fatalf("want 1 body, got %d", len(bodies))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "hy4.1-flash" {
		t.Fatalf("title target must be alias-translated, sent model=%v", body["model"])
	}
	if res.RoutedModel != "hy4.1-flash" {
		t.Fatalf("RoutedModel=%q want hy4.1-flash", res.RoutedModel)
	}
}

func TestModelFreeMapProductIsolationAndTTL(t *testing.T) {
	svc := &Service{}
	yes, no := true, false
	svc.storeModelAliasesFor("domestic", "codebuddy", []models.Model{{ID: "foo-free", ModelID: "foo-free", UpstreamID: "foo", Free: &yes}})
	if !svc.isFreeModelFor("domestic", "codebuddy", "foo-free") {
		t.Fatal("codebuddy foo-free should be free")
	}
	if svc.isFreeModelFor("domestic", "workbuddy", "foo-free") {
		t.Fatal("workbuddy must not reuse codebuddy free map")
	}
	svc.storeModelAliasesFor("domestic", "workbuddy", []models.Model{{ID: "foo-free", ModelID: "foo-free", UpstreamID: "foo-work", Free: &no}})
	if svc.isFreeModelFor("domestic", "workbuddy", "foo-free") {
		t.Fatal("workbuddy paid model must not be free")
	}
	if !svc.isFreeModelFor("domestic", "codebuddy", "foo-free") {
		t.Fatal("codebuddy free map must remain after workbuddy update")
	}
	svc.modelAliasesMu.Lock()
	svc.modelFreeAt[modelCatalogScope("domestic", "codebuddy")] = time.Now().Add(-modelFreeTTL - time.Second).UnixNano()
	svc.modelAliasesMu.Unlock()
	if svc.isFreeModelFor("domestic", "codebuddy", "foo-free") {
		t.Fatal("expired free map must fail closed")
	}
}

func TestInvalidateModelsCacheClearsAliasesAndFreeMap(t *testing.T) {
	svc := &Service{}
	yes := true
	svc.storeModelAliasesFor("domestic", "codebuddy", []models.Model{{ID: "foo-free", ModelID: "foo-free", UpstreamID: "foo-up", Free: &yes}})
	if svc.resolveUpstreamModelFor("domestic", "codebuddy", "foo-free") != "foo-up" {
		t.Fatal("alias should resolve before invalidation")
	}
	svc.invalidateModelsCache()
	if svc.isFreeModelFor("domestic", "codebuddy", "foo-free") {
		t.Fatal("invalidation must clear free map")
	}
	if got := svc.resolveUpstreamModelFor("domestic", "codebuddy", "foo-free"); got != "foo-free" {
		t.Fatalf("invalidation must clear alias map, got %q", got)
	}
}

func TestModelAliasMergeKeepsExistingOnPartialCatalog(t *testing.T) {
	svc := &Service{}
	yes := true
	svc.storeModelAliasesFor("global", "codebuddy", []models.Model{{ID: "deepseek-v4.1-flash-free", ModelID: "deepseek-v4.1-flash-free", UpstreamID: "deepseek-v4.1-flash", Free: &yes}})
	// 模拟暂时/局部编目（缺少旧模型）不应抹掉已有别名映射。
	svc.storeModelAliasesFor("global", "codebuddy", []models.Model{{ID: "other-model", ModelID: "other-model", UpstreamID: "other-raw"}})
	if got := svc.resolveUpstreamModelFor("global", "codebuddy", "deepseek-v4.1-flash-free"); got != "deepseek-v4.1-flash" {
		t.Fatalf("existing alias lost after partial catalog: got %q", got)
	}
	if got := svc.resolveUpstreamModelFor("global", "codebuddy", "other-model"); got != "other-raw" {
		t.Fatalf("new alias not stored: got %q", got)
	}
	if svc.isFreeModelFor("global", "codebuddy", "deepseek-v4.1-flash-free") {
		t.Fatal("partial catalog should fail closed on free table (not present)")
	}
}
