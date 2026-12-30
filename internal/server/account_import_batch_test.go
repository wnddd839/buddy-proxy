package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
)

func TestAccountsImportLargeBatchStateAndDedupe(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	const n = 200
	items := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		site := "domestic"
		if i%4 == 0 {
			site = "global"
		}
		items = append(items, map[string]any{
			"uid":           fmt.Sprintf("bulk-%d", i),
			"nickname":      fmt.Sprintf("nick-%d", i),
			"site":          site,
			"access_token":  fmt.Sprintf("tok-bulk-%d", i),
			"refresh_token": fmt.Sprintf("rt-bulk-%d", i),
		})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"text": string(raw)})

	rec, out := postImport(t, srv, string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if out["added"] != float64(n) || out["updated"] != float64(0) || out["failed"] != float64(0) || out["ok"] != true {
		t.Fatalf("unexpected counters: added=%v updated=%v failed=%v ok=%v", out["added"], out["updated"], out["failed"], out["ok"])
	}
	rows, _ := out["results"].([]any)
	if len(rows) != n {
		t.Fatalf("results=%d want %d", len(rows), n)
	}
	ids := map[string]struct{}{}
	for i, row := range rows {
		item, _ := row.(map[string]any)
		if item["status"] != "added" || item["index"] != float64(i) {
			t.Fatalf("row %d unexpected: %+v", i, item)
		}
		id, _ := item["id"].(string)
		if id == "" {
			t.Fatalf("row %d missing id", i)
		}
		if _, dup := ids[id]; dup {
			t.Fatalf("duplicate id %q", id)
		}
		ids[id] = struct{}{}
	}
	store, err := srv.Svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Accounts) != n {
		t.Fatalf("pool accounts=%d want %d", len(store.Accounts), n)
	}
	diskRaw, err := os.ReadFile(srv.Svc.Pool.Path())
	if err != nil {
		t.Fatal(err)
	}
	var onDisk accounts.Store
	if err := json.Unmarshal(diskRaw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if len(onDisk.Accounts) != n {
		t.Fatalf("disk accounts=%d want %d", len(onDisk.Accounts), n)
	}

	// Re-importing the same batch updates every account in one transaction.
	rec, out = postImport(t, srv, string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("reimport status=%d body=%s", rec.Code, rec.Body.String())
	}
	if out["added"] != float64(0) || out["updated"] != float64(n) || out["failed"] != float64(0) {
		t.Fatalf("reimport counters: added=%v updated=%v failed=%v", out["added"], out["updated"], out["failed"])
	}
	store, _ = srv.Svc.Pool.Read()
	if len(store.Accounts) != n {
		t.Fatalf("reimport changed account count: %d", len(store.Accounts))
	}
}

func TestAccountsImportBatchPreservesMixedFailuresAndUpdates(t *testing.T) {
	srv := testServer(t, true, "", "secret-key")
	if _, out := postImport(t, srv, `{"text":"{\"uid\":\"u\",\"site\":\"domestic\",\"access_token\":\"old\"}"}`); out["added"] != float64(1) {
		t.Fatalf("seed import failed: %+v", out)
	}
	// Same uid with rotated credential counts as an update; bad rows stay failed.
	payload, _ := json.Marshal(map[string]string{"text": `[{"uid":"u","site":"domestic","access_token":"new"},{"uid":"bad","access_token":123},{"uid":"u2","access_token":"ok2"}]`})
	rec, out := postImport(t, srv, string(payload))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if out["added"] != float64(1) || out["updated"] != float64(1) || out["failed"] != float64(1) || out["ok"] != false {
		t.Fatalf("unexpected counters: %+v", out)
	}
	store, _ := srv.Svc.Pool.Read()
	if len(store.Accounts) != 2 || !strings.Contains(store.Accounts[0].BearerToken, "new") {
		t.Fatalf("unexpected store: %+v", store.Accounts)
	}
}
