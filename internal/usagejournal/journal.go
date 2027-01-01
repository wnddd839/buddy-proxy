// Package usagejournal keeps request明细与按日汇总，可选落盘到 proxy-usage.json。
package usagejournal

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultCapacity = 400
	defaultPageSize = 20
	maxPageSize     = 100
)

// journalNow 是时间源，测试可替换以验证跨日窗口；生产使用 time.Now。
var journalNow = time.Now

// beijingLocation 与 checkin 保持同一时区口径（固定 UTC+8，无夏令时，
// 不依赖进程 TZ 或系统 tzdata）。usage 的自然日分桶与日窗口都按北京时间。
var beijingLocation = time.FixedZone("UTC+8", 8*60*60)

// Entry is one completed chat completion through the gateway.
type Entry struct {
	At int64 `json:"at"`

	ProxyRequestID string `json:"proxyRequestId"`

	UpstreamConversationID        string `json:"upstreamConversationId,omitempty"`
	UpstreamConversationRequestID string `json:"upstreamConversationRequestId,omitempty"`
	UpstreamMessageID             string `json:"upstreamMessageId,omitempty"`

	SessionKey   string `json:"sessionKey,omitempty"`
	SessionLabel string `json:"sessionLabel,omitempty"`

	Model string `json:"model"`
	// RoutedModel 是实际发给上游的模型名（被模型路由/标题改写改过时才有值）。
	// 与 Model 并列：前者是客户端要的，后者是真正跑的。
	RoutedModel string `json:"routedModel,omitempty"`
	Stream      bool   `json:"stream"`

	Ok    bool   `json:"ok"`
	Error string `json:"error,omitempty"`

	AccountID    string `json:"accountId,omitempty"`
	AccountLabel string `json:"accountLabel,omitempty"`

	PromptTokens     int64 `json:"promptTokens"`
	CompletionTokens int64 `json:"completionTokens"`
	CachedTokens     int64 `json:"cachedTokens"`
	// ReasoningTokens 是 completion_tokens 里用于思考的那部分。
	//
	// 必须单记的原因：这两个模型（deepseek-v4.1-flash）思考占 completion
	// 的比例可以到 77%~96%（实测 high=77%、max=96%），也就是说
	// 「输出慢/话少」很可能不是上游慢，而是预算被思考吃掉了。
	// 只记 completion_tokens 无法区分这两种情况 —— 而它们的处置完全不同：
	// 前者要降档位，后者要查链路。
	ReasoningTokens int64 `json:"reasoningTokens,omitempty"`
	// ReasoningEffort 是客户端本次请求的档位原值（未传时为空）。
	// 与 ReasoningTokens 配对才能回答「哪一档真的更省/更快」。
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	// ReasoningTier 是要求思考时最后一次出站的档位。旧明细是根据客户端档位推算的。
	ReasoningTier string `json:"reasoningTier,omitempty"`
	// UpstreamReasoningEfforts 是每次出站的实际 reasoning_effort（含重试）。
	// 空字符串表示该次未发字段；没有列表则表示旧记录或没有出站尝试。
	UpstreamReasoningEfforts []string `json:"upstreamReasoningEfforts,omitempty"`
	Credit                   *float64 `json:"credit,omitempty"`

	DurationMs int64 `json:"durationMs"`

	// SystemForm 是本次请求的 system 形态（keep / fold）；空 = 旧数据或未观测。
	SystemForm string `json:"systemForm,omitempty"`
	// SystemFp 是 system 的 SHA-256 前 8 位指纹。绝不存原文。
	SystemFp string `json:"systemFp,omitempty"`
	// SystemDegraded 表示本次请求因 11128 从 keep 降级为 fold。
	SystemDegraded bool `json:"systemDegraded,omitempty"`
	// SystemLen 是 system 的 **UTF-8 字节数**（出站口径）。
	//
	// Go 的 len(string) 就是字节数，中文每字 3 字节 —— 所以中文 system
	// 的字节数约为字符数的 3 倍。用字节数而不是字符数，是为了与
	// StripReport.Bytes（剥离字节数）同口径，两个数字能直接相减。
	//
	// 需要「字符数」的场景是 tokenizer 指纹（tokfp.Composition.Chars），
	// 那里用 utf8.RuneCountInString，是另一套口径。
	// SystemStripped 表示删过已知指纹。
	SystemLen      int    `json:"systemLen,omitempty"`
	SystemStripped bool   `json:"systemStripped,omitempty"`
	StripScope     string `json:"stripScope,omitempty"`
	// ErrorCode 是分类后的错误码（空 = 未分类）。与 Error 的区别：
	// Error 是给人看的原文，ErrorCode 是给统计与断言用的枚举。
	ErrorCode string `json:"errorCode,omitempty"`
	// UsageSource 区分上游真实值与本地估算（upstream | estimated）。
	UsageSource string `json:"usageSource,omitempty"`
	// TitleRewrite 标记被改写成标题生成模型的请求（会话级统计要排除它）。
	TitleRewrite bool `json:"titleRewrite,omitempty"`
	// InMessages/OutMessages/InBytes/OutBytes 是进/出两侧的消息统计。
	InMessages  int `json:"inMessages,omitempty"`
	OutMessages int `json:"outMessages,omitempty"`
	InBytes     int `json:"inBytes,omitempty"`
	OutBytes    int `json:"outBytes,omitempty"`
	// 分词器指纹：入站内容的字符成分与上游 prompt_tokens 的比值。
	// 与 UpstreamModel 互补 —— 后者是「上游说它跑了哪个」，
	// 这里是对「它到底用哪个分词器」的物理证据。
	TokChars  int    `json:"tokChars,omitempty"`
	TokCJK    int    `json:"tokCJK,omitempty"`
	TokDigits int    `json:"tokDigits,omitempty"`
	TokASCII  int    `json:"tokASCII,omitempty"`
	TokBucket string `json:"tokBucket,omitempty"`
	// TokRatio 是 prompt_tokens / 入站字符数（保留 4 位小数）。
	TokRatio float64 `json:"tokRatio,omitempty"`

	// UpstreamModel 是上游 SSE 回显的模型名（空 = 未观测或旧数据）。
	// 与 Model 并列：前者是客户端要的，后者是上游说它跑了哪个。
	UpstreamModel string `json:"upstreamModel,omitempty"`
	// ModelMismatch 标记「上游回显的模型与请求的不一致且不是 auto 一族」。
	ModelMismatch bool `json:"modelMismatch,omitempty"`
}

