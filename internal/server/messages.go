package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/anthropic"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
	"github.com/wnddd839/codebuddy-proxy/internal/openai"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/sessionpin"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

// handleMessagesAuth 对 /v1/messages 做 API Key 鉴权后分发。
func (s *Server) handleMessagesAuth(w http.ResponseWriter, r *http.Request) {
	ok, keySite := s.authorizeAPI(w, r)
	if !ok {
		return
	}
	s.handleMessages(w, r, keySite)
}

// writeMessagesError 以 Anthropic Messages 的错误形态返回错误。
// Claude Code 只认 {type:"error", error:{type,message}}。
func (s *Server) writeMessagesError(w http.ResponseWriter, status int, typ, message string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	httputil.WriteJSON(w, status, anthropic.NewError(typ, message))
}

// upstreamErrorType 把上游错误归类为 Anthropic 的 error.type。
func upstreamErrorType(err error) string {
	switch openai.ClassifyCause(err) {
	case "rate_limited":
		return "rate_limit_error"
	case "pool_state":
		return "invalid_request_error"
	case "account_blocked", "upstream_infra":
		return "api_error"
	}
	return "api_error"
}

// handleMessages 是 Anthropic Messages API 的入口：请求翻译成 Chat Completions
// 打到上游号池，响应再翻译回 Anthropic 形态。
func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request, keySite string) {
	var req anthropic.MessagesRequest
	if err := httputil.ReadJSONLimited(r, &req, s.maxJSONBodyBytes); err != nil {
		if errors.Is(err, httputil.ErrBodyTooLarge) {
			s.writeMessagesError(w, http.StatusRequestEntityTooLarge, "request_too_large_error", s.bodyTooLargeMessage())
			return
		}
		s.writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", "Invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		s.writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if len(req.Messages) == 0 {
		s.writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", "messages: at least one message is required")
		return
	}
	var maxTokens int
	if req.MaxTokens > 0 {
		maxTokens = req.MaxTokens
	}

	chat := req.ToChat()
	if len(chat.Messages) == 0 {
		s.writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", "messages: no usable content")
		return
	}

	providerModel := gateway.ResolveProviderModel(req.Model)
	promptChars := estimatePromptChars(chat.Messages)
	chatStarted := time.Now()
	proxyRequestID := s.newProxyRequestID()
	finish := s.Svc.BeginRequest(providerModel.PublicModel, promptChars, req.Stream)
	site := resolveRequestSite(providerModel.Site, r.Header.Get("X-Site"), keySite)
	siteExplicit := config.OptionalSite(providerModel.Site) != ""
	if !boundSiteAllowed(w, r, site) {
		finish(false, 0, 0, 0, 0, "请求区域与绑定账号不一致", provider.Usage{})
		return
	}

	// Claude Code 不发通用会话头，用 system + 首条 user 的内容哈希兜底（第三级）。
	sessionKey, sessionKeySource := sessionpin.Key(r.Header, "", chat.Messages)
	if key := claudeCodeSessionKey(r); key != "" {
		sessionKey, sessionKeySource = "hdr:"+key, sessionpin.KeySourceHeader
	}
	// 服务端搜索工具桥接成内部 function（见 messagesTools）。
	tools, searchRequested, err := messagesTools(chat.Tools, chat.HostedSearch, chat.ToolChoice)
	if err != nil {
		s.writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		finish(false, 0, 0, 0, 0, err.Error(), provider.Usage{})
		return
	}
	completeOpts := gateway.CompleteOptions{
		AccountID:           requestBinding(r).AccountID,
		FixedAccount:        requestBinding(r).AccountID != "",
		Model:               providerModel.Model,
		Messages:            chat.Messages,
		Tools:               tools,
		ToolChoice:          chat.ToolChoice,
		Temperature:         req.Temperature,
		TopP:                req.TopP,
		MaxCompletionTokens: maxTokens,
		ReasoningEffort:     chat.ReasoningEffort,
		SessionKey:          sessionKey,
		SessionKeySource:    sessionKeySource,
		ClientHint:          sessionpin.ClientHint(r.Header),
		RequestID:           proxyRequestID,
		SystemOutcome:       &gateway.SystemPromptOutcome{},
		SessionLabel:        sessionpin.SessionLabel(chat.Messages),
		Site:                site,
		SiteExplicit:        siteExplicit,
	}

	if req.Stream {
		s.streamMessages(w, r, &req, providerModel, completeOpts, searchRequested, chatStarted, proxyRequestID, finish)
		return
	}

	completeOpts.Stream = false
	result, err := s.completeMessagesWithSearch(r.Context(), completeOpts, searchRequested)
	if err != nil {
		s.finishMessagesError(w, chatStarted, proxyRequestID, completeOpts, providerModel.PublicModel, false, err, finish)
		return
	}
	s.recordChatJournal(chatStarted, proxyRequestID, completeOpts, providerModel.PublicModel, false, true, "", result.Turn.Usage, &result)
	finish(true, len(result.Turn.Text), result.Bytes, int64(result.EventCount), int64(result.DeltaCount), "", result.Turn.Usage)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	httputil.WriteJSON(w, http.StatusOK, anthropic.ResponseFromTurn(result.Turn, newMessageID(), providerModel.PublicModel))
}

// finishMessagesError 统一处理上游失败：记日志、调用 finish、写错误响应。
func (s *Server) finishMessagesError(
	w http.ResponseWriter,
	started time.Time,
	proxyRequestID string,
	opts gateway.CompleteOptions,
	publicModel string,
	stream bool,
	err error,
	finish func(bool, int, int64, int64, int64, string, provider.Usage),
) {
	if openai.IsClientCanceled(err) {
		s.recordChatJournal(started, proxyRequestID, opts, publicModel, stream, true, "", provider.Usage{}, nil)
		finish(true, 0, 0, 0, 0, "", provider.Usage{})
		return
	}
	s.recordChatJournal(started, proxyRequestID, opts, publicModel, stream, false, err.Error(), provider.Usage{}, nil)
	finish(false, 0, 0, 0, 0, err.Error(), provider.Usage{})
	typ := upstreamErrorType(err)
	if retryAfter := openai.RetryAfter(err); retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	httputil.WriteJSON(w, http.StatusBadGateway, anthropic.NewError(typ, err.Error()))
}

// newMessageID 生成 Anthropic 风格的响应 id。
func newMessageID() string {
	return "msg_" + strutil.RandomHex(12)
}

// claudeCodeSessionKey 从 Claude Code 专属请求头取会话键。
//
// Claude Code 不发 X-Session-Id 这类通用头，sessionHeaders 匹配不到；
// 它稳定发送的是 X-Session-Id 之外的 anthropic 侧标识。取到即用，
// 取不到返回空串，由调用方回落到内容哈希。
func claudeCodeSessionKey(r *http.Request) string {
	for _, name := range []string{"X-Session-Id", "X-Claude-Code-Session-Id"} {
		if v := strings.TrimSpace(r.Header.Get(name)); v != "" {
			return v
		}
	}
	return ""
}

// handleMessagesCountTokens 是 POST /v1/messages/count_tokens 的近似实现。
//
// 上游没有对应的计数接口，这里按字符构成估算（与 provider 估算用量同口径），
// 返回 Anthropic 形态的 {input_tokens}。Claude Code 用它判断上下文占用，
// 估算值足以满足「快满了没有」的判断。
func (s *Server) handleMessagesCountTokens(w http.ResponseWriter, r *http.Request) {
	ok, _ := s.authorizeAPI(w, r)
	if !ok {
		return
	}
	var req anthropic.MessagesRequest
	if err := httputil.ReadJSONLimited(r, &req, s.maxJSONBodyBytes); err != nil {
		if errors.Is(err, httputil.ErrBodyTooLarge) {
			s.writeMessagesError(w, http.StatusRequestEntityTooLarge, "request_too_large_error", s.bodyTooLargeMessage())
			return
		}
		s.writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", "Invalid JSON body")
		return
	}
	chat := req.ToChat()
	total := estimatePromptChars(chat.Messages) / 3
	if total < 1 {
		total = 1
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"input_tokens": total})
}
