package systemprompt

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/dailyjsonl"
)

const storeFilePrefix = "proxy-systemprompt-"
const storeFileSuffix = ".jsonl"
const storeDateLayout = "20060102"

const (
	// 内存模式只保留最近这么多事件，避免退化为无界 append。
	defaultStoreMemoryLimit = 10000
	// 持久模式的异步写队列上限：队列满时 Append 立即返回错误（调用方只 WARN），
	// 绝不阻塞请求路径，也不无限堆积待写事件。
	storeWriteQueueLimit = 4096
	// 解析缓存上限：按日期存最近解析结果，按 (size, mtime) 失效；
	// 日期数/事件总数都有界，避免长期运行或大文件把内存撑爆。
	parsedCacheMaxEntries = 32
	parsedCacheMaxEvents  = 20000
)

type parsedFileCacheEntry struct {
	size      int64
	modTimeNs int64
	events    []Event
	lastUsed  uint64
}

var (
	errStoreClosed    = errors.New("systemprompt: store is closed")
	errStoreQueueFull = errors.New("systemprompt: write queue is full")
)

type storeWrite struct {
	date    string
	line    []byte
	barrier chan struct{}
}

// Store 按天把事件追加到 jsonl 文件。
// dir 为空时退化为纯内存 store（测试与未配置场景），只保留最近事件。
// dir 非空时 Append 只入有界异步队列，后台单协程按天追加写盘；
// Read/Stats/Dates/Prune/Close 会先 flush 队列，保证已确认写入可见且不丢。
type Store struct {
	// mu 保护内存环与 writeFailed。
	mu          sync.Mutex
	fileMu      sync.RWMutex
	lifeMu      sync.RWMutex
	dir         string
	retention   time.Duration
	memoryLimit int
	mem         []Event
	memStart    int
	writeFailed bool

	queue     chan storeWrite
	done      chan struct{}
	closed    bool
	closeOnce sync.Once
	// writeFn 仅供测试注入；nil 表示真实写盘。
	writeFn func(date string, line []byte) error

	// cacheMu 保护持久模式按日期解析缓存。fileMu 保护文件一致性；
	// 锁顺序固定为 fileMu -> cacheMu（Prune 持 fileMu 时清缓存）。
	cacheMu     sync.Mutex
	parsedCache map[string]parsedFileCacheEntry
	cacheSeq    uint64
}

// IsPersistent 报告当前 Store 是否处于健康的磁盘落盘模式。
func (s *Store) IsPersistent() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dir != "" && !s.writeFailed
}

// OpenStore 打开（或创建）dir 下的按天事件存储。
// retention<=0 时用 7 天。
func OpenStore(dir string, retention time.Duration) (*Store, error) {
	if retention <= 0 {
		retention = 7 * 24 * time.Hour
	}
	s := &Store{dir: dir, retention: retention, memoryLimit: defaultStoreMemoryLimit}
	if dir == "" {
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("systemprompt: 创建事件目录 %s 失败: %w", dir, err)
	}
	s.queue = make(chan storeWrite, storeWriteQueueLimit)
	s.done = make(chan struct{})
	go s.runWriter()
	return s, nil
}

func (s *Store) runWriter() {
	defer close(s.done)
	for item := range s.queue {
		if item.barrier != nil {
			close(item.barrier)
			continue
		}
		err := s.writePersistent(item.date, item.line)
		s.mu.Lock()
		s.writeFailed = err != nil
		s.mu.Unlock()
	}
}

func (s *Store) writePersistent(date string, line []byte) error {
	if fn := s.writeFn; fn != nil {
		return fn(date, line)
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	f, err := os.OpenFile(s.pathFor(date), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("systemprompt: 打开事件文件失败: %w", err)
	}
	defer f.Close()
	// 一次 Write 一整行：O_APPEND 下单次写是原子的，避免高并发行交错。
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("systemprompt: 写入事件失败: %w", err)
	}
	return nil
}

// flush 等待此前入队的写入全部落盘。Store 关闭后直接等写协程退出。
func (s *Store) flush() {
	if s == nil || s.dir == "" || s.queue == nil {
		return
	}
	s.lifeMu.RLock()
	if s.closed {
		s.lifeMu.RUnlock()
		<-s.done
		return
	}
	barrier := make(chan struct{})
	s.queue <- storeWrite{barrier: barrier}
	s.lifeMu.RUnlock()
	<-barrier
}