// Summary rolls up token / credit totals for a time window.
type Summary struct {
	Range string `json:"range"`
	From  int64  `json:"from"`
	To    int64  `json:"to"`

	Requests         int64   `json:"requests"`
	Failed           int64   `json:"failed"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	TotalTokens      int64   `json:"totalTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	CacheHitRate     float64 `json:"cacheHitRate"`
	Credits          float64 `json:"credits"`
	CreditRows       int64   `json:"creditRows"`
}

// ChartPoint is one bucket on the usage trend line chart.
type ChartPoint struct {
	At           int64   `json:"at"`
	Label        string  `json:"label"`
	TotalTokens  int64   `json:"totalTokens"`
	CacheHitRate float64 `json:"cacheHitRate"`
}

// ModelStat is cache / token totals for one model in the current window.
type ModelStat struct {
	Model        string  `json:"model"`
	Requests     int64   `json:"requests"`
	PromptTokens int64   `json:"promptTokens"`
	TotalTokens  int64   `json:"totalTokens"`
	CachedTokens int64   `json:"cachedTokens"`
	CacheHitRate float64 `json:"cacheHitRate"`
}

// Query selects a time range, optional account/model filter, and a request page.
type Query struct {
	Range   string
	Account string
	Model   string
	Limit   int
	Offset  int
}

// View is the admin API payload.
type View struct {
	Summary       Summary      `json:"summary"`
	Series        []ChartPoint `json:"series"`
	ByModel       []ModelStat  `json:"byModel"`
	Accounts      []string     `json:"accounts"`
	Models        []string     `json:"models"`
	Requests      []Entry      `json:"requests"`
	RequestsTotal int          `json:"requestsTotal"`
	Limit         int          `json:"limit"`
	Offset        int          `json:"offset"`
}

type dayBucket struct {
	Requests         int64
	Failed           int64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	Credits          float64
	CreditRows       int64
}

// Journal stores recent requests and per-day aggregates in local timezone.
type Journal struct {
	capacity int
	path     string
	persist  bool

	mu      sync.Mutex
	entries []Entry
	byDay   map[string]dayBucket
	dirty   bool

	persistMu sync.Mutex
	dirReady  bool
	stopCh    chan struct{}
	wakeCh    chan struct{}
	doneCh    chan struct{}
	closeOnce sync.Once
	closed    bool
	closeErr  error
}

