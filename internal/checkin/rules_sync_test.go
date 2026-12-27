package checkin

import (
	"path/filepath"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func TestSyncDomesticRulesAutoAddsNewDomesticOnly(t *testing.T) {
	dir := t.TempDir()
	pool := checkinTestPool(t, dir, accounts.Store{Accounts: []accounts.Account{
		{ID: "d1", Site: "domestic", Enabled: true, BearerToken: "tok"},
		{ID: "d2", Site: "domestic", Enabled: true, BearerToken: "tok"},
		{ID: "g1", Site: "global", Enabled: true, BearerToken: "tok"},
	}})
	file := Open(filepath.Join(dir, "proxy-checkin.json"))
	if err := file.Write(Store{Rules: []Rule{
		{AccountID: "d2", Enabled: false, Mode: "fixed", Start: "09:00"},
		{AccountID: "g1", Enabled: true, Mode: "human"},
	}}); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(file, OpenLog(filepath.Join(dir, "log.json")), pool, provider.NewClient(config.Config{}), nil, func() config.Config { return config.Config{} })
	if err := r.SyncDomesticRules(); err != nil {
		t.Fatalf("SyncDomesticRules: %v", err)
	}
	store, err := file.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Rules) != 2 {
		t.Fatalf("rules=%+v want d1+d2 only", store.Rules)
	}
	byID := map[string]Rule{}
	for _, rule := range store.Rules {
		byID[rule.AccountID] = rule
	}
	if d1, ok := byID["d1"]; !ok || !d1.Enabled || d1.Mode != "human" {
		t.Fatalf("new domestic account should be auto-enabled human, got %+v", d1)
	}
	if d2, ok := byID["d2"]; !ok || d2.Enabled || d2.Start != "09:00" {
		t.Fatalf("existing disabled rule must be preserved, got %+v", d2)
	}
	if _, ok := byID["g1"]; ok {
		t.Fatal("existing global auto-checkin rule must be removed")
	}
	if err := r.SyncDomesticRules(); err != nil {
		t.Fatal(err)
	}
	again, _ := file.Read()
	if len(again.Rules) != 2 {
		t.Fatalf("SyncDomesticRules must be idempotent: %+v", again.Rules)
	}
}
