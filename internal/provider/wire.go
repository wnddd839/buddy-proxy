package provider

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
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
	return EffectiveWireProfile(c.wire.profile, opts.Product)
}

// EffectiveWireProfile 返回给定配置画像与外发 product 下实际生效的画像。
// 文档 §8.3：只有配置为 workbuddy-cli 且 product=workbuddy 时才生效，否则 legacy。
func EffectiveWireProfile(configuredProfile, product string) string {
	if config.NormalizeWireProfile(configuredProfile) == config.WireProfileWorkBuddyCLI &&
		config.NormalizeProduct(product) == "workbuddy" {
		return config.WireProfileWorkBuddyCLI
	}
	return config.WireProfileLegacy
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

// SessionKey 与显式 ConversationID 的隔离派生使用固定合成时间戳，
// 保证同一 (uid, clientValue) 在进程重启/多实例后仍得到相同 UUIDv7（不依赖内存归属表）。
const (
	wbDeterministicEpochMs int64 = 1761140833592
	wireStepTTLMs          int64 = 2 * 60 * 60 * 1000
	wireStepMaxEntries           = 4096
	wireStepMaxAttempts          = 16
	wireStepMaxCommitted         = 64
)

type wireCommittedStep struct {
	MessageID   string
	Fingerprint string
}

type wireStepAttempt struct {
	Fingerprint       string
	MessageID         string
	StepIndex         int
	PreviousMessageID string
}

type wireStepEntry struct {
	Committed []wireCommittedStep
	Attempts  []wireStepAttempt
	UpdatedAt int64
}

func randomUUIDv7(nowMs int64) string {
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		seed = wireSeed("rand", "fallback", strconv.FormatInt(nowMs, 10)+":"+strconv.FormatInt(time.Now().UnixNano(), 10))
	}
	return wireUUIDv7(seed, nowMs)
}

// deriveConversationID 按 (uid, scope) 确定性派生账号隔离的 X-Conversation-ID。
func deriveConversationID(uid, scope string) string {
	return wireUUIDv7(wireSeed("conv", uid, scope), wbDeterministicEpochMs)
}

