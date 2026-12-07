package gateway

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/decision"
	"github.com/wnddd839/codebuddy-proxy/internal/freeguard"
	"github.com/wnddd839/codebuddy-proxy/internal/invariant"
	"github.com/wnddd839/codebuddy-proxy/internal/models"
)

// newGatewaySink 造一个真实可用的 invariant.Sink（写临时目录）。
func newGatewaySink(t *testing.T) *invariant.Sink {
	t.Helper()
	dir := t.TempDir()
	store, err := decision.OpenStore(dir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sink := invariant.NewSink(store, invariant.DefaultRegistry(),
		invariant.NewState(16, 16), 32, 64)
	sink.Start()
	t.Cleanup(sink.Stop)
	return sink
}

// countFindings 从 sink 的只读视图里数某个断言的条数。
func countFindings(t *testing.T, sink *invariant.Sink, id string) int {
	t.Helper()
	// 队列是异步的：给它一点时间落盘。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n := 0
		for _, f := range sink.Findings(50) {
			if f.Invariant == id {
				n++
			}
		}
		if n > 0 {
			return n
		}
		time.Sleep(20 * time.Millisecond)
	}
	return 0
}

// observeFreeCatalog 必须在「免费 → 收费」时上报 I13，
// 且首次观测（还没历史）时不上报。
func TestObserveFreeCatalogEmitsI13(t *testing.T) {
	sink := newGatewaySink(t)
	svc := &Service{freeGuard: freeguard.New()}
	svc.SetInvariants(sink)

	zero, paid := 0.0, 0.03
	svc.observeFreeCatalog("global", []models.Model{
		{ModelID: "m", CreditMultiplier: &zero},
	})
	if n := countFindings(t, sink, "I13"); n != 0 {
		t.Fatalf("首次观测不应产生 I13，实际 %d 条", n)
	}

	svc.observeFreeCatalog("global", []models.Model{
		{ModelID: "m", CreditMultiplier: &paid},
	})
	if n := countFindings(t, sink, "I13"); n == 0 {
		t.Fatal("免费转收费必须产生 I13")
	}
}

// 模型从编目消失同样要上报。
func TestObserveFreeCatalogEmitsI13OnGone(t *testing.T) {
	sink := newGatewaySink(t)
	svc := &Service{freeGuard: freeguard.New()}
	svc.SetInvariants(sink)

	zero := 0.0
	svc.observeFreeCatalog("global", []models.Model{{ModelID: "m", CreditMultiplier: &zero}})
	svc.observeFreeCatalog("global", nil)

	if n := countFindings(t, sink, "I13"); n == 0 {
		t.Fatal("免费模型下线必须产生 I13")
	}
}

// 确保 os/filepath 被用到（临时目录清理路径）。
var _ = os.TempDir
var _ = filepath.Join
