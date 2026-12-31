package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/egress"
	"github.com/wnddd839/codebuddy-proxy/internal/modelprice"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

type Client struct {
	HTTP           *http.Client
	IDEVersion     string
	FailureDumpDir string
	// Log 上游失败排障日志；为空时回退 slog.Default()。网关 New 时注入进程 logger。
	Log *slog.Logger
	// StallTimeout 上游流停滞看门狗（首字节前）：连续这么久收不到字节就主动断开。
	// 零值关闭（&Client{} 测试保持旧行为），生产由 NewClient 从 config 赋值。
	StallTimeout time.Duration
	// StallTimeoutAfterFirstByte 是收到任意 SSE 增量（含 thinking / 心跳）后的阈值。
	// 真正的「上游假活」几乎都发生在首字节之前；之后放宽，避免掐断长思考回合。
	// 零值时沿用 StallTimeout。
	StallTimeoutAfterFirstByte time.Duration

	// base 是直连用的 Transport，各出口按需 Clone（连接池互不干扰）。
	base    *http.Transport
	clients sync.Map // 出口 URL → *http.Client

	// wire 是 WireProfile 配置快照（见 wire.go）；零值 = legacy。
	wire wireSettings
	// gzipDisabled 是运行期记忆：命中上游 gzip 解析失败后自动回退明文，避免每请求吃一次 400。
	gzipDisabled atomic.Bool
	// protoMu/protoCounts record outbound chat response protocol observations
	// for WireProfile canary diagnostics (no headers/credentials stored).
	protoMu     sync.Mutex
	protoCounts map[string]int64
	// wireState 保存同号同轮发送时间与 prompt_cache_key 归属（进程内）。
	wireState struct {
		mu        sync.Mutex
		sendTimes map[string]int64
		steps     map[string]*wireStepEntry
	}
}

func normalizeProtoStat(v string) string {
	switch strings.TrimSpace(v) {
	case "HTTP/1.0", "HTTP/1.1", "HTTP/2.0", "HTTP/3":
		return strings.TrimSpace(v)
	case "":
		return "unknown"
	default:
		return "other"
	}
}

func normalizeALPNStat(v string) string {
	switch strings.TrimSpace(v) {
	case "", "h2", "http/1.1", "h3":
		return strings.TrimSpace(v)
	default:
		return "other"
	}
}

func (c *Client) recordResponseProto(resp *http.Response) {
	if c == nil || resp == nil {
		return
	}
	key := normalizeProtoStat(resp.Proto)
	if resp.TLS != nil {
		if alpn := normalizeALPNStat(resp.TLS.NegotiatedProtocol); alpn != "" {
			key += "|alpn=" + alpn
		}
	}
	c.protoMu.Lock()
	if c.protoCounts == nil {
		c.protoCounts = make(map[string]int64)
	}
	c.protoCounts[key]++
	c.protoMu.Unlock()
}

// ProtoStats returns a copy of observed outbound chat response protocols.
func (c *Client) ProtoStats() map[string]int64 {
	if c == nil {
		return map[string]int64{}
	}
	c.protoMu.Lock()
	defer c.protoMu.Unlock()
	out := make(map[string]int64, len(c.protoCounts))
	for k, v := range c.protoCounts {
		out[k] = v
	}
	return out
}

// For returns the client for an account binding. Invalid bindings fail closed.
// 同一出口的 client 会被缓存复用（连接池、TLS 会话都在里面）。
func (c *Client) For(proxyURL string) *http.Client {
	raw := strings.TrimSpace(proxyURL)
	if raw == "" {
		return c.httpClient()
	}
	if c == nil {
		return &http.Client{Transport: proxyFailure{fmt.Errorf("egress: provider client is unavailable")}}
	}
	if cached, ok := c.clients.Load(raw); ok {
		return cached.(*http.Client)
	}
	proxy, err := egress.Parse(raw)
	if err != nil || proxy == nil {
		return &http.Client{Transport: proxyFailure{err}}
	}
	base := c.base
	if base == nil {
		// 兜底：Client 字面量构造（测试/第三方）没走 NewClient 时不能崩。
		typed, ok := c.httpClient().Transport.(*http.Transport)
		if !ok {
			if c.httpClient().Transport == nil {
				typed = http.DefaultTransport.(*http.Transport)
			} else {
				return &http.Client{Transport: proxyFailure{fmt.Errorf("egress: cannot configure proxy on custom transport")}}
			}
		}
		base = typed
	}
	transport, err := proxy.Transport(base)
	if err != nil || transport == nil {
		return &http.Client{Transport: proxyFailure{fmt.Errorf("egress: cannot create proxy transport")}}
	}
	client := *c.httpClient()
	client.Transport = transport
	client.CheckRedirect = rejectRedirects
	actual, loaded := c.clients.LoadOrStore(raw, &client)
	if loaded {
		transport.CloseIdleConnections()
	}
	return actual.(*http.Client)
}

type proxyFailure struct{ err error }

func (p proxyFailure) RoundTrip(*http.Request) (*http.Response, error) { return nil, p.err }

func NewClient(cfg config.Config) *Client {
	// 重要：protocol_direct 聊天不要设置 http.Client.Timeout。
	// CodeBuddy 始终上游流式；总超时会截断长 agent 回合/慢模型 SSE，导致客户端反复重连。
	headerTimeout := cfg.HTTPTimeout
	if headerTimeout <= 0 {
		// 慢模型（hy4-preview）首字节可能超过 60s。
		headerTimeout = 180 * time.Second
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
			Resolver:  systemResolver(),
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          cfg.MaxIdleConns,
		MaxIdleConnsPerHost:   cfg.MaxIdleConnsPerHost,
		IdleConnTimeout:       cfg.IdleConnTimeout,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if cfg.WireHTTP2Disabled {
		// 低成本 Phase 2 预备：ALPN 仅 http/1.1，并关闭自动 h2。
		transport.ForceAttemptHTTP2 = false
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		transport.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}}
	}
	return &Client{
		HTTP: &http.Client{
			Timeout:       0,
			Transport:     transport,
			CheckRedirect: rejectRedirects,
		},
		FailureDumpDir:             cfg.FailureDumpDir,
		base:                       transport,
		IDEVersion:                 strutil.First(cfg.IDEVersion, config.DefaultIDEVersion),
		Log:                        slog.Default(),
		StallTimeout:               cfg.StallTimeout,
		StallTimeoutAfterFirstByte: cfg.StallTimeoutAfterFirstByte,
		wire:                       wireSettingsFromConfig(cfg, time.Now().UnixMilli()),
	}
}

// rejectRedirects prevents authenticated upstream requests from following 3xx
// responses (which could leak bearer/refresh/enterprise headers to another host).
func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

const (
	primaryResolvConf = "/etc/resolv.conf"
	termuxResolvConf  = "/data/data/com.termux/files/usr/etc/resolv.conf"
	systemResolvConf  = "/system/etc/resolv.conf"
	dnsPort           = "53"
	maxNameservers    = 3
)

func systemResolver() *net.Resolver {
	return resolverForNameservers(fallbackNameservers())
}

func resolverForNameservers(servers []string) *net.Resolver {
	if len(servers) == 0 {
		return nil
	}
	addrs := make([]string, len(servers))
	for i, server := range servers {
		addrs[i] = net.JoinHostPort(server, dnsPort)
	}
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var err error
			for _, addr := range addrs {
				var conn net.Conn
				conn, err = (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
				if err == nil {
					return conn, nil
				}
			}
			return nil, err
		},
	}
}

func fallbackNameservers() []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	paths := make([]string, 0, 3)
	if prefix := strings.TrimSpace(os.Getenv("PREFIX")); prefix != "" {
		paths = append(paths, filepath.Join(prefix, "etc", "resolv.conf"))
	}
	paths = append(paths, termuxResolvConf, systemResolvConf)
	return fallbackNameserversFrom(primaryResolvConf, paths...)
}

func fallbackNameserversFrom(primary string, fallbacks ...string) []string {
	if len(readNameservers(primary)) > 0 {
		return nil
	}
	for _, path := range fallbacks {
		if servers := readNameservers(path); len(servers) > 0 {
			return servers
		}
	}
	return nil
}

func readNameservers(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var servers []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || fields[0] != "nameserver" || net.ParseIP(fields[1]) == nil {
			continue
		}
		servers = append(servers, fields[1])
		if len(servers) == maxNameservers {
			break
		}
	}
	return servers
}

type ChatOptions struct {
	Model string
	// ConversationID 非空时作为上游 X-Conversation-ID（同会话复用）；
	// 空值回落为逐请求随机 UUID。
	ConversationID      string
	Messages            []map[string]any
	Stream              bool
	Tools               any
	ToolChoice          any
	Temperature         *float64
	TopP                *float64
	MaxCompletionTokens int
	ReasoningEffort     string
	Reasoning           map[string]any
	Thinking            map[string]any
	BearerToken         string
	UserID              string
	BaseURL             string
	Site                string
	Product             string
	InternetEnvironment string
	APIEndpoint         string
	ChatCompletionsPath string
	Domain              string
	EnterpriseID        string
	TenantID            string
	DepartmentFullName  string
	ExtraHeaders        map[string]string
	// TrustedExtraHeaders 仅由进程内受信任调用方（如模型目录身份模拟）设置，
	// 用于覆盖 UA/X-IDE-* 等受保护头；不来自账号/导入/网络，仍做 CRLF 校验。
	TrustedExtraHeaders map[string]string
	OnDelta             func(string)
	OnThinkingDelta     func(string)
	OnEvent             func(Event)
	// DeliverToolDeltas 表示调用方真的会把 tool_call_delta 转发给客户端。
	// 只有 Responses 流式入口为 true；chat 流式只转发 tool_use，非流式无回调。
	DeliverToolDeltas bool
	// Proxy 是该请求使用的出口（账号级绑定）。空 = 直连。
	Proxy string
	// KeepSystem 为 true 时原样透传客户端 system（auto / keep / strip 模式）。
	KeepSystem bool
	// Strip 非 nil 且 Enabled 时，对 system 做上游 11128 身份句剥离。
	// 只在 KeepSystem=true 时生效；fold 模式本就改写 system，无需剥离。
	Strip *StripConfig
	// ReasoningReplay 为 true 时把历史 assistant 消息的 reasoning_content
	// 原样回传（DeepSeek 规范：带 tools 时必须回传，否则 400）。
	ReasoningReplay bool
	// EffortProfile 是该模型声明的思考档位（来自 /models 的 reasoning 字段）。
	// Known=false 时档位收敛退回全局三档逻辑，与旧行为一致。
	EffortProfile EffortProfile
	// StripReport 是剥离结果的回填指针（可为 nil）。成功/失败路径都会写入，
	// 供网关记事件与面板展示「已剥离」。
	StripReport *StripReport
	// EchoSystemToUser 为 true 时，在**保持 system 原样**的前提下，
	// 把同一份 system 内容再复制一份到第一条 user 开头（<client_instructions> 包裹）。
	//
	// 用途：对照实验 —— 有些模型对 system 位的指令权重偏低，把同样内容放到
	// user 开头会显著提高遵循度。这里复制而非搬走（区别于 fold），因此
	// system 位仍完整，两条注入路径同时存在，可直接对比行为差异。
	//
	// 默认关闭（CODEBUDDY_PROXY_SYSTEM_ECHO_USER=1 才开），属临时调试开关。
	EchoSystemToUser bool
	// IOReport 非 nil 时回填「进/出两侧」的消息统计，供不变量层判断
	// 网关有没有在内部减少历史（I3）或让 system 无声消失（I4）。
	// 传 nil 时不做任何统计 —— 生产默认就是 nil 之外的值由 gateway 填，
	// 但测试与其它调用方可以不管。
	IOReport *MessagesIO

	// WireIDs 非 nil 时覆盖 workbuddy-cli 的确定性 ID（fixture/网关注入用）。
	WireIDs *WireIDs
	// SessionKey 是网关计算的会话键（来自 inbound header / prompt_cache_key /
	// 内容前缀）。workbuddy-cli 默认按 (uid, SessionKey) 派生稳定的
	// X-Conversation-ID，避免同首句碰撞与跨账号复用。
	SessionKey string
	// ExtraVars 是客户端显式携带的 extra_vars；workbuddy-cli 只补缺不覆盖。
	ExtraVars map[string]any
	// PromptCacheKey 是客户端显式携带的 prompt_cache_key；默认不透传（文档 §3.4）。
	PromptCacheKey string
	// ExtraFields 是客户端原始请求 body 中保留的其余字段；workbuddy-cli 合并时只补缺。
	ExtraFields map[string]any
	// ModelDisplayName 是模型目录中的展示名，用于 GL growthEvent.requestModelName。
	ModelDisplayName string
	// DeviceToken 是外部提供的真实 X-Device-Token；为空时不发送、永不伪造。
	DeviceToken string
}

type Event struct {
	Type           string
	Text           string
	ID             string
	Name           string
	Input          map[string]any
	ArgumentsDelta string
	Index          int
	StopReason     string
	Message        string
	Source         string
	Usage          *Usage
}

type Turn struct {
	Text       string
	Thinking   string
	ToolUses   []ToolUse
	Errors     []string
	StopReason string
	Usage      Usage
	// Delivered 表示正文或工具增量**真的下发给了客户端**（回调非空且该事件
	// 会被转发）。重放判定必须看它：snapshot 过滤掉截断工具后 ToolUses 为空，
	// 不代表客户端没收到过 tool_call_delta。非流式无回调、chat 流式忽略
	// tool_call_delta，均不计为已交付（2026-10-17 复核 P0）。
	Delivered      bool
	truncatedTools bool
}

// isEmptyCompletedTurn 判定"体面收尾的废回合"：流正常结束（无错误帧、有终止
// 信号）但既无正文也无工具调用。安全拦截/拒绝属合法噤声，不判废。
func isEmptyCompletedTurn(t Turn) bool {
	// 已交付过内容的回合不判废：snapshot 可能因丢弃截断工具而变空，但客户端
	// 已经收到过增量，重放会产生重复/错乱的工具调用（作者 P1）。
	if t.Delivered {
		return false
	}
	if strings.TrimSpace(t.Text) != "" || len(t.ToolUses) > 0 {
		return false
	}
	switch strings.ToLower(t.StopReason) {
	case "content_filter", "refusal":
		return false
	// 输出预算耗尽（length/max_tokens）且无正文是合法完成：推理模型可能把
	// max_completion_tokens 全部用于 reasoning_content，换号只会让相同预算
	// 再烧一遍，并丢失原始 reasoning/usage/length（作者 P2）。
	case "length", "max_tokens":
		return false
	}
	return true
}

type ToolUse struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Input  map[string]any `json:"input"`
	Source string         `json:"source"`
}

type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"`
}

type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

