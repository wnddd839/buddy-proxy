package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/systemprompt"
)

// systemPromptRetention 是按天事件文件的保留时长。
const systemPromptRetention = 7 * 24 * time.Hour

// systemPromptPruneInterval 是惰性清理的最小间隔。
const systemPromptPruneInterval = time.Hour

// SystemPromptOutcome 是一次请求**实际**使用的 system 形态。
//
// 由 CompleteFromPool 回填到调用方传入的指针里（opts.SystemOutcome 为 nil 则不回填）。
// 用共享指针而不是返回值：CompleteFromPool 内部会递归重试，只有指针能把
// 「最终形态 + 是否降级」带回最外层调用者，供 07 用量明细交叉对照。
type SystemPromptOutcome struct {
	Form        string `json:"form,omitempty"`        // keep / fold
	Fingerprint string `json:"fingerprint,omitempty"` // system 的 SHA-256 前 8 位
	Degraded    bool   `json:"degraded,omitempty"`    // 是否因 11128 降级过
	// Stripped 表示 strip 档实际删掉了身份句（system 内容与客户端原文不同）。
	// 与 Degraded 语义不同：stripped 是「定向删除一句」，degraded 是「整条降级」。
	Stripped bool `json:"stripped,omitempty"`
	// StripScope / StripSystemBytes / StripAssistantBytes 说明剥离位置。
	// system 侧为 0 时，客户端发的 system 与模型看到的是同一条 —— 这正是
	// 「注入是否原样」的判据。
	StripScope          string `json:"stripScope,omitempty"`
	StripSystemBytes    int    `json:"stripSystemBytes,omitempty"`
	StripAssistantBytes int    `json:"stripAssistantBytes,omitempty"`
	// StrippedBytes 是删除的字节数，便于核对「只删了那一句」。
	StrippedBytes int `json:"strippedBytes,omitempty"`
	// IO 是进/出两侧的消息统计（条数与字节数），供不变量层判断
	// 网关有没有在内部减少历史。与 Stripped 的区别：Stripped 只看
	// 「有没有删指纹」，IO 看「整体形状有没有变」。
	IO *provider.MessagesIO `json:"io,omitempty"`
}

// systemAttempt 是一次上游尝试的 system 侧快照，只算一次指纹。
// mode 是请求入口快照的模式（auto / keep / fold），不随管理员热切换变化：
// 事件归因与 11128 降级判定都必须用它，而不是请求结束时的实时 Config。
type systemAttempt struct {
	started  time.Time
	keepForm bool
	fp       string
	size     int
	mode     string
	// stripped / strippedBytes 是 strip 档的实际剥离结果（provider 回填）。
	// stripScope 与两个分侧字节数用于回答「被改的是 system 还是 assistant」。
	stripped            bool
	strippedBytes       int
	stripScope          string
	stripSystemBytes    int
	stripAssistantBytes int
}

func formName(keep bool) string {
	if keep {
		return "keep"
	}
	return "fold"
}

// isChannelBlocked 判定上游是否以 11128（未授权渠道 / 竞品 CLI 指纹）拒收。
// 使用 upstreamErrorCode 提取业务码，避免把本地代理端口（如 127.0.0.1:11128）误判为上游拦截。
func isChannelBlocked(err error) bool {
	if err == nil {
		return false
	}
	raw := err.Error()
	return upstreamErrorCode(raw) == "11128" || strings.Contains(strings.ToLower(raw), "unapproved channel")
}

