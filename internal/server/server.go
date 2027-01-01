package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wnddd839/codebuddy-proxy/internal/accountimport"
	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/admin"
	"github.com/wnddd839/codebuddy-proxy/internal/billing"
	"github.com/wnddd839/codebuddy-proxy/internal/checkin"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/egress"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
	"github.com/wnddd839/codebuddy-proxy/internal/invariant"
	"github.com/wnddd839/codebuddy-proxy/internal/modelroute"
	modelspkg "github.com/wnddd839/codebuddy-proxy/internal/models"
	"github.com/wnddd839/codebuddy-proxy/internal/oauth"
	"github.com/wnddd839/codebuddy-proxy/internal/openai"
	"github.com/wnddd839/codebuddy-proxy/internal/opencode"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/proxies"
	"github.com/wnddd839/codebuddy-proxy/internal/sessionpin"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
	"github.com/wnddd839/codebuddy-proxy/internal/systemprompt"
	"github.com/wnddd839/codebuddy-proxy/internal/update"
	"github.com/wnddd839/codebuddy-proxy/internal/usagejournal"
	"github.com/wnddd839/codebuddy-proxy/internal/version"
)

type Server struct {
	Svc     *gateway.Service
	HTTP    *http.Server
	Updater *update.Manager
	// Proxies 是候选出口清单（proxies.json），账号绑定仍以 Account.Proxy 为准。
	Proxies *proxies.File
	// drainTimeout 是优雅关闭宽限期，0 时由 DrainTimeout 回退默认值。
	drainTimeout time.Duration
	// Checkin 是每账号自动签到规则与调度器（proxy-checkin.json）。
	Checkin *checkin.Runner
	// ModelRoutes 是跨区模型路由表（proxy-model-routes.json）。
	ModelRoutes *modelroute.File
	// modelRoutesMu 保护 model-routes 的读改写（Read → merge → Write）整段。
	modelRoutesMu sync.Mutex
	// checkinMu 串行化管理台的签到规则保存与自动同步（SyncDomesticRules）。
	checkinMu        sync.Mutex
	maxJSONBodyBytes int64
	envMu            sync.Mutex
	adminAuth        adminAuthLimiter
	// oauthMu 串行化管理台 OAuth 的 start/poll/launch/callback，避免旧会话的
	// 在途轮询或旧回调覆盖/污染新会话。
	oauthMu sync.Mutex
	// profileRefreshMu 记录每个账号在途的手工资料刷新，避免多标签页/并发请求
	// 重复抓取上游并重复评估身份漂移。
	profileRefreshMu       sync.Mutex
	profileRefreshInFlight map[string]struct{}
	// backfillMu 保证同一时间只有一个全局画像回填任务。
	backfillMu sync.Mutex
}

func New(cfg config.Config, svc *gateway.Service) *Server {
	s := &Server{
		Svc:     svc,
		Updater: update.New(version.Version),
		Proxies: proxies.Open(filepath.Join(filepath.Dir(cfg.AccountsPath), "proxies.json")),
	}
	if cfg.ShutdownGrace > 0 {
		s.drainTimeout = cfg.ShutdownGrace
	}
	s.ModelRoutes = modelroute.Open(filepath.Join(filepath.Dir(cfg.AccountsPath), "proxy-model-routes.json"))
	svc.ModelRoutes = s.ModelRoutes
	// 积分阈值：选号时低于该值的账号直接跳过。
	svc.Pool.SetQuotaFloor(cfg.QuotaFloorCredits)
	s.Checkin = checkin.NewRunner(
		checkin.Open(filepath.Join(filepath.Dir(cfg.AccountsPath), "proxy-checkin.json")),
		checkin.OpenLog(filepath.Join(filepath.Dir(cfg.AccountsPath), "proxy-checkin-log.json")),
		svc.Pool, svc.Provider, svc.Log, svc.Config,
	)
	maxBodyMB := cfg.MaxBodyMB
	if maxBodyMB <= 0 || int64(maxBodyMB) > (1<<63-1)>>20 {
		maxBodyMB = config.DefaultMaxBodyMB
	}
	s.maxJSONBodyBytes = int64(maxBodyMB) << 20
	idleTimeout := cfg.ServerIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = config.DefaultServerIdleTimeout
	}
	mux := http.NewServeMux()
	// Go 1.22+ 方法感知路由（http_servemux_patterns）
	// 避免与方法相关的尾斜杠子树与更深层精确路由冲突。
	mux.HandleFunc("OPTIONS /{$}", s.handleOptions)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("HEAD /health", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.HandleFunc("HEAD /readyz", s.handleReadyz)
	mux.HandleFunc("GET /v1/models", s.handleModelsAuth)
	mux.HandleFunc("GET /models", s.handleModelsAuth)
	mux.HandleFunc("GET /v1/model/info", s.handleModelInfoAuth)
	mux.HandleFunc("GET /model/info", s.handleModelInfoAuth)
	mux.HandleFunc("POST /v1/chat/completions", s.handleChatAuth)
	mux.HandleFunc("POST /chat/completions", s.handleChatAuth)
	mux.HandleFunc("POST /v1/responses", s.handleResponsesAuth)
	mux.HandleFunc("POST /responses", s.handleResponsesAuth)
	mux.HandleFunc("POST /v1/images/generations", s.handleImagesAuth)
	mux.HandleFunc("POST /images/generations", s.handleImagesAuth)
	mux.HandleFunc("POST /v1/images/edits", s.handleImageEditsAuth)
	mux.HandleFunc("POST /images/edits", s.handleImageEditsAuth)
	mux.HandleFunc("POST /v1/search", s.handleSearchAuth)
	mux.HandleFunc("POST /search", s.handleSearchAuth)
	mux.HandleFunc("POST /v1/webfetch", s.handleWebFetchAuth)
	mux.HandleFunc("POST /webfetch", s.handleWebFetchAuth)
	mux.HandleFunc("POST /v1/agentic_search", s.handleAgenticSearchAuth)
	mux.HandleFunc("POST /agentic_search", s.handleAgenticSearchAuth)
	mux.HandleFunc("GET /direct-admin", s.handleAdminPage)
	mux.HandleFunc("GET /direct-admin/{$}", s.handleAdminPage)
	mux.HandleFunc("HEAD /direct-admin", s.handleAdminPage)
	mux.HandleFunc("HEAD /direct-admin/{$}", s.handleAdminPage)
	mux.HandleFunc("GET /direct-admin/codebuddy/oauth/launch", s.handleOAuthLaunch)
	mux.HandleFunc("HEAD /direct-admin/codebuddy/oauth/launch", s.handleOAuthLaunch)
	mux.HandleFunc("GET /direct-admin/codebuddy/oauth/callback", s.handleOAuthCallback)
	mux.HandleFunc("HEAD /direct-admin/codebuddy/oauth/callback", s.handleOAuthCallback)
	mux.HandleFunc("/direct-admin/api/", s.handleAdminAPIEntry)
	mux.HandleFunc("/", s.handleFallback)
	s.HTTP = &http.Server{
		Addr:              cfg.Addr(),
		Handler:           recoverHandler(svc.Log, adminSecurityHeaders(mux)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       0,
		WriteTimeout:      0,
		IdleTimeout:       idleTimeout,
	}
	return s
}

// DrainTimeout 返回优雅关闭宽限期：必须大于一个 agent 回合的常见时长，
// 否则每次部署都会硬切在途请求。默认 10 分钟，可用
// CODEBUDDY_PROXY_SHUTDOWN_GRACE_MS 覆盖。
func (s *Server) DrainTimeout() time.Duration {
	if s != nil && s.drainTimeout > 0 {
		return s.drainTimeout
	}
	return config.DefaultShutdownGrace
}

func (s *Server) ListenAndServe() error {
	listener, err := net.Listen("tcp", s.HTTP.Addr)
	if err != nil {
		return err
	}
	if err := update.ReportReady(); err != nil {
		listener.Close()
		return err
	}
	return s.HTTP.Serve(listener)
}

func (s *Server) Shutdown(ctx context.Context) error {
	err := s.HTTP.Shutdown(ctx)
	if s.Svc != nil {
		if cerr := s.Svc.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}
	return err
}

func (s *Server) handleOptions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-Key, X-Site")
	w.Header().Set("Access-Control-Allow-Methods", "GET,POST,DELETE,OPTIONS")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	deep := queryTruthy(r.URL.Query().Get("deep"))
	payload := map[string]any{
		"ok":        true,
		"provider":  "codebuddy",
		"transport": s.Svc.Config().Transport,
		"version":   version.Version,
	}
	if deep {
		upstream := s.Svc.ProbeUpstream(r.Context(), false)
		payload["upstream"] = upstream
		if !upstream.OK {
			payload["ok"] = false
			httputil.WriteJSON(w, http.StatusServiceUnavailable, payload)
			return
		}
	} else {
		payload["upstream"] = s.Svc.Status()["upstream"]
	}
	// watch 只作观测暴露，不改变 HTTP 状态码：真正的告警走 watch 自身的通知通道，
	// 避免外部探针因为“上游变慢”而把整个网关判死。
	if st := s.Svc.WatchStatus(); st.Enabled {
		payload["watch"] = st
	}
	httputil.WriteJSON(w, http.StatusOK, payload)
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	upstream := s.Svc.ProbeUpstream(r.Context(), false)
	payload := map[string]any{
		"ok":        upstream.OK,
		"provider":  "codebuddy",
		"transport": s.Svc.Config().Transport,
		"version":   version.Version,
		"upstream":  upstream,
	}
	status := http.StatusOK
	if !upstream.OK {
		status = http.StatusServiceUnavailable
	}
	httputil.WriteJSON(w, status, payload)
}

func (s *Server) handleModelsAuth(w http.ResponseWriter, r *http.Request) {
	ok, keySite := s.authorizeAPI(w, r)
	if !ok {
		return
	}
	s.handleModels(w, r, keySite)
}

func (s *Server) handleChatAuth(w http.ResponseWriter, r *http.Request) {
	ok, keySite := s.authorizeAPI(w, r)
	if !ok {
		return
	}
	s.handleChatCompletions(w, r, keySite)
}

// Responses API 的实现见 responses.go（handleResponsesAuth / handleResponses / streamResponses）。

func (s *Server) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeAdmin(w, r) {
		return
	}
	httputil.WriteHTML(w, http.StatusOK, admin.PageHTML())
}

func (s *Server) handleAdminAPIEntry(w http.ResponseWriter, r *http.Request) {
	path := httputil.NormalizePath(r.URL.Path)
	s.handleAdminAPI(w, r, path)
}

func (s *Server) handleFallback(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		s.handleOptions(w, r)
		return
	}
	path := httputil.NormalizePath(r.URL.Path)
	httputil.WriteJSON(w, http.StatusNotFound, openai.NewError(fmt.Sprintf("Unsupported route: %s", path), "not_found_error"))
}

func (s *Server) authorizeAPI(w http.ResponseWriter, r *http.Request) (bool, string) {
	cfg := s.Svc.Config()
	if !cfg.RequireAPIKey {
		return true, ""
	}
	token := httputil.BearerToken(r)
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-API-Key"))
	}
	ok, binding := cfg.LookupAPIKeyBinding(token)
	if !ok {
		httputil.WriteJSON(w, http.StatusUnauthorized, openai.NewError("Missing or invalid API key", "authentication_error"))
		return false, ""
	}
	if binding.AccountID != "" {
		var err error
		binding, err = s.bindAccount(r, binding)
		if err != nil {
			message := "绑定账号不可用，请联系管理员"
			if errors.Is(err, accounts.ErrAccountNotFound) {
				message = "绑定账号不存在，请联系管理员"
			} else if isAccountStoreFailure(err) {
				_, message = accountErrorClassification(err)
			} else if !strings.Contains(err.Error(), "绑定账号") {
				s.logInternalError("authorizeAPI: bind account pool read failed", err)
				message = "账号池暂时不可用"
			}
			httputil.WriteJSON(w, http.StatusServiceUnavailable, openai.NewError(message, "account_unavailable"))
			return false, ""
		}
	}
	return true, binding.Site
}

func (s *Server) authorizeAdmin(w http.ResponseWriter, r *http.Request) bool {
	cfg := s.Svc.Config()
	if cfg.AdminPassword == "" {
		return true
	}
	ip := adminClientIP(r)
	if wait, blocked := s.adminAuth.blocked(ip); blocked {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		httputil.WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"ok":    false,
			"error": "too many failed admin authentication attempts; retry later",
		})
		return false
	}
	user, pass, ok := r.BasicAuth()
	if ok && secretEqual(pass, cfg.AdminPassword) && (user == "" || user == "admin") {
		s.adminAuth.succeed(ip)
		return true
	}
	token := httputil.BearerToken(r)
	// Only the admin password grants console access. The gateway API key is
	// distributed to every client; accepting it here would let any client
	// read /direct-admin/api/client-config (which returns every key in
	// plaintext) and mutate the account pool.
	if token != "" && secretEqual(token, cfg.AdminPassword) {
		s.adminAuth.succeed(ip)
		return true
	}
	s.adminAuth.fail(ip)
	// 故意不支持 ?password= 查询参数鉴权：URL 中的密钥会进入代理日志、
	// 浏览器历史与 Referer。请用 Basic Auth 或 Bearer。
	w.Header().Set("WWW-Authenticate", `Basic realm="CodeBuddy Admin"`)
	httputil.WriteJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "admin auth required"})
	return false
}

func secretEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) handleModelInfoAuth(w http.ResponseWriter, r *http.Request) {
	ok, keySite := s.authorizeAPI(w, r)
	if !ok {
		return
	}
	s.handleModelInfo(w, r, keySite)
}

func (s *Server) handleModelInfo(w http.ResponseWriter, r *http.Request, keySite string) {
	if !boundSiteAllowed(w, r, resolveRequestSite("", r.Header.Get("X-Site"), keySite)) {
		return
	}
	fresh := queryTruthy(r.URL.Query().Get("fresh"))
	listed, err := s.Svc.ListModelsForSite(r.Context(), resolveRequestSite("", r.Header.Get("X-Site"), keySite), fresh)
	models := listed.Models
	if err != nil || len(models) == 0 {
		models = s.Svc.ConfiguredModels()
	}
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		if model.ID == "" {
			continue
		}
		data = append(data, opencode.LiteLLMModelInfoEntry(model))
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request, keySite string) {
	if !boundSiteAllowed(w, r, resolveRequestSite("", r.Header.Get("X-Site"), keySite)) {
		return
	}
	fresh := queryTruthy(r.URL.Query().Get("fresh"))
	listed, err := s.Svc.ListModelsForSite(r.Context(), resolveRequestSite("", r.Header.Get("X-Site"), keySite), fresh)
	models := listed.Models
	if err != nil || len(models) == 0 {
		models = s.Svc.ConfiguredModels()
	}
	created := time.Now().Unix()
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		item := map[string]any{
			"id":       model.ID,
			"object":   "model",
			"created":  created,
			"owned_by": strutil.First(model.OwnedBy, "codebuddy"),
		}
		if model.Credits != "" {
			item["credits"] = model.Credits
		}
		if model.CreditMultiplier != nil {
			item["credit_multiplier"] = *model.CreditMultiplier
		}
		if model.Free != nil || model.CreditMultiplier != nil {
			item["free"] = model.IsFree()
		}
		if model.Description != "" {
			item["description"] = model.Description
		}
		if model.SupportsReasoning {
			item["supportsReasoning"] = true
		}
		if model.OnlyReasoning {
			item["onlyReasoning"] = true
		}
		if len(model.Tags) > 0 {
			item["tags"] = model.Tags
		}
		if modelspkg.IsImageModel(model.Tags) {
			item["mode"] = "image_generation"
		}
		for key, value := range opencode.ModelListFields(model) {
			item[key] = value
		}
		data = append(data, item)
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func resolveRequestSite(modelSite, headerSite, keySite string) string {
	if site := config.OptionalSite(modelSite); site != "" {
		return site
	}
	if site := config.OptionalSite(headerSite); site != "" {
		return site
	}
	return config.OptionalSite(keySite)
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request, keySite string) {
	var body struct {
		Model               string           `json:"model"`
		Messages            []map[string]any `json:"messages"`
		Stream              bool             `json:"stream"`
		StreamOptions       *streamOptions   `json:"stream_options"`
		Tools               any              `json:"tools"`
		ToolChoice          any              `json:"tool_choice"`
		WebSearchOptions    *struct{}        `json:"web_search_options"`
		Temperature         *float64         `json:"temperature"`
		TopP                *float64         `json:"top_p"`
		MaxTokens           *int             `json:"max_tokens"`
		MaxCompletionTokens *int             `json:"max_completion_tokens"`
		ReasoningEffort     string           `json:"reasoning_effort"`
		ReasoningEffortAlt  string           `json:"reasoningEffort"`
		Reasoning           map[string]any   `json:"reasoning"`
		Thinking            map[string]any   `json:"thinking"`
		PromptCacheKey      string           `json:"prompt_cache_key"`
	}
	rawBody, err := httputil.ReadJSONRawLimited(r, s.maxJSONBodyBytes)
	if err != nil {
		if errors.Is(err, httputil.ErrBodyTooLarge) {
			httputil.WriteJSON(w, http.StatusRequestEntityTooLarge, openai.NewError(s.bodyTooLargeMessage(), "invalid_request_error"))
			return
		}
		httputil.WriteJSON(w, http.StatusBadRequest, openai.NewError("Invalid JSON body", "invalid_request_error"))
		return
	}
	if err := decodeJSONUseNumber(rawBody, &body); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, openai.NewError("Invalid JSON body", "invalid_request_error"))
		return
	}
	extraVars, extraFields, rawPromptCacheKey := extractPassthroughFields(rawBody, chatBodyKnownKeys)
	promptCacheKey := strutil.First(body.PromptCacheKey, rawPromptCacheKey)
	tools, searchRequested, err := openai.ChatSearchTools(body.Tools, body.WebSearchOptions != nil, body.ToolChoice)
	if err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, openai.NewError(err.Error(), "invalid_request_error"))
		return
	}
	providerModel := gateway.ResolveProviderModel(body.Model)
	promptChars := estimatePromptChars(body.Messages)
	chatStarted := time.Now()
	proxyRequestID := s.newProxyRequestID()
	finish := s.Svc.BeginRequest(providerModel.PublicModel, promptChars, body.Stream)
	maxTokens := 0
	if body.MaxCompletionTokens != nil && *body.MaxCompletionTokens > 0 {
		maxTokens = *body.MaxCompletionTokens
	} else if body.MaxTokens != nil && *body.MaxTokens > 0 {
		maxTokens = *body.MaxTokens
	}
	reasoningEffort := strutil.First(body.ReasoningEffort, body.ReasoningEffortAlt)
	site := resolveRequestSite(providerModel.Site, r.Header.Get("X-Site"), keySite)
	// 只有模型名的 cn:/global: 前缀算「客户端硬钉站点」——前缀是最高优先级的
	// 单次指定，路由绝不覆盖它。X-Site 头不算：它只是选「从哪个区的号池进来」，
	// 规则本来就按源站点匹配，若把 X-Site 也当硬钉，国内来源的规则就永远触发不了。
	siteExplicit := config.OptionalSite(providerModel.Site) != ""
	if !boundSiteAllowed(w, r, site) {
		finish(false, 0, 0, 0, 0, "请求区域与绑定账号不一致", provider.Usage{})
		return
	}
	// 会话键必须在任何 system 改写之前算好：strip 档会剥掉身份句，
	// 若在剥离后再算，不同客户端的空 system 会撞成同一个键。
	sessionKey, sessionKeySource := sessionpin.Key(r.Header, promptCacheKey, body.Messages)
	completeOpts := gateway.CompleteOptions{
		AccountID:           requestBinding(r).AccountID,
		FixedAccount:        requestBinding(r).AccountID != "",
		Model:               providerModel.Model,
		Messages:            body.Messages,
		Tools:               tools,
		ToolChoice:          body.ToolChoice,
		Temperature:         body.Temperature,
		TopP:                body.TopP,
		MaxCompletionTokens: maxTokens,
		ReasoningEffort:     reasoningEffort,
		Reasoning:           body.Reasoning,
		Thinking:            body.Thinking,
		ExtraVars:           extraVars,
		ExtraFields:         extraFields,
		PromptCacheKey:      promptCacheKey,
		SessionKey:          sessionKey,
		SessionKeySource:    sessionKeySource,
		ClientHint:          sessionpin.ClientHint(r.Header),
		RequestID:           proxyRequestID,
		// system 形态由 CompleteFromPool 回填，供 07 用量明细交叉对照。
		SystemOutcome: &gateway.SystemPromptOutcome{},
		SessionLabel:  sessionpin.SessionLabel(body.Messages),
		Site:          site,
		SiteExplicit:  siteExplicit,
	}

	if body.Stream {
		s.streamChat(w, r, providerModel, completeOpts, chatStarted, proxyRequestID, resolveIncludeUsage(body.StreamOptions), searchRequested, finish)
		return
	}

	completeOpts.Stream = false
	result, err := s.completeWithRequestedSearch(r.Context(), completeOpts, searchRequested)
	if err != nil {
		if openai.IsClientCanceled(err) {
			// 客户端在非流式聚合前/中主动断开，不算网关故障。
			s.recordChatJournal(chatStarted, proxyRequestID, completeOpts, providerModel.PublicModel, false, true, "", provider.Usage{}, nil)
			finish(true, 0, 0, 0, 0, "", provider.Usage{})
			return
		}
		safeErr := sanitizeClientError(err)
		s.recordChatJournal(chatStarted, proxyRequestID, completeOpts, providerModel.PublicModel, false, false, safeErr, provider.Usage{}, nil)
		finish(false, 0, 0, 0, 0, safeErr, provider.Usage{})
		s.writeChatError(w, http.StatusBadGateway, err)
		return
	}
	s.recordChatJournal(chatStarted, proxyRequestID, completeOpts, providerModel.PublicModel, false, true, "", result.Turn.Usage, &result)
	finish(true, len(result.Turn.Text), result.Bytes, int64(result.EventCount), int64(result.DeltaCount), "", result.Turn.Usage)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	httputil.WriteJSON(w, http.StatusOK, openai.FromTurn(result.Turn, "", providerModel.PublicModel))
}

func (s *Server) streamChat(
	w http.ResponseWriter,
	r *http.Request,
	providerModel gateway.ProviderModel,
	opts gateway.CompleteOptions,
	chatStarted time.Time,
	proxyRequestID string,
	includeUsage bool,
	searchRequested bool,
	finish func(bool, int, int64, int64, int64, string, provider.Usage),
) {
	sse, ok := httputil.NewSSEStream(w, 16<<10)
	if !ok {
		httputil.WriteJSON(w, http.StatusInternalServerError, openai.NewError("streaming unsupported", "internal_error"))
		return
	}
	// SSE 连接是否强制 close，取决于是否经由隧道转发。
	//
	// 隧道下：服务端关闭连接的 FIN 未必能可靠送达客户端，客户端会把已失效的
	// 连接当作 keep-alive 复用，导致下一个请求挂起直到超时（opencode 默认
	// headersTimeout=60s，表现为 "Timed out waiting for response headers"）。
	// 所以隧道下必须 close，且要在 WriteHeader 之前决定。
	//
	// 直连（本机 / 局域网）没有这个问题，保持 keep-alive 可以省掉每次 SSE
	// 新建 TCP 的 60–90ms。是否走隧道由 ViaTunnel 判定（看 X-Forwarded-*
	// 与 Host），在 startStream 里设置响应头。
	id := fmt.Sprintf("chatcmpl_codebuddy_%d", time.Now().UnixMilli())
	var (
		mu                sync.Mutex
		started           bool
		done              bool
		streamedToolCalls int
		streamedChars     int
		streamedThinking  int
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
		if started {
			return
		}
		started = true
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		// 隧道下强制 close（见函数开头说明），直连保持 keep-alive。
		if httputil.ViaTunnel(r) {
			r.Close = true
			w.Header().Set("Connection", "close")
		} else {
			w.Header().Set("Connection", "keep-alive")
		}
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{Role: "assistant"}, nil))
		_ = sse.Flush()
	}

	// 立即打开 SSE，避免客户端把上游建连延迟误判为挂起；
	// 也让 keep-alive 注释有可写的响应流。
	writeLocked(startStream)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	keepAlive := s.Svc.Config().StreamKeepAlive
	if keepAlive <= 0 {
		// 频率足够高，避免 ZCode/NewAPI 把长 TTFB 误判为挂起。
		keepAlive = 5 * time.Second
	}
	keepAliveStop := make(chan struct{})
	go func() {
		safeCall(s.Svc.Log, "stream-keep-alive", func() {
			ticker := time.NewTicker(keepAlive)
			defer ticker.Stop()
			for {
				select {
				case <-keepAliveStop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					writeLocked(func() {
						startStream()
						_ = sse.WriteComment("keep-alive")
					})
				}
			}
		})
	}()
	defer close(keepAliveStop)

	opts.Stream = true
	opts.OnEvent = func(event provider.Event) {
		if event.Type != "tool_use" {
			return
		}
		writeLocked(func() {
			startStream()
			streamedToolCalls++
			_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{
				ToolCalls: []openai.ToolCallDelta{{
					Index: streamedToolCalls - 1,
					ID:    strutil.First(event.ID, fmt.Sprintf("call_%d", time.Now().UnixNano())),
					Type:  "function",
					Function: openai.ToolFunction{
						Name:      strutil.First(event.Name, "tool"),
						Arguments: mustJSON(event.Input),
					},
				}},
			}, nil))
		})
	}
	opts.OnDelta = func(delta string) {
		if delta == "" {
			return
		}
		writeLocked(func() {
			startStream()
			streamedChars += len(delta)
			_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{Content: delta}, nil))
		})
	}
	opts.OnThinkingDelta = func(delta string) {
		if delta == "" {
			return
		}
		writeLocked(func() {
			startStream()
			streamedThinking += len(delta)
			_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{ReasoningContent: delta}, nil))
		})
	}
	result, err := s.completeWithRequestedSearch(ctx, opts, searchRequested)
	if err != nil {
		if openai.IsClientCanceled(err) {
			// ZCode/浏览器常因慢模型（hy4-preview）中止并重试——
			// 表现为 context canceled，而非上游宕机。
			s.recordChatJournal(chatStarted, proxyRequestID, opts, providerModel.PublicModel, true, true, "", provider.Usage{}, nil)
			finish(true, streamedChars, 0, 0, 0, "", provider.Usage{})
			writeLocked(func() { done = true })
			return
		}
		safeErr := sanitizeClientError(err)
		s.recordChatJournal(chatStarted, proxyRequestID, opts, providerModel.PublicModel, true, false, safeErr, provider.Usage{}, nil)
		finish(false, streamedChars, 0, 0, 0, safeErr, provider.Usage{})
		typ, code := openai.ClassifyUpstream(err)
		cause := openai.ClassifyCause(err)
		retryAfter := openai.RetryAfter(err)
		writeLocked(func() {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			if !started {
				httputil.WriteJSON(w, http.StatusBadGateway, openai.NewErrorDetail(safeErr, typ, code, cause, retryAfter))
				done = true
				return
			}
			errObj := map[string]any{"message": safeErr, "type": typ, "cause": cause}
			if code != nil {
				errObj["code"] = code
			}
			if retryAfter != "" {
				errObj["retry_after"] = retryAfter
			}
			_ = sse.WriteEvent(map[string]any{"error": errObj})
			_ = sse.WriteDone()
			done = true
		})
		return
	}
	s.recordChatJournal(chatStarted, proxyRequestID, opts, providerModel.PublicModel, true, true, "", result.Turn.Usage, &result)
	finish(true, len(result.Turn.Text), result.Bytes, int64(result.EventCount), int64(result.DeltaCount), "", result.Turn.Usage)
	writeLocked(func() {
		startStream()
		if streamedChars == 0 && result.Turn.Text != "" {
			_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{Content: result.Turn.Text}, nil))
		}
		if streamedThinking == 0 && result.Turn.Thinking != "" {
			_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{ReasoningContent: result.Turn.Thinking}, nil))
		}
		if len(result.Turn.ToolUses) > 0 && streamedToolCalls == 0 {
			for i, tool := range result.Turn.ToolUses {
				_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{
					ToolCalls: []openai.ToolCallDelta{{
						Index: i,
						ID:    strutil.First(tool.ID, fmt.Sprintf("call_%d", time.Now().UnixNano())),
						Type:  "function",
						Function: openai.ToolFunction{
							Name:      strutil.First(tool.Name, "tool"),
							Arguments: mustJSON(tool.Input),
						},
					}},
				}, nil))
			}
		}
		finishReason := openai.FinishReasonFromTurn(result.Turn)
		_ = sse.WriteEvent(openai.StreamChunkOf(id, providerModel.PublicModel, openai.Delta{}, &finishReason))
		// OpenAI stream_options.include_usage：空 choices + usage。
		// 显式 false 时跳过，避免严格客户端对 choices[0] 越界。
		if includeUsage {
			_ = sse.WriteEvent(openai.StreamUsageChunk(id, providerModel.PublicModel, openai.UsageFromProvider(result.Turn.Usage)))
			_ = sse.Flush() // 确保 usage 在 [DONE] 前落到客户端，避免下游提前断开丢统计
		}
		_ = sse.WriteDone()
		done = true
	})
}