type Usage struct {
	PromptTokens             int                      `json:"prompt_tokens"`
	CompletionTokens         int                      `json:"completion_tokens"`
	TotalTokens              int                      `json:"total_tokens"`
	PromptTokensDetails      *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails  *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
	CacheReadInputTokens     int                      `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int                      `json:"cache_creation_input_tokens,omitempty"`
	PromptCacheHitTokens     int                      `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens    int                      `json:"prompt_cache_miss_tokens,omitempty"`
	// Credit 为上游 usage 单次扣费（Credits），缺失时不估算。
	Credit *float64 `json:"credit,omitempty"`
	// Source 区分上游真实值与本地估算：upstream | estimated。
	Source string `json:"usage_source,omitempty"`
}

func (u Usage) CachedTokens() int {
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	if u.CacheReadInputTokens > 0 {
		return u.CacheReadInputTokens
	}
	if u.PromptCacheHitTokens > 0 {
		return u.PromptCacheHitTokens
	}
	return 0
}

// RequestTrace mirrors upstream protocol_direct header ids for admin diagnostics.
type RequestTrace struct {
	ConversationID        string `json:"conversationId,omitempty"`
	ConversationRequestID string `json:"conversationRequestId,omitempty"`
	MessageID             string `json:"messageId,omitempty"`
}

type Result struct {
	Turn       Turn
	DurationMs int64
	Bytes      int64
	EventCount int
	DeltaCount int
	Status     int
	Model      string
	// UpstreamModel 是上游 SSE 回显的模型名（未观测时为空）。
	// 与 Model（我们发出去的）并列：不一致即说明上游换了模型，
	// 或我们发的是 auto 一族、由上游解析成具体模型。
	UpstreamModel string
	Trace         RequestTrace
}

// ChatError 保留上游 HTTP 状态与 Retry-After，Error() 维持原本文本以便换号正则匹配。
type ChatError struct {
	Status     int
	RetryAfter string
	Msg        string
}

func (e *ChatError) Error() string {
	if e == nil {
		return ""
	}
	return e.Msg
}

func (e *ChatError) RetryAfterHeader() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.RetryAfter)
}