// Close 刷新并关闭后台写协程；重复调用安全。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.lifeMu.Lock()
		s.closed = true
		if s.queue != nil {
			close(s.queue)
		}
		s.lifeMu.Unlock()
		if s.done != nil {
			<-s.done
		}
	})
	return nil
}

func (s *Store) pathFor(date string) string {
	return dailyjsonl.Path(s.dir, storeFilePrefix, date)
}

func eventDate(e Event) string {
	return time.UnixMilli(e.At).In(time.Local).Format(storeDateLayout)
}

// Append 写入一条事件。内存模式仅记录最近事件；持久模式入有界异步队列。
// 队列满或已关闭时返回明确错误，不阻塞调用方。
func (s *Store) Append(e Event) error {
	if s == nil {
		return nil
	}
	date := eventDate(e)
	if s.dir == "" {
		s.mu.Lock()
		s.appendMemoryLocked(e)
		s.mu.Unlock()
		return nil
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("systemprompt: 序列化事件失败: %w", err)
	}
	line = append(line, '\n')

	s.lifeMu.RLock()
	defer s.lifeMu.RUnlock()
	if s.closed {
		return errStoreClosed
	}
	select {
	case s.queue <- storeWrite{date: date, line: line}:
		return nil
	default:
		return errStoreQueueFull
	}
}

func (s *Store) appendMemoryLocked(e Event) {
	limit := s.memoryLimit
	if limit <= 0 {
		limit = defaultStoreMemoryLimit
		s.memoryLimit = limit
	}
	if len(s.mem) < limit {
		s.mem = append(s.mem, e)
		return
	}
	s.mem[s.memStart] = e
	s.memStart = (s.memStart + 1) % limit
}

// memSnapshotLocked 按时间顺序（旧→新）复制内存环快照。
func (s *Store) memSnapshotLocked() []Event {
	n := len(s.mem)
	out := make([]Event, 0, n)
	if s.memStart == 0 {
		return append(out, s.mem...)
	}
	for i := 0; i < n; i++ {
		out = append(out, s.mem[(s.memStart+i)%n])
	}
	return out
}

// Dates 返回升序的日期列表（20060102）。
func (s *Store) Dates() []string {
	if s == nil {
		return nil
	}
	if s.dir == "" {
		s.mu.Lock()
		snapshot := s.memSnapshotLocked()
		s.mu.Unlock()
		seen := make(map[string]struct{}, len(snapshot))
		for _, e := range snapshot {
			seen[eventDate(e)] = struct{}{}
		}
		out := make([]string, 0, len(seen))
		for d := range seen {
			out = append(out, d)
		}
		sort.Strings(out)
		return out
	}
	s.flush()
	return dailyjsonl.Dates(s.dir, storeFilePrefix)
}

// Read 返回指定日期的事件页（最新在前）与当日总条数。
func (s *Store) Read(date string, offset, limit int) ([]Event, int, error) {
	if s == nil {
		return nil, 0, nil
	}
	date = strings.TrimSpace(date)
	if _, err := time.ParseInLocation(storeDateLayout, date, time.Local); err != nil {
		return nil, 0, fmt.Errorf("systemprompt: 非法日期 %q", date)
	}
	all, err := s.eventsForDate(date)
	if err != nil {
		return nil, 0, err
	}

	total := len(all)
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = total
	}
	// 反序：最新在前。
	out := make([]Event, 0, limit)
	for i := total - 1 - offset; i >= 0 && len(out) < limit; i-- {
		out = append(out, all[i])
	}
	return out, total, nil
}

// eventsForDate 返回某天的全部事件（时间升序）。持久模式下先 flush 异步队列，
// 再以 (size, mtime) 为键复用解析缓存；文件变化或旧日期清理都会使其失效。
func (s *Store) eventsForDate(date string) ([]Event, error) {
	if s.dir == "" {
		s.mu.Lock()
		snapshot := s.memSnapshotLocked()
		s.mu.Unlock()
		var all []Event
		for _, e := range snapshot {
			if eventDate(e) == date {
				all = append(all, e)
			}
		}
		return all, nil
	}
	// 先 flush：已接受入队的写入在 Read 返回前必须可见。
	s.flush()
	path := s.pathFor(date)
	s.fileMu.RLock()
	info, statErr := os.Stat(path)
	if statErr != nil {
		s.fileMu.RUnlock()
		if errors.Is(statErr, os.ErrNotExist) {
			s.invalidateParsedFile(date)
			return nil, nil
		}
		return nil, fmt.Errorf("systemprompt: 读取事件文件失败: %w", statErr)
	}
	size, modTimeNs := info.Size(), info.ModTime().UnixNano()
	if events, ok := s.cachedParsedFile(date, size, modTimeNs); ok {
		s.fileMu.RUnlock()
		return events, nil
	}
	raw, readErr := os.ReadFile(path)
	s.fileMu.RUnlock()
	events, err := parseFileEvents(raw, readErr)
	if err != nil {
		return nil, err
	}
	s.storeParsedFile(date, size, modTimeNs, events)
	return events, nil
}

