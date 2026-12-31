package provider

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFallbackNameserversWhenPrimaryMissing(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "etc-resolv.conf")
	prefixConf := filepath.Join(dir, "termux-resolv.conf")
	systemConf := filepath.Join(dir, "system-resolv.conf")

	if err := os.WriteFile(prefixConf, []byte("# comment\nnameserver not-an-ip\nnameserver 8.8.8.8\nnameserver 2001:4860:4860::8888 # v6\nnameserver 1.1.1.1\nnameserver 9.9.9.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(systemConf, []byte("nameserver 114.114.114.114\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Primary missing: falls back to first valid resolv.conf and caps at maxNameservers.
	got := fallbackNameserversFrom(primary, prefixConf, systemConf)
	want := []string{"8.8.8.8", "2001:4860:4860::8888", "1.1.1.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fallbackNameserversFrom=%v want %v", got, want)
	}
	if r := resolverForNameservers(got); r == nil || !r.PreferGo || r.Dial == nil {
		t.Fatalf("expected PreferGo fallback resolver, got %+v", r)
	}

	// Primary present and valid: keep Go's default resolver (nil).
	if err := os.WriteFile(primary, []byte("nameserver 127.0.0.53\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fallbackNameserversFrom(primary, prefixConf, systemConf); got != nil {
		t.Fatalf("expected nil when primary resolv.conf is valid, got %v", got)
	}
	if r := resolverForNameservers(nil); r != nil {
		t.Fatalf("expected nil resolver for empty servers, got %+v", r)
	}
}