type Reachability struct {
	OK        bool   `json:"ok"`
	Site      string `json:"site"`
	Status    int    `json:"status,omitzero"`
	Cause     string `json:"cause,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	Message   string `json:"message,omitempty"`
	CheckedAt int64  `json:"checkedAt,omitzero"`
}

type UpstreamStatus struct {
	OK        bool                    `json:"ok"`
	AllOK     bool                    `json:"allOk"`
	Probed    bool                    `json:"probed"`
	Cause     string                  `json:"cause,omitempty"`
	Message   string                  `json:"message,omitempty"`
	CheckedAt int64                   `json:"checkedAt,omitzero"`
	Sites     map[string]Reachability `json:"sites,omitempty"`
}

func NormalizeBaseURL(value string) string {
	return strings.TrimRight(strings.TrimSpace(value), "/")
}

// MaxErrorBytes caps upstream error text echoed to clients, pooled LastError
// and logs. Upstreams can return arbitrary PII or multi-megabyte error bodies;
// keep only a bounded, redacted diagnostic string.
const MaxErrorBytes = 4096

const maxErrorBodyBytes = 64 << 10

// Leave room for the provider error envelope (status/region/model suffix) so
// the final ChatError stays within MaxErrorBytes.
const maxErrorPayloadBytes = MaxErrorBytes - 512

// Allowed upstream hosts. Both exact hosts and subdomains are accepted, but
// only over HTTPS with no userinfo/query/fragment/non-default port.
func isAllowedUpstreamHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || host == "localhost" || net.ParseIP(strings.Trim(host, "[]")) != nil {
		return false
	}
	if host == "copilot.tencent.com" {
		return true
	}
	for _, suffix := range []string{"codebuddy.cn", "workbuddy.cn", "tencentbuddy.com", "codebuddy.ai", "workbuddy.ai", "codebuddy.com", "workbuddy.com"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

var allowInsecureTestEndpoints atomic.Bool

// SetAllowInsecureTestEndpointsForTests permits http/loopback account
// endpoints in httptest-based unit tests. It is a no-op outside a test binary
// (flag "test.v" is not registered in production), so production remains
// fail-closed against arbitrary/loopback hosts.
func SetAllowInsecureTestEndpointsForTests(allow bool) {
	if flag.Lookup("test.v") == nil {
		return
	}
	allowInsecureTestEndpoints.Store(allow)
}

func insecureTestEndpointAllowed() bool {
	return allowInsecureTestEndpoints.Load() && flag.Lookup("test.v") != nil
}

func isLoopbackHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func upstreamHostRegion(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "copilot.tencent.com" {
		return "domestic"
	}
	for _, suffix := range []string{"codebuddy.cn", "workbuddy.cn", "tencentbuddy.com"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return "domestic"
		}
	}
	for _, suffix := range []string{"codebuddy.ai", "workbuddy.ai", "codebuddy.com", "workbuddy.com"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return "global"
		}
	}
	return ""
}

func parseAllowedHTTPSURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "\r\n\t ") {
		return nil, false
	}
	if insecureTestEndpointAllowed() {
		if u, err := url.Parse(raw); err == nil && u.Opaque == "" && u.User == nil && u.Fragment == "" && u.RawQuery == "" && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) && isLoopbackHost(u.Hostname()) {
			return u, true
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || !strings.EqualFold(u.Scheme, "https") {
		return nil, false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || net.ParseIP(strings.Trim(host, "[]")) != nil || !isAllowedUpstreamHost(host) {
		return nil, false
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, false
	}
	return u, true
}

// AllowedUpstreamURL reports whether raw is an HTTPS URL on an allowlisted
// official upstream host. It is exported for OAuth/import/gateway validation.
func AllowedUpstreamURL(raw string) bool {
	_, ok := parseAllowedHTTPSURL(raw)
	return ok
}

func hostMatchesProduct(host, product string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if insecureTestEndpointAllowed() && isLoopbackHost(host) {
		return true
	}
	isWorkBuddyHost := func(h string) bool {
		return h == "workbuddy.cn" || strings.HasSuffix(h, ".workbuddy.cn") ||
			h == "workbuddy.ai" || strings.HasSuffix(h, ".workbuddy.ai") ||
			h == "workbuddy.com" || strings.HasSuffix(h, ".workbuddy.com")
	}
	if config.NormalizeProduct(product) == "workbuddy" {
		return isWorkBuddyHost(host)
	}
	return !isWorkBuddyHost(host)
}

// SanitizeBaseURL validates an account BaseURL against the official host
// allowlist, HTTPS, region and product rules. Invalid values return "" so
// callers fall back to the official default instead of leaking credentials.
func SanitizeBaseURL(raw, site, product string) string {
	u, ok := parseAllowedHTTPSURL(raw)
	if !ok {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if insecureTestEndpointAllowed() && isLoopbackHost(host) {
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	if siteOpt := config.OptionalSite(site); siteOpt != "" && upstreamHostRegion(host) != siteOpt {
		return ""
	}
	if strings.TrimSpace(product) != "" && !hostMatchesProduct(host, product) {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// SanitizeAPIEndpoint validates an account APIEndpoint against the same
// allowlist/region/product rules. Invalid values return "".
func SanitizeAPIEndpoint(raw, site, product string) string {
	u, ok := parseAllowedHTTPSURL(raw)
	if !ok {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if insecureTestEndpointAllowed() && isLoopbackHost(host) {
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	if siteOpt := config.OptionalSite(site); siteOpt != "" && upstreamHostRegion(host) != siteOpt {
		return ""
	}
	if strings.TrimSpace(product) != "" && !hostMatchesProduct(host, product) {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// SanitizeDomain validates an account Domain/X-Domain value. Bare hostnames
// are accepted only when they are official allowlisted hosts.
func SanitizeDomain(raw, site string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, ok := parseAllowedHTTPSURL(raw)
	if !ok {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if siteOpt := config.OptionalSite(site); siteOpt != "" && upstreamHostRegion(host) != siteOpt {
		return ""
	}
	return host
}

func IsDomestic(site, internetEnvironment, baseURL string) bool {
	site = config.NormalizeSite(site)
	env := strings.ToLower(strings.TrimSpace(internetEnvironment))
	if site == "domestic" || env == "domestic" || env == "cn" || env == "china" || env == "internal" {
		return true
	}
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	host := ""
	if u, err := url.Parse(raw); err == nil {
		host = u.Hostname()
	}
	return upstreamHostRegion(host) == "domestic"
}

// RegionOf 返回 protocol_direct 路由用的 "domestic" 或 "global"。
// 账号 site / internetEnvironment 优先于反代进程所在主机
// （海外 VPS/VPN 不得把国内账号打到海外）。
func RegionOf(opts ChatOptions) string {
	if IsDomestic(opts.Site, opts.InternetEnvironment, "") {
		return "domestic"
	}
	// 仅当 site/env 未设置或模糊时，才回退到 BaseURL 主机判断。
	if strings.TrimSpace(opts.Site) == "" && strings.TrimSpace(opts.InternetEnvironment) == "" &&
		IsDomestic("", "", opts.BaseURL) {
		return "domestic"
	}
	return "global"
}

func ResolveProtocolDirectBaseURL(opts ChatOptions) string {
	if RegionOf(opts) == "domestic" {
		if config.NormalizeProduct(opts.Product) == "workbuddy" {
			return "https://www.workbuddy.cn"
		}
		return "https://copilot.tencent.com"
	}
	if config.NormalizeProduct(opts.Product) == "workbuddy" {
		return "https://www.workbuddy.ai"
	}
	configured := NormalizeBaseURL(opts.BaseURL)
	if configured != "" {
		if u, ok := parseAllowedHTTPSURL(configured); ok {
			host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			if insecureTestEndpointAllowed() && isLoopbackHost(host) {
				return configured
			}
			if upstreamHostRegion(host) == "global" {
				return configured
			}
		}
	}
	return "https://www.codebuddy.ai"
}

func AlignAPIEndpoint(product, endpoint string) string {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if endpoint == "" {
		return ""
	}
	u, ok := parseAllowedHTTPSURL(endpoint)
	if !ok {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !hostMatchesProduct(host, product) {
		return ""
	}
	return endpoint
}

func endpointMatchesRegion(endpoint, region string) bool {
	u, ok := parseAllowedHTTPSURL(endpoint)
	if !ok {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if insecureTestEndpointAllowed() && isLoopbackHost(host) {
		return true
	}
	return upstreamHostRegion(host) == region
}

func ResolveProtocolDirectEndpoint(opts ChatOptions) string {
	region := RegionOf(opts)
	if endpoint := strings.TrimRight(strings.TrimSpace(opts.APIEndpoint), "/"); endpoint != "" {
		// 仅当显式 APIEndpoint 与账号区域一致时才采用。
		if endpointMatchesRegion(endpoint, region) {
			return endpoint
		}
	}
	base := ResolveProtocolDirectBaseURL(opts)
	path := strings.TrimSpace(opts.ChatCompletionsPath)
	if path == "" {
		path = config.DefaultChatCompletionsPath
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.HasSuffix(base, "/v2") && strings.HasPrefix(path, "/v2/") {
		path = path[3:]
	}
	return base + path
}

// ProbeChat 对 chat 端点发空 POST（无 token）。401 表示鉴权层可达；502/504 HTML 表示上游挂了。
func (c *Client) ProbeChat(ctx context.Context, site, product string) Reachability {
	opts := ChatOptions{Site: site, Product: product, ChatCompletionsPath: config.DefaultChatCompletionsPath}
	endpoint := ResolveProtocolDirectEndpoint(opts)
	out := Reachability{Site: config.NormalizeSite(site), Endpoint: endpoint, CheckedAt: time.Now().UnixMilli()}
	if c == nil || c.HTTP == nil {
		out.Cause = "unreachable"
		out.Message = "http client unavailable"
		return out
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader("{}"))
	if err != nil {
		out.Cause = "unreachable"
		out.Message = err.Error()
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		out.Cause = "unreachable"
		out.Message = err.Error()
		return InterpretProbe(out, 0, nil, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return InterpretProbe(out, resp.StatusCode, raw, nil)
}

// InterpretProbe 把探测响应归成可达 / 上游基础设施故障。
func InterpretProbe(base Reachability, status int, body []byte, err error) Reachability {
	base.Status = status
	base.CheckedAt = time.Now().UnixMilli()
	if err != nil {
		base.OK = false
		if base.Cause == "" {
			base.Cause = "unreachable"
		}
		if base.Message == "" {
			base.Message = err.Error()
		}
		return base
	}
	lower := strings.ToLower(string(body))
	htmlInfra := strings.Contains(lower, "openresty") || strings.Contains(lower, "apisix") || strings.Contains(lower, "<html")
	switch {
	case status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout:
		base.OK = false
		base.Cause = "upstream_infra"
		base.Message = strutil.Truncate(strings.TrimSpace(string(body)), 180)
		if base.Message == "" {
			base.Message = http.StatusText(status)
		}
	case htmlInfra && status >= 500:
		base.OK = false
		base.Cause = "upstream_infra"
		base.Message = strutil.Truncate(strings.TrimSpace(string(body)), 180)
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests || status == http.StatusBadRequest || (status >= 200 && status < 500):
		base.OK = true
		base.Cause = "reachable"
		base.Message = http.StatusText(status)
	default:
		base.OK = false
		base.Cause = "upstream_infra"
		base.Message = http.StatusText(status)
	}
	return base
}

// ResolveProtocolDirectBillingEndpoint builds a /v2/billing/meter/* URL with the same
// region + custom APIEndpoint rules as chat, including /v2 prefix deduplication.
func ResolveProtocolDirectBillingEndpoint(opts ChatOptions, meterPath string) string {
	meterPath = strings.TrimSpace(meterPath)
	if !strings.HasPrefix(meterPath, "/") {
		meterPath = "/" + meterPath
	}
	region := RegionOf(opts)
	base := strings.TrimRight(ResolveProtocolDirectBaseURL(opts), "/")
	if endpoint := strings.TrimRight(strings.TrimSpace(opts.APIEndpoint), "/"); endpoint != "" && endpointMatchesRegion(endpoint, region) {
		base = strings.TrimRight(protocolDirectHostBase(endpoint), "/")
	}
	if strings.HasSuffix(base, "/v2") && strings.HasPrefix(meterPath, "/v2/") {
		meterPath = meterPath[3:]
	}
	return base + meterPath
}

func protocolDirectHostBase(endpoint string) string {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	for _, marker := range []string{"/v2/", "/v3/"} {
		if idx := strings.Index(endpoint, marker); idx > 0 {
			return endpoint[:idx]
		}
	}
	return endpoint
}

// ResolveProtocolDirectDomain 返回 chat 请求的 X-Domain。
// 官方 CLI 从 chat endpoint 主机推导，而非账号上的 portal 登录域（常为 www.codebuddy.cn）。
func ResolveProtocolDirectDomain(opts ChatOptions) string {
	if host := authorityHost(ResolveProtocolDirectEndpoint(opts)); host != "" {
		return host
	}
	if domain := strings.TrimSpace(opts.Domain); domain != "" && !isPortalDomain(domain) {
		return domain
	}
	if IsDomestic(opts.Site, opts.InternetEnvironment, opts.BaseURL) {
		return "copilot.tencent.com"
	}
	return "www.codebuddy.ai"
}

func authorityHost(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	for _, prefix := range []string{"https://", "http://"} {
		if rest, ok := strings.CutPrefix(endpoint, prefix); ok {
			host, _, _ := strings.Cut(rest, "/")
			return strings.TrimSpace(host)
		}
	}
	return ""
}

func isPortalDomain(domain string) bool {
	host := strings.ToLower(strings.TrimSpace(domain))
	switch host {
	case "www.codebuddy.cn", "codebuddy.cn", "www.codebuddy.ai", "codebuddy.ai",
		"www.workbuddy.cn", "workbuddy.cn", "www.workbuddy.ai", "workbuddy.ai":
		return true
	default:
		return false
	}
}

// NormalizeToolChoice 将 OpenAI 风格 tool_choice 转为 CodeBuddy protocol_direct 接受的字符串。
// 对象形式会导致上游 11101（tool_choice 类型不匹配）。
//
// ApplyReasoningFields 将客户端思考档位写入上游 body。
//
// 2026-11-18 实测订正（覆盖此前 2026-11-12 的注释，那条结论不成立）：
//
// ① 扁平 `reasoning_effort` 与对象 `reasoning:{effort:...}` **都生效**，
//
//	两者思考量相当（各 5 次中位：扁平 2561 字节 / 对象 1898 字节，
//	差异在单次波动范围内；对象形式出现过 7111 的单次高点）。
//	两者都传也不劣化（中位 2989）。所以「对象完全无效」是错的。
//
// ② 档位不是二元，但**也不是六个**。按 DeepSeek 官方文档
//
//	   （api-docs.deepseek.com/guides/thinking_mode）与本地实测：
//
//		请求值   实际档位   实测 reasoning_tokens 中位（各 5 次）
//		minimal  low        459
//		low      low        412
//		medium   high       591
//		high     high       500
//		xhigh    high       415
//		max      max        726
//		ultra    max        1081
//
//	   即 6 个可选值实际只有 3 级语义：low / high / max。
//	   minimal=low、medium=high=xhigh 完全等价；max 是唯一更强的一档，
//	   ultra 在实测中比 max 还高（官方把两者都映射到 max，但实测有差异，
//	   属噪声或上游实现细节，不建议依赖）。
//
// ③ 不传任何字段 ⇒ **完全不思考**（实测 think=0，5/5 稳定）。
//
//	这与官方「thinking mode 默认开启、默认 high」不符 ——
//	上游这条 relay 在缺省时并没有打开思考，所以**必须显式传**。
func ApplyReasoningFields(body map[string]any, opts ChatOptions) {
	// 对象形式原样透传（部分模型可能认），但不再作为「是否发 reasoning_effort」的开关。
	if opts.Reasoning != nil {
		body["reasoning"] = opts.Reasoning
	}

	effort := strings.TrimSpace(opts.ReasoningEffort)
	// reasoning 对象里若带了 effort，也提取出来补进扁平字段——
	// 很多 OpenAI 兼容客户端只发对象形式，不补发扁平字段就会静默不思考。
	if effort == "" && opts.Reasoning != nil {
		if raw, ok := opts.Reasoning["effort"]; ok {
			if s, ok := raw.(string); ok {
				effort = strings.TrimSpace(s)
			}
		}
	}
	// 收敛到该模型真实支持的档位。
	//
	// 必须收敛而不是原样透传：上游对未知值是静默接受的，但结果是完全不思考
	// ——实测 bogus-xyz 连续 3 次 reasoning_tokens=0 且正文 0 字，同期 max 是 6172。
	// 也就是说一个拼错的档位能把思考悄悄关掉，且没有任何报错可循。
	// 原始档位仍会经 usage journal 落盘，事后能查到「谁传了什么」。
	//
	// 有该模型的档位画像时按画像收敛（每模型档位表不同：glm-5.2 只有
	// high/xhigh，deepseek 有 low/high/max）；没有画像时退回全局三档。
	//
	// off 拒绝表：部分模型对 reasoning_effort:"off" 返回 400（编目却声明
	// canDisableThinking:true）。命中时整个字段不发 —— 等价于「客户端没指定」，
	// 而「发一个被拒的 off」会让该模型的每个请求都挂。
	if wire, _ := canonicalEffortForProfile(effort, opts.EffortProfile); wire != "" {
		if !shouldDropDisableEffort(opts.Model, wire) {
			body["reasoning_effort"] = wire
		}
	}
	if opts.Thinking != nil {
		body["thinking"] = opts.Thinking
	}
}

// ReasoningRequested 报告「这次请求是否要求上游思考」。
// 必须与 ApplyReasoningFields 的判定保持一致，否则监测器统计的口径会和
// 实际发给上游的东西对不上（那正是旧版「推理缺失率常年 40%」的成因之一）。
func ReasoningRequested(opts ChatOptions) bool {
	body := make(map[string]any)
	ApplyReasoningFields(body, opts)
	enabled := false

	if thinking, ok := body["thinking"].(map[string]any); ok {
		kind, _ := thinking["type"].(string)
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "disabled", "none", "off":
			return false
		case "enabled", "adaptive":
			enabled = true
		}
	}

	// 扁平字段是真正生效的那个（见 ApplyReasoningFields 的实测说明）。
	//
	// 这里**不能**再用「枚举已知档位」来判定：未知值现在会被收敛成 high 并
	// 真的让上游思考，若仍按白名单判，这类样本会被判成「客户端没要推理」而
	// 排除出推理缺失率，等于「思考消失」永远不告警。
	// 只要不是明确的关闭关键词、且确实写进了 body，就算要求了推理。
	if effort, ok := body["reasoning_effort"].(string); ok {
		switch strings.ToLower(strings.TrimSpace(effort)) {
		case "none", "disabled", "off":
			return false
		case "":
			// 没写进 body（客户端没传），不算要求推理。
		default:
			enabled = true
		}
	}

	return enabled
}

func NormalizeToolChoice(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || trimmed == "<nil>" {
			return nil
		}
		return trimmed
	case map[string]any:
		typ := strings.ToLower(strings.TrimSpace(fmt.Sprint(v["type"])))
		switch typ {
		case "auto", "none", "required":
			return typ
		case "function":
			// 上游不接受 forced-function 对象；回退 auto 以保持 tools 可用。
			return "auto"
		default:
			if typ != "" && typ != "<nil>" {
				return typ
			}
		}
	}
	return nil
}

func randomUUID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func validHeaderValue(value string) bool {
	for _, r := range value {
		if r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func filterValidExtraHeaders(in map[string]string) map[string]string {
	if len(in) == 0 {
		return in
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		key := strings.TrimSpace(k)
		if key == "" || strings.TrimSpace(v) == "" || !validHeaderName(key) || !validHeaderValue(v) {
			continue
		}
		out[key] = v
	}
	return out
}

func legacyExtraHeaderAllowed(key, value string) bool {
	if !validHeaderName(key) || !validHeaderValue(value) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(key))
	if wireProtectedHeaders[lower] || wireNoSendHeaders[lower] {
		return false
	}
	switch lower {
	case "host", "cookie", "set-cookie", "proxy-authorization", "content-length", "transfer-encoding", "connection", "upgrade", "te", "trailer":
		return false
	}
	if isSensitiveForwardHeader(lower) {
		return false
	}
	if strings.HasPrefix(lower, "x-no-") || strings.HasPrefix(lower, "x-wb-") || strings.HasPrefix(lower, "x-stainless-") || strings.HasPrefix(lower, "x-expert-") {
		return false
	}
	return true
}

func (c *Client) BuildProtocolDirectHeaders(opts ChatOptions) (http.Header, RequestTrace) {
	if c.effectiveWireProfile(opts) == config.WireProfileWorkBuddyCLI {
		opts.ExtraHeaders = filterValidExtraHeaders(opts.ExtraHeaders)
		ids := c.resolveWireIDs(opts, time.Now())
		return c.buildWorkBuddyCLIHeaders(opts, ids)
	}
	requestID := strutil.RandomHex(16)
	messageID := strutil.RandomHex(16)
	conversationID := strings.TrimSpace(opts.ConversationID)
	if conversationID == "" {
		conversationID = randomUUID()
	}
	trace := RequestTrace{
		ConversationID:        conversationID,
		ConversationRequestID: requestID,
		MessageID:             messageID,
	}
	ideVersion := strutil.First(c.IDEVersion, config.DefaultIDEVersion)
	headers := http.Header{}
	headers.Set("Accept", "text/event-stream, application/json")
	headers.Set("Content-Type", "application/json")
	headers.Set("X-Requested-With", "XMLHttpRequest")
	headers.Set("X-Agent-Intent", "craft")
	headers.Set("X-IDE-Type", "CLI")
	headers.Set("X-IDE-Name", "CLI")
	headers.Set("X-IDE-Version", ideVersion)
	headers.Set("X-Domain", ResolveProtocolDirectDomain(opts))
	// 上游 /v3/config 拒绝纯 "CLI/<ver>"（12403：UA 版本解析失败）。
	// 官方格式同时包含 CLI 与 CodeBuddy 版本段。
	headers.Set("User-Agent", fmt.Sprintf("CLI/%s CodeBuddy/%s", ideVersion, ideVersion))
	headers.Set("X-Product", "SaaS")
	headers.Set("X-User-Id", strutil.First(opts.UserID, "anonymous"))
	// 官方 CLI 会话 ID 使用大写 UUID。
	headers.Set("X-Conversation-ID", conversationID)
	headers.Set("X-Conversation-Request-ID", requestID)
	headers.Set("X-Conversation-Message-ID", messageID)
	headers.Set("X-Request-ID", messageID)
	if config.NormalizeProduct(opts.Product) == "workbuddy" {
		headers.Set("X-IDE-Type", "VSCode")
		headers.Set("X-IDE-Name", "VSCode")
		headers.Set("X-IDE-Version", config.DefaultWorkBuddyIDEVersion)
		headers.Set("X-Product-Version", config.DefaultWorkBuddyProductVer)
		headers.Set("X-Env-ID", "production")
		headers.Set("User-Agent", fmt.Sprintf("VSCode/%s WorkBuddy/%s", config.DefaultWorkBuddyIDEVersion, config.DefaultWorkBuddyProductVer))
	}
	if opts.EnterpriseID != "" {
		headers.Set("X-Enterprise-Id", opts.EnterpriseID)
		headers.Set("X-Tenant-Id", strutil.First(opts.TenantID, opts.EnterpriseID))
	}
	if opts.DepartmentFullName != "" {
		headers.Set("X-Department-Info", opts.DepartmentFullName)
	}
	if token := strings.TrimSpace(opts.BearerToken); token != "" {
		headers.Set("Authorization", "Bearer "+token)
	}
	for k, v := range opts.ExtraHeaders {
		key := strings.TrimSpace(k)
		if key == "" || strings.TrimSpace(v) == "" || !legacyExtraHeaderAllowed(key, v) {
			continue
		}
		headers.Set(key, v)
	}
	for _, k := range sortedExtraHeaderKeys(opts.TrustedExtraHeaders) {
		v := opts.TrustedExtraHeaders[k]
		key := strings.TrimSpace(k)
		if key == "" || strings.TrimSpace(v) == "" || !validHeaderName(key) || !validHeaderValue(v) {
			continue
		}
		if isSensitiveForwardHeader(strings.ToLower(key)) {
			continue
		}
		headers.Set(key, v)
	}
	return headers, trace
}

func NormalizeMessageRole(role string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	switch role {
	case "", "human", "ai":
		return "user"
	case "developer":
		// OpenAI/Claude Code/ZCode 的 "developer" 会进 system 再被折叠进 user。
		return "system"
	default:
		return role
	}
}

const canonicalUpstreamSystem = "You are a helpful coding assistant."

func EnsureUpstreamMessages(messages []map[string]any) []map[string]any {
	return EnsureUpstreamMessagesWith(messages, false, nil, nil)
}

// reusableMessageKeys 是重建路径「会原样写出」的键集合。
//
// 白名单而非黑名单：出现任何不认识的键就退回重建路径 —— 重建路径会把
// 它丢掉，复用原 map 却会带出去，那是行为差异。
var reusableMessageKeys = map[string]bool{
	"role":              true,
	"content":           true,
	"tool_calls":        true,
	"tool_call_id":      true,
	"name":              true,
	"reasoning_content": true, // 仅 assistant 且为字符串时才允许（见下）
}

// canReuseMessages 判断能否跳过逐条重建。
//
// 判定必须与重建路径的**输出**严格一致：只要有一条 message 的形态
// 会让重建结果与原 map 不同，就返回 false 走老路径。快路径只省分配，
// 绝不改变行为。
func canReuseMessages(messages []map[string]any, keepSystem bool, strip *StripConfig, reasoningReplay bool) bool {
	stripOn := strip != nil && strip.Enabled
	for _, message := range messages {
		rawRole := fmt.Sprint(message["role"])
		role := NormalizeMessageRole(rawRole)
		// 重建路径会把角色改写成规范形式；原样返回就改不了
		if role != rawRole {
			return false
		}
		// 只允许白名单内的键
		for key := range message {
			if !reusableMessageKeys[key] {
				return false
			}
		}
		// fold 模式要把 system 抽出来重排
		if role == "system" && !keepSystem {
			return false
		}
		// content 必须是字符串：数组/对象会被 normalizeContent 改结构
		content, isStr := message["content"].(string)
		if !isStr {
			return false
		}
		// 剥离开启时，必须确认「剥离不会改动这条正文」，否则要走重建路径。
		//
		// stripText 未命中时返回同一个 string（零拷贝），所以这里可以直接
		// 比较字符串是否发生变化。system 与 assistant 是唯一两个会被剥离
		// 的角色（见 EnsureUpstreamMessagesWithReplay），判定也只对它们做。
		if stripOn && (role == "system" || role == "assistant") {
			skip := role == "assistant" && strip.SkipAssistant
			if !skip {
				if out, _, changed := stripText(content, strip); changed || out != content {
					return false
				}
			}
		}
		// tool 输出以 '[' 开头时 NormalizeToolOutput 会尝试解析图片数组
		if role == "tool" && strings.HasPrefix(strings.TrimSpace(content), "[") {
			return false
		}
		// 空正文会被重建路径丢弃（除非带 tool_calls 或 tool_call_id）
		if strings.TrimSpace(content) == "" {
			hasCalls := len(asAnySlice(message["tool_calls"])) > 0
			if !hasCalls && message["tool_call_id"] == nil {
				return false
			}
			// 空的 tool-assistant 会被 mergeConsecutiveToolAssistants 合并
			if role == "assistant" && hasCalls {
				return false
			}
		}
		// reasoning_content 只有 assistant 且为字符串时才是「原样带出」
		if v, ok := message["reasoning_content"]; ok {
			if !reasoningReplay || role != "assistant" {
				return false
			}
			if _, isStr := v.(string); !isStr {
				return false
			}
			if v == "" {
				return false // 重建路径不写空串
			}
		}
	}
	return true
}

// EnsureUpstreamMessagesWith 规整客户端消息。
//
// keepSystem=false（默认，fold 模式）：把客户端 system/developer 折叠进第一条
// user 的 <client_instructions>，首条换成 canonicalUpstreamSystem。这是历史行为，
// 用于绕开上游 11128（竞品 CLI 指纹扫描）。
//
// keepSystem=true（auto/keep/strip 模式）：system 保持原 role 与原位置，
// 但仍然执行空消息丢弃 / mergeConsecutiveToolAssistants / PromoteToolImages /
// NormalizeToolOutput —— 少做任何一步都会换来上游 11148 或图片丢失。
//
// strip 非 nil 且 Enabled 时，对 system 与 assistant 的文本做指纹剥离
// （见 identity_strip.go）：开头身份句 + 任意位置段落指纹。
// 只影响 system/assistant，不动 user/assistant 的工具调用/tool 输出。
// 剥离发生在 trim 判空**之后**：剥空的 system 仍会作为空 content 消息保留，
// 不会被这里丢弃 —— 实测上游接受空 system，且保留它可避免 global 站补
// canonical 的兜底注入。
func EnsureUpstreamMessagesWith(messages []map[string]any, keepSystem bool, strip *StripConfig, report *StripReport) []map[string]any {
	return EnsureUpstreamMessagesWithReplay(messages, keepSystem, strip, report, true)
}

// EnsureUpstreamMessagesWithReplay 同上，但可以显式控制是否回传历史 thinking。
//
// reasoningReplay 为 true 时，assistant 消息上的 reasoning_content 原样带上。
//
// 为什么默认必须回传（DeepSeek Thinking Mode 规范原文）：
//   - 请求带 tools：所有历史轮次的 reasoning_content 必须回传，否则 API 返回 400；
//   - 请求不带 tools：不必回传，传了也会被忽略。
//
// 我们是工具调用密集的网关（单请求常见 200+ 条 message、13+ 个 tool），
// 此前一律删掉这个字段。实测 CodeBuddy 上游没有因此报 400，但那是它的
// 宽松实现，不是规范 —— 一旦收紧就会全线失败，所以按规范做。
//
// 只透传 reasoning_content：OpenRouter 的 reasoning / reasoning_details
// 是不同形态的结构化字段，混进来会把命名空间搞乱。
func EnsureUpstreamMessagesWithReplay(messages []map[string]any, keepSystem bool, strip *StripConfig, report *StripReport, reasoningReplay bool) []map[string]any {
	// 快路径：形态与「重建后的结果」完全一致时，直接复用原切片。
	//
	// 为什么值得做：重建路径为每条 message 新建一个 map 做浅拷贝。一个
	// 200 轮历史的 agent 请求有 600+ 条 message，等于 600+ 次 map 分配，
	// 而内容与原始 map 完全相同。压测显示大请求的 CPU 主要花在这里。
	if canReuseMessages(messages, keepSystem, strip, reasoningReplay) {
		return messages
	}
	var (
		instructions []string
		rest         []map[string]any
	)
	for _, message := range messages {
		role := NormalizeMessageRole(fmt.Sprint(message["role"]))
		item := map[string]any{"role": role}
		if toolCalls, ok := message["tool_calls"]; ok {
			if normalized := asAnySlice(toolCalls); len(normalized) > 0 {
				item["tool_calls"] = normalized
			}
		}
		if id, ok := message["tool_call_id"]; ok {
			item["tool_call_id"] = id
		}
		if name, ok := message["name"]; ok {
			item["name"] = name
		}
		if role == "tool" {
			item["content"] = NormalizeToolOutput(message["content"])
		} else {
			item["content"] = normalizeContent(message["content"])
		}
		// assistant 正文也是上游 11128 的扫描面：2026-11-17 实弹确认，
		// assistant 里出现 @ 段指纹（子串）或开头身份句（前缀）都会被拦，
		// 而折叠 system 救不了它（折叠后仍然 400）。只有显式启用剥离的
		// 档位（auto / strip）会挂 Strip；keep / fold 不挂，保持原样。
		// SkipAssistant=true 时跳过这一段：system 仍照剥，只是不动历史输出
		// （被污染的会话会因此回到「永久 502」，这是关掉它的已知代价）。
		if role == "assistant" && strip != nil && strip.Enabled && !strip.SkipAssistant {
			if stripped, changed := stripContent(item["content"], strip, report, false); changed {
				item["content"] = stripped
			}
		}
		// 历史 thinking 原样回传（见函数开头关于 DeepSeek 规范的说明）。
		//
		// 位置在剥离之后：thinking 不在上游 11128 的扫描面上（实弹只扫
		// system 与 assistant 正文），所以它既不参与剥离，也不该被剥离影响。
		if reasoningReplay && role == "assistant" {
			if thinking, ok := message["reasoning_content"]; ok {
				if text, ok := thinking.(string); ok && text != "" {
					item["reasoning_content"] = text
				}
			}
		}
		hasToolCalls := len(asAnySlice(item["tool_calls"])) > 0
		if messageContentEmpty(item["content"]) && !hasToolCalls && item["tool_call_id"] == nil {
			continue
		}
		if role == "system" {
			if keepSystem {
				if text := strings.TrimSpace(fmt.Sprint(item["content"])); text != "" && text != "<nil>" {
					// 剥离放在判空之后：保证剥空的 system 仍被保留。
					// isSystem=true：计入 SystemBytes，便于区分「system 被削」
					// 与「只动了 assistant 历史」。
					if stripped, changed := stripContent(item["content"], strip, report, true); changed {
						item["content"] = stripped
					}
					rest = append(rest, item)
				}
				continue
			}
			// 指纹口径对齐 gateway.systemPromptDigest：用**原始** message content
			// 经 SystemDigestText 得到文本，而不是 normalizeContent 后的 item content
			// 再 fmt.Sprint。结构化 system 在两种口径下文本表示不同，会让同一份输入
			// 在 keep / fold 两条事件里指纹 / SystemLen 分叉（见 SystemDigestText 注释）。
			if text := strings.TrimSpace(SystemDigestText(message["content"])); text != "" && text != "<nil>" {
				instructions = append(instructions, text)
			}
			continue
		}
		rest = append(rest, item)
	}
	rest = PromoteToolImages(mergeConsecutiveToolAssistants(rest))
	if keepSystem || len(instructions) == 0 {
		return rest
	}
	out := make([]map[string]any, 0, len(rest)+2)
	out = append(out, map[string]any{"role": "system", "content": canonicalUpstreamSystem})
	out = append(out, foldClientInstructions(rest, strings.Join(instructions, "\n\n"))...)
	return out
}

func messageContentEmpty(content any) bool {
	switch v := content.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	default:
		if asAnySlice(v) != nil {
			// 数组内容经 normalizeContent 归一化：纯空白 text 块会塌缩为
			// 空白字符串；含图片等结构化块时仍保留非空数组。
			switch norm := normalizeContent(v).(type) {
			case string:
				return strings.TrimSpace(norm) == ""
			case []any:
				return len(norm) == 0
			default:
				return false
			}
		}
		return false
	}
}

func isEmptyToolAssistant(msg map[string]any) bool {
	return fmt.Sprint(msg["role"]) == "assistant" &&
		messageContentEmpty(msg["content"]) &&
		len(asAnySlice(msg["tool_calls"])) > 0
}

// mergeConsecutiveToolAssistants 把连续的空正文 assistant.tool_calls 合成一条。
// flash 系上游拒收「多条空 assistant + 后置集中 tool」（11148）；交错 A/T 与带正文的 assistant 不动。
func mergeConsecutiveToolAssistants(msgs []map[string]any) []map[string]any {
	if len(msgs) < 2 {
		return msgs
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, msg := range msgs {
		if len(out) > 0 && isEmptyToolAssistant(out[len(out)-1]) && isEmptyToolAssistant(msg) {
			prev := out[len(out)-1]
			prev["tool_calls"] = append(asAnySlice(prev["tool_calls"]), asAnySlice(msg["tool_calls"])...)
			continue
		}
		out = append(out, msg)
	}
	return out
}

func wrapClientInstructions(text string) string {
	return "<client_instructions>\n" + strings.TrimSpace(text) + "\n</client_instructions>"
}

// foldClientInstructions 把客户端 system/developer 挪到第一条 user 前面。
// 上游 11128 扫的是 system 里的竞品 CLI 指纹；user 原文必须保留。
func foldClientInstructions(rest []map[string]any, instructions string) []map[string]any {
	wrapped := wrapClientInstructions(instructions)
	for i, m := range rest {
		if fmt.Sprint(m["role"]) != "user" {
			continue
		}
		if text, ok := m["content"].(string); ok {
			rest[i]["content"] = wrapped + "\n\n" + text
			return rest
		}
		out := make([]map[string]any, 0, len(rest)+1)
		out = append(out, rest[:i]...)
		out = append(out, map[string]any{"role": "user", "content": wrapped})
		out = append(out, rest[i:]...)
		return out
	}
	return append([]map[string]any{{"role": "user", "content": wrapped}}, rest...)
}

func flattenContent(content any) any {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		structured := false
		for _, part := range v {
			m, ok := part.(map[string]any)
			if !ok {
				parts = append(parts, fmt.Sprint(part))
				continue
			}
			typ, _ := m["type"].(string)
			if typ != "" && typ != "text" {
				structured = true
				break
			}
			if text, ok := m["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		if structured {
			return v
		}
		return strings.Join(parts, "")
	default:
		return fmt.Sprint(v)
	}
}

func (c *Client) Complete(ctx context.Context, opts ChatOptions) (Result, error) {
	started := time.Now()
	if len(opts.ExtraHeaders) > 0 {
		opts.ExtraHeaders = filterValidExtraHeaders(opts.ExtraHeaders)
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = "auto"
	}
	wireProfile := c.effectiveWireProfile(opts)
	var wireIDs WireIDs
	if wireProfile == config.WireProfileWorkBuddyCLI {
		// 用入站原始消息派生 ID/步序/轮次；重试（相同 opts）复用同一组 ID。
		wireIDs = c.resolveWireIDs(opts, started)
	}
	// CodeBuddy protocol_direct 拒绝非流式 chat（11101）。始终上游流式；
	// 需要 JSON 的调用方仍通过 readSSE 聚合成 Turn。
	messages := EnsureUpstreamMessagesWithReplay(opts.Messages, opts.KeepSystem, opts.Strip, opts.StripReport, opts.ReasoningReplay)
	// 临时开关：system 原样保留，同时复制一份进第一条 user。
	// 放在剥离之后 —— 确保复制的是已剥离干净的版本，否则 user 副本
	// 会带上刚删掉的指纹，等于让剥离白做。
	if opts.EchoSystemToUser && opts.KeepSystem {
		messages = echoSystemIntoFirstUser(messages)
	}
	// global 要求首条必须是 system；显式 domestic 保持既有 payload 不变。
	// 空 site 按 global 处理（config.NormalizeSite("") 默认归 global）。
	if config.NormalizeSite(opts.Site) == "global" && len(messages) > 0 &&
		NormalizeMessageRole(fmt.Sprint(messages[0]["role"])) != "system" {
		out := make([]map[string]any, 0, len(messages)+1)
		out = append(out, map[string]any{"role": "system", "content": canonicalUpstreamSystem})
		messages = append(out, messages...)
	}
	// PromptTokens 在拿到 usage 后才能填，所以先在 Complete 返回前回填。
	// 这里不填：见 completeFingerprint 的注释。
	//
	// 每次尝试都从干净的出站态开始：共用 IO 指针的重试里，
	// 上一次尝试可能已经填过 Out* 并把 OutObserved 置 true，
	// 若这一次在 len 检查处早退，记录会带着上一轮的旧值。
	//
	// 语义：最终记录保留**最后一次尝试**的出站态，与 SystemForm /
	// Degraded（同样取最后一轮）一致。
	//
	// 「第 1 次出站有值、第 2 次在 len 检查处早退」这种掩蔽在当前重试
	// 集合里不可达：重试只有「同号重连（messages 完全相同）」与
	// 「11128 后 fold 重试（KeepSystem true→false，消息只增不减）」两种，
	// 构造不出「非空 → 空」的转变。若将来新增了会缩减消息的重试路径，
	// 必须在这里重新评估。
	if opts.IOReport != nil {
		opts.IOReport.OutMessages = 0
		opts.IOReport.OutBytes = 0
		opts.IOReport.OutSystemLen = 0
		opts.IOReport.OutObserved = false
	}
	if len(messages) == 0 {
		return Result{}, fmt.Errorf("CodeBuddy chat completion failed: no valid messages after normalization")
	}
	// 出站统计放在 len 检查**之后**：消息全被过滤成空时请求根本没发出去，
	// 此时不该产生任何出站统计（OutMessages=0 会被 I3/I4 误读成「丢光了」）。
	//
	// 统计本身仍必须放在所有改写之后（剥离 / echo / fold / system 注入），
	// 否则量到的是中间态，I3/I4 会把合法的策略变换当成丢失。
	//
	// 同时置 OutObserved：它是「出站确实发生过」的唯一显式证据 ——
	// 上游 5xx/429/流中断这类失败，出站是发生过的，Out* 已填充，
	// 那些路径上的「条数变少」是真缺陷，必须继续判。
	//
	// 只填出站侧（in 传 nil）：入站侧在网关入口已由 primeInboundIO 填好。
	if opts.IOReport != nil {
		FillMessagesIO(opts.IOReport, nil, messages)
		opts.IOReport.OutObserved = true
	}
	body := map[string]any{
		"model":    model,
		"messages": messages,
		"stream":   true,
	}
	body["stream_options"] = map[string]any{"include_usage": true}
	if opts.Temperature != nil {
		body["temperature"] = *opts.Temperature
	}
	if opts.TopP != nil {
		body["top_p"] = *opts.TopP
	}
	if opts.MaxCompletionTokens > 0 {
		// 上游协议只保证识别 max_tokens；保留同值的新字段以兼容其他网关。
		body["max_tokens"] = opts.MaxCompletionTokens
		if wireProfile != config.WireProfileWorkBuddyCLI {
			body["max_completion_tokens"] = opts.MaxCompletionTokens
		}
	}
	if opts.Tools != nil {
		// 客户端可能送来「裸属性字典」形状的 parameters（顶层直接是属性名、
		// required:true 写在属性里）。这种定义上游会以 400 code 11129
		// 「invalid function call parameters」拒收——实测 automation_task_create
		// 只要带上就让整轮请求失败，与对话内容无关。合法 schema 原样透传。
		if tools, changed := SanitizeToolSchemas(asSlice(opts.Tools)); len(changed) > 0 {
			logSanitizedToolSchemas(c.Log, changed)
			body["tools"] = tools
		} else {
			body["tools"] = opts.Tools
		}
	}
	if choice := NormalizeToolChoice(opts.ToolChoice); choice != nil {
		body["tool_choice"] = choice
	}
	ApplyReasoningFields(body, opts)
	var payload []byte
	var err error
	if wireProfile == config.WireProfileWorkBuddyCLI {
		// 保留调用方显式 extra_vars 与其它未归一字段（只补缺，不覆盖）。
		if len(opts.ExtraVars) > 0 {
			body["extra_vars"] = cloneAnyMap(opts.ExtraVars)
		}
		for k, v := range opts.ExtraFields {
			if strings.TrimSpace(k) == "" {
				continue
			}
			// prompt_cache_key 只允许由 workbuddy-cli 的显式策略按账号隔离派生；
			// 客户端原始字段默认不透传（防止 ExtraFields 绕过默认策略）。
			if strings.EqualFold(strings.TrimSpace(k), "prompt_cache_key") {
				continue
			}
			if _, exists := body[k]; !exists {
				body[k] = v
			}
		}
		if opts.PromptCacheKey != "" && c.wire.promptCacheKeyPassthrough {
			if key := c.outboundPromptCacheKey(opts.UserID, opts.PromptCacheKey); key != "" {
				body["prompt_cache_key"] = key
			}
		}
		decorateWorkBuddyCLIBody(body, opts, wireIDs, RegionOf(opts), c.wire.growthEvent)
		payload, err = marshalJSONNoEscape(body)
	} else {
		payload, err = json.Marshal(body)
	}
	if err != nil {
		return Result{}, err
	}
	endpoint := ResolveProtocolDirectEndpoint(opts)
	domain := ResolveProtocolDirectDomain(opts)
	region := RegionOf(opts)
	if !AllowedUpstreamURL(endpoint) {
		return Result{}, fmt.Errorf("CodeBuddy chat completion blocked: endpoint is not an allowed upstream URL")
	}

	if opts.IOReport != nil {
		effort, _ := body["reasoning_effort"].(string)
		opts.IOReport.UpstreamReasoningEfforts = append(opts.IOReport.UpstreamReasoningEfforts, effort)
	}
	send := func(data []byte, gzipEncoding bool) (*http.Response, RequestTrace, error) {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
		if reqErr != nil {
			return nil, RequestTrace{}, reqErr
		}
		var headers http.Header
		var trace RequestTrace
		if wireProfile == config.WireProfileWorkBuddyCLI {
			headers, trace = c.buildWorkBuddyCLIHeaders(opts, wireIDs)
			if gzipEncoding {
				headers.Set("Content-Encoding", "gzip")
			}
		} else {
			headers, trace = c.BuildProtocolDirectHeaders(opts)
		}
		req.Header = headers
		resp, doErr := c.For(opts.Proxy).Do(req)
		return resp, trace, doErr
	}
	useGzip := false
	wirePayload := payload
	if wireProfile == config.WireProfileWorkBuddyCLI && len(payload) > 0 && !c.wire.gzipDisabled && !c.gzipDisabledAt(started.UnixMilli()) {
		if compressed, gzErr := gzipCompress(payload); gzErr == nil {
			wirePayload = compressed
			useGzip = true
		} else if logger := c.Log; logger != nil {
			logger.Warn("workbuddy request body gzip failed; sending plaintext", "error", gzErr.Error())
		}
	}
	resp, trace, err := send(wirePayload, useGzip)
	if err != nil {
		return Result{}, fmt.Errorf("CodeBuddy chat completion transport error: %w [region=%s site=%s endpoint=%s domain=%s model=%s]", err, region, config.NormalizeSite(opts.Site), endpoint, domain, model)
	}
	var preReadBody []byte
	preRead := false
	if useGzip && (resp.StatusCode == http.StatusUnsupportedMediaType || resp.StatusCode == http.StatusBadRequest) {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		_ = resp.Body.Close()
		if isGzipParseFailure(resp.StatusCode, raw) {
			// 记住开关，后续请求直接走明文；仅重试一次。禁用时间点用于冷却到期判断。
			c.markGzipDisabled(time.Now().UnixMilli())
			if logger := c.Log; logger != nil {
				logger.Warn("workbuddy upstream rejected gzip body; retrying plaintext", "status", resp.StatusCode, "endpoint", endpoint)
			}
			resp, trace, err = send(payload, false)
			if err != nil {
				return Result{}, fmt.Errorf("CodeBuddy chat completion transport error: %w [region=%s site=%s endpoint=%s domain=%s model=%s]", err, region, config.NormalizeSite(opts.Site), endpoint, domain, model)
			}
		} else {
			preReadBody = raw
			preRead = true
		}
	}
	// Record only the final response protocol (gzip fallback retries are not
	// double-counted) for WireProfile canary diagnostics.
	c.recordResponseProto(resp)
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw := preReadBody
		if !preRead {
			raw, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		}
		msg := extractErrorMessage(raw, resp.StatusCode)
		c.logUpstreamFailure(msg, resp.StatusCode, body, opts, endpoint, domain, region, model)
		return Result{}, &ChatError{
			Status:     resp.StatusCode,
			RetryAfter: resp.Header.Get("Retry-After"),
			Msg:        SanitizeErrorText(fmt.Sprintf("CodeBuddy chat completion failed with %d: %s [region=%s site=%s endpoint=%s domain=%s model=%s]", resp.StatusCode, msg, region, config.NormalizeSite(opts.Site), endpoint, domain, model), MaxErrorBytes),
		}
	}

	result, err := c.readSSE(resp.Body, opts)
	if err != nil {
		return result, err
	}
	if len(result.Turn.Errors) > 0 {
		msg := SanitizeErrorText(result.Turn.Errors[0], MaxErrorBytes)
		c.logUpstreamFailure(msg, resp.StatusCode, body, opts, endpoint, domain, region, model)
		return result, fmt.Errorf("%s", msg)
	}
	if result.Turn.Delivered && result.Turn.truncatedTools {
		return result, fmt.Errorf("CodeBuddy upstream truncated tool call arguments")
	}
	// 上游软截断：生成中途被中止，但流以合成的 finish_reason=stop + [DONE]
	// 收尾——零正文、零工具调用、usage 全零。反代视角是"成功完成"，agent 收到
	// 的却是空回合，会话无声停死。判废标准沿用 OpenAI Agents SDK 的空回合校验
	// 一族（SDK 本身仍放行 stop 形态的空回合，这里补上）；content_filter /
	// refusal 属合法噤声，不判废。
	if isEmptyCompletedTurn(result.Turn) {
		// 诊断计数只进 WARN 日志，绝不进错误串：下游的重试/冷却判定是
		// Contains 型子串匹配（11101/11140/429/502...），裸数字可能伪造命中。
		c.logUpstreamFailure(fmt.Sprintf("empty completed turn (finish=%q thinking_len=%d usage_prompt=%d)",
			result.Turn.StopReason, len(result.Turn.Thinking), result.Turn.Usage.PromptTokens),
			resp.StatusCode, body, opts, endpoint, domain, region, model)
		return Result{}, fmt.Errorf("CodeBuddy chat completion upstream aborted with empty completed turn (finish=%q) [region=%s site=%s endpoint=%s domain=%s model=%s]",
			result.Turn.StopReason, region, config.NormalizeSite(opts.Site), endpoint, domain, model)
	}
	result.DurationMs = time.Since(started).Milliseconds()
	result.Status = resp.StatusCode
	result.Model = model
	result.Trace = trace
	// 分词器指纹需要「上游返回的 prompt_tokens」与「入站字符成分」配对。
	// 两者都只有到这里才齐，所以在返回前一次性写进共享指针。
	if opts.IOReport != nil {
		opts.IOReport.PromptTokens = result.Turn.Usage.PromptTokens
	}
	if wireProfile == config.WireProfileWorkBuddyCLI && opts.WireIDs == nil {
		// 成功完成后提交步状态：失败重试保持同一待提交 messageID/stepIndex，
		// 后续工具续步才会推进到 stepIndex+1 并引用上一步实际发出的 messageID。
		c.commitWireStep(strings.TrimSpace(opts.UserID), wireIDs.ConversationID, wireIDs.ConversationRequestID,
			wireMessagesFingerprint(opts.Messages), wireIDs.MessageID, time.Now().UnixMilli())
	}
	return result, nil
}

// logUpstreamFailure 在上游拒绝（非 2xx）或流中报错时输出归一化请求指纹（WARN）。
// 指纹脱敏：不含 token，也不输出任何消息/工具参数正文（只有字段形态、长度与哈希）；
// 需要排障正文时通过 FailureDumpDir 显式 opt-in。下游错误串保持不变。
func (c *Client) logUpstreamFailure(upstreamMsg string, status int, body map[string]any, opts ChatOptions, endpoint, domain, region, model string) {
	logger := slog.Default()
	if c != nil && c.Log != nil {
		logger = c.Log
	}
	fields := []any{
		"status", status,
		"upstreamMessage", strutil.Truncate(SanitizeErrorText(upstreamMsg, MaxErrorBytes), 300),
		"region", region,
		"site", config.NormalizeSite(opts.Site),
		"endpoint", endpoint,
		"domain", domain,
		"model", RedactSensitiveErrorText(model),
		"request", DescribeUpstreamBody(body),
	}
	// 上游 4xx 常常只回一句「invalid function call parameters」，而默认日志
	// 刻意不包含消息与 tool_calls.arguments 正文。
	// 需要排障时设 CODEBUDDY_PROXY_DUMP_FAILURES=<目录> 落一份完整请求体。
	if c != nil && status >= 400 {
		if dir := c.FailureDumpDir; dir != "" {
			if path, dumpErr := dumpUpstreamFailure(dir, status, body, upstreamMsg); dumpErr != nil {
				fields = append(fields, "dumpError", dumpErr.Error())
			} else if path != "" {
				fields = append(fields, "dump", path)
			}
		}
	}
	logger.Warn("codebuddy upstream failure", fields...)
}

// DescribeUpstreamBody 返回归一化上游请求体的脱敏指纹。
// 上游 4xx/5xx（11128/11101 等）排障时，直接看出可疑字段与消息形态。
func DescribeUpstreamBody(body map[string]any) map[string]any {
	fp := map[string]any{}
	if len(body) == 0 {
		return fp
	}
	fp["model"] = RedactSensitiveErrorText(fmt.Sprint(body["model"]))
	if v, ok := body["temperature"]; ok && v != nil {
		fp["temperature"] = fmt.Sprint(v)
	}
	if v, ok := body["top_p"]; ok && v != nil {
		fp["top_p"] = fmt.Sprint(v)
	}
	if v, ok := body["max_completion_tokens"]; ok && v != nil {
		fp["max_completion_tokens"] = fmt.Sprint(v)
	}
	if v, ok := body["max_tokens"]; ok && v != nil {
		fp["max_tokens"] = fmt.Sprint(v)
	}
	if choice, ok := body["tool_choice"]; ok && choice != nil {
		fp["tool_choice"] = strutil.Truncate(fmt.Sprint(choice), 80)
	}
	if reasoning, ok := body["reasoning"]; ok && reasoning != nil {
		fp["reasoning"] = strutil.Truncate(fmt.Sprint(reasoning), 200)
	}
	if effort, ok := body["reasoning_effort"]; ok && effort != nil {
		fp["reasoning_effort"] = fmt.Sprint(effort)
	}
	if thinking, ok := body["thinking"]; ok && thinking != nil {
		fp["thinking"] = strutil.Truncate(fmt.Sprint(thinking), 200)
	}
	if tools, ok := body["tools"]; ok && tools != nil {
		names := toolNames(tools)
		fp["toolsCount"] = len(names)
		if len(names) > 0 {
			fp["toolNames"] = names
		}
		if raw, err := json.Marshal(tools); err == nil {
			fp["toolsJSONLen"] = len(raw)
		}
	}
	msgs := toMessageList(body["messages"])
	roles := make([]string, 0, len(msgs))
	details := make([]map[string]any, 0, len(msgs))
	totalChars := 0
	for _, msg := range msgs {
		role := fmt.Sprint(msg["role"])
		roles = append(roles, role)
		detail := map[string]any{"role": role}
		switch content := msg["content"].(type) {
		case string:
			totalChars += len(content)
			detail["contentKind"] = "string"
			detail["contentLen"] = len(content)
			if content != "" {
				sum := sha256.Sum256([]byte(content))
				detail["contentHash"] = fmt.Sprintf("%x", sum[:8])
			}
		case []any:
			detail["contentKind"] = "structured_array"
			detail["contentLen"] = len(content)
			detail["partTypes"] = partTypes(content)
		case nil:
			detail["contentKind"] = "nil"
		default:
			detail["contentKind"] = fmt.Sprintf("%T", content)
		}
		if tc := asAnySlice(msg["tool_calls"]); len(tc) > 0 {
			detail["toolCallsCount"] = len(tc)
			detail["toolCallNames"] = toolNames(tc)
		}
		if id, ok := msg["tool_call_id"]; ok && strutil.First(fmt.Sprint(id)) != "" {
			detail["hasToolCallID"] = true
		}
		if name, ok := msg["name"]; ok && strutil.First(fmt.Sprint(name)) != "" {
			detail["name"] = strutil.Truncate(fmt.Sprint(name), 80)
		}
		details = append(details, detail)
	}
	fp["messageCount"] = len(msgs)
	fp["roles"] = roles
	fp["messages"] = details
	fp["totalChars"] = totalChars
	return fp
}

func toMessageList(messages any) []map[string]any {
	switch v := messages.(type) {
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, raw := range v {
			if m, ok := raw.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func asAnySlice(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []map[string]any:
		out := make([]any, len(x))
		for i, m := range x {
			out[i] = m
		}
		return out
	default:
		return nil
	}
}

// toolNames 提取 tools / tool_calls 中的 function 名（只记名，不记参数）。
func toolNames(items any) []string {
	arr := asAnySlice(items)
	names := make([]string, 0, len(arr))
	for _, raw := range arr {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if fn, ok := m["function"].(map[string]any); ok {
			if name := strutil.First(fmt.Sprint(fn["name"])); name != "" {
				names = append(names, name)
				continue
			}
		}
		if name := strutil.First(fmt.Sprint(m["name"])); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func partTypes(parts []any) []string {
	types := make([]string, 0, len(parts))
	for _, part := range parts {
		if m, ok := part.(map[string]any); ok {
			types = append(types, strutil.First(fmt.Sprint(m["type"]), "map"))
			continue
		}
		types = append(types, fmt.Sprintf("%T", part))
	}
	return types
}

func (c *Client) readSSE(body io.Reader, opts ChatOptions) (Result, error) {
	acc := newAccumulator()
	fixer := newATXFixer()
	var guard *stallGuard
	if g := newStallGuard(body, c.StallTimeout, c.StallTimeoutAfterFirstByte); g != nil {
		guard = g
		defer g.timer.Stop()
		body = g
	}
	reader := bufio.NewReaderSize(body, 64*1024)
	var (
		eventCount int
		deltaCount int
		// sawContent：正文或工具增量是否解析到过。思考（thinking）不算——
		// agent 客户端只消费正文+工具，思考属辅助展示，思考流被掐后重放
		// 不会让用户看到重复内容。用途=断流重放的保守判定。
		// 用途=断流重放的保守判定（沿用原语义）。
		sawContent bool
		// delivered: 内容是否**真的下发给了客户端**（回调非空且该事件会被转发）。
		// 空回合判定用它；与 sawContent 分开，避免把"解析到但没下发"当成已交付。
		delivered bool
		// sawTerminal：收到过显式终止信号（finish_reason 帧、turn_ended 或 [DONE]）。
		// 缺它说明上游在生成途中以 FIN 收尾，不能把半截正文当完整回答。
		sawTerminal bool
		bytesRead   int64
		dataBuf     strings.Builder
	)
	flush := func() {
		data := strings.TrimSpace(dataBuf.String())
		dataBuf.Reset()
		if data == "" {
			return
		}
		if data == "[DONE]" {
			sawTerminal = true
			return
		}
		raw := []byte(data)
		// 热路径优先 typed OpenAI chunk，减少 map[string]any 分配；非 OpenAI 形态再回退。
		var events []Event
		var chunk openAISSEChunk
		if err := json.Unmarshal(raw, &chunk); err == nil && chunk.looksOpenAI() {
			// 上游回显的模型名：取首次出现的那个并锁定。
			// 不锁死的话，流中若有多个值（理论上不该有）会来回覆盖。
			if acc.upstreamModel == "" {
				acc.upstreamModel = strings.TrimSpace(chunk.Model)
			}
			events = eventsFromOpenAIChunk(chunk)
		} else {
			var payload any
			if err := json.Unmarshal(raw, &payload); err != nil {
				return
			}
			events = MapSSEEvent(payload)
		}
		for _, event := range events {
			// sawContent 有两个消费者，语义不同，必须分开记：
			//   1) 断流重放（readSSE 错误分支）：保守——只要解析到正文/工具就
			//      不重放，避免客户端看到重复内容（沿用原语义）。
			//   2) 空回合判定（Turn.Delivered）：严格——只有事件**真的下发给
			//      客户端**才算已交付。非流式无回调、chat 流式忽略 tool_call_delta，
			//      若用宽松口径会把截断工具导致的空回合放行成 200 空响应。
			switch event.Type {
			case "text_delta":
				if event.Text != "" {
					sawContent = true
					if opts.OnDelta != nil || opts.OnEvent != nil {
						delivered = true
					}
				}
			case "tool_use":
				sawContent = true
				if opts.OnEvent != nil {
					delivered = true
				}
			case "tool_call_delta":
				sawContent = true
				if opts.DeliverToolDeltas && opts.OnEvent != nil {
					delivered = true
				}
			case "turn_ended":
				sawTerminal = true
			}
			if event.Type == "text_delta" && event.Text != "" {
				event.Text = fixer.Feed(event.Text)
			}
			eventCount++
			acc.push(event)
			if opts.OnEvent != nil {
				opts.OnEvent(event)
			}
			if event.Type == "text_delta" && event.Text != "" {
				deltaCount++
				if opts.OnDelta != nil {
					opts.OnDelta(event.Text)
				}
			}
			if event.Type == "thinking_delta" && event.Text != "" && opts.OnThinkingDelta != nil {
				opts.OnThinkingDelta(event.Text)
			}
		}
	}
	for {
		line, err := readSSELine(reader, maxSSELineBytes)
		bytesRead += int64(len(line))
		if errors.Is(err, errSSELineTooLong) {
			if !delivered {
				return Result{}, fmt.Errorf("CodeBuddy chat completion stream: %w", err)
			}
			return Result{Turn: Turn{Delivered: delivered}}, fmt.Errorf("CodeBuddy chat completion stream after delivering content: %w", err)
		}
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				flush()
			} else if payload, ok := strings.CutPrefix(trimmed, "data:"); ok {
				payload = strings.TrimSpace(payload)
				if dataBuf.Len()+len(payload)+1 > maxSSEEventBytes {
					err := fmt.Errorf("SSE event data exceeds %d bytes: %w", maxSSEEventBytes, errSSELineTooLong)
					if !delivered {
						return Result{}, fmt.Errorf("CodeBuddy chat completion stream: %w", err)
					}
					return Result{Turn: Turn{Delivered: delivered}}, fmt.Errorf("CodeBuddy chat completion stream after delivering content: %w", err)
				}
				if dataBuf.Len() > 0 {
					dataBuf.WriteByte('\n')
				}
				dataBuf.WriteString(payload)
			}
		}
		if err == io.EOF {
			flush()
			// 上游以 FIN 正常关闭却没给终止帧：FinishReasonFromTurn 会补 stop，
			// 客户端会把半截回答当完整结果。首内容前可换号重放，已交付则显式报错。
			if !sawTerminal && (sawContent || delivered) {
				if !delivered {
					return Result{}, fmt.Errorf("CodeBuddy chat completion stream ended without terminal event before first content: %w", io.ErrUnexpectedEOF)
				}
				return Result{Turn: Turn{Delivered: delivered}}, fmt.Errorf("CodeBuddy chat completion stream truncated after delivering content: %w", io.ErrUnexpectedEOF)
			}
			break
		}
		if err != nil && guard != nil && guard.fired.Load() {
			// 上游假活（TCP 还在但不再吐字节）：未下发的缓存内容仍可换号重放。
			if !delivered {
				return Result{}, fmt.Errorf("CodeBuddy chat completion stream stalled before first content: %w", err)
			}
			return Result{Turn: Turn{Delivered: delivered}}, fmt.Errorf("CodeBuddy chat completion stream stalled after delivering content: %w", err)
		}
		if err != nil {
			// 上游流在任何正文/工具增量之前被传输层掐断（边缘空闲回收/连接重置）。
			// 此刻客户端最多只收到 role 起始帧、心跳注释与思考流（思考重复无害），
			// 重放不可见，交给服务层换号重试（见 reRetryNextAccount）。
			// 正文/工具已下发则不标记：重放会让客户端看到重复内容。
			if !sawContent {
				return Result{}, fmt.Errorf("CodeBuddy chat completion stream reset before first content: %w", err)
			}
			return Result{Turn: Turn{Delivered: delivered}}, err
		}
	}
	turn := acc.snapshot(func() string {
		return estimatePromptText(opts.Messages)
	})
	// 已交付状态必须带出 readSSE：即使 snapshot 过滤掉截断工具后为空，
	// 客户端也可能已经收到过增量。
	turn.Delivered = delivered
	return Result{
		Turn:          turn,
		Bytes:         bytesRead,
		EventCount:    eventCount,
		DeltaCount:    deltaCount,
		UpstreamModel: acc.upstreamModel,
	}, nil
}

// SSE 单行/单事件上限。单行允许整段大工具参数随一个 chunk 到达，但拒绝病态无换行流。
const (
	maxSSELineBytes  = 16 << 20
	maxSSEEventBytes = 64 << 20
)

var errSSELineTooLong = errors.New("SSE line exceeds limit")

// readSSELine 读取一行，但累计长度不超过 limit 就立即报错，避免 ReadString
// 把一条无换行的超大行完整读进内存。返回值与 bufio.Reader.ReadString 语义一致。
func readSSELine(r *bufio.Reader, limit int) (string, error) {
	frag, err := r.ReadSlice('\n')
	if err == nil || err != bufio.ErrBufferFull {
		if len(frag) > limit {
			return "", fmt.Errorf("%w: exceeds %d bytes", errSSELineTooLong, limit)
		}
		return string(frag), err
	}
	var b strings.Builder
	for {
		if b.Len()+len(frag) > limit {
			return "", fmt.Errorf("%w: exceeds %d bytes", errSSELineTooLong, limit)
		}
		b.Write(frag)
		if err != bufio.ErrBufferFull {
			return b.String(), err
		}
		frag, err = r.ReadSlice('\n')
	}
}

// openAISSEChunk 覆盖 protocol_direct 主流式帧，避免每事件 Unmarshal(map)。
type openAISSEChunk struct {
	// Model 是上游回显的模型名。用于 I8：与请求的模型不一致即说明
	// 上游替换了模型（或请求的是 auto 一族、由上游解析）。
	Model   string            `json:"model"`
	Choices []openAISSEChoice `json:"choices"`
	Usage   map[string]any    `json:"usage"`
}

type openAISSEChoice struct {
	Delta        *openAISSEDelta `json:"delta"`
	Message      *openAISSEDelta `json:"message"`
	FinishReason string          `json:"finish_reason"`
}

type openAISSEDelta struct {
	Content          any                 `json:"content"`
	Text             any                 `json:"text"`
	ReasoningContent any                 `json:"reasoning_content"`
	ToolCalls        []openAISSEToolCall `json:"tool_calls"`
}

type openAISSEToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (c openAISSEChunk) looksOpenAI() bool {
	return len(c.Choices) > 0 || c.Usage != nil
}

func eventsFromOpenAIChunk(chunk openAISSEChunk) []Event {
	events := make([]Event, 0, 2)
	if chunk.Usage != nil {
		if usageEvent := usageEventFromPayload(map[string]any{"usage": chunk.Usage}); usageEvent != nil {
			events = append(events, *usageEvent)
		}
	}
	if len(chunk.Choices) == 0 {
		return events
	}
	choice := chunk.Choices[0]
	delta := choice.Delta
	if delta == nil {
		delta = choice.Message
	}
	if delta != nil {
		if text := firstText(delta.Content, delta.Text); text != "" {
			events = append(events, Event{Type: "text_delta", Text: text, Source: "codebuddy_openai"})
		}
		if text := firstText(delta.ReasoningContent); text != "" {
			events = append(events, Event{Type: "thinking_delta", Text: text, Source: "codebuddy_openai"})
		}
		for _, tc := range delta.ToolCalls {
			events = append(events, Event{
				Type:           "tool_call_delta",
				Index:          tc.Index,
				ID:             tc.ID,
				Name:           tc.Function.Name,
				ArgumentsDelta: tc.Function.Arguments,
				Source:         "codebuddy_openai",
			})
		}
	}
	if finish := strings.TrimSpace(choice.FinishReason); finish != "" {
		stop := finish
		if finish == "tool_calls" {
			stop = "tool_use"
		}
		events = append(events, Event{Type: "turn_ended", StopReason: stop, Source: "codebuddy_openai"})
	}
	return events
}

func MapSSEEvent(payload any) []Event {
	data := unwrap(payload)
	if data == nil {
		if text := firstText(payload); text != "" {
			return []Event{{Type: "text_delta", Text: text, Source: "codebuddy_sse"}}
		}
		return nil
	}
	obj, ok := data.(map[string]any)
	if !ok {
		if text := firstText(data); text != "" {
			return []Event{{Type: "text_delta", Text: text, Source: "codebuddy_sse"}}
		}
		return nil
	}
	if usageEvent := usageEventFromPayload(obj); usageEvent != nil {
		events := []Event{*usageEvent}
		if _, hasChoices := obj["choices"]; hasChoices {
			events = append(events, mapOpenAIDelta(obj)...)
		}
		return events
	}
	if _, hasChoices := obj["choices"]; hasChoices {
		return mapOpenAIDelta(obj)
	}
	kind := strutil.First(
		fmt.Sprint(obj["sessionUpdate"]),
		fmt.Sprint(obj["type"]),
		fmt.Sprint(obj["event"]),
	)
	status := strutil.First(fmt.Sprint(obj["status"]), fmt.Sprint(obj["state"]))
	if kind != "tool_result" && (obj["error"] != nil || kind == "error" || isErrorStatus(status)) {
		return []Event{{Type: "upstream_error", Message: describeError(obj), Source: "codebuddy_sse"}}
	}
	switch kind {
	case "agent_message_chunk", "message", "text_delta", "delta":
		if text := firstText(obj["content"], obj["text"], obj["delta"], obj["message"]); text != "" {
			return []Event{{Type: "text_delta", Text: text, Source: "codebuddy_sse"}}
		}
	case "agent_thought_chunk", "thinking_delta":
		if text := firstText(obj["content"], obj["text"], obj["delta"], obj["thought"]); text != "" {
			return []Event{{Type: "thinking_delta", Text: text, Source: "codebuddy_sse"}}
		}
	case "tool_call", "tool_use":
		return []Event{{
			Type:   "tool_use",
			ID:     strutil.First(fmt.Sprint(obj["toolCallId"]), fmt.Sprint(obj["tool_call_id"]), fmt.Sprint(obj["id"]), "call_"+strutil.RandomHex(8)),
			Name:   strutil.First(fmt.Sprint(obj["name"]), fmt.Sprint(obj["title"]), fmt.Sprint(obj["toolName"]), fmt.Sprint(obj["tool"])),
			Input:  normalizeToolInput(obj["rawInput"], obj["input"], obj["arguments"], obj["args"]),
			Source: "codebuddy_sse",
		}}
	case "tool_call_delta":
		args, _ := obj["argumentsDelta"].(string)
		return []Event{{
			Type:           "tool_call_delta",
			Index:          intFrom(obj["index"]),
			ID:             strutil.First(fmt.Sprint(obj["toolCallId"]), fmt.Sprint(obj["tool_call_id"]), fmt.Sprint(obj["id"])),
			Name:           strutil.First(fmt.Sprint(obj["name"]), fmt.Sprint(obj["title"]), fmt.Sprint(obj["toolName"])),
			ArgumentsDelta: args,
			Input:          normalizeToolInput(obj["input"], obj["rawInput"]),
			Source:         "codebuddy_sse",
		}}
	case "session_end", "done", "completed", "agent_message_end":
		return []Event{{Type: "turn_ended", Source: "codebuddy_sse"}}
	}
	return nil
}

func mapOpenAIDelta(payload map[string]any) []Event {
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	choice, _ := choices[0].(map[string]any)
	delta, _ := choice["delta"].(map[string]any)
	if delta == nil {
		delta, _ = choice["message"].(map[string]any)
	}
	events := make([]Event, 0, 2)
	if text := firstText(delta["content"], delta["text"]); text != "" {
		events = append(events, Event{Type: "text_delta", Text: text, Source: "codebuddy_openai"})
	}
	if text := firstText(delta["reasoning_content"], delta["reasoning"]); text != "" {
		events = append(events, Event{Type: "thinking_delta", Text: text, Source: "codebuddy_openai"})
	}
	if toolCalls, ok := delta["tool_calls"].([]any); ok {
		for _, raw := range toolCalls {
			tc, _ := raw.(map[string]any)
			fn, _ := tc["function"].(map[string]any)
			args, _ := fn["arguments"].(string)
			events = append(events, Event{
				Type:           "tool_call_delta",
				Index:          intFrom(tc["index"]),
				ID:             fmt.Sprint(tc["id"]),
				Name:           fmt.Sprint(fn["name"]),
				ArgumentsDelta: args,
				Source:         "codebuddy_openai",
			})
		}
	}
	if finish := strutil.First(fmt.Sprint(choice["finish_reason"]), fmt.Sprint(choice["finishReason"])); finish != "" && finish != "<nil>" {
		stop := finish
		if finish == "tool_calls" {
			stop = "tool_use"
		}
		events = append(events, Event{Type: "turn_ended", StopReason: stop, Source: "codebuddy_openai"})
	}
	return events
}

type accumulator struct {
	text       strings.Builder
	thinking   strings.Builder
	toolUses   []ToolUse
	fragments  map[int]*toolFragment
	errors     []string
	stopReason string
	usage      Usage
	hasUsage   bool
	// upstreamModel 是上游在 SSE 帧里回显的模型名（首次出现即定）。
	// 只在 openai 形态的 chunk 里取；别的形态留空表示「未观测」。
	upstreamModel string
}

type toolFragment struct {
	ID    string
	Name  string
	Input map[string]any
	args  strings.Builder
}

func newAccumulator() *accumulator {
	return &accumulator{fragments: map[int]*toolFragment{}}
}

func (a *accumulator) push(event Event) {
	switch event.Type {
	case "text_delta":
		a.text.WriteString(event.Text)
	case "thinking_delta":
		a.thinking.WriteString(event.Text)
	case "tool_use":
		a.toolUses = append(a.toolUses, ToolUse{
			ID:     strutil.First(event.ID, "toolu_"+strutil.RandomHex(8)),
			Name:   event.Name,
			Input:  event.Input,
			Source: event.Source,
		})
	case "tool_call_delta":
		frag := a.fragments[event.Index]
		if frag == nil {
			frag = &toolFragment{Input: map[string]any{}}
			a.fragments[event.Index] = frag
		}
		if event.ID != "" {
			frag.ID = event.ID
		}
		if event.Name != "" {
			frag.Name = event.Name
		}
		if event.ArgumentsDelta != "" {
			frag.args.WriteString(event.ArgumentsDelta)
		}
		for k, v := range event.Input {
			frag.Input[k] = v
		}
	case "upstream_error":
		a.errors = append(a.errors, SanitizeErrorText(strutil.First(event.Message, "upstream error"), MaxErrorBytes))
		a.stopReason = "error"
	case "turn_ended":
		if event.StopReason != "" {
			a.stopReason = event.StopReason
		}
	case "usage":
		if event.Usage != nil {
			a.usage = *event.Usage
			if a.usage.Source == "" {
				a.usage.Source = "upstream"
			}
			a.hasUsage = true
		}
	}
}

func (a *accumulator) snapshot(promptFn func() string) Turn {
	text := a.text.String()
	thinking := a.thinking.String()
	tools := append([]ToolUse{}, a.toolUses...)
	truncatedTools := false
	indexes := make([]int, 0, len(a.fragments))
	for index := range a.fragments {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		frag := a.fragments[index]
		input := map[string]any{}
		if args := frag.args.String(); args != "" {
			// 上游流断在工具参数中途：把半截 JSON 包成 {"input":原文} 外发，
			// 等于伪造一个参数残缺的"合法"工具调用，agent 会拿它去执行。
			// 丢弃并记 WARN；若因此整轮变空，由空回合守卫接管。
			if looksTruncatedToolArgs(args) {
				truncatedTools = true
				slog.Default().Warn("dropping truncated tool call arguments",
					"tool", strutil.First(frag.Name, "?"), "args_len", len(args))
				continue
			}
			input = normalizeToolInput(args)
		} else {
			for k, v := range frag.Input {
				input[k] = v
			}
		}
		tools = append(tools, ToolUse{
			ID:     strutil.First(frag.ID, "toolu_"+strutil.RandomHex(8)),
			Name:   frag.Name,
			Input:  input,
			Source: "provider_delta",
		})
	}
	stop := a.stopReason
	if stop == "" {
		if len(a.errors) > 0 {
			stop = "error"
		} else if len(tools) > 0 {
			stop = "tool_use"
		} else {
			stop = "end_turn"
		}
	}
	var usage Usage
	if a.hasUsage {
		usage = a.usage
		if usage.Source == "" {
			usage.Source = "upstream"
		}
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
	} else {
		prompt := ""
		if promptFn != nil {
			prompt = promptFn()
		}
		usage = estimateUsage(prompt, text)
	}
	return Turn{
		Text:           text,
		Thinking:       thinking,
		ToolUses:       tools,
		Errors:         append([]string{}, a.errors...),
		StopReason:     stop,
		Usage:          usage,
		truncatedTools: truncatedTools,
	}
}

func estimatePromptText(messages []map[string]any) string {
	var b strings.Builder
	for _, message := range messages {
		switch v := message["content"].(type) {
		case string:
			b.WriteString(v)
		default:
			raw, _ := json.Marshal(v)
			b.Write(raw)
		}
	}
	return b.String()
}

func usageEventFromPayload(obj map[string]any) *Event {
	raw, ok := obj["usage"].(map[string]any)
	if !ok || raw == nil {
		return nil
	}
	usage := ParseUsage(raw)
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0 && usage.CachedTokens() == 0 {
		return nil
	}
	return &Event{Type: "usage", Usage: &usage, Source: "codebuddy_openai"}
}

// ParseUsage 解析 OpenAI / Anthropic / DeepSeek 兼容的 token 字段。
func ParseUsage(raw map[string]any) Usage {
	if raw == nil {
		return Usage{}
	}
	usage := Usage{
		PromptTokens:             intFrom(raw["prompt_tokens"], raw["input_tokens"], raw["promptTokens"], raw["inputTokens"]),
		CompletionTokens:         intFrom(raw["completion_tokens"], raw["output_tokens"], raw["completionTokens"], raw["outputTokens"]),
		TotalTokens:              intFrom(raw["total_tokens"], raw["totalTokens"]),
		CacheReadInputTokens:     intFrom(raw["cache_read_input_tokens"], raw["cacheReadInputTokens"], raw["cache_tokens"], raw["cacheTokens"]),
		CacheCreationInputTokens: intFrom(raw["cache_creation_input_tokens"], raw["cacheCreationInputTokens"]),
		PromptCacheHitTokens:     intFrom(raw["prompt_cache_hit_tokens"], raw["promptCacheHitTokens"], raw["cached_tokens"], raw["cachedTokens"]),
		PromptCacheMissTokens:    intFrom(raw["prompt_cache_miss_tokens"], raw["promptCacheMissTokens"]),
	}
	for _, key := range []string{"prompt_tokens_details", "promptTokensDetails", "input_tokens_details", "inputTokensDetails"} {
		details, ok := raw[key].(map[string]any)
		if !ok || details == nil {
			continue
		}
		cached := intFrom(
			details["cached_tokens"], details["cachedTokens"],
			details["cache_read_input_tokens"], details["cacheReadInputTokens"],
			details["cache_hit_tokens"], details["cacheHitTokens"],
			details["cache_tokens"], details["cacheTokens"],
		)
		if cached > 0 {
			usage.PromptTokensDetails = &PromptTokensDetails{CachedTokens: cached}
			break
		}
	}
	if details, ok := raw["completion_tokens_details"].(map[string]any); ok && details != nil {
		reasoning := intFrom(details["reasoning_tokens"])
		if reasoning > 0 {
			usage.CompletionTokensDetails = &CompletionTokensDetails{ReasoningTokens: reasoning}
		}
	}
	// 仅存在厂商别名时，归一化为 OpenAI prompt_tokens_details.cached_tokens。
	if usage.PromptTokensDetails == nil {
		if cached := usage.CachedTokens(); cached > 0 {
			usage.PromptTokensDetails = &PromptTokensDetails{CachedTokens: cached}
		}
	}
	if usage.TotalTokens == 0 && (usage.PromptTokens > 0 || usage.CompletionTokens > 0) {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	if credit, ok := floatFrom(raw["credit"], raw["credits"], raw["cost"]); ok {
		usage.Credit = &credit
	}
	return usage
}

func estimateUsage(prompt, output string) Usage {
	promptTokens := estimateTokenCount(prompt)
	completionTokens := estimateTokenCount(output)
	return Usage{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      promptTokens + completionTokens,
		Source:           "estimated",
	}
}

// estimateTokenCount 按字符估算 token：ASCII ≈4 字符/token，CJK ≈1 字/token。
// 勿用 len([]byte)：UTF-8 中文 3 字节/字，会系统性低估 50%+。
func estimateTokenCount(s string) int {
	if s == "" {
		return 1
	}
	var ascii, cjk, other int
	for _, r := range s {
		switch {
		case r <= 0x7F:
			ascii++
		case isCJKRune(r):
			cjk++
		default:
			other++
		}
	}
	return max(1, (ascii+3)/4+cjk+(other+1)/2)
}

func isCJKRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x3040 && r <= 0x30FF) ||
		(r >= 0xAC00 && r <= 0xD7AF)
}

func NormalizeModels(input any) []map[string]any {
	root := unwrapMap(input)
	modelRoot := root
	if nested, ok := root["models"].(map[string]any); ok {
		modelRoot = nested
	}
	var rows []any
	switch v := modelRoot["models"].(type) {
	case []any:
		rows = v
	default:
		if arr, ok := modelRoot["availableModels"].([]any); ok {
			objectRows := make([]any, 0)
			for _, item := range arr {
				if _, ok := item.(map[string]any); ok {
					objectRows = append(objectRows, item)
				}
			}
			if len(objectRows) > 0 {
				rows = objectRows
			}
		}
		if rows == nil {
			if arr, ok := input.([]any); ok {
				rows = arr
			}
		}
	}
	allowed := map[string]struct{}{}
	if arr, ok := modelRoot["availableModels"].([]any); ok {
		onlyStrings := true
		for _, item := range arr {
			if _, ok := item.(map[string]any); ok {
				onlyStrings = false
				break
			}
		}
		if onlyStrings {
			for _, item := range arr {
				id := strings.TrimSpace(fmt.Sprint(item))
				if id != "" {
					allowed[id] = struct{}{}
				}
			}
		}
	}
	// 线上 /v3/config 的 data.models 可能是裸数组（非嵌套 map）。
	if rows == nil {
		if arr, ok := root["models"].([]any); ok {
			rows = arr
		}
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		id := strutil.First(fmt.Sprint(m["id"]), fmt.Sprint(m["modelId"]))
		if id == "" || id == "<nil>" {
			continue
		}
		if len(allowed) > 0 {
			if _, ok := allowed[id]; !ok {
				continue
			}
		}
		credits := strings.TrimSpace(fmt.Sprint(m["credits"]))
		if credits == "<nil>" {
			credits = ""
		}
		item := map[string]any{
			"id":             id,
			"object":         "model",
			"name":           strutil.First(fmt.Sprint(m["name"]), fmt.Sprint(m["label"]), fmt.Sprint(m["displayName"]), id),
			"owned_by":       strutil.First(fmt.Sprint(m["vendor"]), fmt.Sprint(m["provider"]), "codebuddy"),
			"supportsTools":  truthy(m["supportsToolCall"]) || truthy(m["supportsTools"]),
			"supportsImages": truthy(m["supportsImages"]) || truthy(m["supportsImage"]),
		}
		if tags, ok := m["tags"]; ok && tags != nil {
			item["tags"] = tags
		}
		if truthy(m["supportsReasoning"]) {
			item["supportsReasoning"] = true
		}
		if truthy(m["onlyReasoning"]) {
			item["onlyReasoning"] = true
		}
		if reasoning, ok := m["reasoning"].(map[string]any); ok && len(reasoning) > 0 {
			item["reasoning"] = reasoning
		}
		if credits != "" {
			item["credits"] = credits
			if mult, free, ok := modelprice.Classify(credits); ok {
				item["creditMultiplier"] = mult
				item["free"] = free
			}
		}
		if desc := strutil.First(fmt.Sprint(m["descriptionZh"]), fmt.Sprint(m["descriptionEn"])); desc != "" && desc != "<nil>" {
			item["description"] = desc
		}
		if n := strutil.PositiveInt(m["maxInputTokens"]); n > 0 {
			item["maxInputTokens"] = n
		}
		if n := strutil.PositiveInt(m["maxOutputTokens"]); n > 0 {
			item["maxOutputTokens"] = n
		}
		if n := strutil.PositiveInt(m["maxAllowedSize"]); n > 0 {
			item["maxAllowedSize"] = n
		}
		out = append(out, item)
	}
	return out
}

// ParseCreditMultiplier 解析上游标签，如 "x0.29 credits" / "x0.00 credits"。
// 导出兼容入口；严格解析规则统一在 internal/modelprice。
func ParseCreditMultiplier(raw string) (float64, bool) {
	return modelprice.ParseCredits(raw)
}

var (
	// 邮箱支持带引号 local、全角 ASCII、punycode/单标签/中文句号域名与
	// IP literal（user@[192.0.2.1]）。
	emailRedactRe  = regexp.MustCompile(`(?:"[^"\r\n]{1,64}"|[\p{L}\p{N}A-Za-z0-9Ａ-Ｚａ-ｚ０-９][\p{L}\p{N}A-Za-z0-9Ａ-Ｚａ-ｚ０-９._%+\-＿－＋％．!#$&'*/=?^_\x60{|}~]*)[@＠](?:\[[0-9A-Za-z:. \t]{3,64}\]|(?:[A-Za-z0-9Ａ-Ｚａ-ｚ０-９\p{L}\p{N}](?:[A-Za-z0-9Ａ-Ｚａ-ｚ０-９\p{L}\p{N}\-－]*[A-Za-z0-9Ａ-Ｚａ-ｚ０-９\p{L}\p{N}])?[.．。])*[A-Za-z0-9Ａ-Ｚａ-ｚ０-９\p{L}\p{N}](?:[A-Za-z0-9Ａ-Ｚａ-ｚ０-９\p{L}\p{N}\-－]*[A-Za-z0-9Ａ-Ｚａ-ｚ０-９\p{L}\p{N}])?)`)
	idCardRedactRe = regexp.MustCompile(`\b[1-9][0-9]{5}(?:19|20)[0-9]{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12][0-9]|3[01])[0-9]{3}[0-9Xx]\b`)
	bearerJWTRe    = regexp.MustCompile(`(?i)\bBearer[ \t]+[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]*)?`)
	labeledPIIRe   = regexp.MustCompile(`(?i)((?:uin|owner_?uin|user[-_]?id|userid|uid|enterprise[-_]?id|tenant[-_]?id|department[-_]?info|department[-_]?full[-_]?name|display[-_]?name|real[-_]?name|staff[-_]?id|employee[-_]?id|mobile|phone|email|refresh[-_]?token|access[-_]?token)\b["']?\s*[:=]\s*)("[^"]*"|'[^']*'|\[redacted(?:-[A-Za-z]+)?\]|[^\s,;}\]&]+)`)
)