func (s *Server) handleAdminAPI(w http.ResponseWriter, r *http.Request, path string) {
	if !s.authorizeAdmin(w, r) {
		return
	}
	if !httputil.AdminMutationAllowedFor(r, s.Svc.Config().PublicBaseURL) {
		httputil.WriteJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "cross-origin admin mutation blocked"})
		return
	}
	publicOrigin := httputil.PublicOrigin(r, s.Svc.Config().PublicBaseURL)
	switch {
	case strings.HasPrefix(path, "/direct-admin/api/update"):
		s.handleUpdate(w, r, path)
		return
	case path == "/direct-admin/api/status" && r.Method == http.MethodGet:
		fresh := queryTruthy(r.URL.Query().Get("fresh"))
		if fresh && !httputil.AdminSideEffectAllowedFor(r, s.Svc.Config().PublicBaseURL) {
			httputil.WriteJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "cross-origin admin mutation blocked"})
			return
		}
		var payload map[string]any
		var usages []gateway.PoolUsageItem
		if fresh {
			// fresh=1 必须真实刷新上游探活与账号额度；两者互不依赖，并行执行后
			// 再统一取一次 Status，响应字段与串行版本保持一致但不再串行等待。
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_ = s.Svc.ProbeUpstream(r.Context(), true)
			}()
			go func() {
				defer wg.Done()
				usages = s.Svc.RefreshPoolUsage(r.Context(), "")
			}()
			wg.Wait()
			payload = s.Svc.Status()
		} else {
			_ = s.Svc.ProbeUpstream(r.Context(), false)
			payload = s.Svc.Status()
		}
		if summary, ok := payload["accounts"].(accounts.StoreSummary); ok {
			s.injectCheckinSummary(&summary)
			payload["accounts"] = summary
		}
		if fresh {
			payload["accountUsages"] = usages
			payload["creditsRefreshed"] = true
		}
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/concurrency" && r.Method == http.MethodGet:
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"concurrency": s.Svc.ConcurrencyStatus(),
		})
		return
	case path == "/direct-admin/api/wire-profile" && r.Method == http.MethodGet:
		// 只读诊断：只返回配置/生效 WireProfile 与可能发送的头名列表，绝不返回任何头值/凭据。
		cfg := s.Svc.Config()
		configured := config.NormalizeWireProfile(cfg.WireProfile)
		effective := provider.EffectiveWireProfile(configured, cfg.Product)
		var protoStats map[string]int64
		if s.Svc != nil && s.Svc.Provider != nil {
			protoStats = s.Svc.Provider.ProtoStats()
		}
		if protoStats == nil {
			protoStats = map[string]int64{}
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":                true,
			"wireProfile":       effective,
			"effectiveProfile":  effective,
			"configuredProfile": configured,
			"wireHttp2Disabled": cfg.WireHTTP2Disabled,
			"headerNames":       provider.WireHeaderNames(effective),
			"protoStats":        protoStats,
		})
		return
	case path == "/direct-admin/api/usage" && r.Method == http.MethodGet:
		rangeName := strings.TrimSpace(r.URL.Query().Get("range"))
		// Page size default 20; usagejournal.normalizePageSize caps at 100.
		limit := 20
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				limit = n
			}
		}
		offset := 0
		if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
				offset = n
			}
		}
		if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
			if page, err := strconv.Atoi(raw); err == nil && page > 1 {
				offset = (page - 1) * limit
			}
		}
		view := s.Svc.UsageQuery(usagejournal.Query{
			Range:   rangeName,
			Account: strings.TrimSpace(r.URL.Query().Get("account")),
			Model:   strings.TrimSpace(r.URL.Query().Get("model")),
			Limit:   limit,
			Offset:  offset,
		})
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"summary":       view.Summary,
			"series":        view.Series,
			"byModel":       view.ByModel,
			"accounts":      view.Accounts,
			"models":        view.Models,
			"requests":      view.Requests,
			"requestsTotal": view.RequestsTotal,
			"limit":         view.Limit,
			"offset":        view.Offset,
		})
		return
	case path == "/direct-admin/api/pool-site" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body struct {
			Site string `json:"site"`
		}
		if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON：" + err.Error()})
			return
		}
		site, ok := normalizeAdminPoolSite(body.Site)
		if !ok {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "site 必须是 domestic 或 global"})
			return
		}
		payload, err := s.Svc.SetPoolSite(site)
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/pool-product" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body struct {
			Product string `json:"product"`
		}
		if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON：" + err.Error()})
			return
		}
		product, ok := normalizeAdminPoolProduct(body.Product)
		if !ok {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "product 必须是 codebuddy 或 workbuddy"})
			return
		}
		payload, err := s.Svc.SetPoolProduct(product)
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/admin-password" && r.Method == http.MethodGet:
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"enabled": s.Svc.Config().AdminPassword != "",
		})
		return
	case path == "/direct-admin/api/admin-password" && r.Method == http.MethodPost:
		s.handleAdminPasswordUpdate(w, r)
		return
	case path == "/direct-admin/api/client-config" && r.Method == http.MethodGet:
		httputil.WriteJSON(w, http.StatusOK, s.clientConfigPayload(publicOrigin))
		return
	case path == "/direct-admin/api/client-config/generate-key" && r.Method == http.MethodPost:
		key, err := GenerateProxyAPIKey()
		if err != nil {
			s.writeInternalError(w, "client-config generate key", err)
			return
		}
		envPath := config.ResolveEnvFilePath()
		values := map[string]string{
			"CODEBUDDY_PROXY_API_KEY":         key,
			"CODEBUDDY_PROXY_REQUIRE_API_KEY": "true",
		}
		s.envMu.Lock()
		if err := config.UpsertEnvFile(envPath, values); err != nil {
			s.envMu.Unlock()
			s.writeInternalError(w, "client-config generate key env write", err)
			return
		}
		s.Svc.SetAPIKey(key)
		s.envMu.Unlock()
		payload := s.clientConfigPayload(publicOrigin)
		payload["generated"] = true
		payload["envFile"] = envPath
		payload["note"] = "新 API Key 已写入 " + envPath + "，重启后仍然有效。请同步更新 ZCode / NewAPI 等客户端里的 Key。"
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/client-config/bound-keys" && r.Method == http.MethodPost:
		var body struct {
			Site      string `json:"site"`
			AccountID string `json:"accountId"`
		}
		if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的绑定配置"})
			return
		}
		site := config.OptionalSite(body.Site)
		body.AccountID = strings.TrimSpace(body.AccountID)
		if body.AccountID != "" {
			binding, err := s.bindAccount(r, config.APIKeyBinding{AccountID: body.AccountID})
			if err != nil || (site != "" && site != binding.Site) {
				httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "绑定账号不可用或区域不一致"})
				return
			}
			site = binding.Site
		} else if site == "" {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "site 必须是 domestic 或 global"})
			return
		}
		key, err := GenerateProxyAPIKey()
		if err != nil {
			s.writeInternalError(w, "client-config bound-key generate", err)
			return
		}
		// 「读 APIKeys → 追加 → 落盘 + 写内存」是读改写，必须与其它
		// .env 写入端点共用 envMu：不加锁时两个并发请求会拿同一份旧快照，
		// 后落盘的那个把前一个绑定静默覆盖掉（两边都拿到 200）。
		var envPath string
		func() {
			s.envMu.Lock()
			defer s.envMu.Unlock()
			cfg := s.Svc.Config()
			next := append(slices.Clone(cfg.APIKeys), config.APIKeyBinding{Key: key, Site: site, AccountID: body.AccountID})
			envPath, err = s.persistBoundAPIKeys(next)
		}()
		if err != nil {
			s.writeInternalError(w, "client-config bound-key env write", err)
			return
		}
		payload := s.clientConfigPayload(publicOrigin)
		payload["generated"] = true
		payload["envFile"] = envPath
		payload["note"] = "绑定 Key 已写入 " + envPath + "，立即生效。"
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/client-config/bound-keys" && r.Method == http.MethodDelete:
		var body struct {
			Key string `json:"key"`
		}
		if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的请求体：" + err.Error()})
			return
		}
		target := strings.TrimSpace(body.Key)
		if target == "" {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少要删除的绑定 Key"})
			return
		}
		// 同「生成绑定 Key」：过滤 + 落盘是读改写，必须串行化，
		// 否则并发删除/新增会互相覆盖绑定表。
		var envPath string
		var err error
		found := false
		func() {
			s.envMu.Lock()
			defer s.envMu.Unlock()
			cfg := s.Svc.Config()
			next := make([]config.APIKeyBinding, 0, len(cfg.APIKeys))
			for _, binding := range cfg.APIKeys {
				if binding.Key == target {
					found = true
					continue
				}
				next = append(next, binding)
			}
			if !found {
				return
			}
			envPath, err = s.persistBoundAPIKeys(next)
		}()
		if !found {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "绑定 Key 不存在"})
			return
		}
		if err != nil {
			s.writeInternalError(w, "client-config bound-key env delete write", err)
			return
		}
		payload := s.clientConfigPayload(publicOrigin)
		payload["envFile"] = envPath
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/codebuddy/status" && r.Method == http.MethodGet:
		store, err := s.Svc.Pool.Read()
		if err != nil {
			s.writeAccountError(w, "codebuddy status pool read", err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, s.summarizeStore(store, s.Svc.Pool.Path()))
		return
	case path == "/direct-admin/api/codebuddy/oauth/session" && r.Method == http.MethodGet:
		httputil.WriteJSON(w, http.StatusOK, s.Svc.OAuthSession(publicOrigin))
		return
	case path == "/direct-admin/api/codebuddy/oauth/start" && r.Method == http.MethodPost:
		var body struct {
			Site          string `json:"site"`
			Label         string `json:"label"`
			ReuseExisting bool   `json:"reuseExisting"`
		}
		if err := s.readOptionalAdminJSON(r, &body); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON：" + err.Error()})
			return
		}
		if _, ok := normalizeAdminPoolSite(body.Site); strings.TrimSpace(body.Site) != "" && !ok {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "site 必须是 domestic 或 global"})
			return
		}
		s.oauthMu.Lock()
		payload, err := s.Svc.StartOAuth(r.Context(), body.Site, body.Label, publicOrigin, body.ReuseExisting)
		s.oauthMu.Unlock()
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/codebuddy/oauth/poll" && r.Method == http.MethodPost:
		s.oauthMu.Lock()
		payload, err := s.Svc.PollOAuth(r.Context(), publicOrigin)
		s.oauthMu.Unlock()
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/codebuddy/oauth/callback" && r.Method == http.MethodPost:
		s.oauthMu.Lock()
		payload, err := s.Svc.PollOAuth(r.Context(), publicOrigin)
		s.oauthMu.Unlock()
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case path == "/direct-admin/api/codebuddy/accounts" && r.Method == http.MethodGet:
		store, err := s.Svc.Pool.Read()
		if err != nil {
			s.writeAccountError(w, "codebuddy accounts pool read", err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, s.summarizeStore(store, s.Svc.Pool.Path()))
		return
	case path == "/direct-admin/api/codebuddy/models" && r.Method == http.MethodGet:
		// 默认走 60s 缓存；只有显式 fresh=1 才回源，避免普通 GET 触发上游请求。
		fresh := false
		if q := r.URL.Query().Get("fresh"); q != "" {
			fresh = queryTruthy(q)
		}
		if fresh && !httputil.AdminSideEffectAllowedFor(r, s.Svc.Config().PublicBaseURL) {
			httputil.WriteJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "cross-origin admin mutation blocked"})
			return
		}
		// site 缺省时沿用当前号池站点，保持老调用方行为不变。
		// 传 domestic / global 可分别拉取两站的模型编目（两站模型集不同）。
		site := config.NormalizeSite(strutil.First(r.URL.Query().Get("site"), s.Svc.ActivePoolSite()))
		listed, err := s.Svc.ListModelsForSite(r.Context(), site, fresh)
		if err != nil {
			s.logInternalError("codebuddy models refresh", err)
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err), "site": site})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, listed)
		return
	case path == "/direct-admin/api/codebuddy/probe" && r.Method == http.MethodPost:
		site := config.NormalizeSite(strutil.First(r.URL.Query().Get("site"), s.Svc.ActivePoolSite()))
		listed, err := s.Svc.ListModelsForSite(r.Context(), site, true)
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, listed)
		return
	// 一键导入：接受多种来源的凭据文本（CodeBuddy 客户端快照 / 账号池文件 /
	// account+auth 包装），逐条 upsert。放在 accounts/{id} 分支之前，避免
	// "import" 被当成账号 ID。
	case path == "/direct-admin/api/codebuddy/accounts/import" && r.Method == http.MethodPost:
		s.handleAccountsImport(w, r)
		return
	case path == "/direct-admin/api/codebuddy/accounts/backfill-profiles" && r.Method == http.MethodPost:
		s.handleAccountsBackfillProfiles(w, r)
		return
	case path == "/direct-admin/api/codebuddy/accounts/sanitize-identities" && r.Method == http.MethodPost:
		s.handleAccountsSanitizeIdentities(w, r)
		return
	// Batch check-in for enabled accounts. Defaults to the active pool site so the
	// button follows CODEBUDDY_SITE; optional body {"site":"domestic"} overrides it.
	case path == "/direct-admin/api/codebuddy/checkin" && r.Method == http.MethodPost:
		store, err := s.Svc.Pool.Read()
		if err != nil {
			s.writeAccountError(w, "codebuddy checkin pool read", err)
			return
		}
		var body struct {
			Site      string `json:"site"`
			AccountID string `json:"accountId"`
		}
		if err := s.readOptionalAdminJSON(r, &body); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON：" + err.Error()})
			return
		}
		if _, ok := normalizeAdminPoolSite(body.Site); strings.TrimSpace(body.Site) != "" && !ok {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "site 必须是 domestic 或 global"})
			return
		}
		var result billing.CheckinBatchResult
		if strings.TrimSpace(body.AccountID) != "" {
			var err error
			result, err = billing.RunAccountCheckin(r.Context(), s.Svc.Provider, store, s.Svc.Config(), body.AccountID)
			if err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, billing.ErrCheckinAccountNotFound) {
					code = http.StatusNotFound
				}
				httputil.WriteJSON(w, code, map[string]any{"ok": false, "error": sanitizeClientError(err)})
				return
			}
		} else {
			poolSite := config.NormalizeSite(strutil.First(body.Site, s.Svc.ActivePoolSite()))
			result = billing.RunPoolCheckin(r.Context(), s.Svc.Provider, store, s.Svc.Config(), poolSite)
		}
		// 手动签到也写结果日志：否则用户点完「每日签到」后徽章仍显示「未签到」，
		// 前端看不出这一轮到底成没成。
		s.recordCheckinBatch(result)
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	// 跨区模型路由：列表（附当前可用模型，供前端下拉选择）。
	case path == "/direct-admin/api/model-routes" && r.Method == http.MethodGet:
		if !httputil.AdminSideEffectAllowedFor(r, s.Svc.Config().PublicBaseURL) {
			httputil.WriteJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "cross-origin admin mutation blocked"})
			return
		}
		store, err := s.ModelRoutes.Read()
		if err != nil {
			s.writeInternalError(w, "model-routes read", err)
			return
		}
		// 附带两站模型编目（缓存优先，不强制刷新）：两站并发、每站只取一次，
		// catalog 与 freeModels 复用同一份结果，避免冷调用串行 4 次编目拉取。
		type siteModelCatalog struct {
			names []string
			free  []string
		}
		bySite := make(map[string]siteModelCatalog, 2)
		var catalogMu sync.Mutex
		var wg sync.WaitGroup
		for _, site := range []string{"domestic", "global"} {
			site := site
			wg.Add(1)
			go func() {
				defer wg.Done()
				listed, err := s.Svc.ListModelsForSite(r.Context(), site, false)
				if err != nil {
					return
				}
				names := make([]string, 0, len(listed.Models))
				for _, m := range listed.Models {
					names = append(names, m.ModelID)
				}
				catalogMu.Lock()
				bySite[site] = siteModelCatalog{names: names, free: modelspkg.FreeModelIDs(listed.Models)}
				catalogMu.Unlock()
			}()
		}
		wg.Wait()
		catalog := map[string][]string{}
		freeModels := map[string][]string{}
		for _, site := range []string{"domestic", "global"} {
			if entry, ok := bySite[site]; ok {
				catalog[site] = entry.names
				freeModels[site] = entry.free
			}
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok": true, "rules": store.Rules, "path": s.ModelRoutes.Path(),
			"catalog": catalog, "titleRoute": store.TitleRoute, "freeModels": freeModels,
		})
		return
	case path == "/direct-admin/api/model-routes" && r.Method == http.MethodPost:
		// rules / titleRoute 都是「给了才改」：漏传一个字段不能把另一块清空。
		// 用 RawMessage 区分「没给」与「显式 null」—— null 表示清空。
		var body struct {
			Rules      json.RawMessage `json:"rules"`
			TitleRoute json.RawMessage `json:"titleRoute"`
		}
		if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if len(body.Rules) == 0 && len(body.TitleRoute) == 0 {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "至少要给 rules 或 titleRoute（null 表示清空）",
			})
			return
		}
		s.modelRoutesMu.Lock()
		defer s.modelRoutesMu.Unlock()
		before, err := s.ModelRoutes.Read()
		if err != nil {
			// 读不到现有表就不能合并写入：把损坏/不可读的文件当空表覆盖，
			// 会静默清空整张路由表。
			s.writeInternalError(w, "model-routes read before write", err)
			return
		}
		next := before
		if len(body.Rules) > 0 {
			if string(body.Rules) == "null" {
				next.Rules = nil
			} else if err := json.Unmarshal(body.Rules, &next.Rules); err != nil {
				httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "rules 解析失败：" + err.Error()})
				return
			}
		}
		if len(body.TitleRoute) > 0 {
			if string(body.TitleRoute) == "null" {
				next.TitleRoute = nil
			} else {
				var tr modelroute.TitleRoute
				if err := json.Unmarshal(body.TitleRoute, &tr); err != nil {
					httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "titleRoute 解析失败：" + err.Error()})
					return
				}
				next.TitleRoute = &tr
			}
		}
		if err := s.ModelRoutes.Write(next); err != nil {
			if strings.HasPrefix(err.Error(), "modelroute:") {
				httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			} else {
				s.writeInternalError(w, "model-routes write", err)
			}
			return
		}
		// 路由表能改「请求打到哪个区、哪个模型」，属于高危配置：
		// 每次写入都留一条 WARN 级审计（默认日志级别下也会落盘），
		// 记下条数变化和每条规则的完整内容，事后可追溯。
		s.Svc.Log.Warn("model routes updated",
			"before", len(before.Rules), "after", len(next.Rules),
			"remote", r.RemoteAddr,
			"rules", modelroute.AuditLine(next.Rules))
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	// 签到结果查询：返回 48h 内的明细，供管理台渲染徽章与「48 小时 N/2」。
	case path == "/direct-admin/api/checkin-log" && r.Method == http.MethodGet:
		entries, err := s.Checkin.Log().Read()
		if err != nil {
			s.writeInternalError(w, "checkin-log read", err)
			return
		}
		masked := make([]checkin.Entry, len(entries))
		for i, entry := range entries {
			entry.Egress = egress.Mask(entry.Egress)
			masked[i] = entry
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "entries": masked})
		return
	// 每账号自动签到：总开关写 .env，规则写 proxy-checkin.json，保存后立即生效。
	case path == "/direct-admin/api/checkin-config" && r.Method == http.MethodGet:
		if !httputil.AdminSideEffectAllowedFor(r, s.Svc.Config().PublicBaseURL) {
			httputil.WriteJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "cross-origin admin mutation blocked"})
			return
		}
		if err := s.syncDomesticCheckinRules(); err != nil && s.Svc != nil && s.Svc.Log != nil {
			s.Svc.Log.Warn("checkin: 同步国内账号规则失败", "error", err)
		}
		store, err := s.Checkin.Rules()
		if err != nil {
			s.writeInternalError(w, "checkin-config read", err)
			return
		}
		cfg := s.Svc.Config()
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok": true, "auto": s.Checkin.Auto(), "rules": store.Rules, "path": s.Checkin.Path(),
			"allowDirectFallback": cfg.CheckinAllowDirectFallback,
			"checkinRetryMin":     int(cfg.CheckinRetryInterval / time.Minute),
			"checkinRetryMax":     cfg.CheckinRetryMax,
			"growthRedeem":        s.Checkin.GrowthRedeem(),
			"growthActivity":      s.Checkin.GrowthActivity(),
		})
		return
	case path == "/direct-admin/api/checkin-config" && r.Method == http.MethodPost:
		s.handleCheckinConfigUpdate(w, r)
		return
	// system 提示词面板：模式热切换 / 实时事件流 / 按天历史回溯。
	// 三个都是只读观测 + 一个模式开关，不碰账号与请求路径。
	case path == "/direct-admin/api/system-prompt" && r.Method == http.MethodGet:
		// 指标口径优先用「今天落盘」的全量统计（重启不清零）；
		// 落盘不可用时才退回进程内近 24h，并用 statsScope 明确告诉前端当前口径。
		stats, scope := s.systemPromptOverviewStats()
		cfg := s.Svc.Config()
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"mode":           config.NormalizeSystemPromptMode(cfg.SystemPromptMode),
			"strip":          !cfg.SystemStripDisabled,
			"stripAssistant": !cfg.SystemStripAssistantDisabled,
			"echoUser":       cfg.SystemEchoUser,
			"stats":          stats,
			"statsScope":     scope,
			"recent":         s.Svc.SystemPromptJournal.Recent(systemPromptRealtimeLimit),
			"dates":          s.Svc.SystemPromptStore.Dates(),
		})
		return
	case path == "/direct-admin/api/system-prompt/events" && r.Method == http.MethodGet:
		s.handleSystemPromptEvents(w, r)
		return
	case path == "/direct-admin/api/system-prompt" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		s.handleSystemPromptMode(w, r)
		return
	// 积分下限：独立端点，配独立的保存按钮。
	// 单独拆出来的原因：这是选号门槛，改错会让整池号瞬间不可用，
	// 放在签到表单里跟「保存签到」混在一起容易被误改、又不知道该不该点保存。
	// 静默失效体检：只读，无写接口。
	// 返回三类东西：命中的断言（附带 why 供 tooltip）、按断言聚合的计数、
	// 以及「这份数据从什么时候开始」—— 没有覆盖说明的仪表盘会被误读成「没发生」。
	case path == "/direct-admin/api/invariants" && r.Method == http.MethodGet:
		s.handleInvariants(w, r)
		return
	// 分词器指纹基线：属于 State（跨请求累积），不是 finding，
	// 所以单独一个只读端点。
	case path == "/direct-admin/api/tok-baselines" && r.Method == http.MethodGet:
		s.handleTokBaselines(w, r)
		return
	case path == "/direct-admin/api/tok-fingerprint" && r.Method == http.MethodPost:
		s.handleTokFingerprintToggle(w, r)
		return
	// 词表身份鉴定：手动触发（成本约 0.02 credit/模型），不做定时。
	case path == "/direct-admin/api/tok-identity-check" && r.Method == http.MethodPost:
		s.handleTokIdentityCheck(w, r)
		return
	// system 预览：纯本地函数，零网络、零成本。
	case path == "/direct-admin/api/system-dryrun" && r.Method == http.MethodPost:
		s.handleSystemDryRun(w, r)
		return
	case path == "/direct-admin/api/quota-floor" && r.Method == http.MethodGet:
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok": true, "quotaFloor": s.Svc.Config().QuotaFloorCredits,
		})
		return
	case path == "/direct-admin/api/quota-floor" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body struct {
			QuotaFloor *float64 `json:"quotaFloor"`
		}
		if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if body.QuotaFloor == nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 quotaFloor"})
			return
		}
		if *body.QuotaFloor < 0 {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "积分下限不能是负数"})
			return
		}
		cfg, err := s.setQuotaFloor(*body.QuotaFloor)
		if err != nil {
			s.writeInternalError(w, "quota-floor save", err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok": true, "quotaFloor": cfg.QuotaFloorCredits,
		})
		return
	// Batch chat test for enabled accounts. Same-level path as checkin so it is not
	// swallowed by /accounts/{id}. Optional body: {"site":"...","model":"..."}.
	case path == "/direct-admin/api/codebuddy/test" && r.Method == http.MethodPost:
		var body struct {
			Site  string `json:"site"`
			Model string `json:"model"`
		}
		if err := s.readOptionalAdminJSON(r, &body); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON：" + err.Error()})
			return
		}
		if _, ok := normalizeAdminPoolSite(body.Site); strings.TrimSpace(body.Site) != "" && !ok {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "site 必须是 domestic 或 global"})
			return
		}
		poolSite := config.NormalizeSite(strutil.First(body.Site, s.Svc.ActivePoolSite()))
		model, err := s.Svc.ResolveChatTestModel(r.Context(), poolSite, body.Model)
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		result := s.Svc.RunPoolChatTest(r.Context(), poolSite, model, gateway.RunPoolChatTestOptions{})
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	case path == "/direct-admin/api/codebuddy/proxies" && r.Method == http.MethodGet:
		s.handleProxiesList(w, r)
		return
	case path == "/direct-admin/api/codebuddy/proxies/check" && r.Method == http.MethodPost:
		s.handleProxyCheck(w, r)
		return
	case path == "/direct-admin/api/codebuddy/proxies/candidates" && (r.Method == http.MethodPost || r.Method == http.MethodDelete):
		s.handleProxyCandidate(w, r)
		return
	case path == "/direct-admin/api/codebuddy/proxies/balance" && r.Method == http.MethodPost:
		s.handleProxyBalance(w, r)
		return
	}

	if strings.HasPrefix(path, "/direct-admin/api/codebuddy/accounts/") {
		s.handleAccountAction(w, r, path)
		return
	}
	httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "unknown admin api"})
}

