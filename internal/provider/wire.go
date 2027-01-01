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
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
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
// 说明（P3 评估）：provider 内对同号同轮的 message/turn/request id 固定使用
// Client.wire.startedMs 作为 UUIDv7 时间前缀，而不是每条请求取实时时间。这是
// 有意为之：进程内重试/工具续步必须稳定复现同一 UUIDv7，且固定前缀让前 48bit
// 仅反映进程启动时刻；代价是不同时间生成的 ID 时间前缀相同、跨进程重启后才变化。
// 上游未依赖该前缀做时间排序，改变它会破坏文档 §4.4 与既有 golden/重试测试，
// 因此保持现状，仅记录语义。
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
	// wireStepMaxIssued 保留已分配过的 messageID 原始步序/previous，覆盖 attempt
	// 滑窗淘汰后的迟到提交，避免旧 attempt 被当成新步污染步链。
	wireStepMaxIssued      = 64
	wireSendTimeMaxEntries = 4096
	// wireGzipRetryCooldownMs 限制 gzip 回退后的禁用时长：客户端命中一次
	// gzip 解析失败后短时间内继续走明文，冷却结束后自动再试 gzip，避免
	// 进程级永久退化（例如上游临时灰度/偶发 415 之后长期失去压缩）。
	wireGzipRetryCooldownMs int64 = 5 * 60 * 1000
)

type wireCommittedStep struct {
	MessageID         string
	Fingerprint       string
	StepIndex         int
	PreviousMessageID string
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
	// Issued 按 messageID 记录创建时的 StepIndex/PreviousMessageID；Attempts
	// 只保留最近 16 条，迟到提交仍能按原始步序落库。
	Issued    map[string]wireStepAttempt
	UpdatedAt int64
	// NextStep 是单调递增的下一个步序；Committed/Attempts 只是滑窗，
	// 不能再用 len(Committed)+len(Attempts) 推导 stepIndex，否则滑窗裁剪后
	// 会复用旧步序与 MessageID。
	NextStep int
	// Generation 在状态条目因 TTL 过期或容量淘汰被清理时递增，用于让
	// 重新开始的 step0 派生到不同的 MessageID，避免跨 TTL 复用同一 ID。
	Generation int

	// 以下字段只由 wireState.mu 保护，用于 O(1) 的 LRU 淘汰。
	key   string
	prev  *wireStepEntry
	next  *wireStepEntry
	inLRU bool
}

type wireSendTimeNode struct {
	key        string
	value      int64
	prev, next *wireSendTimeNode
}

type wireGenerationNode struct {
	key        string
	gen        int
	prev, next *wireGenerationNode
}

// wireStepAux 是 Client.wireState 的辅助索引。Client 结构体在 client.go 中，
// wire.go 不改该文件，因此按 Client 指针挂在包级表里；所有字段只在持有
// 对应 Client.wireState.mu 时访问。
type wireStepAux struct {
	head  *wireStepEntry
	tail  *wireStepEntry
	count int

	sendHead  *wireSendTimeNode
	sendTail  *wireSendTimeNode
	sendCount int
	sendByKey map[string]*wireSendTimeNode

	genHead  *wireGenerationNode
	genTail  *wireGenerationNode
	genCount int
	genByKey map[string]*wireGenerationNode

	gzipDisabledSinceMs int64
}

// wireAuxByClient 按 *Client 缓存辅助索引；Client 生命周期内复用，进程内
// 通常只有个位数 Client，条目本身很小。测试可通过 dropWireAux 清理。
var wireAuxByClient sync.Map // *Client -> *wireStepAux

