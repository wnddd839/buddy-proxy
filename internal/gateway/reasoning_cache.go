package gateway

import (
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

const (
	reasoningCacheMaxEntryBytes = 64 << 10 // 单条 thinking 上限 64KB
	reasoningCacheMaxBytes      = 64 << 20 // 总内存上限 64MB
)

// reasoningCache 保存上游返回过的 thinking，用于在客户端丢掉
// reasoning_content 时把它补回历史。
//
// 背景：DeepSeek 规范要求带 tools 的请求回传历史 reasoning_content，
// 但网关只能回放「客户端消息里已经有的字段」。opencode / Codex 等客户端
// 在重建历史时可能把它丢掉，长会话就会逐渐失去思考上下文。
//
// key 分两类：
//   - tool:<tool_call_id>  —— 工具轮，ID 由上游生成，最可靠；
//   - content:<fnv64(text+prevHash)> —— 无工具调用的 assistant 轮次，
//     带上一轮消息指纹，避免同一句 "Done." 在多轮里互相覆盖。
//
// 只注入 assistant 消息；已有非空 reasoning_content 不覆盖；不带 tools 的
// 请求不注入（官方明确不拼上下文，注入只会白烧 token）。
type reasoningCache struct {
	mu       sync.Mutex
	entries  map[string]reasoningEntry
	bytes    int
	max      int
	maxBytes int
	ttl      time.Duration
	now      func() time.Time
	hits     atomic.Int64
	misses   atomic.Int64
}

type reasoningEntry struct {
	thinking  string
	size      int
	createdAt time.Time
	lastUsed  time.Time
	expiresAt time.Time
}

type reasoningCacheStats struct {
	Hits    int64 `json:"hits"`
	Misses  int64 `json:"misses"`
	Entries int   `json:"entries"`
	Bytes   int   `json:"bytes"`
}

func newReasoningCache(max int, ttl time.Duration) *reasoningCache {
	if max <= 0 {
		max = 4096
	}
	if ttl <= 0 {
		ttl = 45 * time.Minute
	}
	return &reasoningCache{
		entries:  map[string]reasoningEntry{},
		max:      max,
		maxBytes: reasoningCacheMaxBytes,
		ttl:      ttl,
		now:      time.Now,
	}
}

func reasoningCacheKey(sessionKey, sub string) string {
	return sessionKey + "\x00" + sub
}

// reasoningNamespace 把站点也放进缓存命名空间：同一 sessionKey 在
// domestic/global 两站之间切换时，不能互相命中。
func reasoningNamespace(site, sessionKey string) string {
	return site + "\x00" + sessionKey
}

func reasoningContentKey(text, prevHash string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.TrimSpace(text)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(prevHash))
	return fmt.Sprintf("%d", h.Sum64())
}

func messageFingerprint(m map[string]any) string {
	if m == nil {
		return ""
	}
	h := fnv.New64a()
	fmt.Fprintf(h, "%v\x00%v\x00%v", m["role"], m["content"], m["tool_call_id"])
	return fmt.Sprintf("%d", h.Sum64())
}

func (c *reasoningCache) put(sessionKey, sub, thinking string) {
	if c == nil || sessionKey == "" || thinking == "" {
		return
	}
	size := len(thinking)
	if size > reasoningCacheMaxEntryBytes {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	key := reasoningCacheKey(sessionKey, sub)
	if old, ok := c.entries[key]; ok {
		c.bytes -= old.size
		delete(c.entries, key)
	}
	c.pruneLocked(now)
	for (len(c.entries) >= c.max || c.bytes+size > c.maxBytes) && len(c.entries) > 0 {
		c.evictOldestLocked()
	}
	if c.bytes+size > c.maxBytes {
		return
	}
	c.entries[key] = reasoningEntry{
		thinking:  thinking,
		size:      size,
		createdAt: now,
		lastUsed:  now,
		expiresAt: now.Add(c.ttl),
	}
	c.bytes += size
}

func (c *reasoningCache) get(sessionKey, sub string) (string, bool) {
	if c == nil || sessionKey == "" {
		return "", false
	}
	now := c.now()
	key := reasoningCacheKey(sessionKey, sub)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || !now.Before(e.expiresAt) {
		if ok {
			c.bytes -= e.size
			delete(c.entries, key)
		}
		c.misses.Add(1)
		return "", false
	}
	// 命中后滑动续期；eviction 按 lastUsed，活跃长会话不会被优先淘汰。
	e.expiresAt = now.Add(c.ttl)
	e.lastUsed = now
	c.entries[key] = e
	c.hits.Add(1)
	return e.thinking, true
}

func (c *reasoningCache) pruneLocked(now time.Time) {
	for k, e := range c.entries {
		if !now.Before(e.expiresAt) {
			c.bytes -= e.size
			delete(c.entries, k)
		}
	}
}

func (c *reasoningCache) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for k, e := range c.entries {
		used := e.lastUsed
		if used.IsZero() {
			used = e.createdAt
		}
		if oldestKey == "" || used.Before(oldest) {
			oldestKey = k
			oldest = used
		}
	}
	if oldestKey != "" {
		c.bytes -= c.entries[oldestKey].size
		delete(c.entries, oldestKey)
	}
}

