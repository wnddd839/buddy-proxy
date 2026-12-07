package gateway

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/freeguard"
)

// 进程重启后必须沿用磁盘上的「曾免费」基线，不能把已经改成收费的模型
// 当成「一直收费」而放行。
func TestNewLoadsPersistedFreeGuardState(t *testing.T) {
	dir := t.TempDir()
	zero, paid := 0.0, 0.03
	seed := freeguard.New()
	seed.Observe("domestic", []freeguard.Model{
		{ModelID: "revoked", CreditMultiplier: &zero},
		{ModelID: "gone", CreditMultiplier: &zero},
		{ModelID: "still-free", CreditMultiplier: &zero},
	})
	seed.Observe("domestic", []freeguard.Model{
		{ModelID: "revoked", CreditMultiplier: &paid},
		{ModelID: "still-free", CreditMultiplier: &zero},
	})
	if err := seed.SaveFile(filepath.Join(dir, "freeguard-state.json")); err != nil {
		t.Fatal(err)
	}

	svc := New(config.Config{
		Site:         "domestic",
		AccountsPath: filepath.Join(dir, "accounts.json"),
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = svc.Close() })

	if revoked, _ := svc.FreeGuard().Revoked("domestic", "revoked"); !revoked {
		t.Fatal("重启后应加载「曾免费→收费」的基线并继续阻断")
	}
	if revoked, _ := svc.FreeGuard().Revoked("domestic", "gone"); !revoked {
		t.Fatal("重启后应加载「曾免费→下线」的基线并继续阻断")
	}
	if revoked, _ := svc.FreeGuard().Revoked("domestic", "still-free"); revoked {
		t.Fatal("仍免费的模型不能阻断")
	}
}