// New creates a ring buffer with the given capacity (default 400).
func New(capacity int) *Journal {
	if capacity <= 0 {
		capacity = defaultCapacity
	}
	return &Journal{
		capacity: capacity,
		entries:  make([]Entry, 0, min(capacity, 64)),
		byDay:    map[string]dayBucket{},
	}
}

// Record appends an entry and updates daily totals.
func (j *Journal) Record(e Entry) {
	if j == nil {
		return
	}
	if e.At <= 0 {
		e.At = journalNow().UnixMilli()
	}
	j.mu.Lock()

	if len(j.entries) >= j.capacity {
		j.entries = slices.Delete(j.entries, 0, 1)
	}
	j.entries = append(j.entries, e)

	day := time.UnixMilli(e.At).In(beijingLocation).Format("2006-01-02")
	b := j.byDay[day]
	b.Requests++
	if !e.Ok {
		b.Failed++
	}
	b.PromptTokens += e.PromptTokens
	b.CompletionTokens += e.CompletionTokens
	b.CachedTokens += e.CachedTokens
	if e.Credit != nil {
		b.Credits += *e.Credit
		b.CreditRows++
	}
	j.byDay[day] = b
	j.markDirty()
	closed := j.closed
	j.mu.Unlock()
	if closed {
		// Close already stopped the background loop. Persist synchronously so a
		// late record is not silently lost after Close returned.
		_ = j.Flush()
	}
}

// View returns summary for range and a page of requests (newest first).
func (j *Journal) View(rangeName string, limit, offset int) View {
	return j.Query(Query{Range: rangeName, Limit: limit, Offset: offset})
}

// Query returns summary, per-model stats, and a page of requests.
func (j *Journal) Query(q Query) View {
	rangeName := strings.TrimSpace(q.Range)
	if rangeName == "" {
		rangeName = "day"
	}
	account := strings.TrimSpace(q.Account)
	model := strings.TrimSpace(q.Model)
	if j == nil {
		return View{Summary: Summary{Range: rangeName}, Limit: normalizePageSize(q.Limit), Offset: max(0, q.Offset)}
	}
	limit := normalizePageSize(q.Limit)
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	now := journalNow().In(beijingLocation)
	from, to := windowBounds(rangeName, now)

	j.mu.Lock()
	defer j.mu.Unlock()

	if rangeName == "month" {
		from, to = monthWindowOrWeek(now, j.byDay)
	} else if rangeName == "all" {
		from, to = allWindow(now, j.byDay, j.entries)
	}

	windowed := make([]Entry, 0, len(j.entries))
	for i := len(j.entries) - 1; i >= 0; i-- {
		e := j.entries[i]
		at := time.UnixMilli(e.At)
		if at.Before(from) || at.After(to) {
			continue
		}
		windowed = append(windowed, e)
	}

	accounts, models := distinctFacets(windowed)

	matched := windowed
	if account != "" || model != "" {
		matched = matched[:0]
		for _, e := range windowed {
			if matchEntry(e, account, model) {
				matched = append(matched, e)
			}
		}
	}
	// 按模型统计必须与明细/summary/series 使用同一过滤条件；
	// accounts/models 两个 facet 仍取窗口全量，供筛选下拉继续可选。
	byModel := buildModelStats(matched)

	var sum Summary
	var series []ChartPoint
	if account != "" || model != "" {
		sum = aggregateEntries(matched)
		series = buildSeriesFromEntries(rangeName, from, to, matched)
	} else {
		sum = aggregateBuckets(j.byDay, from, to)
		series = buildSeries(rangeName, from, to, j.entries, j.byDay)
	}
	sum.Range = rangeName
	sum.From = from.UnixMilli()
	sum.To = to.UnixMilli()

	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := matched[offset:end]

	finalizeSummary(&sum)
	return View{
		Summary:       sum,
		Series:        series,
		ByModel:       byModel,
		Accounts:      accounts,
		Models:        models,
		Requests:      page,
		RequestsTotal: total,
		Limit:         limit,
		Offset:        offset,
	}
}