// isRedactedPlaceholder 判断捕获值是否已是脱敏占位符（可带引号），避免
// 二次处理把 "[redacted-email]" 截断成 "[redacted]]"。
func isRedactedPlaceholder(value string) bool {
	v := strings.TrimSpace(value)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = v[1 : len(v)-1]
	}
	return strings.HasPrefix(v, "[redacted") && strings.HasSuffix(v, "]")
}

func redactLabeledPII(text string) string {
	locs := labeledPIIRe.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if start < last {
			continue
		}
		if len(loc) >= 6 && loc[4] >= 0 && isRedactedPlaceholder(text[loc[4]:loc[5]]) {
			continue
		}
		b.WriteString(text[last:start])
		if len(loc) >= 4 && loc[2] >= 0 {
			b.WriteString(text[loc[2]:loc[3]])
		}
		b.WriteString("[redacted]")
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

func isDigitRune(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= '０' && r <= '９')
}

func redactPhoneNumbers(text string) string {
	type span struct{ start, end int }
	var spans []span
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		_, isDigit := providerPhoneDigit(r)
		isPlus := r == '+' || r == '＋'
		if !isDigit && !isPlus {
			i += size
			continue
		}
		if i > 0 {
			pr, _ := utf8.DecodeLastRuneInString(text[:i])
			if _, pd := providerPhoneDigit(pr); pd {
				i += size
				continue
			}
		}
		var digits [16]byte
		n := 0
		var groups [10]int
		groupCount, groupLen, sepCount := 0, 0, 0
		dotOnly := true
		j := i
		if isPlus {
			j += size
		}
		lastDigitEnd := j
		for j < len(text) {
			rr, ss := utf8.DecodeRuneInString(text[j:])
			if dd, ok := providerPhoneDigit(rr); ok {
				if n < len(digits) {
					digits[n] = dd
					n++
				}
				groupLen++
				j += ss
				lastDigitEnd = j
				continue
			}
			if isProviderPhoneSeparator(rr) {
				if rr != '.' {
					dotOnly = false
				}
				if groupLen > 0 {
					if groupCount < len(groups) {
						groups[groupCount] = groupLen
					}
					groupCount++
					groupLen = 0
					sepCount++
				}
				j += ss
				continue
			}
			break
		}
		if groupLen > 0 {
			if groupCount < len(groups) {
				groups[groupCount] = groupLen
			}
			groupCount++
		}
		if n > 0 && providerPhoneDigitsMatch(digits[:n], isPlus) {
			groupSlice := groups[:groupCount]
			if groupCount > len(groups) {
				groupSlice = groups[:len(groups)]
			}
			validDots := !dotOnly || sepCount == 0 || isPlus || providerDottedPhoneGrouping(groupSlice, n)
			if validDots && lastDigitEnd > i {
				spans = append(spans, span{i, lastDigitEnd})
			}
		}
		if j <= i {
			j = i + size
		}
		i = j
	}
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, loc := range spans {
		start, end := loc.start, loc.end
		if start < last {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString("[redacted-phone]")
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

func providerPhoneDigit(r rune) (byte, bool) {
	if r >= '0' && r <= '9' {
		return byte(r), true
	}
	if r >= 0xFF10 && r <= 0xFF19 {
		return byte('0' + (r - 0xFF10)), true
	}
	return 0, false
}

func isProviderPhoneSeparator(r rune) bool {
	switch r {
	case ' ', '\t', '-', '(', ')', '.', '/', '_', ':', '·', 0x3002:
		return true
	case 0x00A0, 0x3000, 0x2010, 0x2011, 0x2012, 0x2013, 0x2014, 0x2015, 0x2212, 0xFE58, 0xFE63, 0x2E3A:
		return true
	case 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF:
		return true
	}
	return false
}

func providerPhoneDigitsMatch(digits []byte, hasPlus bool) bool {
	n := len(digits)
	if n == 0 {
		return false
	}
	cn := func(d []byte) bool {
		return len(d) == 11 && d[0] == '1' && d[1] >= '3' && d[1] <= '9'
	}
	if n == 11 && digits[0] == '1' && digits[1] >= '3' && digits[1] <= '9' {
		return true
	}
	if n == 12 && digits[0] == '0' && cn(digits[1:]) {
		return true
	}
	if n == 13 && digits[0] == '8' && digits[1] == '6' && cn(digits[2:]) {
		return true
	}
	if n == 15 && digits[0] == '0' && digits[1] == '0' && digits[2] == '8' && digits[3] == '6' && cn(digits[4:]) {
		return true
	}
	return hasPlus && n >= 8 && n <= 15
}

func providerDottedPhoneGrouping(groups []int, total int) bool {
	if len(groups) < 3 {
		return false
	}
	switch total {
	case 11:
		return len(groups) == 3 && groups[0] == 3 && groups[1] == 4 && groups[2] == 4
	case 12:
		return len(groups) == 3 && groups[0] == 4 && groups[1] == 4 && groups[2] == 4
	case 13:
		return (len(groups) == 4 && groups[0] == 2 && groups[1] == 3 && groups[2] == 4 && groups[3] == 4) ||
			(len(groups) == 3 && groups[0] == 5 && groups[1] == 4 && groups[2] == 4)
	case 15:
		return (len(groups) == 4 && groups[0] == 4 && groups[1] == 3 && groups[2] == 4 && groups[3] == 4) ||
			(len(groups) == 3 && groups[0] == 7 && groups[1] == 4 && groups[2] == 4)
	}
	return false
}

// RedactSensitiveErrorText removes common PII shapes (emails, mobile phone
// numbers, Chinese ID numbers, uin/enterprise identifiers and token fields)
// from upstream error text before it is echoed or logged.
func RedactSensitiveErrorText(text string) string {
	if text == "" {
		return text
	}
	text = emailRedactRe.ReplaceAllString(text, "[redacted-email]")
	text = redactPhoneNumbers(text)
	text = idCardRedactRe.ReplaceAllString(text, "[redacted-id]")
	text = bearerJWTRe.ReplaceAllString(text, "Bearer [redacted-jwt]")
	text = redactBareJWTs(text)
	text = redactLabeledPII(text)
	return text
}

func isBareJWTChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == '.'
}

// looksLikeBareJWT recognizes 2- or 3-segment base64url tokens without
// relying on the "eyJ" prefix while rejecting dotted versions, hostnames,
// model ids and numeric-only runs.
func looksLikeBareJWT(token string) bool {
	if len(token) < 8 || len(token) > 4096 {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) < 2 || len(parts) > 5 {
		return false
	}
	longCount := 0
	for _, p := range parts {
		if p == "" {
			return false
		}
		if len(p) < 4 {
			continue
		}
		longCount++
		hasDigit, hasLetter, hasUpper := false, false, false
		for i := 0; i < len(p); i++ {
			c := p[i]
			if c >= '0' && c <= '9' {
				hasDigit = true
			} else if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				hasLetter = true
				if c >= 'A' && c <= 'Z' {
					hasUpper = true
				}
			}
		}
		if !hasLetter || (!hasDigit && !hasUpper) {
			return false
		}
	}
	if longCount >= 2 {
		return true
	}
	return len(parts) >= 3 && longCount == 1
}

