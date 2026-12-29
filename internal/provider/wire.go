package provider

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

// WorkBuddy CLI WireProfile 常量集中在此文件（见 docs/WORKBUDDY-WIRE-PROFILE.md）。
// 版本漂移时只改这里；头值从常量 + region/platform 配置生成，禁止散落硬编码。
const (
	wbCNRegion = "domestic"
	wbGLRegion = "global"

	wbCNClientVersion = "5.13.2"
	wbGLClientVersion = "5.13.4"
	wbCLIVersion      = "2.185.0"

	wbStainlessPackageVersion = "7.39.0"
	wbStainlessRuntimeVersion = "v22.21.1"
	wbStainlessTimeoutValue   = "1200"

	wbDefaultModelDisplayName = ""
)

// WireIDs 是一次 WorkBuddy CLI 聊天请求用到的全部 ID 与步序。
// 由 provider 确定性派生；也可由网关/测试通过 ChatOptions.WireIDs 注入。
type WireIDs struct {
	ConversationID        string
	ConversationRequestID string
	MessageID             string
	RootRequestID         string
	TraceID               string
	ParentSpanID          string
	SpanID                string
	ContextWindowID       string
	ClientSendTimeMs      int64
	StepIndex             int
	PreviousMessageID     string
}

type workBuddyRegionSpec struct {
	desktopVersion string
	cliVersion     string
	clientProduct  string
	domain         string
	chatUA         string
}

func workBuddyRegion(region string) workBuddyRegionSpec {
	if region == wbCNRegion {
		return workBuddyRegionSpec{
			desktopVersion: wbCNClientVersion,
			cliVersion:     wbCLIVersion,
			clientProduct:  "WorkBuddy",
			domain:         "www.workbuddy.cn",
			chatUA:         "WorkBuddy/" + wbCNClientVersion + " WorkBuddy/" + wbCNClientVersion + " CLI/" + wbCLIVersion,
		}
	}
	return workBuddyRegionSpec{
		desktopVersion: wbGLClientVersion,
		cliVersion:     wbCLIVersion,
		clientProduct:  "workbuddy-ai",
		domain:         "www.workbuddy.ai",
		chatUA:         "WorkBuddy/" + wbGLClientVersion + " WorkBuddy/" + wbGLClientVersion + " CLI/" + wbCLIVersion,
	}
}

type workBuddyPlatformSpec struct {
	clientPlatform string
	stainlessOS    string
	stainlessArch  string
}

func workBuddyPlatform(platform string) workBuddyPlatformSpec {
	if config.NormalizeWirePlatform(platform) == config.WirePlatformWindowsX64 {
		return workBuddyPlatformSpec{clientPlatform: "windows", stainlessOS: "Windows", stainlessArch: "x64"}
	}
	return workBuddyPlatformSpec{clientPlatform: "macos", stainlessOS: "MacOS", stainlessArch: "arm64"}
}

type wireSettings struct {
	profile                   string
	platform                  string
	privateDataMode           string
	gzipDisabled              bool
	emitStainlessTimeout      bool
	growthEvent               bool
	promptCacheKeyPassthrough bool
	startedMs                 int64
}

func wireSettingsFromConfig(cfg config.Config, startedMs int64) wireSettings {
	return wireSettings{
		profile:                   config.NormalizeWireProfile(cfg.WireProfile),
		platform:                  config.NormalizeWirePlatform(cfg.WirePlatform),
		privateDataMode:           config.NormalizeWirePrivateDataMode(cfg.WirePrivateDataMode),
		gzipDisabled:              cfg.WireGzipDisabled,
		emitStainlessTimeout:      cfg.WireEmitStainlessTimeout,
		growthEvent:               cfg.WireGrowthEvent,
		promptCacheKeyPassthrough: cfg.WirePromptCacheKeyPassthrough,
		startedMs:                 startedMs,
	}
}

func (c *Client) effectiveWireProfile(opts ChatOptions) string {
	if c == nil {
		return config.WireProfileLegacy
	}
	if config.NormalizeWireProfile(c.wire.profile) != config.WireProfileWorkBuddyCLI {
		return config.WireProfileLegacy
	}
	// 文档 §8.3：product=workbuddy 才启用 workbuddy-cli；codebuddy 保持 legacy。
	if config.NormalizeProduct(opts.Product) != "workbuddy" {
		return config.WireProfileLegacy
	}
	return config.WireProfileWorkBuddyCLI
}

// wireSeed = SHA-256("wbproxy:" + kind + "\x00" + uid + "\x00" + scope)。
func wireSeed(kind, uid, scope string) [32]byte {
	return sha256.Sum256([]byte("wbproxy:" + kind + "\x00" + uid + "\x00" + scope))
}

