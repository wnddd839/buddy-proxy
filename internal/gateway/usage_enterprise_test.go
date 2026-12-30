package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func TestRefreshPoolUsageExposesEnterpriseFlag(t *testing.T) {
	svc := New(config.Config{Site: "domestic", AccountsPath: filepath.Join(t.TempDir(), "accounts.json")},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = svc.Close() })
	svc.Provider.HTTP = &http.Client{Transport: identityRT(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "get-enterprise-user-usage") {
			return identityJSONResp(200, `{"code":0,"data":{"Data":{"credit":250,"limitNum":1000,"cycleEndTime":"2026-12-31T23:59:59+08:00"}}}`), nil
		}
		return identityJSONResp(404, `{}`), nil
	})}
	if _, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "ent", Site: "domestic", BearerToken: "ent-token", Enabled: true,
		EnterpriseID: "ent-1", TenantID: "tenant-1", AuthStatus: accounts.AuthStatus{UserID: "u-1"},
	})); err != nil {
		t.Fatal(err)
	}
	items := svc.RefreshPoolUsage(context.Background(), "domestic")
	if len(items) != 1 || !items[0].OK || !items[0].Enterprise {
		t.Fatalf("usage item = %+v", items)
	}
	raw, _ := json.Marshal(items[0])
	if !strings.Contains(string(raw), `"enterprise":true`) {
		t.Fatalf("usage JSON missing enterprise:true: %s", raw)
	}
}