// wireMessagesFingerprint 标识一次具体请求的消息形态：
// 重试（消息完全相同）命中同一待提交步；工具续步（追加 assistant/tool）产生新指纹。
func wireMessagesFingerprint(messages []map[string]any) string {
	raw, err := json.Marshal(messages)
	if err != nil {
		raw = []byte(fmt.Sprint(messages))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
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

func (c *Client) pruneWireStepsLocked(nowMs int64) {
	if c.wireState.steps == nil {
		c.wireState.steps = map[string]*wireStepEntry{}
		return
	}
	if len(c.wireState.steps) == 0 {
		return
	}
	cutoff := nowMs - wireStepTTLMs
	for key, entry := range c.wireState.steps {
		if entry == nil || entry.UpdatedAt < cutoff {
			delete(c.wireState.steps, key)
		}
	}
	for len(c.wireState.steps) >= wireStepMaxEntries {
		var oldestKey string
		var oldest int64
		first := true
		for k, e := range c.wireState.steps {
			if first || e.UpdatedAt < oldest {
				oldestKey, oldest, first = k, e.UpdatedAt, false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(c.wireState.steps, oldestKey)
	}
}

// peekWireStep 在发送前取该 (uid, conversationID, turnID) 的下一/当前步：
//   - 已提交步或待提交尝试命中同一消息指纹 => 重试复用同一 messageID/stepIndex/previous；
//   - 新指纹（工具续步）=> stepIndex = 已提交+在途尝试数，previous = 上一实际发出 messageID；
//   - 换 uid/会话/新轮 => 新状态条目，从 stepIndex=0、无 previous 开始。
func (c *Client) peekWireStep(uid, convID, turnID, fingerprint string, baseMs, nowMs int64) (stepIndex int, messageID, previousMessageID string) {
	derive := func(idx int) string {
		return wireUUIDv7Hex(wireSeed("msg", uid, convID+"\x1e"+turnID+"\x1e"+strconv.Itoa(idx)), baseMs)
	}
	if c == nil {
		return 0, derive(0), ""
	}
	key := uid + "\x00" + convID + "\x00" + turnID
	c.wireState.mu.Lock()
	defer c.wireState.mu.Unlock()
	c.pruneWireStepsLocked(nowMs)
	entry := c.wireState.steps[key]
	if entry == nil {
		entry = &wireStepEntry{}
		c.wireState.steps[key] = entry
	}
	for i := len(entry.Committed) - 1; i >= 0; i-- {
		if entry.Committed[i].Fingerprint == fingerprint {
			prev := ""
			if i > 0 {
				prev = entry.Committed[i-1].MessageID
			}
			entry.UpdatedAt = nowMs
			return i, entry.Committed[i].MessageID, prev
		}
	}
	for _, attempt := range entry.Attempts {
		if attempt.Fingerprint == fingerprint {
			entry.UpdatedAt = nowMs
			return attempt.StepIndex, attempt.MessageID, attempt.PreviousMessageID
		}
	}
	stepIndex = len(entry.Committed) + len(entry.Attempts)
	if stepIndex > 0 {
		if len(entry.Attempts) > 0 {
			previousMessageID = entry.Attempts[len(entry.Attempts)-1].MessageID
		} else if len(entry.Committed) > 0 {
			previousMessageID = entry.Committed[len(entry.Committed)-1].MessageID
		}
	}
	messageID = derive(stepIndex)
	entry.Attempts = append(entry.Attempts, wireStepAttempt{
		Fingerprint:       fingerprint,
		MessageID:         messageID,
		StepIndex:         stepIndex,
		PreviousMessageID: previousMessageID,
	})
	if len(entry.Attempts) > wireStepMaxAttempts {
		entry.Attempts = entry.Attempts[len(entry.Attempts)-wireStepMaxAttempts:]
	}
	entry.UpdatedAt = nowMs
	return stepIndex, messageID, previousMessageID
}

// commitWireStep 在上游成功完成一次模型调用后推进步状态；同一 messageID 重复提交幂等。
func (c *Client) commitWireStep(uid, convID, turnID, fingerprint, messageID string, nowMs int64) {
	if c == nil || messageID == "" {
		return
	}
	key := uid + "\x00" + convID + "\x00" + turnID
	c.wireState.mu.Lock()
	defer c.wireState.mu.Unlock()
	c.pruneWireStepsLocked(nowMs)
	entry := c.wireState.steps[key]
	if entry == nil {
		entry = &wireStepEntry{}
		c.wireState.steps[key] = entry
	}
	kept := entry.Attempts[:0]
	for _, attempt := range entry.Attempts {
		if attempt.MessageID == messageID || attempt.Fingerprint == fingerprint {
			continue
		}
		kept = append(kept, attempt)
	}
	entry.Attempts = kept
	for _, committed := range entry.Committed {
		if committed.MessageID == messageID {
			entry.UpdatedAt = nowMs
			return
		}
	}
	entry.Committed = append(entry.Committed, wireCommittedStep{MessageID: messageID, Fingerprint: fingerprint})
	if len(entry.Committed) > wireStepMaxCommitted {
		entry.Committed = entry.Committed[len(entry.Committed)-wireStepMaxCommitted:]
	}
	entry.UpdatedAt = nowMs
}

func (c *Client) resolveWireIDs(opts ChatOptions, now time.Time) WireIDs {
	uid := strings.TrimSpace(opts.UserID)
	nowMs := now.UnixMilli()
	baseMs := nowMs
	if c != nil && c.wire.startedMs > 0 {
		baseMs = c.wire.startedMs
	}
	override := opts.WireIDs

	// ConversationID 优先级：
	//   1. WireIDs 覆盖（网关/测试注入的最终 ID）
	//   2. SessionKey（默认：按 (uid, SessionKey) 稳定派生，避免同首句碰撞）
	//   3. 外部显式 ConversationID（按 (uid, clientValue) 确定性隔离派生）
	//   4. 请求级随机 UUIDv7（无会话信号，避免同首句碰撞）
	var convID string
	if override != nil {
		if raw := strings.TrimSpace(override.ConversationID); raw != "" {
			if isUUID36(raw) {
				convID = strings.ToLower(raw)
			} else {
				convID = deriveConversationID(uid, "override:"+raw)
			}
		}
	}
	if convID == "" {
		switch {
		case strings.TrimSpace(opts.SessionKey) != "":
			convID = deriveConversationID(uid, "session:"+strings.TrimSpace(opts.SessionKey))
		case strings.TrimSpace(opts.ConversationID) != "":
			convID = deriveConversationID(uid, "conv:"+strings.TrimSpace(opts.ConversationID))
		default:
			convID = randomUUIDv7(nowMs)
		}
	}

	_, turnScope := lastUserTurn(opts.Messages)
	turnSeed := wireSeed("turn", uid, convID+"\x1e"+turnScope)
	turnID := wireUUIDv7Hex(turnSeed, baseMs)
	ctxSeed := wireSeed("ctxwin", uid, convID)
	ctxWindowID := wireUUIDv7(ctxSeed, wbDeterministicEpochMs)
	traceSeed := wireSeed("trace", uid, convID)
	traceID := hex.EncodeToString(traceSeed[:16])
	parentSeed := wireSeed("pspan", uid, convID)
	parentSpanID := hex.EncodeToString(parentSeed[:8])

	stepIndex := 0
	messageID := ""
	prevMessageID := ""
	if override != nil {
		stepIndex = override.StepIndex
		prevMessageID = strings.ToLower(strings.TrimSpace(override.PreviousMessageID))
		messageID = wireUUIDv7Hex(wireSeed("msg", uid, convID+"\x1e"+turnID+"\x1e"+strconv.Itoa(stepIndex)), baseMs)
	} else {
		fingerprint := wireMessagesFingerprint(opts.Messages)
		stepIndex, messageID, prevMessageID = c.peekWireStep(uid, convID, turnID, fingerprint, baseMs, nowMs)
	}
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

// outboundPromptCacheKey 实现文档 §3.4 的账号隔离透传：
// 无论是否首次出现，都按 (uid, clientKey) 确定性派生，重启/多实例后仍隔离。
// 仅在 WirePromptCacheKeyPassthrough 开启时调用。
func (c *Client) outboundPromptCacheKey(uid, clientKey string) string {
	uid = strings.TrimSpace(uid)
	clientKey = strings.TrimSpace(clientKey)
	if uid == "" || clientKey == "" {
		return ""
	}
	return derivePromptCacheKey(uid, clientKey, wbDeterministicEpochMs)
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
	"x-stainless-arch": true, "x-stainless-lang": true, "x-stainless-os": true,
	"x-stainless-package-version": true, "x-stainless-retry-count": true,
	"x-stainless-runtime": true, "x-stainless-runtime-version": true,
	"x-stainless-timeout": true, "x-device-token": true,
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
		if strings.HasPrefix(lower, "x-stainless-") {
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
	text := string(raw)
	lower := strings.ToLower(text)
	if status == http.StatusUnsupportedMediaType {
		// 415 仅在响应体确实指向 gzip/Content-Encoding 解析失败时才回退；
		// 泛化的 415（空体/其它媒体类型）不得触发永久禁用 gzip。
		if strings.Contains(lower, "gzip") || strings.Contains(lower, "content-encoding") ||
			strings.Contains(lower, "content encoding") || strings.Contains(lower, "compressed") {
			return true
		}
		if strings.Contains(lower, "encoding") && (strings.Contains(lower, "parse") || strings.Contains(lower, "invalid") ||
			strings.Contains(lower, "unsupported") || strings.Contains(lower, "decode") || strings.Contains(lower, "failed")) {
			return true
		}
		return false
	}
	if status != http.StatusBadRequest {
		return false
	}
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