// wireUUIDv7 按文档 §4.4 用 seed 前 10 字节 + nowMs 组成 UUIDv7 字符串（带连字符）。
func wireUUIDv7(seed [32]byte, nowMs int64) string {
	var b [16]byte
	ms := uint64(nowMs)
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	copy(b[6:], seed[:10])
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func wireUUIDv7Hex(seed [32]byte, nowMs int64) string {
	return strings.ReplaceAll(wireUUIDv7(seed, nowMs), "-", "")
}

func isUUID36(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F') {
				return false
			}
		}
	}
	return true
}

// sessionFingerprint 用于在没有显式 X-Conversation-ID 时，为同账号同会话派生稳定 id。
// 取首条 user 消息内容 + 其序号；多轮对话共享同一首条 user 消息，因而保持不变。
func sessionFingerprint(messages []map[string]any) string {
	for i, msg := range messages {
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(msg["role"])), "user") {
			raw, _ := json.Marshal(msg["content"])
			sum := sha256.Sum256(raw)
			return "user:" + strconv.Itoa(i) + ":" + hex.EncodeToString(sum[:16])
		}
	}
	if len(messages) > 0 {
		raw, _ := json.Marshal(messages[0])
		sum := sha256.Sum256(raw)
		return "first:" + hex.EncodeToString(sum[:16])
	}
	return "empty"
}

// lastUserTurn 返回最后一条 user 消息的下标与轮次指纹；无 user 时在最后一条消息上收口。
func lastUserTurn(messages []map[string]any) (lastUserIdx int, turnScope string) {
	lastUserIdx = -1
	for i, msg := range messages {
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(msg["role"])), "user") {
			lastUserIdx = i
		}
	}
	if lastUserIdx >= 0 {
		raw, _ := json.Marshal(messages[lastUserIdx]["content"])
		sum := sha256.Sum256(raw)
		return lastUserIdx, strconv.Itoa(lastUserIdx) + ":" + hex.EncodeToString(sum[:16])
	}
	if len(messages) > 0 {
		raw, _ := json.Marshal(messages[len(messages)-1])
		sum := sha256.Sum256(raw)
		return len(messages) - 1, "no-user:" + strconv.Itoa(len(messages)-1) + ":" + hex.EncodeToString(sum[:16])
	}
	return -1, "no-user:empty"
}

// stepIndexAfterUser 统计最后一个 user 消息之后已有多少个 assistant 回合。
func stepIndexAfterUser(messages []map[string]any, lastUserIdx int) int {
	start := lastUserIdx + 1
	if lastUserIdx < 0 {
		start = 0
	}
	steps := 0
	for i := start; i < len(messages); i++ {
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(messages[i]["role"])), "assistant") {
			steps++
		}
	}
	if steps < 0 {
		steps = 0
	}
	return steps
}