// handleAccountsImport 解析并写入账号池。
//
// body: {"text":"<原始 JSON 文本>","site":"domestic|global","label":"可选前缀"}
// 返回逐条结果，便于前端展示「新增 / 更新 / 失败」。
func (s *Server) handleAccountsImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text  string `json:"text"`
		Site  string `json:"site"`
		Label string `json:"label"`
	}
	if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "text 不能为空"})
		return
	}

	parsed, err := accountimport.Parse([]byte(body.Text), accountimport.Options{
		Site:    config.OptionalSite(body.Site),
		Label:   body.Label,
		Product: s.Svc.ActiveProduct(),
	})
	if err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	store, err := s.Svc.Pool.Read()
	if err != nil {
		s.writeAccountError(w, "codebuddy accounts import pool read", err)
		return
	}
	known := map[string]accounts.Account{}
	remember := func(item accounts.Account) {
		known[item.ID] = item
		if item.CredentialHash != "" {
			known["h:"+item.CredentialHash] = item
		}
		if item.AuthStatus.UserID != "" {
			known["u:"+item.AuthStatus.UserID+"|"+config.NormalizeSite(item.Site)] = item
		}
	}
	for _, item := range store.Accounts {
		remember(item)
	}

	type importResult struct {
		Index  int    `json:"index"`
		ID     string `json:"id,omitempty"`
		Label  string `json:"label,omitempty"`
		Site   string `json:"site,omitempty"`
		Status string `json:"status"` // added | updated | failed
		Error  string `json:"error,omitempty"`
	}
	results := make([]importResult, 0, len(parsed))
	added, updated, failed := 0, 0, 0
	// 整批导入放进一个批量事务：逐条校验/去重/合并语义不变，但内存只提交一次、
	// 磁盘只落盘一次，避免 N 条账号触发 N 次整库序列化与原子写。
	latest, err := s.Svc.Pool.EditAccounts(func(batch *accounts.AccountBatch) error {
		for _, candidate := range parsed {
			if candidate.Err != nil {
				failed++
				results = append(results, importResult{Index: candidate.Index, Status: "failed", Error: candidate.Err.Error()})
				continue
			}
			existing := known[candidate.ID]
			if existing.ID == "" && candidate.CredentialHash != "" {
				existing = known["h:"+candidate.CredentialHash]
			}
			if existing.ID == "" && candidate.AuthStatus.UserID != "" {
				existing = known["u:"+candidate.AuthStatus.UserID+"|"+config.NormalizeSite(candidate.Site)]
			}
			existed := existing.ID != ""
			var saved accounts.Account
			var upsertErr error
			if existed {
				saved, upsertErr = batch.UpdateAccount(existing.ID, candidate.Merge)
			} else {
				saved, upsertErr = batch.Upsert(candidate.Account)
			}
			if upsertErr != nil {
				failed++
				results = append(results, importResult{Index: candidate.Index, Status: "failed", Error: upsertErr.Error()})
				continue
			}
			status := "added"
			if existed {
				status = "updated"
				updated++
			} else {
				added++
			}
			remember(saved)
			results = append(results, importResult{
				Index:  candidate.Index,
				ID:     saved.ID,
				Label:  saved.Label,
				Site:   config.NormalizeSite(saved.Site),
				Status: status,
			})
		}
		return nil
	})
	if err != nil {
		s.writeAccountError(w, "codebuddy accounts import commit", err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":       failed == 0,
		"added":    added,
		"updated":  updated,
		"failed":   failed,
		"results":  results,
		"accounts": s.summarizeStore(latest, s.Svc.Pool.Path()),
	})
}

