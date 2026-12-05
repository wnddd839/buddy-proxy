package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/anthropic"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
	"github.com/wnddd839/codebuddy-proxy/internal/openai"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

// emitMessages 串行写出一批事件；调用方必须已持有锁。
func emitMessages(sse *httputil.SSEStream, events []anthropic.StreamEvent) {
	for _, ev := range events {
		_ = sse.WriteNamedEvent(ev.Event, ev.Data)
	}
}

// streamMessages 驱动 Messages API 的 SSE 流。
//
// 流一打开就发 message_start（Claude Code 据此确认请求已被接受）。此时上游
// 尚未返回 usage，input_tokens 先报 0；output_tokens 在 message_delta 里给全。
func (s *Server) streamMessages(
	w http.ResponseWriter,
	r *http.Request,
	req *anthropic.MessagesRequest,
	providerModel gateway.ProviderModel,
	opts gateway.CompleteOptions,
	searchRequested bool,
	started time.Time,
	proxyRequestID string,
	finish func(bool, int, int64, int64, int64, string, provider.Usage),
) {
	sse, ok := httputil.NewSSEStream(w, 16<<10)
	if !ok {
		s.writeMessagesError(w, http.StatusInternalServerError, "api_error", "streaming unsupported")
		return
	}
	builder := anthropic.NewStreamBuilder(newMessageID(), providerModel.PublicModel)
	var (
		mu               sync.Mutex
		streamStarted    bool
		done             bool
		streamedChars    int
		streamedThinking int
	)
	writeLocked := func(fn func()) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		fn()
	}
	startStream := func() {
		if streamStarted {
			return
		}
		streamStarted = true
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		if httputil.ViaTunnel(r) {
			r.Close = true
			w.Header().Set("Connection", "close")
		} else {
			w.Header().Set("Connection", "keep-alive")
		}
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		emitMessages(sse, builder.Start(anthropic.Usage{}))
		_ = sse.Flush()
	}
	writeLocked(startStream)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	keepAlive := s.Svc.Config().StreamKeepAlive
	if keepAlive <= 0 {
		keepAlive = 5 * time.Second
	}
	keepAliveStop := make(chan struct{})
	go func() {
		safeCall(s.Svc.Log, "messages-stream-keep-alive", func() {
			ticker := time.NewTicker(keepAlive)
			defer ticker.Stop()
			for {
				select {
				case <-keepAliveStop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					writeLocked(func() { _ = sse.WriteComment("keep-alive") })
				}
			}
		})
	}()
	defer close(keepAliveStop)

	opts.Stream = true
	opts.DeliverToolDeltas = true
	opts.OnEvent = func(event provider.Event) {
		writeLocked(func() {
			switch event.Type {
			case "tool_use":
				emitMessages(sse, builder.Tool(event.ID, event.Name, event.Input))
			case "tool_call_delta":
				emitMessages(sse, builder.ToolDelta(event.ID, event.Name, event.ArgumentsDelta, event.Index))
			}
		})
	}
	opts.OnDelta = func(delta string) {
		if delta == "" {
			return
		}
		writeLocked(func() {
			streamedChars += len(delta)
			emitMessages(sse, builder.Text(delta))
		})
	}
	opts.OnThinkingDelta = func(delta string) {
		if delta == "" {
			return
		}
		writeLocked(func() {
			streamedThinking += len(delta)
			emitMessages(sse, builder.Thinking(delta))
		})
	}

	result, err := s.completeMessagesWithSearch(ctx, opts, searchRequested)
	if err != nil {
		if openai.IsClientCanceled(err) {
			s.recordChatJournal(started, proxyRequestID, opts, providerModel.PublicModel, true, true, "", provider.Usage{}, nil)
			finish(true, streamedChars, 0, 0, 0, "", provider.Usage{})
			writeLocked(func() { done = true })
			return
		}
		s.recordChatJournal(started, proxyRequestID, opts, providerModel.PublicModel, true, false, err.Error(), provider.Usage{}, nil)
		finish(false, streamedChars, 0, 0, 0, err.Error(), provider.Usage{})
		writeLocked(func() {
			_ = sse.WriteNamedEvent("error", anthropic.NewError(upstreamErrorType(err), err.Error()))
			_ = sse.Flush()
			done = true
		})
		return
	}
	s.recordChatJournal(started, proxyRequestID, opts, providerModel.PublicModel, true, true, "", result.Turn.Usage, &result)
	finish(true, len(result.Turn.Text), result.Bytes, int64(result.EventCount), int64(result.DeltaCount), "", result.Turn.Usage)
	writeLocked(func() {
		// 补偿非流式上游：回调未触发时用 Turn 补发完整内容。
		if streamedThinking == 0 && result.Turn.Thinking != "" {
			emitMessages(sse, builder.Thinking(result.Turn.Thinking))
		}
		if streamedChars == 0 && result.Turn.Text != "" {
			emitMessages(sse, builder.Text(result.Turn.Text))
		}
		emitMessages(sse, builder.Finish(result.Turn))
		_ = sse.Flush()
		done = true
	})
}