// rememberTurn 把一次成功回合的 thinking 写入缓存。
// prevHash 是这次响应之前最后一条消息的指纹，用来区分重复正文的轮次。
func (c *reasoningCache) rememberTurn(sessionKey string, turn provider.Turn, prevHash string) {
	if c == nil || sessionKey == "" || turn.Thinking == "" {
		return
	}
	for _, tool := range turn.ToolUses {
		if tool.ID != "" {
			c.put(sessionKey, "tool:"+tool.ID, turn.Thinking)
		}
	}
	if text := strings.TrimSpace(turn.Text); text != "" {
		c.put(sessionKey, "content:"+reasoningContentKey(text, prevHash), turn.Thinking)
	}
}

// hydrateMessages 给历史 assistant 消息补 reasoning_content。
func (c *reasoningCache) hydrateMessages(sessionKey string, messages []map[string]any, hasTools bool) {
	if c == nil || sessionKey == "" || !hasTools {
		return
	}
	for i, m := range messages {
		if fmt.Sprint(m["role"]) != "assistant" {
			continue
		}
		if text, ok := m["reasoning_content"].(string); ok && text != "" {
			continue
		}
		if id := firstToolCallID(m["tool_calls"]); id != "" {
			if thinking, ok := c.get(sessionKey, "tool:"+id); ok {
				m["reasoning_content"] = thinking
			}
			continue
		}
		if text, ok := m["content"].(string); ok {
			prevHash := ""
			if i > 0 {
				prevHash = messageFingerprint(messages[i-1])
			}
			if thinking, ok := c.get(sessionKey, "content:"+reasoningContentKey(text, prevHash)); ok {
				m["reasoning_content"] = thinking
			}
		}
	}
}

func (c *reasoningCache) stats() reasoningCacheStats {
	if c == nil {
		return reasoningCacheStats{}
	}
	c.mu.Lock()
	n := len(c.entries)
	bytes := c.bytes
	c.mu.Unlock()
	return reasoningCacheStats{
		Hits:    c.hits.Load(),
		Misses:  c.misses.Load(),
		Entries: n,
		Bytes:   bytes,
	}
}

// cloneMessages 做浅拷贝，缓存注入只改副本，不污染调用方消息/跨站重试。
func cloneMessages(in []map[string]any) []map[string]any {
	out := make([]map[string]any, len(in))
	for i, m := range in {
		c := make(map[string]any, len(m)+1)
		for k, v := range m {
			c[k] = v
		}
		out[i] = c
	}
	return out
}

// hasTools 判断请求是否真的带了工具。空数组按「没带」处理。
func hasTools(tools any) bool {
	switch v := tools.(type) {
	case nil:
		return false
	case []map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	default:
		return true
	}
}

func firstToolCallID(v any) string {
	switch calls := v.(type) {
	case []map[string]any:
		for _, c := range calls {
			if id := strings.TrimSpace(fmt.Sprint(c["id"])); id != "" && id != "<nil>" {
				return id
			}
		}
	case []any:
		for _, raw := range calls {
			c, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if id := strings.TrimSpace(fmt.Sprint(c["id"])); id != "" && id != "<nil>" {
				return id
			}
		}
	case map[string]any:
		if id := strings.TrimSpace(fmt.Sprint(calls["id"])); id != "" && id != "<nil>" {
			return id
		}
	}
	return ""
}