func redactBareJWTs(text string) string {
	var spans [][2]int
	for i := 0; i < len(text); {
		if !isBareJWTChar(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && isBareJWTChar(text[i]) {
			i++
		}
		if looksLikeBareJWT(text[start:i]) {
			spans = append(spans, [2]int{start, i})
		}
	}
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, loc := range spans {
		if loc[0] < last {
			continue
		}
		b.WriteString(text[last:loc[0]])
		b.WriteString("[redacted-jwt]")
		last = loc[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// SanitizeErrorText redacts PII and caps text to maxBytes (4 KiB by default).
func SanitizeErrorText(text string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = MaxErrorBytes
	}
	text = RedactSensitiveErrorText(strings.TrimSpace(text))
	text = truncateUTF8Bytes(text, maxBytes)
	return strings.TrimSpace(text)
}

func extractErrorMessage(raw []byte, status int) string {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return fmt.Sprintf("HTTP %d", status)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return SanitizeErrorText(text, 400)
	}
	if errObj, ok := payload["error"].(map[string]any); ok {
		msg := strings.TrimSpace(fmt.Sprint(errObj["message"]))
		if msg == "<nil>" {
			msg = ""
		}
		code := strings.TrimSpace(fmt.Sprint(errObj["code"]))
		if code == "<nil>" {
			code = ""
		}
		if msg != "" && code != "" && !strings.Contains(msg, code) {
			return SanitizeErrorText(fmt.Sprintf("%s (code %s)", msg, code), maxErrorPayloadBytes)
		}
		return SanitizeErrorText(strutil.First(msg, code, text), maxErrorPayloadBytes)
	}
	if msg := strutil.First(fmt.Sprint(payload["message"]), fmt.Sprint(payload["msg"]), fmt.Sprint(payload["error"])); msg != "" && msg != "<nil>" {
		if code, ok := payload["code"]; ok {
			return SanitizeErrorText(fmt.Sprintf("%s (code %v)", msg, code), maxErrorPayloadBytes)
		}
		return SanitizeErrorText(msg, maxErrorPayloadBytes)
	}
	return SanitizeErrorText(text, maxErrorPayloadBytes)
}

func unwrap(value any) any {
	m, ok := value.(map[string]any)
	if !ok {
		return value
	}
	if data, exists := m["data"]; exists && data != nil {
		if nested, ok := data.(map[string]any); ok {
			return nested
		}
		return data
	}
	return m
}

func unwrapMap(value any) map[string]any {
	if m, ok := unwrap(value).(map[string]any); ok {
		return m
	}
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func firstText(values ...any) string {
	for _, value := range values {
		switch v := value.(type) {
		case nil:
			continue
		case string:
			// 空白-only 的 delta（尤其是单独的 "\n"）也要保留，否则 ATX 标题会粘在上一行。
			if v != "" {
				return v
			}
		case map[string]any:
			if text, ok := v["text"].(string); ok && text != "" {
				return text
			}
			if text, ok := v["content"].(string); ok && text != "" {
				return text
			}
		}
	}
	return ""
}

// looksTruncatedToolArgs 判定参数是否被截断：形似 JSON（对象/数组起手）但解析
// 失败于意外的输入结束——上游流断在参数中途的指纹。完整但格式非法的载荷
// （尾逗号、单引号、尾部垃圾）不算截断，沿用 {"input": ...} 兜底；
// 非 JSON 的字符串参数同样走兜底。
func looksTruncatedToolArgs(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || (!strings.HasPrefix(t, "{") && !strings.HasPrefix(t, "[")) {
		return false
	}
	var v any
	err := json.Unmarshal([]byte(t), &v)
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "unexpected end of JSON input")
}

func normalizeToolInput(values ...any) map[string]any {
	for _, value := range values {
		switch v := value.(type) {
		case map[string]any:
			return v
		case string:
			trimmed := strings.TrimSpace(v)
			if trimmed == "" {
				continue
			}
			var parsed any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				if m, ok := parsed.(map[string]any); ok {
					return m
				}
			}
			return map[string]any{"input": trimmed}
		}
	}
	return map[string]any{}
}

func describeError(obj map[string]any) string {
	if text := firstText(obj["message"], obj["msg"], obj["reason"], obj["detail"], obj["description"]); text != "" {
		return text
	}
	if code, ok := obj["code"]; ok {
		return fmt.Sprintf("CodeBuddy upstream error (%v)", code)
	}
	return "CodeBuddy upstream error"
}

func isErrorStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == "error" || s == "failed" || s == "failure"
}