func dropWireAux(c *Client) {
	if c != nil {
		wireAuxByClient.Delete(c)
	}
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

// wireMessagesDefinitelyEmpty 保守判断消息在 EnsureUpstreamMessagesWithReplay
// 之后必然为空（全部 content 空白且无 tool_calls/tool_call_id）。只有确定
// 不会发出的请求才跳过步状态写入，避免误伤非空消息。
func wireMessagesDefinitelyEmpty(messages []map[string]any) bool {
	if len(messages) == 0 {
		return true
	}
	for _, msg := range messages {
		if !messageContentEmpty(msg["content"]) {
			return false
		}
		if len(asAnySlice(msg["tool_calls"])) > 0 || msg["tool_call_id"] != nil {
			return false
		}
	}
	return true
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

// wireMessageID 派生步 MessageID。generation=0 时与文档 §4.4 的公式逐字节一致；
// 状态条目因 TTL 过期/容量淘汰重新开始后 generation>0，避免跨 TTL 复用同一 step0 ID。
func wireMessageID(uid, convID, turnID string, stepIndex, generation int, baseMs int64) string {
	scope := convID + "\x1e" + turnID + "\x1e" + strconv.Itoa(stepIndex)
	if generation > 0 {
		scope += "\x1e" + strconv.Itoa(generation)
	}
	return wireUUIDv7Hex(wireSeed("msg", uid, scope), baseMs)
}

func (c *Client) wireAuxLocked(nowMs int64) *wireStepAux {
	var aux *wireStepAux
	if v, ok := wireAuxByClient.Load(c); ok {
		aux, _ = v.(*wireStepAux)
	}
	if aux == nil {
		aux = &wireStepAux{}
		wireAuxByClient.Store(c, aux)
	}
	if c.wireState.steps == nil {
		c.wireState.steps = map[string]*wireStepEntry{}
	}
	// 外部（测试/调试）直接改写 steps map 时，长度会与索引不一致；此时仅在
	// 索引失配的首次调用重建一次，常规路径是 O(1) 比较。
	if aux.count != len(c.wireState.steps) {
		aux.rebuildStepsLocked(c.wireState.steps)
	}
	return aux
}

func (a *wireStepAux) rebuildStepsLocked(steps map[string]*wireStepEntry) {
	a.head, a.tail, a.count = nil, nil, 0
	entries := make([]*wireStepEntry, 0, len(steps))
	for k, e := range steps {
		if e == nil {
			delete(steps, k)
			continue
		}
		e.key = k
		e.prev, e.next = nil, nil
		e.inLRU = false
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].UpdatedAt != entries[j].UpdatedAt {
			return entries[i].UpdatedAt < entries[j].UpdatedAt
		}
		return entries[i].key < entries[j].key
	})
	for _, e := range entries {
		a.linkTail(e)
	}
}

func (a *wireStepAux) linkTail(e *wireStepEntry) {
	e.prev = a.tail
	e.next = nil
	if a.tail != nil {
		a.tail.next = e
	} else {
		a.head = e
	}
	a.tail = e
	e.inLRU = true
	a.count++
}

func (a *wireStepAux) unlink(e *wireStepEntry) {
	if !e.inLRU {
		return
	}
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		a.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		a.tail = e.prev
	}
	e.prev, e.next = nil, nil
	e.inLRU = false
	if a.count > 0 {
		a.count--
	}
}

func (a *wireStepAux) moveTail(e *wireStepEntry) {
	if a.tail == e {
		return
	}
	if e.inLRU {
		a.unlink(e)
	}
	a.linkTail(e)
}

func (c *Client) bumpWireGenerationLocked(a *wireStepAux, key string, oldGen int) {
	if key == "" {
		return
	}
	if a.genByKey == nil {
		a.genByKey = map[string]*wireGenerationNode{}
	}
	if n := a.genByKey[key]; n != nil {
		if oldGen >= n.gen {
			n.gen = oldGen + 1
		} else {
			n.gen++
		}
		// move to tail
		if a.genTail != n {
			if n.prev != nil {
				n.prev.next = n.next
			} else {
				a.genHead = n.next
			}
			if n.next != nil {
				n.next.prev = n.prev
			}
			n.prev, n.next = a.genTail, nil
			if a.genTail != nil {
				a.genTail.next = n
			} else {
				a.genHead = n
			}
			a.genTail = n
		}
	} else {
		n := &wireGenerationNode{key: key, gen: oldGen + 1}
		a.genByKey[key] = n
		n.prev = a.genTail
		if a.genTail != nil {
			a.genTail.next = n
		} else {
			a.genHead = n
		}
		a.genTail = n
		a.genCount++
	}
	for a.genCount > wireStepMaxEntries && a.genHead != nil {
		h := a.genHead
		a.genHead = h.next
		if a.genHead != nil {
			a.genHead.prev = nil
		} else {
			a.genTail = nil
		}
		delete(a.genByKey, h.key)
		a.genCount--
	}
}