func (c *Client) resolveWireIDs(opts ChatOptions, now time.Time) WireIDs {
	uid := strings.TrimSpace(opts.UserID)
	nowMs := now.UnixMilli()
	baseMs := nowMs
	startedMs := int64(0)
	if c != nil {
		startedMs = c.wire.startedMs
	}
	if startedMs > 0 {
		baseMs = startedMs
	}
	override := opts.WireIDs

	// ConversationID：优先注入值 / 入站合法 UUID；否则按 (uid, 会话指纹) 派生稳定 UUIDv7。
	convID := ""
	if override != nil {
		convID = strings.TrimSpace(override.ConversationID)
	}
	if convID == "" {
		raw := strings.TrimSpace(opts.ConversationID)
		if isUUID36(raw) {
			convID = strings.ToLower(raw)
		} else if raw != "" {
			convID = wireUUIDv7(wireSeed("conv", uid, raw), baseMs)
		} else {
			convID = wireUUIDv7(wireSeed("conv", uid, sessionFingerprint(opts.Messages)), baseMs)
		}
	} else if !isUUID36(convID) {
		convID = wireUUIDv7(wireSeed("conv", uid, convID), baseMs)
	} else {
		convID = strings.ToLower(convID)
	}
	if override == nil && convID != "" {
		convID = c.scopeConversationID(uid, convID, baseMs)
	}

	lastUserIdx, turnScope := lastUserTurn(opts.Messages)
	stepIndex := stepIndexAfterUser(opts.Messages, lastUserIdx)
	turnSeed := wireSeed("turn", uid, convID+"\x1e"+turnScope)
	turnID := wireUUIDv7Hex(turnSeed, baseMs)
	msgSeed := wireSeed("msg", uid, convID+"\x1e"+turnID+"\x1e"+strconv.Itoa(stepIndex))
	messageID := wireUUIDv7Hex(msgSeed, baseMs)
	prevMessageID := ""
	if stepIndex > 0 {
		prevSeed := wireSeed("msg", uid, convID+"\x1e"+turnID+"\x1e"+strconv.Itoa(stepIndex-1))
		prevMessageID = wireUUIDv7Hex(prevSeed, baseMs)
	}
	ctxSeed := wireSeed("ctxwin", uid, convID)
	ctxWindowID := wireUUIDv7(ctxSeed, baseMs)
	traceSeed := wireSeed("trace", uid, convID)
	traceID := hex.EncodeToString(traceSeed[:16])
	parentSeed := wireSeed("pspan", uid, convID)
	parentSpanID := hex.EncodeToString(parentSeed[:8])
	spanSeed := wireSeed("span", uid, messageID)
	spanID := hex.EncodeToString(spanSeed[:8])
	sendMs := c.clientSendTimeMs(uid, convID, turnID, nowMs)

	ids := WireIDs{
		ConversationID:        convID,
		ConversationRequestID: turnID,
		MessageID:             messageID,
		RootRequestID:         turnID,
		TraceID:               traceID,
		ParentSpanID:          parentSpanID,
		SpanID:                spanID,
		ContextWindowID:       ctxWindowID,
		ClientSendTimeMs:      sendMs,
		StepIndex:             stepIndex,
		PreviousMessageID:     prevMessageID,
	}
	if override != nil {
		if v := strings.TrimSpace(override.ConversationRequestID); v != "" {
			ids.ConversationRequestID = strings.ToLower(v)
		}
		if v := strings.TrimSpace(override.MessageID); v != "" {
			ids.MessageID = strings.ToLower(v)
		}
		if v := strings.TrimSpace(override.RootRequestID); v != "" {
			ids.RootRequestID = strings.ToLower(v)
		}
		if v := strings.TrimSpace(override.TraceID); v != "" {
			ids.TraceID = strings.ToLower(v)
		}
		if v := strings.TrimSpace(override.ParentSpanID); v != "" {
			ids.ParentSpanID = strings.ToLower(v)
		}
		if v := strings.TrimSpace(override.SpanID); v != "" {
			ids.SpanID = strings.ToLower(v)
		}
		if v := strings.TrimSpace(override.ContextWindowID); v != "" {
			ids.ContextWindowID = strings.ToLower(v)
		}
		if override.ClientSendTimeMs > 0 {
			ids.ClientSendTimeMs = override.ClientSendTimeMs
		}
		// StepIndex 零值在“显式覆盖”里也是合法值；仅当覆盖明确携带步序字段时采用。
		if override.StepIndex > 0 {
			ids.StepIndex = override.StepIndex
		}
		if v := strings.TrimSpace(override.PreviousMessageID); v != "" {
			ids.PreviousMessageID = strings.ToLower(v)
		}
	}
	if ids.RootRequestID == "" {
		ids.RootRequestID = ids.ConversationRequestID
	}
	return ids
}

// scopeConversationID 保证同一显式 X-Conversation-ID 不被不同账号复用：
// 首个使用该值的账号保持不变，后续账号按 (uid, convID) 派生独享 UUIDv7。
func (c *Client) scopeConversationID(uid, convID string, baseMs int64) string {
	if c == nil {
		return convID
	}
	c.wireState.mu.Lock()
	defer c.wireState.mu.Unlock()
	if c.wireState.convOwner == nil {
		c.wireState.convOwner = map[string]string{}
	}
	if owner, ok := c.wireState.convOwner[convID]; ok {
		if owner == uid {
			return convID
		}
		return wireUUIDv7(wireSeed("conv", uid, convID), baseMs)
	}
	c.wireState.convOwner[convID] = uid
	return convID
}

// clientSendTimeMs 同号同轮重试复用首次发送毫秒；换号/新轮重新计。
func (c *Client) clientSendTimeMs(uid, convID, turnID string, nowMs int64) int64 {
	if c == nil {
		return nowMs
	}
	key := uid + "\x00" + convID + "\x00" + turnID
	c.wireState.mu.Lock()
	defer c.wireState.mu.Unlock()
	if c.wireState.sendTimes == nil {
		c.wireState.sendTimes = map[string]int64{}
	}
	if v, ok := c.wireState.sendTimes[key]; ok {
		return v
	}
	// 粗略清理超过 2 小时的旧条目，避免进程长跑无限增长。
	if len(c.wireState.sendTimes) > 4096 {
		cutoff := nowMs - 2*60*60*1000
		for k, v := range c.wireState.sendTimes {
			if v < cutoff {
				delete(c.wireState.sendTimes, k)
			}
		}
		if len(c.wireState.sendTimes) > 4096 {
			c.wireState.sendTimes = map[string]int64{}
		}
	}
	c.wireState.sendTimes[key] = nowMs
	return nowMs
}