func normalizePageSize(limit int) int {
	if limit <= 0 {
		return defaultPageSize
	}
	if limit > maxPageSize {
		return maxPageSize
	}
	return limit
}

func finalizeSummary(sum *Summary) {
	if sum == nil {
		return
	}
	if sum.TotalTokens == 0 {
		sum.TotalTokens = sum.PromptTokens + sum.CompletionTokens
	}
	sum.CacheHitRate = cacheHitRate(sum.CachedTokens, sum.PromptTokens)
}

// formatChartDayLabel uses Go layout 1/2 (month/day). Do not use "m-d" — m is minutes.
func formatChartDayLabel(t time.Time) string {
	return t.Format("1/2")
}

func cacheHitRate(cached, prompt int64) float64 {
	if prompt <= 0 {
		return -1
	}
	return float64(cached) / float64(prompt) * 100
}

func buildSeries(rangeName string, from, to time.Time, entries []Entry, byDay map[string]dayBucket) []ChartPoint {
	loc := from.Location()
	switch rangeName {
	case "day":
		return buildHourlySeries(entries, from, to, loc)
	default:
		return buildDailySeriesFromBuckets(byDay, from, to, loc)
	}
}

func buildSeriesFromEntries(rangeName string, from, to time.Time, entries []Entry) []ChartPoint {
	if rangeName == "day" {
		return buildHourlySeries(entries, from, to, from.Location())
	}
	byDay := map[string]dayBucket{}
	loc := from.Location()
	for _, e := range entries {
		key := time.UnixMilli(e.At).In(loc).Format("2006-01-02")
		b := byDay[key]
		b.PromptTokens += e.PromptTokens
		b.CompletionTokens += e.CompletionTokens
		b.CachedTokens += e.CachedTokens
		byDay[key] = b
	}
	return buildDailySeriesFromBuckets(byDay, from, to, loc)
}

func matchEntry(e Entry, account, model string) bool {
	if model != "" && !strings.EqualFold(strings.TrimSpace(e.Model), model) {
		return false
	}
	if account == "" {
		return true
	}
	return e.AccountLabel == account || e.AccountID == account
}

func distinctFacets(entries []Entry) (accounts, models []string) {
	accSeen := map[string]struct{}{}
	modelSeen := map[string]struct{}{}
	for _, e := range entries {
		if name := strings.TrimSpace(e.AccountLabel); name != "" {
			if _, ok := accSeen[name]; !ok {
				accSeen[name] = struct{}{}
				accounts = append(accounts, name)
			}
		}
		if name := strings.TrimSpace(e.Model); name != "" {
			if _, ok := modelSeen[name]; !ok {
				modelSeen[name] = struct{}{}
				models = append(models, name)
			}
		}
	}
	slices.Sort(accounts)
	slices.Sort(models)
	return accounts, models
}

func buildModelStats(entries []Entry) []ModelStat {
	by := map[string]*ModelStat{}
	order := make([]string, 0, 8)
	for _, e := range entries {
		key := strings.TrimSpace(e.Model)
		if key == "" {
			key = "unknown"
		}
		row, ok := by[key]
		if !ok {
			row = &ModelStat{Model: key}
			by[key] = row
			order = append(order, key)
		}
		row.Requests++
		row.PromptTokens += e.PromptTokens
		row.TotalTokens += e.PromptTokens + e.CompletionTokens
		row.CachedTokens += e.CachedTokens
	}
	out := make([]ModelStat, 0, len(order))
	for _, key := range order {
		row := *by[key]
		row.CacheHitRate = cacheHitRate(row.CachedTokens, row.PromptTokens)
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b ModelStat) int {
		if a.Requests == b.Requests {
			return strings.Compare(a.Model, b.Model)
		}
		if a.Requests > b.Requests {
			return -1
		}
		return 1
	})
	return out
}

func aggregateEntries(entries []Entry) Summary {
	var sum Summary
	for _, e := range entries {
		sum.Requests++
		if !e.Ok {
			sum.Failed++
		}
		sum.PromptTokens += e.PromptTokens
		sum.CompletionTokens += e.CompletionTokens
		sum.CachedTokens += e.CachedTokens
		if e.Credit != nil {
			sum.Credits += *e.Credit
			sum.CreditRows++
		}
	}
	sum.TotalTokens = sum.PromptTokens + sum.CompletionTokens
	finalizeSummary(&sum)
	return sum
}