func (c *Client) removeWireEntryLocked(a *wireStepAux, e *wireStepEntry, bumpGen bool) {
	if e == nil {
		return
	}
	a.unlink(e)
	if e.key != "" {
		if c.wireState.steps[e.key] == e {
			delete(c.wireState.steps, e.key)
		}
		if bumpGen {
			c.bumpWireGenerationLocked(a, e.key, e.Generation)
		}
	}
	e.key = ""
}

func (c *Client) pruneWireStepsWithAuxLocked(a *wireStepAux, nowMs int64) {
	// gzip 运行期禁用的冷却（见 maybeReenableGzipLocked）挂在同一把锁下。
	c.maybeReenableGzipLocked(a, nowMs)
	cutoff := nowMs - wireStepTTLMs
	// LRU 列表按最近访问排序，最老条目都在队首；只有过期队列前缀会被清理，
	// 不再每次请求扫描整个 map。非队首的过期条目在按 key 访问时单独判定。
	for a.head != nil && a.head.UpdatedAt < cutoff {
		c.removeWireEntryLocked(a, a.head, true)
	}
	// 外部直接预填造成超表时也只做一次 O(k) 淘汰（常规路径 count 不超过上限，
	// 这里直接跳过），保证任意入口后表大小都 <= wireStepMaxEntries。
	for a.count > wireStepMaxEntries && a.head != nil {
		c.removeWireEntryLocked(a, a.head, true)
	}
}

func (c *Client) pruneWireStepsLocked(nowMs int64) {
	a := c.wireAuxLocked(nowMs)
	c.pruneWireStepsWithAuxLocked(a, nowMs)
}

func (c *Client) getWireEntryLocked(a *wireStepAux, key string, nowMs int64) *wireStepEntry {
	e := c.wireState.steps[key]
	if e == nil {
		return nil
	}
	if e.UpdatedAt < nowMs-wireStepTTLMs {
		c.removeWireEntryLocked(a, e, true)
		return nil
	}
	if !e.inLRU {
		e.key = key
		a.linkTail(e)
	}
	return e
}

func (c *Client) insertWireEntryLocked(a *wireStepAux, key string, nowMs int64) *wireStepEntry {
	gen := 0
	if n := a.genByKey[key]; n != nil {
		gen = n.gen
	}
	e := &wireStepEntry{UpdatedAt: nowMs, Generation: gen, key: key}
	c.wireState.steps[key] = e
	a.linkTail(e)
	for a.count > wireStepMaxEntries && a.head != nil {
		c.removeWireEntryLocked(a, a.head, true)
	}
	return e
}

func (c *Client) touchWireEntryLocked(a *wireStepAux, e *wireStepEntry, nowMs int64) {
	e.UpdatedAt = nowMs
	a.moveTail(e)
}

// wireEntryNextStep 取下一个单调步序；兼容测试直接预填旧结构（StepIndex 为 0）
// 或旧状态（NextStep 未写）的情况，避免步序回退。
func wireEntryNextStep(entry *wireStepEntry) int {
	next := entry.NextStep
	fallback := len(entry.Committed) + len(entry.Attempts)
	if fallback > next {
		next = fallback
	}
	for _, cs := range entry.Committed {
		if cs.StepIndex+1 > next {
			next = cs.StepIndex + 1
		}
	}
	for _, attempt := range entry.Attempts {
		if attempt.StepIndex+1 > next {
			next = attempt.StepIndex + 1
		}
	}
	return next
}

// wireLatestMessageID 返回步序最高的 messageID（在途尝试优先于已提交步），
// 作为下一步 previous，避免并发乱序提交时 previous 回退到较旧消息。
func wireLatestMessageID(entry *wireStepEntry) string {
	bestIdx := -1
	best := ""
	for _, cs := range entry.Committed {
		if cs.StepIndex >= bestIdx {
			bestIdx = cs.StepIndex
			best = cs.MessageID
		}
	}
	for _, attempt := range entry.Attempts {
		if attempt.StepIndex >= bestIdx {
			bestIdx = attempt.StepIndex
			best = attempt.MessageID
		}
	}
	return best
}

func trimCommittedWindow(committed []wireCommittedStep) []wireCommittedStep {
	if len(committed) <= wireStepMaxCommitted {
		return committed
	}
	trimmed := make([]wireCommittedStep, wireStepMaxCommitted)
	copy(trimmed, committed[len(committed)-wireStepMaxCommitted:])
	return trimmed
}