func (s *Server) handleAccountAction(w http.ResponseWriter, r *http.Request, path string) {
	rest := strings.TrimPrefix(path, "/direct-admin/api/codebuddy/accounts/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing account id"})
		return
	}
	id := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}
	switch {
	case r.Method == http.MethodDelete && action == "":
		store, err := s.Svc.Pool.Delete(id)
		if err != nil {
			s.writeAccountError(w, "codebuddy account delete", err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, s.summarizeStore(store, s.Svc.Pool.Path()))
		return
	case r.Method == http.MethodPost && (action == "enable" || action == "disable"):
		account, store, err := s.Svc.Pool.SetEnabled(id, action == "enable")
		if err != nil {
			s.writeAccountError(w, "codebuddy account set-enabled", err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"account":  accounts.SummarizeAccount(account),
			"accounts": s.summarizeStore(store, s.Svc.Pool.Path()),
		})
		return
	case r.Method == http.MethodPost && action == "proxy":
		var body struct {
			Proxy       string `json:"proxy"`
			CandidateID string `json:"candidateId"`
			Clear       bool   `json:"clear"`
		}
		if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		proxyURL := ""
		if !body.Clear {
			resolved, err := s.resolveProxyRef(body.Proxy, body.CandidateID)
			if err != nil {
				httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			proxyURL = resolved
		}
		account, store, err := s.Svc.Pool.SetProxy(id, proxyURL)
		if err != nil {
			status, message := accountErrorClassification(err)
			if status == http.StatusInternalServerError && strings.HasPrefix(err.Error(), "egress:") {
				status, message = http.StatusBadRequest, sanitizeClientError(err)
			} else if status == http.StatusInternalServerError {
				s.logInternalError("codebuddy account set-proxy", err)
			}
			httputil.WriteJSON(w, status, map[string]any{"ok": false, "error": message})
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"account":  accounts.SummarizeAccount(account),
			"accounts": s.summarizeStore(store, s.Svc.Pool.Path()),
		})
		return
	case r.Method == http.MethodGet && action == "usage":
		if !httputil.AdminSideEffectAllowedFor(r, s.Svc.Config().PublicBaseURL) {
			httputil.WriteJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "cross-origin admin mutation blocked"})
			return
		}
		store, err := s.Svc.Pool.Read()
		if err != nil {
			s.writeAccountError(w, "codebuddy account usage pool read", err)
			return
		}
		var selected accounts.Account
		found := false
		for _, item := range store.Accounts {
			if item.ID == id {
				selected = item
				found = true
				break
			}
		}
		if !found {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
			return
		}
		if !accounts.HasCredentials(selected) {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "account has no credentials"})
			return
		}
		baseline := s.Svc.Pool.QuotaBaseline(selected.ID)
		usage, err := billing.FetchAccountUsage(r.Context(), s.Svc.Provider, selected, s.Svc.Config())
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		quotaState := billing.QuotaStateFromUsage(usage, time.Now())
		if updated, applyErr := s.Svc.Pool.ApplyQuotaProbe(selected.ID, baseline, quotaState.Remaining, quotaState.Unlimited, quotaState.ResetAt, quotaState.CheckedAt); applyErr == nil {
			selected = updated
		}
		payload := map[string]any{
			"ok":               usage.OK,
			"enterprise":       usage.Enterprise,
			"provider":         usage.Provider,
			"accountId":        usage.AccountID,
			"site":             usage.Site,
			"endpoint":         usage.Endpoint,
			"officialUsageUrl": usage.OfficialUsageURL,
			"note":             usage.Note,
			"credits":          usage.Credits,
			"notify":           usage.Notify,
			"quota":            quotaState,
			"account":          accounts.SummarizeAccount(selected),
		}
		httputil.WriteJSON(w, http.StatusOK, payload)
		return
	case r.Method == http.MethodPost && action == "refresh-token":
		store, err := s.Svc.Pool.Read()
		if err != nil {
			s.writeAccountError(w, "codebuddy account refresh-token pool read", err)
			return
		}
		var selected accounts.Account
		found := false
		for _, item := range store.Accounts {
			if item.ID == id {
				selected = item
				found = true
				break
			}
		}
		if !found {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
			return
		}
		token, err := s.Svc.OAuth.Refresh(r.Context(), oauth.RefreshOptions{
			Site:         strutil.First(selected.Site, s.Svc.Config().Site),
			BaseURL:      strutil.First(selected.BaseURL, s.Svc.Config().BaseURL),
			AccessToken:  selected.BearerToken,
			RefreshToken: selected.RefreshToken,
			HTTPClient:   s.Svc.RefreshHTTPFor(selected),
		})
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		saved, store, err := s.Svc.SaveRefreshedToken(selected, token)
		if err != nil {
			s.writeAccountError(w, "codebuddy account refresh-token persist", err)
			return
		}
		verified, verifyStore, verifyErr := s.Svc.VerifyRefreshedIdentity(r.Context(), saved)
		if verifyErr != nil {
			s.Svc.Log.Warn("codebuddy identity verification failed after admin refresh", "accountId", saved.ID, "error", verifyErr.Error())
		}
		if verified.ID != "" {
			saved = verified
		}
		if len(verifyStore.Accounts) > 0 {
			store = verifyStore
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"account":  accounts.SummarizeAccount(saved),
			"accounts": s.summarizeStore(store, s.Svc.Pool.Path()),
		})
		return
	case r.Method == http.MethodGet && action == "profile" && len(parts) == 2:
		s.handleAccountProfileGet(w, r, id)
		return
	case r.Method == http.MethodPost && action == "profile" && len(parts) == 3 && parts[2] == "refresh":
		s.handleAccountProfileRefresh(w, r, id)
		return
	case r.Method == http.MethodPost && action == "test":
		store, err := s.Svc.Pool.Read()
		if err != nil {
			s.writeAccountError(w, "codebuddy account test pool read", err)
			return
		}
		var selected accounts.Account
		found := false
		for _, item := range store.Accounts {
			if item.ID == id {
				selected = item
				found = true
				break
			}
		}
		if !found {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
			return
		}
		if !accounts.HasCredentials(selected) {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "account has no credentials"})
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		if err := s.readOptionalAdminJSON(r, &body); err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是合法 JSON：" + err.Error()})
			return
		}
		site := config.NormalizeSite(strutil.First(selected.Site, s.Svc.ActivePoolSite()))
		model, err := s.Svc.ResolveChatTestModel(r.Context(), site, body.Model)
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": sanitizeClientError(err)})
			return
		}
		result := s.Svc.TestAccountChat(r.Context(), selected, model)
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	default:
		httputil.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "unknown account action"})
	}
}

