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

// reasoningCache 保存上游返回过的 thinking，用于在客户端丢掉
// reasoning_content 时把它补回历史。
//
// 背景：DeepSeek 规范要求带 tools 的请求回传历史 reasoning_content，
// 但网关只能回放「客户端消息里已经有的字段」。opencode / Codex 等客户端
// 在重建历史时可能把它丢掉，长会话就会逐渐失去思考上下文。
//
// key 分两类：
//   - tool:<tool_call_id>  —— 工具轮，ID 由上游生成，最可靠；
//   - content:<fnv64(text)> —— 没有工具调用的 assistant 轮次，用正文指纹。
//
// 只注入 assistant 消息；已有非空 reasoning_content 不覆盖；不带 tools 的
// 请求不注入（官方明确不拼上下文，注入只会白烧 token）。
type reasoningCache struct {
	mu      sync.Mutex
	entries map[string]reasoningEntry
	max     int
	ttl     time.Duration
	now     func() time.Time
	hits    atomic.Int64
	misses  atomic.Int64
}

type reasoningEntry struct {
	thinking  string
	createdAt time.Time
	expiresAt time.Time
}

type reasoningCacheStats struct {
	Hits    int64 `json:"hits"`
	Misses  int64 `json:"misses"`
	Entries int   `json:"entries"`
}

func newReasoningCache(max int, ttl time.Duration) *reasoningCache {
	if max <= 0 {
		max = 4096
	}
	if ttl <= 0 {
		ttl = 45 * time.Minute
	}
	return &reasoningCache{
		entries: map[string]reasoningEntry{},
		max:     max,
		ttl:     ttl,
		now:     time.Now,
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

func reasoningContentKey(text string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return fmt.Sprintf("%d", h.Sum64())
}

func (c *reasoningCache) put(sessionKey, sub, thinking string) {
	if c == nil || sessionKey == "" || thinking == "" {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.max {
		c.pruneLocked(now)
		if len(c.entries) >= c.max {
			c.evictOldestLocked()
		}
	}
	c.entries[reasoningCacheKey(sessionKey, sub)] = reasoningEntry{
		thinking:  thinking,
		createdAt: now,
		expiresAt: now.Add(c.ttl),
	}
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
			delete(c.entries, key)
		}
		c.misses.Add(1)
		return "", false
	}
	// 命中后滑动续期：活跃会话的 thinking 不该在 45 分钟内被清掉。
	e.expiresAt = now.Add(c.ttl)
	c.entries[key] = e
	c.hits.Add(1)
	return e.thinking, true
}

func (c *reasoningCache) pruneLocked(now time.Time) {
	for k, e := range c.entries {
		if !now.Before(e.expiresAt) {
			delete(c.entries, k)
		}
	}
}

func (c *reasoningCache) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for k, e := range c.entries {
		if oldestKey == "" || e.createdAt.Before(oldest) {
			oldestKey = k
			oldest = e.createdAt
		}
	}
	if oldestKey != "" {
		delete(c.entries, oldestKey)
	}
}

// rememberTurn 把一次成功回合的 thinking 写入缓存。
func (c *reasoningCache) rememberTurn(sessionKey string, turn provider.Turn) {
	if c == nil || sessionKey == "" || turn.Thinking == "" {
		return
	}
	for _, tool := range turn.ToolUses {
		if tool.ID != "" {
			c.put(sessionKey, "tool:"+tool.ID, turn.Thinking)
		}
	}
	if text := strings.TrimSpace(turn.Text); text != "" {
		c.put(sessionKey, "content:"+reasoningContentKey(text), turn.Thinking)
	}
}

// hydrateMessages 给历史 assistant 消息补 reasoning_content。
func (c *reasoningCache) hydrateMessages(sessionKey string, messages []map[string]any, hasTools bool) {
	if c == nil || sessionKey == "" || !hasTools {
		return
	}
	for _, m := range messages {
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
			if thinking, ok := c.get(sessionKey, "content:"+reasoningContentKey(text)); ok {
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
	c.mu.Unlock()
	return reasoningCacheStats{
		Hits:    c.hits.Load(),
		Misses:  c.misses.Load(),
		Entries: n,
	}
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