func trimAttemptWindow(attempts []wireStepAttempt) []wireStepAttempt {
	if len(attempts) <= wireStepMaxAttempts {
		return attempts
	}
	trimmed := make([]wireStepAttempt, wireStepMaxAttempts)
	copy(trimmed, attempts[len(attempts)-wireStepMaxAttempts:])
	return trimmed
}

// markGzipDisabled 记录 gzip 被禁用的实际时间点，供冷却按时间判断。
func (c *Client) markGzipDisabled(nowMs int64) {
	if c == nil {
		return
	}
	c.wireState.mu.Lock()
	a := c.wireAuxLocked(nowMs)
	c.gzipDisabled.Store(true)
	a.gzipDisabledSinceMs = nowMs
	c.wireState.mu.Unlock()
}

// gzipDisabledAt 按请求时间判断 gzip 是否仍处于禁用冷却期；冷却到期时
// 立即清除禁用标记，即使期间没有任何请求（稀疏流量不必等第二次请求）。
func (c *Client) gzipDisabledAt(nowMs int64) bool {
	if c == nil || !c.gzipDisabled.Load() {
		return false
	}
	c.wireState.mu.Lock()
	a := c.wireAuxLocked(nowMs)
	c.maybeReenableGzipLocked(a, nowMs)
	disabled := c.gzipDisabled.Load()
	c.wireState.mu.Unlock()
	return disabled
}

// maybeReenableGzipLocked 在冷却期结束后清除进程级 gzipDisabled 标记。
// 兼容测试/旧路径直接 Store(true) 未记录时间点的情况：首次遇到时以当前
// 请求时间起算；正常路径由 markGzipDisabled 记录真实禁用时间。
func (c *Client) maybeReenableGzipLocked(a *wireStepAux, nowMs int64) {
	if c == nil || !c.gzipDisabled.Load() {
		return
	}
	if a.gzipDisabledSinceMs == 0 {
		a.gzipDisabledSinceMs = nowMs
		return
	}
	if nowMs-a.gzipDisabledSinceMs >= wireGzipRetryCooldownMs {
		c.gzipDisabled.Store(false)
		a.gzipDisabledSinceMs = 0
	}
}

// peekWireStep 在发送前取该 (uid, conversationID, turnID) 的下一/当前步：
//   - 已提交步或待提交尝试命中同一消息指纹 => 重试复用同一 messageID/stepIndex/previous；
//   - 新指纹（工具续步）=> stepIndex 单调递增，previous = 上一实际发出 messageID；
//   - 换 uid/会话/新轮 => 新状态条目，从 stepIndex=0、无 previous 开始。
func (c *Client) peekWireStep(uid, convID, turnID, fingerprint string, baseMs, nowMs int64) (stepIndex int, messageID, previousMessageID string) {
	if c == nil {
		return 0, wireMessageID(uid, convID, turnID, 0, 0, baseMs), ""
	}
	key := uid + "\x00" + convID + "\x00" + turnID
	c.wireState.mu.Lock()
	defer c.wireState.mu.Unlock()
	a := c.wireAuxLocked(nowMs)
	c.pruneWireStepsWithAuxLocked(a, nowMs)
	entry := c.getWireEntryLocked(a, key, nowMs)
	if entry == nil {
		entry = c.insertWireEntryLocked(a, key, nowMs)
	}
	for i := len(entry.Committed) - 1; i >= 0; i-- {
		if entry.Committed[i].Fingerprint == fingerprint {
			prev := entry.Committed[i].PreviousMessageID
			if prev == "" && i > 0 {
				prev = entry.Committed[i-1].MessageID
			}
			c.touchWireEntryLocked(a, entry, nowMs)
			return entry.Committed[i].StepIndex, entry.Committed[i].MessageID, prev
		}
	}
	for _, attempt := range entry.Attempts {
		if attempt.Fingerprint == fingerprint {
			c.touchWireEntryLocked(a, entry, nowMs)
			return attempt.StepIndex, attempt.MessageID, attempt.PreviousMessageID
		}
	}
	stepIndex = wireEntryNextStep(entry)
	entry.NextStep = stepIndex + 1
	previousMessageID = wireLatestMessageID(entry)
	messageID = wireMessageID(uid, convID, turnID, stepIndex, entry.Generation, baseMs)
	attempt := wireStepAttempt{
		Fingerprint:       fingerprint,
		MessageID:         messageID,
		StepIndex:         stepIndex,
		PreviousMessageID: previousMessageID,
	}
	entry.Attempts = append(entry.Attempts, attempt)
	entry.Attempts = trimAttemptWindow(entry.Attempts)
	recordWireIssued(entry, attempt)
	c.touchWireEntryLocked(a, entry, nowMs)
	return stepIndex, messageID, previousMessageID
}

