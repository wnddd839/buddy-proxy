package freeguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "freeguard-state.json")

	s := New()
	s.Observe("global", []Model{
		{ModelID: "still-free", CreditMultiplier: ptr(0)},
		{ModelID: "now-paid", CreditMultiplier: ptr(0)},
		{ModelID: "vanished", CreditMultiplier: ptr(0)},
		{ModelID: "always-paid", CreditMultiplier: ptr(0.5)},
	})
	s.Observe("global", []Model{
		{ModelID: "still-free", CreditMultiplier: ptr(0)},
		{ModelID: "now-paid", CreditMultiplier: ptr(0.03)},
		{ModelID: "always-paid", CreditMultiplier: ptr(0.5)},
	})
	if err := s.SaveFile(path); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if revoked, _ := loaded.Revoked("global", "now-paid"); !revoked {
		t.Fatal("曾免费→收费：重启后必须仍阻断")
	}
	if revoked, _ := loaded.Revoked("global", "vanished"); !revoked {
		t.Fatal("曾免费→下线：重启后必须仍阻断")
	}
	if revoked, _ := loaded.Revoked("global", "still-free"); revoked {
		t.Fatal("仍免费不能阻断")
	}
	if revoked, _ := loaded.Revoked("global", "always-paid"); revoked {
		t.Fatal("从未免费的模型不能阻断")
	}
	if st, _ := loaded.Lookup("global", "still-free"); st != StatusFree {
		t.Fatalf("仍免费状态丢失: %v", st)
	}
}

func TestLoadFileMissingAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	if s, err := LoadFile(filepath.Join(dir, "missing.json")); err != nil || s == nil {
		t.Fatalf("缺失文件应返回空状态且不报错: %v", err)
	}

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadFile(bad)
	if err == nil {
		t.Fatal("损坏文件应报错")
	}
	if s == nil || len(s.entries) != 0 {
		t.Fatal("损坏时应返回空状态")
	}
}

func TestSaveFileEmptyPathIsNoop(t *testing.T) {
	s := New()
	s.Observe("global", []Model{{ModelID: "m", CreditMultiplier: ptr(0)}})
	if err := s.SaveFile(""); err != nil {
		t.Fatal(err)
	}
}