// safeOAuthCookieToken 限制进 Cookie 的 token 字符集，防止 ;/CRLF 注入额外
// Cookie 属性；同时避免在鉴权前就把它写入响应头。
func safeOAuthCookieToken(token string) bool {
	if token == "" || len(token) > 256 {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			continue
		}
		return false
	}
	return true
}

func (s *Server) handleOAuthLaunch(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	// 在 service 锁内鉴权；禁止对共享 *OAuthSession 产生竞态。
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	if !safeOAuthCookieToken(token) || !s.Svc.OAuthLaunchAuthorized(id, token) {
		httputil.WriteHTML(w, http.StatusForbidden, admin.LaunchPage("登录入口已失效或参数不正确，请回到管理台重新生成 CodeBuddy 登录入口。", false))
		return
	}
	setCookie := fmt.Sprintf("cursor_codebuddy_oauth=%s; Path=/; Max-Age=900; HttpOnly; SameSite=Lax", token)
	session := s.Svc.CurrentOAuth()
	if session.URL != "" && session.Status == "waiting" {
		w.Header().Set("Set-Cookie", setCookie)
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, session.URL, http.StatusFound)
		return
	}
	w.Header().Set("Set-Cookie", setCookie)
	httputil.WriteHTML(w, http.StatusConflict, admin.LaunchPage(strutil.First(session.Error, "请回到管理台重新发起 CodeBuddy OAuth 登录。"), false))
}

func (s *Server) handleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	publicOrigin := httputil.PublicOrigin(r, s.Svc.Config().PublicBaseURL)
	// 鉴权 + 轮询必须是同一临界区：否则旧回调可能通过鉴权后，新 start
	// 重置会话，随后 PollOAuth 把新会话误标为 success/failed。
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	if !safeOAuthCookieToken(token) || !s.Svc.OAuthLaunchAuthorized(id, token) {
		httputil.WriteHTML(w, http.StatusForbidden, admin.LaunchPage("登录回调无效，请回到管理台重试。", false))
		return
	}
	w.Header().Set("Set-Cookie", fmt.Sprintf("cursor_codebuddy_oauth=%s; Path=/; Max-Age=900; HttpOnly; SameSite=Lax", token))
	payload, err := s.Svc.PollOAuth(r.Context(), publicOrigin)
	if err != nil {
		httputil.WriteHTML(w, http.StatusBadGateway, admin.LaunchPage("CodeBuddy 登录回调失败："+sanitizeClientError(err), false))
		return
	}
	ok, _ := payload["ok"].(bool)
	// poll 后重新读取值快照。
	liveAfter := s.Svc.CurrentOAuth()
	msg := "CodeBuddy 登录已确认，账号已导入账号池。"
	if !ok {
		msg = strutil.First(liveAfter.Error, "CodeBuddy 登录尚未完成。")
	}
	status := http.StatusOK
	if !ok {
		status = http.StatusConflict
	}
	httputil.WriteHTML(w, status, admin.LaunchPage(msg, ok))
}

func (s *Server) clientConfigPayload(publicOrigin string) map[string]any {
	cfg := s.Svc.Config()
	apiBase := strings.TrimRight(publicOrigin, "/") + "/v1"
	key := strings.TrimSpace(cfg.APIKey)
	bound := make([]map[string]any, 0, len(cfg.APIKeys))
	for _, binding := range cfg.APIKeys {
		bound = append(bound, map[string]any{
			"site":       binding.Site,
			"accountId":  binding.AccountID,
			"preview":    strutil.MaskSecret(binding.Key, 6),
			"configured": true,
			"key":        binding.Key,
		})
	}
	return map[string]any{
		"ok":                 true,
		"baseUrl":            apiBase,
		"apiBase":            apiBase,
		"apiBasePath":        "/v1",
		"chatCompletionsUrl": apiBase + "/chat/completions",
		"responsesUrl":       apiBase + "/responses",
		"recommendedModel":   "auto",
		"requireApiKey":      cfg.RequireAPIKey,
		"apiKeyConfigured":   key != "",
		"apiKeyPreview":      strutil.MaskSecret(key, 6),
		"apiKey":             key,
		"apiKeys":            bound,
		"transport":          cfg.Transport,
		"site":               s.Svc.ActivePoolSite(),
		"poolSite":           s.Svc.ActivePoolSite(),
		"product":            s.Svc.ActiveProduct(),
		"poolProduct":        s.Svc.ActiveProduct(),
	}
}

func (s *Server) persistBoundAPIKeys(keys []config.APIKeyBinding) (string, error) {
	envPath := config.ResolveEnvFilePath()
	if err := config.UpsertEnvFile(envPath, map[string]string{
		"CODEBUDDY_PROXY_API_KEYS": config.FormatAPIKeys(keys),
	}); err != nil {
		return envPath, err
	}
	s.Svc.SetAPIKeys(keys)
	return envPath, nil
}

// GenerateProxyAPIKey 生成网关 API Key（cbp_... 前缀）。
func GenerateProxyAPIKey() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "cbp_" + hex.EncodeToString(buf), nil
}

func estimatePromptChars(messages []map[string]any) int {
	total := 0
	for _, message := range messages {
		switch v := message["content"].(type) {
		case string:
			total += len(v)
		default:
			raw, _ := json.Marshal(v)
			total += len(raw)
		}
	}
	return total
}

type streamOptions struct {
	IncludeUsage *bool `json:"include_usage"`
}

// resolveIncludeUsage 决定是否推送空 choices 的 usage 收尾 chunk。
// 缺省 true（保留历史代理行为，下游常依赖该分片做统计）；显式 false 时跳过。
func resolveIncludeUsage(opts *streamOptions) bool {
	if opts == nil || opts.IncludeUsage == nil {
		return true
	}
	return *opts.IncludeUsage
}

func (s *Server) writeChatError(w http.ResponseWriter, status int, err error) {
	typ, code := openai.ClassifyUpstream(err)
	cause := openai.ClassifyCause(err)
	retryAfter := openai.RetryAfter(err)
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	if isAccountStoreFailure(err) {
		status = http.StatusServiceUnavailable
	}
	httputil.WriteJSON(w, status, openai.NewErrorDetail(sanitizeClientError(err), typ, code, cause, retryAfter))
}

// sanitizeClientError bounds and redacts upstream error text before it is
// echoed to clients, written to the journal or stored as LastError.
func sanitizeClientError(err error) string {
	if err == nil {
		return ""
	}
	if isAccountStoreFailure(err) {
		// Store/pool failures embed absolute paths, sidecar filenames and
		// internal details; never echo them to clients or journals.
		_, message := accountErrorClassification(err)
		return message
	}
	return redactInternalErrorDetails(provider.SanitizeErrorText(err.Error(), provider.MaxErrorBytes))
}

var (
	// localFilePathRe matches absolute filesystem paths under common roots so
	// I/O errors never expose the host layout to clients or journals.
	localFilePathRe = regexp.MustCompile(`(?:[A-Za-z]:)?(?:/|\\\\)(?:home|tmp|var|etc|root|Users|private|mnt|opt|srv|run|proc|sys|dev)(?:/|\\\\)[^\s"'<>()\[\]{}]+`)
	// accountStoreFileRe matches relative store/sidecar filenames that may be
	// embedded in classification or backup messages.
	accountStoreFileRe = regexp.MustCompile(`\baccounts\.json(?:\.[A-Za-z0-9._-]+)?`)
)

func redactInternalErrorDetails(text string) string {
	if text == "" {
		return text
	}
	text = localFilePathRe.ReplaceAllString(text, "[redacted-path]")
	text = accountStoreFileRe.ReplaceAllString(text, "[redacted-store-file]")
	return text
}

// isAccountStoreFailure reports whether err is an account-pool/store failure
// whose raw text must not be returned to callers (paths, sidecar names,
// internal details).
func isAccountStoreFailure(err error) bool {
	return errors.Is(err, accounts.ErrPoolClosed) ||
		errors.Is(err, accounts.ErrStoreCorrupt) ||
		errors.Is(err, accounts.ErrIdentityGuardDegraded)
}

// accountErrorClassification maps account-pool/store errors to a client-safe
// HTTP status and message. The returned message is deliberately fixed and
// never derived from err.Error(): readDisk failures include absolute paths
// and backup/sidecar filenames. Unknown errors fall back to a generic 500 so
// callers can log the original server-side.
func accountErrorClassification(err error) (int, string) {
	switch {
	case err == nil:
		return http.StatusOK, ""
	case errors.Is(err, accounts.ErrAccountNotFound):
		return http.StatusNotFound, "account not found"
	case errors.Is(err, accounts.ErrNoCredentials):
		return http.StatusBadRequest, "account has no credentials"
	case errors.Is(err, accounts.ErrAccountDisabled):
		return http.StatusConflict, "account is disabled"
	case errors.Is(err, accounts.ErrAccountCoolingDown):
		return http.StatusConflict, "account is cooling down"
	case errors.Is(err, accounts.ErrQuotaBelowFloor):
		return http.StatusConflict, "account is below the quota floor"
	case errors.Is(err, accounts.ErrProfileStale):
		return http.StatusConflict, "cached profile is newer than the snapshot"
	case errors.Is(err, accounts.ErrProfileIdentityMismatch):
		return http.StatusConflict, "account identity does not match the profile"
	case errors.Is(err, accounts.ErrPoolClosed):
		return http.StatusServiceUnavailable, "account pool is unavailable"
	case errors.Is(err, accounts.ErrStoreCorrupt):
		return http.StatusServiceUnavailable, "account store is unavailable"
	case errors.Is(err, accounts.ErrIdentityGuardDegraded):
		return http.StatusServiceUnavailable, "account pool is temporarily unavailable"
	case errors.Is(err, accounts.ErrNoAccounts):
		return http.StatusServiceUnavailable, "no enabled accounts with credentials are available"
	default:
		return http.StatusInternalServerError, "internal server error"
	}
}

// logInternalError records an internal failure server-side without echoing
// the raw error text to the client.
func (s *Server) logInternalError(context string, err error) {
	if err == nil || s == nil || s.Svc == nil || s.Svc.Log == nil {
		return
	}
	s.Svc.Log.Warn(context, "error", sanitizeClientError(err))
}

// writeAccountError writes {"ok":false,"error":...} for account-pool/store
// failures using the safe status/message classification.
func (s *Server) writeAccountError(w http.ResponseWriter, context string, err error) {
	status, message := accountErrorClassification(err)
	if status == http.StatusInternalServerError {
		s.logInternalError(context, err)
	}
	httputil.WriteJSON(w, status, map[string]any{"ok": false, "error": message})
}

// writeInternalError returns a fixed generic 500 body and logs the original
// error server-side so local paths/sidecar filenames never reach clients.
func (s *Server) writeInternalError(w http.ResponseWriter, context string, err error) {
	s.logInternalError(context, err)
	httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "internal server error"})
}