var (
	upstreamStatusPattern = regexp.MustCompile(`(?i)failed with (\d{3})`)
	upstreamCodePattern   = regexp.MustCompile(`\(code (\d+)\)`)
	// 上游有时只回裸码（没有 "(code N)" 包裹），且新码会不断出现。
	// 用通用 5 位 1xxxx 正则，别再维护一份会漏的手工白名单：
	// 线上出现过 11134，旧白名单漏它 → ErrorCode 为空 → 被误标成 Status=0（传输失败）。
	//
	// 约束要严，别把网络地址/端口/路径/参数里的数字当错误码：
	//  - 前后都不能紧贴 ASCII 词字符（字母/数字/下划线，避免拼在更长串里）、
	//    ':'（127.0.0.1:14080）、'.'（IP 片段/小数）、'/'（URL 路径）、'-'（ID）、
	//    '=' / '?' / '&'（key=value、查询参数）、'\\'、'+'、'#'、'@'、'%'；
	//  - 前后都要求是空白/括号/标点/中文等分隔符或文本边界，
	//    这样 3 位 HTTP 状态、6 位数字、长度/耗时、十六进制 ID 都不会命中。
	upstreamBareCodePattern = regexp.MustCompile(`(^|[^0-9A-Za-z_:./\\+=?&#@%-])(1\d{4})([^0-9A-Za-z_:./\\+=?&#@%-]|$)`)
)

// systemPromptErrorStatus 把上游错误压成面板可读的 (status, code)。
// 上游有 HTTP 响应但拒绝 → 该 HTTP 状态；流已建立后（HTTP 200）在流级失败
// （流中断/协议错误/上游流内报错/空回合/工具参数截断）→ 502，不能混成 0；
// 根本没拿到响应（建连失败 / 首内容前断流）→ 0。
func systemPromptErrorStatus(err error) (int, string) {
	if err == nil {
		return http.StatusOK, ""
	}
	msg := err.Error()
	var chatErr *provider.ChatError
	if errors.As(err, &chatErr) && chatErr.Status > 0 {
		return chatErr.Status, upstreamErrorCode(msg)
	}
	if m := upstreamStatusPattern.FindStringSubmatch(msg); m != nil {
		if n, convErr := strconv.Atoi(m[1]); convErr == nil {
			return n, upstreamErrorCode(msg)
		}
	}
	if isStreamLevelFailure(msg) {
		return http.StatusBadGateway, upstreamErrorCode(msg)
	}
	if code := upstreamErrorCode(msg); code != "" {
		return http.StatusBadGateway, code
	}
	return 0, ""
}