func (s *Store) cachedParsedFile(date string, size, modTimeNs int64) ([]Event, bool) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	entry, ok := s.parsedCache[date]
	if !ok || entry.size != size || entry.modTimeNs != modTimeNs {
		return nil, false
	}
	s.cacheSeq++
	entry.lastUsed = s.cacheSeq
	s.parsedCache[date] = entry
	return entry.events, true
}

func (s *Store) storeParsedFile(date string, size, modTimeNs int64, events []Event) {
	if len(events) > parsedCacheMaxEvents {
		s.invalidateParsedFile(date)
		return
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.parsedCache == nil {
		s.parsedCache = make(map[string]parsedFileCacheEntry)
	}
	delete(s.parsedCache, date)
	total := 0
	for _, entry := range s.parsedCache {
		total += len(entry.events)
	}
	for len(s.parsedCache) >= parsedCacheMaxEntries || total+len(events) > parsedCacheMaxEvents {
		victim := ""
		var oldest uint64
		for key, entry := range s.parsedCache {
			if victim == "" || entry.lastUsed < oldest {
				victim, oldest = key, entry.lastUsed
			}
		}
		if victim == "" {
			break
		}
		total -= len(s.parsedCache[victim].events)
		delete(s.parsedCache, victim)
	}
	if len(events) > parsedCacheMaxEvents || total+len(events) > parsedCacheMaxEvents {
		return
	}
	s.cacheSeq++
	s.parsedCache[date] = parsedFileCacheEntry{size: size, modTimeNs: modTimeNs, events: events, lastUsed: s.cacheSeq}
}

func (s *Store) invalidateParsedFile(date string) {
	s.cacheMu.Lock()
	delete(s.parsedCache, date)
	s.cacheMu.Unlock()
}

func (s *Store) dropParsedCacheBefore(cutoffDate string) {
	s.cacheMu.Lock()
	for date := range s.parsedCache {
		if date < cutoffDate {
			delete(s.parsedCache, date)
		}
	}
	s.cacheMu.Unlock()
}

// StatsForDate 从某一天的 jsonl 全量统计（不受进程重启影响）。
// date 为 20060102；文件不存在返回零值 Stats。
func (s *Store) StatsForDate(date string) (Stats, error) {
	if s == nil {
		return Stats{}, nil
	}
	date = strings.TrimSpace(date)
	if _, err := time.ParseInLocation(storeDateLayout, date, time.Local); err != nil {
		return Stats{}, fmt.Errorf("systemprompt: 非法日期 %q", date)
	}

	all, err := s.eventsForDate(date)
	if err != nil {
		return Stats{}, err
	}
	return statsFrom(all, 0), nil
}

func parseFileEvents(raw []byte, err error) ([]Event, error) {
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("systemprompt: 读取事件文件失败: %w", err)
	}
	var out []Event
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			// 坏行跳过：半行/手工编辑都不该让整页读不出来。
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// Prune 删除超过 retention 的按天文件。
func (s *Store) Prune(now time.Time) error {
	if s == nil {
		return nil
	}
	if s.dir == "" {
		cutoffDate := now.Add(-s.retention).Format(storeDateLayout)
		s.mu.Lock()
		defer s.mu.Unlock()
		snapshot := s.memSnapshotLocked()
		kept := make([]Event, 0, len(snapshot))
		for _, e := range snapshot {
			if eventDate(e) < cutoffDate {
				continue
			}
			kept = append(kept, e)
		}
		s.mem = kept
		s.memStart = 0
		return nil
	}

	s.flush()
	s.fileMu.Lock()
	_, err := dailyjsonl.Prune(s.dir, storeFilePrefix, s.retention, now)
	if err == nil {
		s.dropParsedCacheBefore(now.Add(-s.retention).Format(storeDateLayout))
	}
	s.fileMu.Unlock()
	if err != nil {
		return fmt.Errorf("systemprompt: 清理过期事件文件失败: %w", err)
	}
	return nil
}
