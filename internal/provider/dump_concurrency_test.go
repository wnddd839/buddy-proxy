package provider

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type blockingJSONMarshaler struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingJSONMarshaler) MarshalJSON() ([]byte, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return []byte(`"blocked"`), nil
}

// faildump 的全局锁只做轻量快照：序列化与写盘必须在锁外，否则一次大 body 的
// MarshalIndent 会把所有并发失败请求一起堵住。
func TestDumpUpstreamFailureDoesNotHoldLockDuringMarshal(t *testing.T) {
	dir := t.TempDir()
	blocker := &blockingJSONMarshaler{started: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(blocker.release) }) }
	defer release()

	body := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": blocker}},
	}
	firstDone := make(chan error, 1)
	go func() {
		_, err := dumpUpstreamFailure(dir, 400, body, "first")
		firstDone <- err
	}()
	select {
	case <-blocker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first dump never started marshaling")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := dumpUpstreamFailure(dir, 400, map[string]any{"messages": []any{}}, "second")
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second dump failed: %v", err)
		}
	case <-time.After(1 * time.Second):
		release()
		t.Fatal("second dump blocked behind first dump's serialization (global lock held during marshal)")
	}
	release()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first dump failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first dump did not finish after release")
	}
}

func TestDumpUpstreamFailureConcurrentKeepsRecentBounded(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hello"}}}
			if _, err := dumpUpstreamFailure(dir, 400, body, "concurrent"); err != nil {
				t.Errorf("dump %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".request.json") {
			requests++
		}
	}
	if requests == 0 || requests > maxFailureDumps {
		t.Fatalf("concurrent dumps should retain 1..%d request files, got %d", maxFailureDumps, requests)
	}
}