// derivePromptCacheKey 按 §4.4 的 kind=pck 公式派生账号隔离后的 prompt_cache_key。
func derivePromptCacheKey(uid, clientKey string, nowMs int64) string {
	return wireUUIDv7(wireSeed("pck", uid, clientKey), nowMs)
}

// outboundPromptCacheKey 实现文档 §3.4 可选的账号隔离透传：
// 首个使用该键的账号原样透传；后续其他账号按 (uid, clientKey) 派生独享 UUIDv7。
// 仅在 WirePromptCacheKeyPassthrough 开启时调用。
func (c *Client) outboundPromptCacheKey(uid, clientKey string) string {
	uid = strings.TrimSpace(uid)
	clientKey = strings.TrimSpace(clientKey)
	if uid == "" || clientKey == "" {
		return ""
	}
	key := clientKey
	if c == nil {
		return derivePromptCacheKey(uid, clientKey, time.Now().UnixMilli())
	}
	c.wireState.mu.Lock()
	defer c.wireState.mu.Unlock()
	if c.wireState.pckOwner == nil {
		c.wireState.pckOwner = map[string]string{}
	}
	if owner, ok := c.wireState.pckOwner[key]; ok {
		if owner == uid {
			return key
		}
		baseMs := c.wire.startedMs
		if baseMs == 0 {
			baseMs = time.Now().UnixMilli()
		}
		return derivePromptCacheKey(uid, clientKey, baseMs)
	}
	c.wireState.pckOwner[key] = uid
	return key
}

func wirePrivateDataValue(mode, region string, enterprise bool) string {
	if enterprise {
		return "true"
	}
	switch config.NormalizeWirePrivateDataMode(mode) {
	case config.WirePrivateDataFalse:
		return "false"
	case config.WirePrivateDataOfficial:
		if region == wbCNRegion {
			return "false"
		}
		return "true"
	default:
		return "true"
	}
}

func rawHeaderSet(h http.Header, name, value string) {
	h[name] = []string{value}
}

func userinfoHeaderValue(uid, enterpriseID string) string {
	var b strings.Builder
	b.WriteString("{\"uin\":")
	uin, _ := json.Marshal(uid)
	b.Write(uin)
	if strings.TrimSpace(enterpriseID) != "" {
		owner, _ := json.Marshal(enterpriseID)
		b.WriteString(",\"owner_uin\":")
		b.Write(owner)
	}
	b.WriteString(",\"token_source\":\"bearer\"}")
	return base64.StdEncoding.EncodeToString([]byte(b.String()))
}

func workBuddyBaggage(ids WireIDs) string {
	return "buddyId=,buddyName=,workbuddy.prompt_request_id=" + ids.TraceID +
		",workbuddy.client_send_time=" + strconv.FormatInt(ids.ClientSendTimeMs, 10) +
		",codebuddy.session_id=" + ids.ConversationID +
		",workbuddy.client_platform=pc" +
		",codebuddy.conversation_request_id=" + ids.ConversationRequestID +
		",x-agent-intent=craft"
}

// wireProtectedHeaders 是 workbuddy-cli 下禁止被 ExtraHeaders 覆盖的关键头。
var wireProtectedHeaders = map[string]bool{
	"accept": true, "content-type": true, "content-encoding": true, "authorization": true,
	"user-agent": true, "x-conversation-id": true, "x-conversation-request-id": true,
	"x-conversation-message-id": true, "x-request-id": true, "x-root-request-id": true,
	"x-agent-intent": true, "x-agent-runtime": true, "x-agent-type": true, "x-agent-core": true,
	"x-agent-purpose": true, "x-feature-module": true, "x-ide-name": true, "x-ide-type": true,
	"x-ide-version": true, "x-client-version": true, "x-client-platform": true, "x-client-product": true,
	"x-private-data": true, "x-domain": true, "x-user-id": true, "x-auth-method": true, "x-userinfo": true,
	"x-enterprise-id": true, "x-tenant-id": true, "x-department-info": true, "x-product": true,
	"traceparent": true, "b3": true, "baggage": true, "x-b3-traceid": true, "x-b3-parentspanid": true,
	"x-b3-spanid": true, "x-b3-sampled": true, "x-trace-id": true,
}

// wireNoSendHeaders 是 §2.1 明确不发送的头（workbuddy-cli 聊天请求）。
var wireNoSendHeaders = map[string]bool{
	"origin": true, "referer": true, "accept-language": true, "x-requested-with": true,
	"x-codebuddy-request": true, "acp-connection-id": true, "x-machine-id": true, "x-session-id": true,
	"x-product-version": true, "x-env-id": true, "x-device-id": true, "x-channel-device-id": true,
	"x-device-name": true, "x-device-token-error": true, "x-device-id-list": true, "x-wb-uid": true,
	"x-id-source": true, "x-refresh-token": true, "x-moderation-type": true,
}