func mustJSON(value map[string]any) string {
	if value == nil {
		return "{}"
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func queryTruthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// summarizeStore 是 accounts.SummarizeStore 的包装，额外注入签到状态。
// 已经由网关构造的账号摘要可直接调用 injectCheckinSummary。
func (s *Server) summarizeStore(store accounts.Store, path string) accounts.StoreSummary {
	payload := accounts.SummarizeStore(store, path)
	s.injectCheckinSummary(&payload)
	return payload
}

// injectCheckinSummary 把签到状态注入账号摘要。
//
// 单独一个方法而不是塞进 accounts.SummarizeStore：accounts 包不该依赖 checkin 包，
// 且签到日志读失败时不能让整个账号列表 500（面板还要用它排障）。
func (s *Server) injectCheckinSummary(payload *accounts.StoreSummary) {
	if payload == nil || s.Checkin == nil {
		return
	}
	// 账号新增/导入后状态接口会立刻走到这里：顺手把国内账号自动加入自动签到规则并落盘，
	// 这样用户加入账号后无需再去签到页手动勾选保存。
	if err := s.syncDomesticCheckinRules(); err != nil && s.Svc != nil && s.Svc.Log != nil {
		s.Svc.Log.Warn("checkin: 同步国内账号规则失败", "error", err)
	}
	logStore := s.Checkin.Log()
	if logStore == nil {
		return
	}
	now := time.Now()
	day := now.In(checkinTimezone()).Format("2006-01-02")
	entries, _ := logStore.Read()
	summary := buildCheckinLogSummary(entries, now, day)
	for i := range payload.Accounts {
		item := &payload.Accounts[i]
		item.CheckinCount48h = summary.count48[item.ID]
		if next, ok := s.Checkin.NextRun(item.ID, now); ok {
			item.CheckinNextAt = next.UnixMilli()
		}
		entry, found := summary.today[item.ID]
		if !found {
			item.CheckinToday = "none"
			continue
		}
		switch {
		case entry.OK && entry.Already:
			item.CheckinToday = "already"
		case entry.OK:
			item.CheckinToday = "done"
		default:
			item.CheckinToday = "failed"
			item.CheckinLastErr = entry.Message
		}
	}
}

// checkinTimezone 与 checkin 包保持同一时区口径（UTC+8 固定偏移，
// 不依赖进程本地时区——容器默认是 UTC）。
func checkinTimezone() *time.Location { return time.FixedZone("UTC+8", 8*60*60) }

// saveBehaviorSwitches 持久化签到降级与故障转移开关。
//
// 每个开关都是 *bool：nil 表示请求没带这个字段（老前端），此时不动它。
// 值真正变化时才写 .env 并更新内存配置，避免每次保存都重写文件。
func (s *Server) saveBehaviorSwitches(allowDirectFallback *bool, retryMin, retryMax *int) error {
	s.envMu.Lock()
	defer s.envMu.Unlock()
	return s.saveBehaviorSwitchesLocked(allowDirectFallback, retryMin, retryMax)
}

// saveBehaviorSwitchesLocked 要求调用方已持有 s.envMu。
func (s *Server) saveBehaviorSwitchesLocked(allowDirectFallback *bool, retryMin, retryMax *int) error {
	type binding struct {
		envKey  string
		value   *bool
		current func(config.Config) bool
	}
	cfg := s.Svc.Config()
	bindings := []binding{
		{
			envKey:  "CODEBUDDY_PROXY_CHECKIN_ALLOW_DIRECT_FALLBACK",
			value:   allowDirectFallback,
			current: func(c config.Config) bool { return c.CheckinAllowDirectFallback },
		},
	}

	values := make(map[string]string, len(bindings))
	for _, b := range bindings {
		if b.value == nil || *b.value == b.current(cfg) {
			continue
		}
		values[b.envKey] = strconv.FormatBool(*b.value)
	}
	// 重试参数：分钟 → 毫秒存 env，与其它 CODEBUDDY_PROXY_*_MS 保持一致。
	retryChanged := false
	if retryMin != nil && *retryMin >= 0 {
		values["CODEBUDDY_PROXY_CHECKIN_RETRY_INTERVAL_MS"] = strconv.Itoa(*retryMin * 60 * 1000)
		retryChanged = true
	}
	if retryMax != nil && *retryMax >= 0 {
		values["CODEBUDDY_PROXY_CHECKIN_RETRY_MAX"] = strconv.Itoa(*retryMax)
		retryChanged = true
	}
	if len(values) == 0 {
		return nil
	}
	envPath := config.ResolveEnvFilePath()
	if err := config.UpsertEnvFile(envPath, values); err != nil {
		return fmt.Errorf("persist behavior switches: %w", err)
	}
	// 内存里先算出「应用后的完整开关集合」，再一次性写回，避免多次 CAS。
	next := gateway.BehaviorSwitches{
		CheckinAllowDirectFallback: cfg.CheckinAllowDirectFallback,
		QuotaFloorCredits:          cfg.QuotaFloorCredits,
		CheckinRetryInterval:       cfg.CheckinRetryInterval,
		CheckinRetryMax:            cfg.CheckinRetryMax,
	}
	if retryMin != nil && *retryMin >= 0 {
		next.CheckinRetryInterval = time.Duration(*retryMin) * time.Minute
	}
	if retryMax != nil && *retryMax >= 0 {
		next.CheckinRetryMax = *retryMax
	}
	for _, b := range bindings {
		if b.value == nil {
			continue
		}
		switch b.envKey {
		case "CODEBUDDY_PROXY_CHECKIN_ALLOW_DIRECT_FALLBACK":
			next.CheckinAllowDirectFallback = *b.value
		}
	}
	s.Svc.SetBehaviorSwitches(next)
	for _, b := range bindings {
		if b.value == nil {
			continue
		}
		_ = os.Setenv(b.envKey, strconv.FormatBool(*b.value))
	}
	if retryChanged {
		_ = os.Setenv("CODEBUDDY_PROXY_CHECKIN_RETRY_INTERVAL_MS", values["CODEBUDDY_PROXY_CHECKIN_RETRY_INTERVAL_MS"])
		_ = os.Setenv("CODEBUDDY_PROXY_CHECKIN_RETRY_MAX", values["CODEBUDDY_PROXY_CHECKIN_RETRY_MAX"])
	}
	return nil
}

// setQuotaFloor 保存并热应用积分下限（独立于签到表单）。
// 0 = 不启用；只有 >0 才会让余额不足的号退出选号。
func (s *Server) setQuotaFloor(floor float64) (config.Config, error) {
	if floor < 0 {
		return config.Config{}, fmt.Errorf("积分下限不能是负数")
	}
	s.envMu.Lock()
	defer s.envMu.Unlock()
	envPath := config.ResolveEnvFilePath()
	if err := config.UpsertEnvFile(envPath, map[string]string{
		"CODEBUDDY_PROXY_QUOTA_FLOOR_CREDITS": strconv.FormatFloat(floor, 'f', -1, 64),
	}); err != nil {
		return config.Config{}, fmt.Errorf("persist quota floor: %w", err)
	}
	_ = os.Setenv("CODEBUDDY_PROXY_QUOTA_FLOOR_CREDITS", strconv.FormatFloat(floor, 'f', -1, 64))
	cfg := s.Svc.Config()
	next := gateway.BehaviorSwitches{
		CheckinAllowDirectFallback: cfg.CheckinAllowDirectFallback,
		QuotaFloorCredits:          floor,
		CheckinRetryInterval:       cfg.CheckinRetryInterval,
		CheckinRetryMax:            cfg.CheckinRetryMax,
	}
	return s.Svc.SetBehaviorSwitches(next), nil
}

// systemPromptOverviewStats 返回面板指标与口径标记。
// 优先按今天落盘事件统计（与 06 历史页同源，重启不清零）；
// 落盘读取失败则退回进程内近 24h，scope 标成 "memory"。
func (s *Server) systemPromptOverviewStats() (systemprompt.Stats, string) {
	if s == nil || s.Svc == nil {
		return systemprompt.Stats{}, "memory"
	}
	date := time.Now().Format("20060102")
	if store := s.Svc.SystemPromptStore; store != nil && store.IsPersistent() {
		if stats, err := store.StatsForDate(date); err == nil {
			return stats, "date:" + date
		}
	}
	if journal := s.Svc.SystemPromptJournal; journal != nil {
		return journal.Stats24h(time.Now()), "memory"
	}
	return systemprompt.Stats{}, "memory"
}

// System Prompt 面板的常量。首屏只要 200 条就够填满一屏，
// 历史分页默认 100、上限 500（单日文件最多几千行，全量读也够快）。
const (
	systemPromptRealtimeLimit   = 200
	systemPromptDefaultPageSize = 100
	systemPromptMaxPageSize     = 500
)

// handleSystemPromptEvents 返回某一天的 system 事件分页（最新在前）。
// onlyProblems=1 时包含传输层失败（Status==0）、被拦截与降级过的请求。
func (s *Server) handleSystemPromptEvents(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	date := strings.TrimSpace(query.Get("date"))
	if date == "" {
		date = time.Now().Format("20060102")
	}
	page := 1
	if n, err := strconv.Atoi(strings.TrimSpace(query.Get("page"))); err == nil && n > 0 {
		page = n
	}
	size := systemPromptDefaultPageSize
	if n, err := strconv.Atoi(strings.TrimSpace(query.Get("size"))); err == nil && n > 0 {
		size = n
	}
	if size > systemPromptMaxPageSize {
		size = systemPromptMaxPageSize
	}
	// 先取全日再过滤：否则「只看问题」的分页总数会算错。
	all, _, err := s.Svc.SystemPromptStore.Read(date, 0, 0)
	if err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": sanitizeClientError(err)})
		return
	}
	if queryTruthy(query.Get("onlyProblems")) {
		filtered := all[:0]
		for _, e := range all {
			if e.IsProblem() {
				filtered = append(filtered, e)
			}
		}
		all = filtered
	}
	total := len(all)
	start := (page - 1) * size
	// page 无上界时 (page-1)*size 可能溢出成负数（如 page=1e17），
	// 负下标切片会 panic，让 net/http 断连并打堆栈。正向越界与溢出都钳到末尾（返回空页）。
	if start < 0 || start > total {
		start = total
	}
	end := start + size
	if end < 0 || end > total {
		end = total
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"date":    date,
		"page":    page,
		"size":    size,
		"total":   total,
		"hasMore": end < total,
		"events":  all[start:end],
	})
}

// handleSystemPromptMode 热切换 system 提示词策略并落盘。
// 非法值直接 400，不静默归一成 auto —— 否则用户拼错了还以为切换成功。
//
// 同一条路径也接受两个剥离开关（对外用**正向语义**，内部存跳过式）：
//   - strip：总开关。false 退回「先直传、被拒再折叠」（每请求多一次 400）。
//   - stripAssistant：只控制 assistant 正文这一路，system 仍照剥。
//
// 指针字段 = 「没传就不动」，这样只改模式不会把开关顺手重置。
// invariantSpecsOnce 保证「面板展示的断言清单」与「实际跑的注册表」同源，
// 且只构造一次（DefaultRegistry() 每次调用都会重新注册全部断言）。
var invariantSpecsOnce sync.Once

var invariantSpecsCache []map[string]string

func invariantSpecs() []map[string]string {
	invariantSpecsOnce.Do(func() {
		invariantSpecsCache = invariant.DefaultRegistry().Specs()
	})
	return invariantSpecsCache
}

// handleSystemDryRun 预览网关会把某段 system 变成什么。
//
// 用**当前生效的配置**（mode / strip / echo）跑 DryRun，
// 所以看到的就是线上真实行为 —— 不需要改配置、不需要发请求。
//
// 这是「即插即拔的 system 验证」：贴一段 system，立刻看到：
//   - keep / strip / fold / echo 各档的输出形态
//   - system 有没有被剥离、剥了多少
//   - 有没有触发「出站 system 为空」这类警告
func (s *Server) handleSystemDryRun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		// System 是客户端会发的那段 system（必填）。
		System string `json:"system"`
		// Messages 可选；不给时自动补一条 "hi" 的 user。
		Messages []map[string]any `json:"messages"`
		// Mode 为空时用当前生效模式；给了就按指定档位试算（不改配置）。
		Mode string `json:"mode"`
		// Strip / Echo 为空时跟随当前配置。
		Strip *bool `json:"strip"`
		Echo  *bool `json:"echo"`
		// Site 指定按哪个站点试算剥离规则（domestic / global）。
		//
		// 生产的剥离规则取「选中账号的站点」（gateway.applyStripConfig），
		// 不是全局 cfg.Site —— 混合站号池里两者可能不同。留空 = 跟随
		// 当前号池站点（旧行为）；给了非法值必须报错，不能静默归一。
		Site string `json:"site"`
	}
	if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if strings.TrimSpace(body.System) == "" && len(body.Messages) == 0 {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "至少要给 system 或 messages",
		})
		return
	}
	if raw := strings.TrimSpace(body.Mode); raw != "" && !config.IsValidSystemPromptMode(raw) {
		// 拼错的档位不能静默按 auto 试算 —— 那会让「预览」展示一个
		// 操作者以为在测、实际没测的档位。
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "mode 只能是 auto / keep / fold / strip（留空 = 跟随当前）",
		})
		return
	}
	// 站点同理：只认精确的 domestic / global，拼错必须 400。
	// NormalizeSite 会把任意垃圾（含 "garbage"）静默归成 global ——
	// 若在这里用它，操作者会在完全不知情的情况下预览国际站规则。
	requestedSite := ""
	if raw := strings.ToLower(strings.TrimSpace(body.Site)); raw != "" {
		switch raw {
		case "domestic", "global":
			requestedSite = raw
		default:
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "site 只能是 domestic / global（留空 = 跟随当前号池站点）",
			})
			return
		}
	}

	cfg := s.Svc.Config()
	// 留空 = 旧行为：跟随当前号池站点。显式指定优先，且整段预览
	// （剥离规则 / contains / 响应 site）都必须用同一个值。
	site := requestedSite
	if site == "" {
		site = config.NormalizeSite(cfg.Site)
	}

	// 组装 messages：给了 messages 就原样用，否则用 system + 一条 user。
	messages := body.Messages
	if len(messages) == 0 {
		messages = []map[string]any{
			{"role": "system", "content": body.System},
			{"role": "user", "content": "hi"},
		}
	}

	// 决定档位：body 指定优先，否则用当前。
	//
	// 不能先 Normalize 再判空：NormalizeSystemPromptMode 对空输入会落到
	// default 返回 auto，判空永远不成立。旧写法因此把「跟随当前」静默
	// 变成了 auto —— 线上是 keep/fold/strip 时试算结果全错。
	mode := ""
	if strings.TrimSpace(body.Mode) != "" {
		mode = config.NormalizeSystemPromptMode(body.Mode)
	} else {
		mode = config.NormalizeSystemPromptMode(cfg.SystemPromptMode)
	}

	// 各档位的 keepSystem 语义与生产一致：
	//   fold        → false（折进 user）
	//   auto/keep/strip → true（直传）
	keepSystem := mode != "fold"

	stripEnabled := !cfg.SystemStripDisabled
	if body.Strip != nil {
		stripEnabled = *body.Strip
	}
	var strip *provider.StripConfig
	// 生产只在 auto / strip 档剥离（gateway.applyStripConfig）；keep 直传
	// 不剥，fold 改写也不剥。试算必须与生产一致，否则会展示一个线上
	// 永远不会发生的 outbound。
	if (mode == config.SystemPromptModeAuto || mode == config.SystemPromptModeStrip) &&
		keepSystem && stripEnabled {
		strip = &provider.StripConfig{
			Enabled:       true,
			Rules:         provider.RulesForSite(site),
			Contains:      provider.ContainsForSite(site),
			SkipAssistant: cfg.SystemStripAssistantDisabled,
		}
	}

	echoEnabled := cfg.SystemEchoUser
	if body.Echo != nil {
		echoEnabled = *body.Echo
	}

	res := provider.DryRun(provider.DryRunOptions{
		Messages:         messages,
		Site:             site,
		KeepSystem:       keepSystem,
		Strip:            strip,
		EchoSystemToUser: echoEnabled,
		ReasoningReplay:  !cfg.ReasoningReplayDisabled,
	})

	modeLabel := map[string]string{
		"auto":  "auto（首试剥离后直传，被 11128 拒则折叠重放）",
		"keep":  "keep（直传，不剥离不折叠）",
		"fold":  "fold（每次都折叠进 user）",
		"strip": "strip（首试剥离后直传，保留 11128 折叠兜底）",
	}[mode]

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"site":         site,
		"mode":         mode,
		"modeLabel":    modeLabel,
		"keepSystem":   keepSystem,
		"stripEnabled": strip != nil,
		"echoEnabled":  echoEnabled,
		"outbound":     res.Outbound,
		"stripReport":  res.Report,
		"inMessages":   res.InMessages,
		"outMessages":  res.OutMessages,
		"inSystemLen":  res.InSystemLen,
		"outSystemLen": res.OutSystemLen,
		"notes":        res.Notes,
		"warnings":     res.Warnings,
	})
}