// recordWireIssued 记录已分配 messageID 的原始步序；超出上限时淘汰步序最旧
// 的记录（最近的 attempt/committed 仍可覆盖绝大多数迟到提交）。
func recordWireIssued(entry *wireStepEntry, attempt wireStepAttempt) {
	if entry.Issued == nil {
		entry.Issued = make(map[string]wireStepAttempt, wireStepMaxAttempts+8)
	}
	entry.Issued[attempt.MessageID] = attempt
	for len(entry.Issued) > wireStepMaxIssued {
		dropKey := ""
		dropStep := int(^uint(0) >> 1)
		for k, a := range entry.Issued {
			if a.StepIndex < dropStep || (a.StepIndex == dropStep && (dropKey == "" || k < dropKey)) {
				dropStep = a.StepIndex
				dropKey = k
			}
		}
		if dropKey == "" {
			break
		}
		delete(entry.Issued, dropKey)
	}
}

// commitWireStep 在上游成功完成一次模型调用后推进步状态；同一 messageID 重复提交幂等。
func (c *Client) commitWireStep(uid, convID, turnID, fingerprint, messageID string, nowMs int64) {
	if c == nil || messageID == "" {
		return
	}
	key := uid + "\x00" + convID + "\x00" + turnID
	c.wireState.mu.Lock()
	defer c.wireState.mu.Unlock()
	a := c.wireAuxLocked(nowMs)
	c.pruneWireStepsWithAuxLocked(a, nowMs)
	entry := c.getWireEntryLocked(a, key, nowMs)
	if entry == nil {
		entry = c.insertWireEntryLocked(a, key, nowMs)
	}
	stepIndex := -1
	prev := ""
	issued, hasIssued := entry.Issued[messageID]
	kept := entry.Attempts[:0]
	for _, attempt := range entry.Attempts {
		if attempt.MessageID == messageID {
			stepIndex = attempt.StepIndex
			prev = attempt.PreviousMessageID
			continue
		}
		kept = append(kept, attempt)
	}
	entry.Attempts = kept
	for _, committed := range entry.Committed {
		if committed.MessageID == messageID {
			delete(entry.Issued, messageID)
			if stepIndex+1 > entry.NextStep {
				entry.NextStep = stepIndex + 1
			}
			c.touchWireEntryLocked(a, entry, nowMs)
			return
		}
	}
	if stepIndex < 0 && hasIssued {
		// attempt 已被 16 条滑窗淘汰，但该 messageID 是先前实际分配过的旧
		// attempt：沿用创建时的步序/previous，不能当新步接到最新消息后面。
		stepIndex = issued.StepIndex
		prev = issued.PreviousMessageID
	}
	if stepIndex < 0 {
		stepIndex = wireEntryNextStep(entry)
		prev = wireLatestMessageID(entry)
	}
	delete(entry.Issued, messageID)
	if stepIndex+1 > entry.NextStep {
		entry.NextStep = stepIndex + 1
	}
	entry.Committed = append(entry.Committed, wireCommittedStep{
		MessageID:         messageID,
		Fingerprint:       fingerprint,
		StepIndex:         stepIndex,
		PreviousMessageID: prev,
	})
	entry.Committed = trimCommittedWindow(entry.Committed)
	c.touchWireEntryLocked(a, entry, nowMs)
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

	// 空请求（含归一化后必为空的消息）不会被 Complete 发出，不能消费/写入
	// 步状态与 sendTimes，否则后续真实请求会被推到 step1 或继承空的在途尝试。
	emptyRequest := wireMessagesDefinitelyEmpty(opts.Messages)
	stepIndex := 0
	messageID := ""
	prevMessageID := ""
	if override != nil {
		stepIndex = override.StepIndex
		prevMessageID = strings.ToLower(strings.TrimSpace(override.PreviousMessageID))
		messageID = wireUUIDv7Hex(wireSeed("msg", uid, convID+"\x1e"+turnID+"\x1e"+strconv.Itoa(stepIndex)), baseMs)
	} else if emptyRequest {
		// 仍返回确定性的 step0 ID（仅 headers/诊断调用可能用到），但不落状态。
		messageID = wireMessageID(uid, convID, turnID, 0, 0, baseMs)
	} else {
		fingerprint := wireMessagesFingerprint(opts.Messages)
		stepIndex, messageID, prevMessageID = c.peekWireStep(uid, convID, turnID, fingerprint, baseMs, nowMs)
	}
	spanSeed := wireSeed("span", uid, messageID)
	spanID := hex.EncodeToString(spanSeed[:8])
	sendMs := nowMs
	if !emptyRequest {
		sendMs = c.clientSendTimeMs(uid, convID, turnID, nowMs)
	}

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
// 表项按 LRU 淘汰（命中会移到队尾，不丢原值），洪泛 4096 个新 key 时只逐出
// 最老条目，不再整表清空导致活跃重试链丢失首次发送时间；同时按 2h TTL 过期。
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
	a := c.wireAuxLocked(nowMs)
	c.syncSendTimesLocked(a)
	if v, ok := c.wireState.sendTimes[key]; ok {
		if v >= nowMs-wireStepTTLMs {
			if n := a.sendByKey[key]; n != nil {
				c.moveSendNodeTailLocked(a, n)
			}
			return v
		}
		if n := a.sendByKey[key]; n != nil {
			c.removeSendNodeLocked(a, n)
		} else {
			delete(c.wireState.sendTimes, key)
		}
	}
	n := &wireSendTimeNode{key: key, value: nowMs}
	if a.sendByKey == nil {
		a.sendByKey = map[string]*wireSendTimeNode{}
	}
	a.sendByKey[key] = n
	n.prev = a.sendTail
	if a.sendTail != nil {
		a.sendTail.next = n
	} else {
		a.sendHead = n
	}
	a.sendTail = n
	a.sendCount++
	c.wireState.sendTimes[key] = nowMs
	for a.sendCount > wireSendTimeMaxEntries && a.sendHead != nil {
		c.removeSendNodeLocked(a, a.sendHead)
	}
	return nowMs
}