func (c *Client) buildWorkBuddyCLIHeaders(opts ChatOptions, ids WireIDs) (http.Header, RequestTrace) {
	region := RegionOf(opts)
	spec := workBuddyRegion(region)
	platform := workBuddyPlatform("")
	settings := wireSettings{privateDataMode: config.WirePrivateDataTrue}
	if c != nil {
		if config.NormalizeWirePlatform(c.wire.platform) == config.WirePlatformWindowsX64 {
			platform = workBuddyPlatform(config.WirePlatformWindowsX64)
		}
		if c.wire.privateDataMode != "" {
			settings.privateDataMode = c.wire.privateDataMode
		} else {
			settings.privateDataMode = config.WirePrivateDataTrue
		}
	}
	uid := strings.TrimSpace(opts.UserID)
	enterpriseID := strings.TrimSpace(opts.EnterpriseID)
	tenantID := strings.TrimSpace(opts.TenantID)
	enterprise := enterpriseID != "" || tenantID != ""

	headers := http.Header{}
	// 大小写逐字对齐抓包/文档（Go 的 Header.Set 会把 ID/Id、x-stainless-* 规范化，故用原始 key）。
	rawHeaderSet(headers, "Accept", "application/json")
	rawHeaderSet(headers, "Content-Type", "application/json")
	rawHeaderSet(headers, "x-stainless-arch", platform.stainlessArch)
	rawHeaderSet(headers, "x-stainless-lang", "js")
	rawHeaderSet(headers, "x-stainless-os", platform.stainlessOS)
	rawHeaderSet(headers, "x-stainless-package-version", wbStainlessPackageVersion)
	rawHeaderSet(headers, "x-stainless-retry-count", "0")
	rawHeaderSet(headers, "x-stainless-runtime", "node")
	rawHeaderSet(headers, "x-stainless-runtime-version", wbStainlessRuntimeVersion)
	if c != nil && c.wire.emitStainlessTimeout {
		rawHeaderSet(headers, "X-Stainless-Timeout", wbStainlessTimeoutValue)
	}
	rawHeaderSet(headers, "X-Conversation-ID", ids.ConversationID)
	rawHeaderSet(headers, "X-Conversation-Request-ID", ids.ConversationRequestID)
	rawHeaderSet(headers, "X-Conversation-Message-ID", ids.MessageID)
	rawHeaderSet(headers, "X-Request-ID", ids.MessageID)
	rawHeaderSet(headers, "X-Root-Request-ID", ids.RootRequestID)
	rawHeaderSet(headers, "X-Agent-Intent", "craft")
	rawHeaderSet(headers, "X-Agent-Runtime", "local-agent")
	rawHeaderSet(headers, "X-Agent-Type", "main")
	rawHeaderSet(headers, "X-Agent-Core", "agent-cli")
	rawHeaderSet(headers, "X-Agent-Purpose", "conversation")
	rawHeaderSet(headers, "X-Feature-Module", "local-task")
	rawHeaderSet(headers, "X-IDE-Name", "WorkBuddy")
	rawHeaderSet(headers, "X-IDE-Type", "WorkBuddy")
	rawHeaderSet(headers, "X-IDE-Version", spec.desktopVersion)
	rawHeaderSet(headers, "X-Client-Version", spec.desktopVersion)
	rawHeaderSet(headers, "X-Client-Platform", platform.clientPlatform)
	rawHeaderSet(headers, "X-Client-Product", spec.clientProduct)
	rawHeaderSet(headers, "X-Private-Data", wirePrivateDataValue(settings.privateDataMode, region, enterprise))
	domain := spec.domain
	if d := ResolveProtocolDirectDomain(opts); d != "" {
		domain = d
	}
	rawHeaderSet(headers, "X-Domain", domain)
	if uid != "" {
		rawHeaderSet(headers, "X-User-Id", uid)
	}
	rawHeaderSet(headers, "X-Auth-Method", "bearer")
	if uid != "" {
		rawHeaderSet(headers, "X-Userinfo", userinfoHeaderValue(uid, enterpriseID))
	}
	if enterpriseID != "" {
		rawHeaderSet(headers, "X-Enterprise-Id", enterpriseID)
		rawHeaderSet(headers, "X-Tenant-Id", firstNonEmpty(tenantID, enterpriseID))
		if strings.TrimSpace(opts.DepartmentFullName) != "" {
			rawHeaderSet(headers, "X-Department-Info", opts.DepartmentFullName)
		}
	}
	if token := strings.TrimSpace(opts.BearerToken); token != "" {
		rawHeaderSet(headers, "Authorization", "Bearer "+token)
	}
	if dt := strings.TrimSpace(opts.DeviceToken); dt != "" {
		rawHeaderSet(headers, "X-Device-Token", dt)
	}
	rawHeaderSet(headers, "User-Agent", spec.chatUA)
	rawHeaderSet(headers, "baggage", workBuddyBaggage(ids))
	rawHeaderSet(headers, "traceparent", "00-"+ids.TraceID+"-"+ids.SpanID+"-01")
	rawHeaderSet(headers, "b3", ids.TraceID+"-"+ids.SpanID+"-1-"+ids.ParentSpanID)
	rawHeaderSet(headers, "X-B3-TraceId", ids.TraceID)
	rawHeaderSet(headers, "X-B3-ParentSpanId", ids.ParentSpanID)
	rawHeaderSet(headers, "X-B3-SpanId", ids.SpanID)
	rawHeaderSet(headers, "X-B3-Sampled", "1")
	rawHeaderSet(headers, "X-Trace-ID", ids.TraceID)
	rawHeaderSet(headers, "X-Product", "SaaS")

	for k, v := range opts.ExtraHeaders {
		key := strings.TrimSpace(k)
		if key == "" || strings.TrimSpace(v) == "" {
			continue
		}
		lower := strings.ToLower(key)
		if wireProtectedHeaders[lower] || wireNoSendHeaders[lower] {
			continue
		}
		if strings.HasPrefix(lower, "x-no-") || strings.HasPrefix(lower, "x-wb-") || strings.HasPrefix(lower, "x-expert-") {
			continue
		}
		rawHeaderSet(headers, key, v)
	}
	trace := RequestTrace{
		ConversationID:        ids.ConversationID,
		ConversationRequestID: ids.ConversationRequestID,
		MessageID:             ids.MessageID,
	}
	return headers, trace
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// harnessMetadata 字段顺序与文档 §3.2 一致（struct 字段顺序即 JSON 顺序）。
type harnessPrevious struct {
	ConversationMessageID string `json:"conversationMessageId"`
}

type harnessAgent struct {
	Depth int `json:"depth"`
}

type harnessMetadata struct {
	SchemaVersion   int              `json:"schemaVersion"`
	HarnessVersion  string           `json:"harnessVersion"`
	StepIndex       int              `json:"stepIndex"`
	Previous        *harnessPrevious `json:"previous,omitempty"`
	ContextWindowID string           `json:"contextWindowId"`
	Agent           harnessAgent     `json:"agent"`
}

func buildHarnessMetadata(ids WireIDs, cliVersion string) string {
	meta := harnessMetadata{
		SchemaVersion:   1,
		HarnessVersion:  cliVersion,
		StepIndex:       ids.StepIndex,
		ContextWindowID: ids.ContextWindowID,
		Agent:           harnessAgent{Depth: 0},
	}
	if ids.StepIndex > 0 && ids.PreviousMessageID != "" {
		meta.Previous = &harnessPrevious{ConversationMessageID: ids.PreviousMessageID}
	}
	raw, err := marshalJSONNoEscape(meta)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func gzipCompress(payload []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(payload); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// isGzipParseFailure 判断响应是否表示上游无法解析 gzip 请求体（§3.5 回退条件）。
func isGzipParseFailure(status int, raw []byte) bool {
	if status == http.StatusUnsupportedMediaType {
		return true
	}
	if status != http.StatusBadRequest {
		return false
	}
	text := string(raw)
	lower := strings.ToLower(text)
	if !strings.Contains(text, "11101") {
		return false
	}
	return strings.Contains(lower, "gzip") || strings.Contains(lower, "compressed") || strings.Contains(lower, "invalid header")
}

func lastMessageRole(messages any) (role string, present bool) {
	switch list := messages.(type) {
	case []map[string]any:
		if len(list) == 0 {
			return "", false
		}
		return strings.ToLower(strings.TrimSpace(fmt.Sprint(list[len(list)-1]["role"]))), true
	case []any:
		if len(list) == 0 {
			return "", false
		}
		if m, ok := list[len(list)-1].(map[string]any); ok {
			return strings.ToLower(strings.TrimSpace(fmt.Sprint(m["role"]))), true
		}
		return "", true
	default:
		return "", false
	}
}

func reasoningSummaryRequested(body map[string]any) bool {
	if thinking, ok := body["thinking"].(map[string]any); ok {
		if kind, ok := thinking["type"].(string); ok {
			switch strings.ToLower(strings.TrimSpace(kind)) {
			case "disabled", "none", "off":
				return false
			case "enabled", "adaptive":
				return true
			}
		}
	}
	if _, ok := body["reasoning_effort"].(string); ok {
		return true
	}
	if _, ok := body["reasoningEffort"].(string); ok {
		return true
	}
	if reasoning, ok := body["reasoning"].(map[string]any); ok {
		if _, ok := reasoning["effort"].(string); ok {
			return true
		}
	}
	if thinking, ok := body["thinking"].(map[string]any); ok {
		if kind, ok := thinking["type"].(string); ok && strings.EqualFold(strings.TrimSpace(kind), "enabled") {
			return true
		}
	}
	return false
}

func ensureExtraVars(body map[string]any) map[string]any {
	if raw, ok := body["extra_vars"]; ok {
		if m, ok := raw.(map[string]any); ok && m != nil {
			return m
		}
	}
	extra := map[string]any{}
	body["extra_vars"] = extra
	return extra
}

func cloneAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func utf16Length(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// userInputLength 复刻 JS String.length：字符串直接取 UTF-16 code unit 数；
// 数组 content 只累加 type 为 text（缺省 type 视为 text）的 text.length。
func userInputLength(content any) int {
	switch c := content.(type) {
	case string:
		return utf16Length(c)
	case []any:
		total := 0
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := m["type"].(string)
			if typ == "" || strings.EqualFold(typ, "text") {
				if text, ok := m["text"].(string); ok {
					total += utf16Length(text)
				}
			}
		}
		return total
	case []map[string]any:
		total := 0
		for _, m := range c {
			typ, _ := m["type"].(string)
			if typ == "" || strings.EqualFold(typ, "text") {
				if text, ok := m["text"].(string); ok {
					total += utf16Length(text)
				}
			}
		}
		return total
	default:
		return 0
	}
}

func lastUserMessageContent(messages any) any {
	switch list := messages.(type) {
	case []map[string]any:
		for i := len(list) - 1; i >= 0; i-- {
			if strings.EqualFold(strings.TrimSpace(fmt.Sprint(list[i]["role"])), "user") {
				return list[i]["content"]
			}
		}
	case []any:
		for i := len(list) - 1; i >= 0; i-- {
			if m, ok := list[i].(map[string]any); ok {
				if strings.EqualFold(strings.TrimSpace(fmt.Sprint(m["role"])), "user") {
					return m["content"]
				}
			}
		}
	}
	return nil
}

type growthEventExtra struct {
	InputLength      int    `json:"inputLength"`
	RequestModelID   string `json:"requestModelId"`
	RequestModelName string `json:"requestModelName"`
	Mode             string `json:"mode"`
	Command          string `json:"command"`
}

type growthEventItem struct {
	EventCode string           `json:"eventCode"`
	ID        string           `json:"id"`
	Extra     growthEventExtra `json:"extra"`
}

func growthEventKey(raw json.RawMessage) (code, id string, ok bool) {
	var probe struct {
		EventCode string `json:"eventCode"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return "", "", false
	}
	return probe.EventCode, probe.ID, true
}

// mergeGrowthEvent 按文档 §3.3 合并 extra_vars.growthEvent（JSON 字符串数组）：
// 保留其他事件；同 code 同 id 不重复；旧会话/旧账号同 code 事件被替换。
func mergeGrowthEvent(extra map[string]any, messages any, convID, modelID, modelDisplayName string) {
	if modelDisplayName == "" {
		modelDisplayName = modelID
	}
	content := lastUserMessageContent(messages)
	event := growthEventItem{
		EventCode: "chat_request_send",
		ID:        convID,
		Extra: growthEventExtra{
			InputLength:      userInputLength(content),
			RequestModelID:   modelID,
			RequestModelName: modelDisplayName,
			Mode:             "craft",
			Command:          "",
		},
	}
	newRaw, err := marshalJSONNoEscape(event)
	if err != nil {
		return
	}
	var existing []json.RawMessage
	if raw, ok := extra["growthEvent"]; ok && raw != nil {
		switch v := raw.(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				if err := json.Unmarshal([]byte(v), &existing); err != nil {
					// 调用方已有值无法解析为数组：原样保留，不冒险覆盖。
					return
				}
			}
		case []any:
			if encoded, err := marshalJSONNoEscape(v); err == nil {
				_ = json.Unmarshal(encoded, &existing)
			}
		case []json.RawMessage:
			existing = append(existing, v...)
		default:
			return
		}
	}
	kept := make([]json.RawMessage, 0, len(existing)+1)
	hasSame := false
	for _, item := range existing {
		code, id, ok := growthEventKey(item)
		if ok && code == "chat_request_send" {
			if id == convID {
				hasSame = true
				kept = append(kept, item)
				continue
			}
			// 旧账号/旧会话的同 code 事件：替换掉。
			continue
		}
		kept = append(kept, item)
	}
	if !hasSame {
		kept = append(kept, json.RawMessage(newRaw))
	}
	encoded, err := marshalJSONNoEscape(kept)
	if err != nil {
		return
	}
	// RawMessage 数组会被正常序列化为 JSON 数组字符串。
	extra["growthEvent"] = string(encoded)
}

// decorateWorkBuddyCLIBody 是单趟 body 装饰器：只补缺，不覆盖调用方显式值。
func decorateWorkBuddyCLIBody(body map[string]any, opts ChatOptions, ids WireIDs, region string, emitGrowthEvent bool) {
	// max_completion_tokens -> max_tokens（显式 max_tokens 优先）并删除别名。
	if raw, ok := body["max_completion_tokens"]; ok {
		if _, has := body["max_tokens"]; !has && raw != nil {
			body["max_tokens"] = raw
		}
		delete(body, "max_completion_tokens")
	}
	delete(body, "prompt_cache_retention")
	if _, ok := body["cache_retention"]; !ok {
		body["cache_retention"] = "long"
	}
	if _, ok := body["reasoning_summary"]; !ok && reasoningSummaryRequested(body) {
		body["reasoning_summary"] = "auto"
	}
	extra := ensureExtraVars(body)
	if _, ok := extra["harnessMetadata"]; !ok {
		extra["harnessMetadata"] = buildHarnessMetadata(ids, workBuddyRegion(region).cliVersion)
	}
	role, hasMessages := lastMessageRole(body["messages"])
	if _, ok := extra["initiator"]; !ok && hasMessages {
		if role == "user" {
			extra["initiator"] = "user"
		} else {
			extra["initiator"] = "agent"
		}
	}
	if _, ok := extra["interactionType"]; !ok && hasMessages {
		extra["interactionType"] = "prompt"
	}
	if region == wbGLRegion && emitGrowthEvent && hasMessages && role == "user" {
		modelID := strings.TrimSpace(opts.Model)
		mergeGrowthEvent(extra, body["messages"], ids.ConversationID, modelID, opts.ModelDisplayName)
	}
}

// WorkBuddyCLIHeaderNames 返回 workbuddy-cli 聊天请求可能出现的头名（仅名称，不含值）。
func WorkBuddyCLIHeaderNames() []string {
	names := []string{
		"Accept", "Content-Type", "Content-Encoding", "Authorization",
		"x-stainless-arch", "x-stainless-lang", "x-stainless-os", "x-stainless-package-version",
		"x-stainless-retry-count", "x-stainless-runtime", "x-stainless-runtime-version",
		"X-Stainless-Timeout",
		"X-Conversation-ID", "X-Conversation-Request-ID", "X-Conversation-Message-ID",
		"X-Request-ID", "X-Root-Request-ID",
		"X-Agent-Intent", "X-Agent-Runtime", "X-Agent-Type", "X-Agent-Core", "X-Agent-Purpose",
		"X-Feature-Module",
		"X-IDE-Name", "X-IDE-Type", "X-IDE-Version",
		"X-Client-Version", "X-Client-Platform", "X-Client-Product",
		"X-Private-Data", "X-Domain", "X-User-Id", "X-Auth-Method", "X-Userinfo",
		"X-Enterprise-Id", "X-Tenant-Id", "X-Department-Info", "X-Device-Token",
		"User-Agent", "baggage", "traceparent", "b3",
		"X-B3-TraceId", "X-B3-ParentSpanId", "X-B3-SpanId", "X-B3-Sampled", "X-Trace-ID",
		"X-Product",
	}
	sort.Strings(names)
	return names
}

// LegacyHeaderNames 返回 legacy 画像可能出现的头名（仅名称，不含值）。
func LegacyHeaderNames() []string {
	names := []string{
		"Accept", "Content-Type", "Authorization", "User-Agent",
		"X-Requested-With", "X-Agent-Intent", "X-IDE-Type", "X-IDE-Name", "X-IDE-Version",
		"X-Domain", "X-Product", "X-User-Id", "X-Conversation-ID",
		"X-Conversation-Request-ID", "X-Conversation-Message-ID", "X-Request-ID",
		"X-Enterprise-Id", "X-Tenant-Id", "X-Department-Info",
		"X-Product-Version", "X-Env-ID",
	}
	sort.Strings(names)
	return names
}

// WireHeaderNames 按当前配置画像返回诊断用头名列表（绝不包含头值）。
func WireHeaderNames(profile string) []string {
	if config.NormalizeWireProfile(profile) == config.WireProfileWorkBuddyCLI {
		return WorkBuddyCLIHeaderNames()
	}
	return LegacyHeaderNames()
}