// handleTokIdentityCheck 对在役模型跑一次词表身份鉴定。
//
// 成本约 0.02 credit/模型，所以只做手动触发。
// 只查「有凭据 + 已启用」的账号所属的模型，避免对全编目 38 个模型都烧一遍。
func (s *Server) handleTokIdentityCheck(w http.ResponseWriter, r *http.Request) {
	store, err := s.Svc.Pool.Read()
	if err != nil {
		s.writeAccountError(w, "tok-identity-check pool read", err)
		return
	}

	// 取每个站点的主模型：优先用当前配置的站点，再补另一个。
	// 不做「全编目」，因为那会跑到 38 个模型 × 7 次 = 266 次请求。
	sites := []string{"domestic", "global"}
	var results []gateway.TokIdentityResult
	for _, site := range sites {
		model := ""
		for _, a := range store.Accounts {
			if !a.Enabled || !accounts.HasCredentials(a) {
				continue
			}
			if config.NormalizeSite(a.Site) != site {
				continue
			}
			model = "deepseek-v4.1-flash"
			break
		}
		if model == "" {
			continue
		}
		res, err := s.Svc.TokIdentityCheck(r.Context(), site, model)
		if err != nil {
			results = append(results, gateway.TokIdentityResult{
				Model: model, Site: site,
				Vocabulary: "无法判定", Weight: "无法验证（上游不提供 logprobs）",
				Note: "校准失败：" + sanitizeClientError(err),
			})
			continue
		}
		results = append(results, res)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"results": results,
		"count":   len(results),
	})
}

// handleAdminPasswordUpdate 从管理台设置/清除管理台密码。
//
// 只写内存 + .env（与其他热切换开关同一套机制），不重启生效。
// 空密码 = 关闭登录（免密）。响应绝不回显密码本身。
func (s *Server) handleAdminPasswordUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password *string `json:"password"`
	}
	reader := http.MaxBytesReader(w, r.Body, min(s.maxJSONBodyBytes, 8<<10))
	defer reader.Close()
	raw, err := io.ReadAll(reader)
	if err != nil || json.Unmarshal(raw, &body) != nil || body.Password == nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体必须是含有字符串 password 的 JSON 对象（不超过 8 KiB）"})
		return
	}
	pw := *body.Password
	if len(pw) > 1024 || strings.TrimSpace(pw) != pw || strings.ContainsFunc(pw, unicode.IsControl) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "密码最多 1024 字节，不能包含首尾空白或控制字符"})
		return
	}
	if err := config.ValidateAdminPassword(pw); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	s.envMu.Lock()
	// 读请求体或等锁期间密码可能已轮换；旧凭证不能再提交修改。
	if !s.authorizeAdmin(w, r) {
		s.envMu.Unlock()
		return
	}
	envPath, err := s.Svc.Config().PersistAdminPassword(pw)
	if err == nil {
		s.Svc.SetAdminPassword(pw)
	}
	s.envMu.Unlock()
	if err != nil {
		if errors.Is(err, config.ErrAdminPasswordEnvConflict) {
			httputil.WriteJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.writeInternalError(w, "admin password persist", err)
		return
	}
	s.Svc.Log.Warn("admin password updated", "enabled", pw != "", "remote", r.RemoteAddr)

	note := "已写入 " + envPath + "。"
	if pw != "" {
		note += "浏览器会要求重新登录：用户名 admin，密码为刚设置的新密码。"
	} else {
		note += "管理台密码已关闭（免密）。"
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"enabled": pw != "",
		"envFile": envPath,
		"note":    note,
	})
}

// handleTokFingerprintToggle 热切换分词器指纹检测。
//
// 只写内存 + .env（与其他热切换开关同一套机制），不重启生效。
func (s *Server) handleTokFingerprintToggle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if body.Enabled == nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "需要 enabled",
		})
		return
	}

	s.envMu.Lock()
	envPath := config.ResolveEnvFilePath()
	updates := map[string]string{
		// .env 里存的是「关掉」标志，所以 enabled=false 要写 1。
		"CODEBUDDY_PROXY_TOK_FP_OFF": boolEnvValue(!*body.Enabled),
	}
	if err := config.UpsertEnvFile(envPath, updates); err != nil {
		s.envMu.Unlock()
		s.writeInternalError(w, "tok-fingerprint env write", err)
		return
	}
	for k, v := range updates {
		_ = os.Setenv(k, v)
	}
	s.envMu.Unlock()

	s.Svc.SetTokFingerprintEnabled(*body.Enabled)
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"enabled": s.Svc.TokFingerprintEnabled(),
	})
}

// handleTokBaselines 返回分词器指纹基线快照。
//
// 基线是按 (模型, 分桶) 的跨请求统计，不进 findings ——
// 面板需要「已经建立了哪些基线」而不是「哪条命中了」。
func (s *Server) handleTokBaselines(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	var rows []map[string]any
	if sink := s.Svc.InvariantSink(); sink != nil {
		rows = sink.TokBaselines(limit)
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"enabled":   s.Svc.TokFingerprintEnabled(),
		"baselines": rows,
		"count":     len(rows),
	})
}

// handleInvariants 返回静默失效体检数据。
func (s *Server) handleInvariants(w http.ResponseWriter, r *http.Request) {
	sink := s.Svc.InvariantSink()
	if sink == nil {
		// disabled 分支也要给出与启用时同形的字段：前端与测试都
		// 按固定契约读，缺字段会被当成「0 命中」而不是「未启用」。
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"enabled":     false,
			"findings":    []any{},
			"counts":      map[string]int{},
			"dropped":     0,
			"suppressed":  0,
			"writeErrors": 0,
			"coverage":    "未启用（需要账号目录可写）",
		})
		return
	}
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	now := time.Now()
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"enabled":     true,
		"findings":    sink.Findings(limit),
		"counts":      sink.Counts(now),
		"dropped":     sink.Dropped(),
		"suppressed":  sink.Suppressed(),
		"writeErrors": sink.WriteErrors(),
		"coverage":    "自 " + time.UnixMilli(sink.StartedAt()).Format("2006-01-02 15:04") + " 起（含回扫的近 24h）",
		"specs":       invariantSpecs(),
	})
}

func (s *Server) handleSystemPromptMode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode           string `json:"mode"`
		Strip          *bool  `json:"strip"`
		StripAssistant *bool  `json:"stripAssistant"`
		EchoUser       *bool  `json:"echoUser"`
	}
	if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	mode := strings.TrimSpace(body.Mode)
	// 允许只改开关、不动模式：没传 mode 就当作「保持当前」。
	if mode != "" && !config.IsValidSystemPromptMode(mode) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "mode 只能是 auto / keep / fold / strip",
		})
		return
	}
	if mode == "" && body.Strip == nil && body.StripAssistant == nil && body.EchoUser == nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "至少要传 mode / strip / stripAssistant / echoUser 之一",
		})
		return
	}
	s.envMu.Lock()
	defer s.envMu.Unlock()
	envPath := config.ResolveEnvFilePath()
	updates := map[string]string{}
	if mode != "" {
		updates["CODEBUDDY_PROXY_SYSTEM_PROMPT_MODE"] = mode
	}
	// .env 里存的是「跳过」开关，所以 false（关掉剥离）要写 1。
	if body.Strip != nil {
		updates["CODEBUDDY_PROXY_SYSTEM_STRIP_OFF"] = boolEnvValue(!*body.Strip)
	}
	if body.StripAssistant != nil {
		updates["CODEBUDDY_PROXY_SYSTEM_STRIP_ASSISTANT_OFF"] = boolEnvValue(!*body.StripAssistant)
	}
	if body.EchoUser != nil {
		updates["CODEBUDDY_PROXY_SYSTEM_ECHO_USER"] = boolEnvValue(*body.EchoUser)
	}
	if err := config.UpsertEnvFile(envPath, updates); err != nil {
		s.writeInternalError(w, "system-prompt mode env write", err)
		return
	}
	for k, v := range updates {
		_ = os.Setenv(k, v)
	}
	// 模式与开关分开更新：SetSystemPromptMode 只碰模式，
	// SetSystemStripSwitches 只碰开关 —— 二者都不覆写积分下限等其它行为开关。
	if mode != "" {
		s.Svc.SetSystemPromptMode(mode)
	}
	var stripOff, stripAsstOff *bool
	if body.Strip != nil {
		v := !*body.Strip
		stripOff = &v
	}
	if body.StripAssistant != nil {
		v := !*body.StripAssistant
		stripAsstOff = &v
	}
	if stripOff != nil || stripAsstOff != nil {
		s.Svc.SetSystemStripSwitches(stripOff, stripAsstOff)
	}
	if body.EchoUser != nil {
		s.Svc.SetSystemEchoUser(*body.EchoUser)
	}
	cfg := s.Svc.Config()
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"mode":           config.NormalizeSystemPromptMode(cfg.SystemPromptMode),
		"strip":          !cfg.SystemStripDisabled,
		"stripAssistant": !cfg.SystemStripAssistantDisabled,
		"echoUser":       cfg.SystemEchoUser,
	})
}

// boolEnvValue 把开关写成 .env 里的规范值（只认 1/0，避免 "True"/"yes" 变体）。
func boolEnvValue(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// recordCheckinBatch 把一轮手动签到的结果逐条写进签到日志，
// 与自动调度的落盘格式保持一致（同一份 Entry 结构、同一套 48h 保留策略）。
func (s *Server) recordCheckinBatch(batch billing.CheckinBatchResult) {
	if s.Checkin == nil {
		return
	}
	logStore := s.Checkin.Log()
	if logStore == nil || len(batch.Results) == 0 {
		return
	}
	now := time.Now()
	day := now.In(checkinTimezone()).Format("2006-01-02")
	for _, item := range batch.Results {
		if item.AccountID == "" {
			continue
		}
		entry := checkin.Entry{
			AccountID: item.AccountID,
			Day:       day,
			At:        now.UnixMilli(),
			OK:        item.OK,
			Already:   item.AlreadyCheckedIn,
			Credits:   item.RewardCredits,
			Message:   item.Message,
			Egress:    egress.Mask(s.accountEgress(item.AccountID)),
		}
		if err := logStore.Append(entry); err != nil {
			s.Svc.Log.Warn("checkin: 手动签到结果落盘失败", "accountId", item.AccountID, "error", err.Error())
		}
	}
}

// accountEgress 查账号当前绑定的出口，仅用于日志留痕（查不到就留空）。
func (s *Server) accountEgress(accountID string) string {
	if s.Svc == nil || s.Svc.Pool == nil {
		return ""
	}
	store, err := s.Svc.Pool.Read()
	if err != nil {
		return ""
	}
	for _, item := range store.Accounts {
		if item.ID == accountID {
			return item.Proxy
		}
	}
	return ""
}

func (s *Server) bodyTooLargeMessage() string {
	return fmt.Sprintf("Request body exceeds %dMB.", s.maxJSONBodyBytes>>20)
}