func (c *Client) syncSendTimesLocked(a *wireStepAux) {
	if a.sendCount == len(c.wireState.sendTimes) {
		return
	}
	a.sendHead, a.sendTail, a.sendCount = nil, nil, 0
	a.sendByKey = make(map[string]*wireSendTimeNode, len(c.wireState.sendTimes))
	nodes := make([]*wireSendTimeNode, 0, len(c.wireState.sendTimes))
	for k, v := range c.wireState.sendTimes {
		n := &wireSendTimeNode{key: k, value: v}
		a.sendByKey[k] = n
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].value != nodes[j].value {
			return nodes[i].value < nodes[j].value
		}
		return nodes[i].key < nodes[j].key
	})
	for _, n := range nodes {
		n.prev = a.sendTail
		if a.sendTail != nil {
			a.sendTail.next = n
		} else {
			a.sendHead = n
		}
		a.sendTail = n
		a.sendCount++
	}
	for a.sendCount > wireSendTimeMaxEntries && a.sendHead != nil {
		c.removeSendNodeLocked(a, a.sendHead)
	}
}

func (c *Client) moveSendNodeTailLocked(a *wireStepAux, n *wireSendTimeNode) {
	if n == nil || a.sendTail == n {
		return
	}
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		a.sendHead = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	}
	n.prev = a.sendTail
	n.next = nil
	if a.sendTail != nil {
		a.sendTail.next = n
	} else {
		a.sendHead = n
	}
	a.sendTail = n
}

func (c *Client) removeSendNodeLocked(a *wireStepAux, n *wireSendTimeNode) {
	if n == nil {
		return
	}
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		a.sendHead = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		a.sendTail = n.prev
	}
	n.prev, n.next = nil, nil
	a.sendCount--
	if a.sendByKey != nil && a.sendByKey[n.key] == n {
		delete(a.sendByKey, n.key)
	}
	if v, ok := c.wireState.sendTimes[n.key]; ok && v == n.value {
		delete(c.wireState.sendTimes, n.key)
	}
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