// isStreamLevelFailure 判断错误是否发生在上游已建立响应/流之后。
// 这些错误不是「建连/首内容前断流」，不应被记成 Status=0（传输失败）。
func isStreamLevelFailure(msg string) bool {
	lower := strings.ToLower(msg)
	for _, marker := range []string{
		"chat completion stream after delivering content",
		"chat completion stream truncated after delivering content",
		"chat completion stream stalled after delivering content",
		"chat completion stream:",
		"upstream aborted with empty completed turn",
		"upstream truncated tool call arguments",
		"codebuddy upstream error",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	// 其它未显式列出的流错误：排除明确标注「首内容前」的传输类失败。
	return strings.Contains(lower, "chat completion stream") &&
		!strings.Contains(lower, "before first content")
}

func upstreamErrorCode(msg string) string {
	// 带 "(code N)" 的优先：这是上游最明确的口径。
	if m := upstreamCodePattern.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	// 否则取文本里第一个 1xxxx 裸码（捕获组 2，组 1 是前导分隔符）。
	if m := upstreamBareCodePattern.FindStringSubmatch(msg); m != nil {
		return m[2]
	}
	return ""
}

// systemPromptText 把 system content 压成文本：字符串零拷贝，其余走 JSON（键序稳定）。
func systemPromptText(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}

// systemPromptDigest 返回客户端 system 的指纹与总字节数。
//
// 多个 system/developer 按出现顺序用 "\n\n" 拼接后再取指纹，与折叠时
// instructions 的拼接方式一致，保证同一份输入得到同一个指纹。
// 只读 role==system 的消息：user 内容永远不进事件、也不进指纹。
func systemPromptDigest(messages []map[string]any) (string, int) {
	parts := make([]string, 0, 2)
	for _, m := range messages {
		if provider.NormalizeMessageRole(fmt.Sprint(m["role"])) != "system" {
			continue
		}
		text := strings.TrimSpace(systemPromptText(m["content"]))
		if text == "" {
			continue
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		return "", 0
	}
	joined := strings.Join(parts, "\n\n")
	return systemprompt.Fingerprint(joined), len(joined)
}

// openSystemPromptStore 在账号文件同目录打开按天事件存储。
// 目录不可用时退化为纯内存：面板观测绝不能拦住服务启动。
func openSystemPromptStore(accountsPath string, logger *slog.Logger) *systemprompt.Store {
	dir := ""
	if trimmed := strings.TrimSpace(accountsPath); trimmed != "" {
		dir = filepath.Dir(trimmed)
	}
	store, err := systemprompt.OpenStore(dir, systemPromptRetention)
	if err != nil {
		if logger != nil {
			logger.Warn("system prompt event store unavailable; running in memory", "dir", dir, "error", err.Error())
		}
		store, _ = systemprompt.OpenStore("", systemPromptRetention)
	}
	return store
}

// RecordSystemPromptEvent 把一条事件写进内存事件流与按天 jsonl。
// 写盘失败只 WARN：面板观测绝不能影响请求本身。
func (s *Service) RecordSystemPromptEvent(e systemprompt.Event) {
	if s == nil {
		return
	}
	if s.SystemPromptJournal != nil {
		s.SystemPromptJournal.Record(e)
	}
	if s.SystemPromptStore != nil {
		if err := s.SystemPromptStore.Append(e); err != nil && s.Log != nil {
			s.Log.Warn("system prompt event append failed", "error", err.Error())
		}
	}
	s.maybePruneSystemPromptStore()
}

// maybePruneSystemPromptStore 最多每小时清一次过期文件。
// 惰性清理而不是后台 goroutine：省掉 Close 时的生命周期管理，也不会在空转时占资源。
func (s *Service) maybePruneSystemPromptStore() {
	if s == nil || s.SystemPromptStore == nil {
		return
	}
	now := time.Now()
	last := s.systemPrunedAt.Load()
	if last > 0 && now.Sub(time.UnixMilli(last)) < systemPromptPruneInterval {
		return
	}
	if !s.systemPrunedAt.CompareAndSwap(last, now.UnixMilli()) {
		return
	}
	if err := s.SystemPromptStore.Prune(now); err != nil {
		s.systemPrunedAt.Store(last)
		if s.Log != nil {
			s.Log.Warn("system prompt store prune failed", "error", err.Error())
		}
	}
}

// recordSystemPromptAttempt 记一条上游尝试的 system 处理结果。
//
// 只记「客户端带了 system」或「本次按 keep 形态发出」的请求：
// 纯 fold 且没有 system 的请求没有观察价值，记了只会把信号淹掉。
func (s *Service) recordSystemPromptAttempt(
	opts CompleteOptions,
	account accounts.Account,
	site string,
	att systemAttempt,
	callErr error,
	degraded bool,
) {
	if s == nil {
		return
	}
	if att.fp == "" && !att.keepForm {
		return
	}
	status, code := systemPromptErrorStatus(callErr)
	// FoldedRetry 表示本次是 11128 降级后的重放；只有重放成功（callErr==nil）
	// 才算「降级恢复成功」。重放再次失败不置 Recovered。
	recovered := opts.FoldedRetry && callErr == nil
	s.RecordSystemPromptEvent(systemprompt.Event{
		At:                  att.started.UnixMilli(),
		RequestID:           opts.RequestID,
		AccountID:           account.ID,
		Site:                site,
		Model:               opts.Model,
		Mode:                att.mode,
		Form:                formName(att.keepForm),
		Degraded:            degraded,
		Recovered:           recovered,
		Fingerprint:         att.fp,
		SystemLen:           att.size,
		Status:              status,
		ErrorCode:           code,
		DurationMs:          time.Since(att.started).Milliseconds(),
		ClientHint:          opts.ClientHint,
		SessionSource:       opts.SessionKeySource,
		Stripped:            att.stripped,
		StrippedBytes:       att.strippedBytes,
		StripScope:          att.stripScope,
		StripSystemBytes:    att.stripSystemBytes,
		StripAssistantBytes: att.stripAssistantBytes,
	})
}
