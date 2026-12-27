package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestConfigWritersShareEnvLock(t *testing.T) {
	isolateConfigEnv(t)
	envPath := filepath.Join(t.TempDir(), "proxy.env")
	cfg := Config{adminPasswordEnvFiles: dotEnvFiles{paths: []string{envPath}, explicit: true}}
	t.Setenv(adminPasswordEnvKey, "")
	t.Setenv("CURSOR_DIRECT_ADMIN_PASSWORD", "")
	t.Setenv("CURSOR_GATEWAY_ADMIN_PASSWORD", "")

	envFileMu.Lock()
	done := make(chan error, 3)
	go func() {
		done <- UpsertEnvFile(envPath, map[string]string{"CODEBUDDY_PROXY_API_KEY": "cbp_lock"})
	}()
	go func() {
		_, err := cfg.PersistAdminPassword("strong-pass-1")
		done <- err
	}()
	go func() {
		done <- RestoreEnvFile(envPath, []byte("RESTORED=1\n"), true)
	}()
	select {
	case err := <-done:
		envFileMu.Unlock()
		t.Fatalf("writer bypassed envFileMu: err=%v", err)
	case <-time.After(120 * time.Millisecond):
	}
	envFileMu.Unlock()
	for i := 0; i < 3; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("writer failed after unlock: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("writer did not finish after unlock")
		}
	}
}

func TestConcurrentConfigWritesDoNotLoseKeys(t *testing.T) {
	isolateConfigEnv(t)
	dir := t.TempDir()
	envPath := filepath.Join(dir, "proxy.env")
	if err := os.WriteFile(envPath, []byte("BASE=keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{adminPasswordEnvFiles: dotEnvFiles{paths: []string{envPath}, explicit: true}}
	t.Setenv(adminPasswordEnvKey, "")
	t.Setenv("CURSOR_DIRECT_ADMIN_PASSWORD", "")
	t.Setenv("CURSOR_GATEWAY_ADMIN_PASSWORD", "")

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers+2)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := fmt.Sprintf("CODEBUDDY_PROXY_TEST_KEY_%02d", i)
			if err := UpsertEnvFile(envPath, map[string]string{key: fmt.Sprintf("value-%02d", i)}); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := cfg.PersistAdminPassword("strong-pass-1"); err != nil {
			errCh <- err
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent write failed: %v", err)
	}

	got := map[string]string{}
	if _, err := loadDotEnv(dotEnvFiles{paths: []string{envPath}}, func(_, key, value string) error {
		got[key] = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got["BASE"] != "keep" {
		t.Fatalf("base key corrupted: %q", got["BASE"])
	}
	for i := 0; i < workers; i++ {
		key := fmt.Sprintf("CODEBUDDY_PROXY_TEST_KEY_%02d", i)
		if want := fmt.Sprintf("value-%02d", i); got[key] != want {
			t.Fatalf("lost update for %s: got %q want %q", key, got[key], want)
		}
	}
	if got[adminPasswordEnvKey] != "strong-pass-1" && got[adminPasswordEnvKey] != "" {
		t.Fatalf("unexpected admin password value %q", got[adminPasswordEnvKey])
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temp leftovers: %v", entries)
	}
}