// wireTrustedOverrideHeaders 是 TrustedExtraHeaders（仅进程内 models 身份模拟
// 等受信任调用方）在 workbuddy-cli 下允许覆盖的生成头白名单。未信任
// ExtraHeaders 仍受 wireProtectedHeaders/wireNoSendHeaders 拦截。
var wireTrustedOverrideHeaders = map[string]bool{
	"user-agent": true,
	"x-ide-name": true, "x-ide-type": true, "x-ide-version": true,
	"x-product-version": true, "x-env-id": true,
	"x-client-version": true, "x-client-platform": true, "x-client-product": true,
	"x-domain": true, "x-product": true,
	"x-agent-intent": true, "x-agent-runtime": true, "x-agent-type": true,
	"x-agent-core": true, "x-agent-purpose": true, "x-feature-module": true,
}

// isSensitiveForwardHeader 判断会暴露代理链/伪造来源或携带外部 API key 的
// 转发头；legacy 与 workbuddy-cli 的未信任 ExtraHeaders 均不得注入。
func isSensitiveForwardHeader(lower string) bool {
	switch lower {
	case "x-api-key", "api-key", "forwarded", "x-forwarded", "x-real-ip",
		"x-original-forwarded-for", "x-client-ip", "true-client-ip":
		return true
	}
	return strings.HasPrefix(lower, "x-forwarded-")
}

// forbiddenOutboundExtraHeaders 是不得经 ExtraHeaders/TrustedExtraHeaders 注入的
// 请求边界/逐跳头；受信任来源（身份模拟白名单）同样不得设置。
var forbiddenOutboundExtraHeaders = map[string]bool{
	"host": true, "cookie": true, "set-cookie": true, "proxy-authorization": true,
	"content-length": true, "transfer-encoding": true, "connection": true,
	"upgrade": true, "te": true, "trailer": true, "keep-alive": true, "proxy-connection": true,
}

func isReservedExtraHeaderPrefix(lower string) bool {
	return strings.HasPrefix(lower, "x-no-") || strings.HasPrefix(lower, "x-wb-") ||
		strings.HasPrefix(lower, "x-stainless-") || strings.HasPrefix(lower, "x-expert-")
}

// outboundExtraHeaderAllowed 统一 legacy 与 workbuddy-cli 的 ExtraHeaders /
// TrustedExtraHeaders 出站校验：校验名称/值，拒绝请求边界/逐跳/敏感转发头与
// 保留前缀；trusted 仅额外允许覆盖 wireTrustedOverrideHeaders 白名单，其余
// wireProtectedHeaders/wireNoSendHeaders 一律拒绝。
func outboundExtraHeaderAllowed(key, value string, trusted bool) bool {
	if !validHeaderName(key) || !validHeaderValue(value) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(key))
	if forbiddenOutboundExtraHeaders[lower] || isSensitiveForwardHeader(lower) || isReservedExtraHeaderPrefix(lower) {
		return false
	}
	if trusted && wireTrustedOverrideHeaders[lower] {
		return true
	}
	if wireProtectedHeaders[lower] || wireNoSendHeaders[lower] {
		return false
	}
	return true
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

	for _, k := range sortedExtraHeaderKeys(opts.ExtraHeaders) {
		v := opts.ExtraHeaders[k]
		key := strings.TrimSpace(k)
		if key == "" || strings.TrimSpace(v) == "" || !outboundExtraHeaderAllowed(key, v, false) {
			continue
		}
		rawHeaderDeleteFold(headers, strings.ToLower(key))
		rawHeaderSet(headers, key, v)
	}
	for _, k := range sortedExtraHeaderKeys(opts.TrustedExtraHeaders) {
		v := opts.TrustedExtraHeaders[k]
		key := strings.TrimSpace(k)
		if key == "" || strings.TrimSpace(v) == "" || !outboundExtraHeaderAllowed(key, v, true) {
			continue
		}
		lower := strings.ToLower(key)
		rawHeaderDeleteFold(headers, lower)
		rawHeaderSet(headers, canonicalTrustedHeaderName(lower), v)
	}
	trace := RequestTrace{
		ConversationID:        ids.ConversationID,
		ConversationRequestID: ids.ConversationRequestID,
		MessageID:             ids.MessageID,
	}
	return headers, trace
}

func sortedExtraHeaderKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// canonicalTrustedHeaderName keeps the wire-profile's expected raw casing for
// known headers and canonicalizes unknown ones, so case-variant duplicates
// collapse to a single header.
func canonicalTrustedHeaderName(lower string) string {
	switch lower {
	case "user-agent":
		return "User-Agent"
	case "x-ide-name":
		return "X-IDE-Name"
	case "x-ide-type":
		return "X-IDE-Type"
	case "x-ide-version":
		return "X-IDE-Version"
	case "x-product-version":
		return "X-Product-Version"
	case "x-env-id":
		return "X-Env-ID"
	case "x-client-version":
		return "X-Client-Version"
	case "x-client-platform":
		return "X-Client-Platform"
	case "x-client-product":
		return "X-Client-Product"
	case "x-domain":
		return "X-Domain"
	case "x-product":
		return "X-Product"
	case "x-agent-intent":
		return "X-Agent-Intent"
	case "x-agent-runtime":
		return "X-Agent-Runtime"
	case "x-agent-type":
		return "X-Agent-Type"
	case "x-agent-core":
		return "X-Agent-Core"
	case "x-agent-purpose":
		return "X-Agent-Purpose"
	case "x-feature-module":
		return "X-Feature-Module"
	}
	return http.CanonicalHeaderKey(lower)
}

func rawHeaderDeleteFold(h http.Header, lower string) {
	for k := range h {
		if strings.EqualFold(k, lower) {
			delete(h, k)
		}
	}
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

type gzipCompressScratch struct {
	buf bytes.Buffer
	zw  *gzip.Writer
}

// gzipCompressPool 复用 gzip.Writer（内部约 800KB 压缩状态）与输出 buffer，
// 避免每个小请求重建 writer 导致 ~815KB/op 的分配与并发尾延迟。
// sync.Pool 保证并发 Get 到不同 scratch，Get 后到 Put 前无共享状态。
var gzipCompressPool = sync.Pool{New: func() any {
	s := &gzipCompressScratch{}
	s.zw = gzip.NewWriter(&s.buf)
	return s
}}

// gzipMaxRetainedBuffer 限制池内保留的输出 buffer 容量，避免一次超大请求
// 把大块内存长期钉在池里；超出时归还空 buffer。
const gzipMaxRetainedBuffer = 256 << 10

func gzipCompress(payload []byte) ([]byte, error) {
	s := gzipCompressPool.Get().(*gzipCompressScratch)
	s.buf.Reset()
	s.zw.Reset(&s.buf)
	_, err := s.zw.Write(payload)
	if err == nil {
		err = s.zw.Close()
	} else {
		_ = s.zw.Close()
	}
	if err != nil {
		s.zw.Reset(io.Discard)
		if s.buf.Cap() > gzipMaxRetainedBuffer {
			s.buf = bytes.Buffer{}
		} else {
			s.buf.Reset()
		}
		gzipCompressPool.Put(s)
		return nil, err
	}
	// 返回独立副本：buffer 归还池后可被下一个并发请求复用。
	out := make([]byte, s.buf.Len())
	copy(out, s.buf.Bytes())
	s.zw.Reset(io.Discard)
	if s.buf.Cap() > gzipMaxRetainedBuffer {
		s.buf = bytes.Buffer{}
	} else {
		s.buf.Reset()
	}
	gzipCompressPool.Put(s)
	return out, nil
}

// isGzipParseFailure 判断响应是否表示上游无法解析 gzip 请求体（§3.5 回退条件）。
// 415 只在响应体明确提到 gzip / Content-Encoding / 压缩请求体时回退；
// 不再匹配泛化的 "encoding" 文案（如 charset/encoding unsupported），避免
// 无关 415 误触发 gzip 禁用。
func isGzipParseFailure(status int, raw []byte) bool {
	text := string(raw)
	lower := strings.ToLower(text)
	if status == http.StatusUnsupportedMediaType {
		if strings.Contains(lower, "gzip") || strings.Contains(lower, "content-encoding") ||
			strings.Contains(lower, "content encoding") || strings.Contains(lower, "compressed") {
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