func buildHourlySeries(entries []Entry, from, to time.Time, loc *time.Location) []ChartPoint {
	buckets := map[int]struct {
		prompt, completion, cached int64
	}{}
	for _, e := range entries {
		at := time.UnixMilli(e.At).In(loc)
		if at.Before(from) || at.After(to) {
			continue
		}
		h := at.Hour()
		b := buckets[h]
		b.prompt += e.PromptTokens
		b.completion += e.CompletionTokens
		b.cached += e.CachedTokens
		buckets[h] = b
	}
	start := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	endHour := to.In(loc).Hour()
	out := make([]ChartPoint, 0, endHour+1)
	for h := 0; h <= endHour; h++ {
		b := buckets[h]
		pt := ChartPoint{
			At:           start.Add(time.Duration(h) * time.Hour).UnixMilli(),
			Label:        fmt.Sprintf("%02d:00", h),
			TotalTokens:  b.prompt + b.completion,
			CacheHitRate: cacheHitRate(b.cached, b.prompt),
		}
		out = append(out, pt)
	}
	return out
}

func buildDailySeriesFromBuckets(byDay map[string]dayBucket, from, to time.Time, loc *time.Location) []ChartPoint {
	cur := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	endDay := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, loc)
	out := make([]ChartPoint, 0, 32)
	for !cur.After(endDay) {
		key := cur.Format("2006-01-02")
		b := byDay[key]
		out = append(out, ChartPoint{
			At:           cur.UnixMilli(),
			Label:        formatChartDayLabel(cur),
			TotalTokens:  b.PromptTokens + b.CompletionTokens,
			CacheHitRate: cacheHitRate(b.CachedTokens, b.PromptTokens),
		})
		cur = cur.AddDate(0, 0, 1)
	}
	return out
}

// monthWindowOrWeek uses the full 30-day window only when data goes back that far; otherwise 7 days.
func monthWindowOrWeek(now time.Time, byDay map[string]dayBucket) (time.Time, time.Time) {
	loc := now.Location()
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	monthFrom := startOfDay.AddDate(0, 0, -29)
	earliest := earliestDataDay(byDay, loc, time.Time{}, now)
	if earliest.IsZero() || earliest.After(monthFrom) {
		return windowBounds("week", now)
	}
	return monthFrom, now
}

func allWindow(now time.Time, byDay map[string]dayBucket, entries []Entry) (time.Time, time.Time) {
	loc := now.Location()
	cutoff := retentionStart(now)
	earliest := earliestDataDay(byDay, loc, cutoff, now)
	for _, e := range entries {
		t := time.UnixMilli(e.At).In(loc)
		if t.Before(cutoff) || t.After(now) {
			continue
		}
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		if earliest.IsZero() || day.Before(earliest) {
			earliest = day
		}
	}
	if earliest.IsZero() {
		return windowBounds("month", now)
	}
	return earliest, now
}

func earliestDataDay(byDay map[string]dayBucket, loc *time.Location, from, to time.Time) time.Time {
	var earliest time.Time
	for key := range byDay {
		t, err := time.ParseInLocation("2006-01-02", key, loc)
		if err != nil || t.Before(from) || t.After(to) {
			continue
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest
}

func windowBounds(rangeName string, now time.Time) (time.Time, time.Time) {
	loc := now.Location()
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	end := now
	switch rangeName {
	case "week":
		from := startOfDay.AddDate(0, 0, -6)
		return from, end
	case "month":
		from := startOfDay.AddDate(0, 0, -29)
		return from, end
	default: // day
		return startOfDay, end
	}
}

func aggregateBuckets(byDay map[string]dayBucket, from, to time.Time) Summary {
	var sum Summary
	loc := from.Location()
	cur := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	endDay := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, loc)
	for !cur.After(endDay) {
		if b, ok := byDay[cur.Format("2006-01-02")]; ok {
			sum.Requests += b.Requests
			sum.Failed += b.Failed
			sum.PromptTokens += b.PromptTokens
			sum.CompletionTokens += b.CompletionTokens
			sum.CachedTokens += b.CachedTokens
			sum.Credits += b.Credits
			sum.CreditRows += b.CreditRows
		}
		cur = cur.AddDate(0, 0, 1)
	}
	sum.TotalTokens = sum.PromptTokens + sum.CompletionTokens
	finalizeSummary(&sum)
	return sum
}
