// Package freeguard 跟踪每个 (site, model) 的免费状态，并在免费额度被撤销
// 或模型被上游下线时发出变化事件。
//
// 为什么需要它：上游编目里的 credits 是实时值（x0.00 / x0.03 ...）。
// 一旦某个「零倍率」模型被改成收费，网关以前会静默继续转发 —— 请求照常
// 成功，只是开始扣费，运维看不到任何信号；模型被下线时也只会得到上游
// 的 4xx。这两种都属于「静默失效」。
//
// 判据只来自编目，不写死名单：
//
//	CreditMultiplier == nil   → 未知（绝不等于免费）
//	CreditMultiplier == 0     → 明确免费
//	CreditMultiplier  > 0     → 明确收费
package freeguard

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// Status 是一个 (site, model) 的免费状态。
type Status string

const (
	// StatusUnknown 表示上游没给倍率字段 —— 未知，不是免费。
	StatusUnknown Status = "unknown"
	// StatusFree 表示上游明确给了 0 倍率。
	StatusFree Status = "free"
	// StatusPaid 表示上游明确给了大于 0 的倍率。
	StatusPaid Status = "paid"
	// StatusGone 表示这个模型曾经存在、现在已从编目消失。
	// 它只在 Change.To 里出现；Lookup 不会返回它之外的语义。
	StatusGone Status = "gone"
)

// StatusFromMultiplier 把编目里的倍率翻译成状态。
//
// nil 是「上游没给这个字段」，与「给了 0」是两件事：前者是未知，
// 后者才是明确免费。混为一谈会让新导入的账号在冷启动时被误判成免费。
func StatusFromMultiplier(mult *float64) Status {
	if mult == nil {
		return StatusUnknown
	}
	if *mult == 0 {
		return StatusFree
	}
	return StatusPaid
}

// Change 描述一次状态变化。
type Change struct {
	Site    string
	ModelID string
	From    Status
	To      Status
	// PrevMultiplier / NowMultiplier 保留原始倍率，供 detail 文案使用。
	// NowMultiplier 为 nil 表示「这一轮没有观测到」（下线）。
	PrevMultiplier *float64
	NowMultiplier  *float64
}

// entry 是一个 (site, model) 的历史观测。
type entry struct {
	status     Status
	multiplier *float64
	seenAt     int64 // 最近一次在编目里出现的毫秒时间
	gone       bool  // 曾免费、现在不在编目里
	// everFree 记录「这个模型是否被观测到过零倍率」。
	// 只看当前 status 无法区分「一直收费」与「曾经免费、现在收费」，
	// 而阻断只应针对后者 —— 否则所有收费模型都会被误拦。
	everFree bool
}

// State 保存所有站点的免费状态快照。
//
// 并发：Observe 在编目刷新路径调用，Lookup 在请求路径调用，
// 所以整体用 RWMutex 保护。
type State struct {
	mu      sync.RWMutex
	entries map[string]entry
	now     func() time.Time
}

// New 建一个空状态。
func New() *State {
	return &State{entries: map[string]entry{}, now: time.Now}
}

func key(site, modelID string) string {
	return site + "\x00" + modelID
}