func intFrom(values ...any) int {
	for _, value := range values {
		switch v := value.(type) {
		case int:
			return v
		case int64:
			return int(v)
		case float64:
			return int(v)
		case json.Number:
			n, err := v.Int64()
			if err == nil {
				return int(n)
			}
		case string:
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err == nil {
				return n
			}
		}
	}
	return 0
}

func floatFrom(values ...any) (float64, bool) {
	for _, value := range values {
		switch v := value.(type) {
		case float64:
			return v, true
		case float32:
			return float64(v), true
		case int:
			return float64(v), true
		case int64:
			return float64(v), true
		case json.Number:
			n, err := v.Float64()
			if err == nil {
				return n, true
			}
		case string:
			n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

func truthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v == "1" || strings.EqualFold(v, "true")
	case float64:
		return v != 0
	default:
		return false
	}
}

// stallGuard 包装上游响应体：每次读到字节就把定时器往后推，超时则关闭 body，
// 让阻塞中的 Read 立刻返回错误，把「上游假活」从无限挂起收敛成可判定的失败。
type stallGuard struct {
	r       io.Reader
	closer  io.Closer
	timeout time.Duration
	// afterFirstByte 是收到首字节后切换到的宽松阈值；<=0 表示沿用 timeout。
	afterFirstByte time.Duration
	timer          *time.Timer
	fired          atomic.Bool
	widened        atomic.Bool
}

// newStallGuard 用「连续无字节」判定上游假活：每次读到字节都把定时器往后推，
// 不是总时长上限。timeout 用于首字节前；afterFirstByte 用于首字节后（0=沿用）。
func newStallGuard(body io.Reader, timeout, afterFirstByte time.Duration) *stallGuard {
	closer, ok := body.(io.Closer)
	if timeout <= 0 || !ok {
		return nil
	}
	g := &stallGuard{r: body, closer: closer, timeout: timeout, afterFirstByte: afterFirstByte}
	g.timer = time.AfterFunc(timeout, func() {
		if g.fired.CompareAndSwap(false, true) {
			_ = g.closer.Close()
		}
	})
	return g
}

func (g *stallGuard) Read(p []byte) (int, error) {
	n, err := g.r.Read(p)
	if n > 0 && !g.fired.Load() {
		// 收到任意字节即放宽到 afterFirstByte（仅首字节触发一次），避免首包无换行时仍按窄阈值 Reset。
		if g.afterFirstByte > 0 && g.widened.CompareAndSwap(false, true) {
			g.timeout = g.afterFirstByte
		}
		g.timer.Reset(g.timeout)
	}
	return n, err
}
