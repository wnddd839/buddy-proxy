package provider

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// slowEOFBody 在 delay 内不吐出任何字节；没有看门狗时调用方会被拖到 delay 才结束。
// 看门狗到点 Close 后阻塞的 Read 立即返回错误。
type slowEOFBody struct {
	delay  time.Duration
	closed chan struct{}
	once   sync.Once
}

func newSlowEOFBody(delay time.Duration) *slowEOFBody {
	return &slowEOFBody{delay: delay, closed: make(chan struct{})}
}

func (b *slowEOFBody) Read(p []byte) (int, error) {
	select {
	case <-time.After(b.delay):
		return 0, io.EOF
	case <-b.closed:
		return 0, io.ErrClosedPipe
	}
}

func (b *slowEOFBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func slowResponseTransport(contentType string, body func() io.ReadCloser) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		header := make(http.Header)
		header.Set("Content-Type", contentType)
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     header,
			Body:       body(),
			Request:    req,
		}, nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestWebSearchStallGuardFiresOnStalledBody(t *testing.T) {
	client := &Client{
		HTTP: &http.Client{Transport: slowResponseTransport("application/json", func() io.ReadCloser {
			return newSlowEOFBody(400 * time.Millisecond)
		})},
		StallTimeout: 40 * time.Millisecond,
	}
	start := time.Now()
	_, err := client.WebSearch(t.Context(), ChatOptions{Site: "domestic"}, WebSearchRequest{Query: "q"})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("want error from stalled upstream")
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("search read did not abort quickly: %s (err=%v)", elapsed, err)
	}
	if !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("error should mention stall, got %v", err)
	}
}

func TestAgenticSearchStallGuardFiresOnStalledStream(t *testing.T) {
	client := &Client{
		HTTP: &http.Client{Transport: slowResponseTransport("text/event-stream", func() io.ReadCloser {
			return newSlowEOFBody(400 * time.Millisecond)
		})},
		StallTimeout: 40 * time.Millisecond,
	}
	start := time.Now()
	_, err := client.AgenticSearch(t.Context(), ChatOptions{Site: "domestic"}, "q", nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("want error from stalled stream")
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("agentic search read did not abort quickly: %s (err=%v)", elapsed, err)
	}
	if !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("error should mention stall, got %v", err)
	}
}

func TestImageStallGuardFiresOnStalledBody(t *testing.T) {
	client := &Client{
		HTTP: &http.Client{Transport: slowResponseTransport("application/json", func() io.ReadCloser {
			return newSlowEOFBody(2 * time.Second)
		})},
		StallTimeout: 80 * time.Millisecond,
	}
	start := time.Now()
	_, err := client.Image(t.Context(), ChatOptions{Site: "domestic", Model: "img"}, ImageRequest{Prompt: "cat"})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("want error from stalled image response")
	}
	// 阈值留足 CI/并发负载余量：只需明显早于 2s 的慢 body 结束即可。
	if elapsed > time.Second {
		t.Fatalf("image read did not abort quickly: %s (err=%v)", elapsed, err)
	}
	if !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("error should mention stall, got %v", err)
	}
}