// Observe 用一份新编目更新快照，返回本次发生的变化。
//
// 规则：
//   - 未知状态不写入、不覆盖已知（未知不是证据）。
//   - 免费 → 收费 产出 revoked；免费 → 未知 不产出（未知不知道）。
//   - 上一轮免费、这一轮整份编目里都没有 → 产出 gone。
//   - 曾经 gone 的模型重新出现：按新状态记录，并且如果变回免费，
//     产出一次 To=StatusFree 的变化，让调用方可以清掉告警。
func (s *State) Observe(site string, list []Model) []Change {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UnixMilli()
	seen := make(map[string]struct{}, len(list))
	var changes []Change

	for _, m := range list {
		if m.ModelID == "" {
			continue
		}
		k := key(site, m.ModelID)
		seen[k] = struct{}{}
		next := StatusFromMultiplier(m.CreditMultiplier)
		if next == StatusUnknown {
			// 未知不覆盖已知价格，但「出现在编目里」本身是事实：
			// 曾消失的模型重新出现时必须清掉 gone，否则会一直被当成
			// 下线阻断。价格保留上一轮结论，等下一次明确值再更新。
			if prev, ok := s.entries[k]; ok && prev.gone {
				prev.gone = false
				prev.seenAt = now
				s.entries[k] = prev
			}
			continue
		}
		prev, ok := s.entries[k]
		if ok && prev.status == StatusFree && next == StatusPaid {
			changes = append(changes, Change{
				Site: site, ModelID: m.ModelID,
				From: StatusFree, To: StatusPaid,
				PrevMultiplier: prev.multiplier, NowMultiplier: m.CreditMultiplier,
			})
		}
		if ok && prev.status == StatusPaid && next == StatusFree {
			changes = append(changes, Change{
				Site: site, ModelID: m.ModelID,
				From: StatusPaid, To: StatusFree,
				PrevMultiplier: prev.multiplier, NowMultiplier: m.CreditMultiplier,
			})
		}
		if ok && prev.gone && next == StatusFree {
			changes = append(changes, Change{
				Site: site, ModelID: m.ModelID,
				From: StatusGone, To: StatusFree,
				PrevMultiplier: nil, NowMultiplier: m.CreditMultiplier,
			})
		}
		s.entries[k] = entry{
			status:     next,
			multiplier: m.CreditMultiplier,
			seenAt:     now,
			gone:       false,
			everFree:   prev.everFree || next == StatusFree,
		}
	}

	// 上一轮免费、这一轮没出现 → 下线。
	for k, e := range s.entries {
		if e.gone || e.status != StatusFree {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		// 只处理本 site 的条目。
		if len(k) < len(site)+1 || k[:len(site)+1] != site+"\x00" {
			continue
		}
		modelID := k[len(site)+1:]
		changes = append(changes, Change{
			Site: site, ModelID: modelID,
			From: StatusFree, To: StatusGone,
			PrevMultiplier: e.multiplier, NowMultiplier: nil,
		})
		e.gone = true
		s.entries[k] = e
	}

	return changes
}

// Lookup 返回 (site, model) 的当前状态与「是否有历史观测」。
//
// 第二返回值 false 表示这个模型从来没被观测过 —— 调用方必须放行，
// 不能把「没见过」当成「已撤销」。
func (s *State) Lookup(site, modelID string) (Status, bool) {
	if s == nil {
		return StatusUnknown, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.entries[key(site, modelID)]
	if !ok {
		return StatusUnknown, false
	}
	if e.gone {
		return StatusGone, true
	}
	return e.status, true
}

// Revoked 判断一个模型是否应该被阻断：只有「曾经免费」的模型
// 在变成收费或从编目消失时才算撤销。一直收费的模型永远返回 false。
//
// 返回 (true, reason) 时，调用方应当拒绝该请求；reason 是给运维看的
// 中文原因。
func (s *State) Revoked(site, modelID string) (bool, string) {
	if s == nil {
		return false, ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.entries[key(site, modelID)]
	if !ok || !e.everFree {
		return false, ""
	}
	if e.gone {
		return true, "该模型已从上游编目消失（此前为零倍率）"
	}
	if e.status == StatusPaid {
		return true, "上游已把该模型从零倍率改为收费"
	}
	return false, ""
}

// EntryView 是给管理台用的只读快照行。
type EntryView struct {
	Site     string `json:"site"`
	ModelID  string `json:"modelId"`
	Status   Status `json:"status"`
	EverFree bool   `json:"everFree"`
}

// Snapshot 返回某个站点里曾被观测为免费的所有条目（含已撤销、已下线），
// 按模型名排序。管理台据此显示「免费模型失效」告警。
func (s *State) Snapshot(site string) []EntryView {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	prefix := site + "\x00"
	out := make([]EntryView, 0, 8)
	for k, e := range s.entries {
		if !e.everFree || !strings.HasPrefix(k, prefix) {
			continue
		}
		status := e.status
		if e.gone {
			status = StatusGone
		}
		out = append(out, EntryView{
			Site: site, ModelID: k[len(prefix):], Status: status, EverFree: true,
		})
	}
	slices.SortFunc(out, func(a, b EntryView) int { return strings.Compare(a.ModelID, b.ModelID) })
	return out
}
