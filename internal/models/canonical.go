package models

import (
	"sort"
	"strings"
)

// variantSuffixes 是上游模型目录中用来区分定价/区域副本的 ID 后缀。
// 这些后缀不是公开模型命名的一部分：公开目录会按模型族归并，
// 零消耗模型统一以 -free 暴露，其他的使用正常基础名。
var variantSuffixes = []string{"-paid", "-sg", "-free"}

type modelVariant struct {
	baseRaw string
	suffix  string
	index   int
	model   Model
}

func rawModelID(m Model) string {
	for _, id := range []string{m.UpstreamID, m.ModelID, m.ID} {
		if v := strings.TrimSpace(id); v != "" {
			return v
		}
	}
	return ""
}

// splitModelVariant 循环剥掉已知的副本后缀，保留原始大小写的基础 ID。
func splitModelVariant(id string) (baseRaw, suffix string) {
	cur := strings.TrimSpace(id)
	last := ""
	for {
		lower := strings.ToLower(cur)
		matched := ""
		for _, s := range variantSuffixes {
			if strings.HasSuffix(lower, s) && len(cur) > len(s) {
				matched = s
				break
			}
		}
		if matched == "" {
			break
		}
		last = matched
		cur = cur[:len(cur)-len(matched)]
	}
	return cur, last
}

func variantScore(v modelVariant, free bool) int {
	if free {
		switch strings.ToLower(v.suffix) {
		case "":
			return 0
		case "-free":
			return 1
		default:
			return 2
		}
	}
	switch strings.ToLower(v.suffix) {
	case "":
		return 0
	case "-paid":
		return 1
	case "-sg":
		return 2
	default:
		return 3
	}
}

// CanonicalizeModels 把上游变体目录收敛成公开模型列表：
//   - 按基础模型归并 -paid / -sg / -free 副本；
//   - 零消耗副本暴露为 <base>-free，UpstreamID 保留真实上游 ID；
//   - 非零消耗副本暴露为正常 <base>，优先保留无后缀行，其次 -paid、-sg；
//   - 同族同价的多个付费副本只保留一个（按上述优先级）；
//   - 不按模型名后缀判断定价，free 仍完全来自 credits 分类。
func CanonicalizeModels(raw []Model) []Model {
	if len(raw) == 0 {
		return []Model{}
	}
	type group struct {
		basePublic string
		rows       []modelVariant
	}
	groups := make(map[string]*group, len(raw))
	order := make([]string, 0, len(raw))
	for i, m := range raw {
		rawID := rawModelID(m)
		baseRaw, suffix := splitModelVariant(rawID)
		if baseRaw == "" {
			continue
		}
		basePublic := PublicModelID(baseRaw)
		key := strings.ToLower(basePublic)
		g := groups[key]
		if g == nil {
			g = &group{basePublic: basePublic}
			groups[key] = g
			order = append(order, key)
		}
		g.rows = append(g.rows, modelVariant{baseRaw: baseRaw, suffix: suffix, index: i, model: m})
	}
	type picked struct {
		index int
		model Model
	}
	picks := make([]picked, 0, len(raw))
	for _, key := range order {
		g := groups[key]
		var freeSel, normalSel *modelVariant
		for i := range g.rows {
			v := &g.rows[i]
			if v.model.IsFree() {
				if freeSel == nil || variantScore(*v, true) < variantScore(*freeSel, true) {
					freeSel = v
				}
			} else if normalSel == nil || variantScore(*v, false) < variantScore(*normalSel, false) {
				normalSel = v
			}
		}
		if freeSel != nil {
			m := freeSel.model
			publicID := g.basePublic + "-free"
			m.UpstreamID = rawModelID(m)
			m.ID = publicID
			m.ModelID = publicID
			picks = append(picks, picked{index: freeSel.index, model: m})
		}
		if normalSel != nil {
			m := normalSel.model
			m.UpstreamID = rawModelID(m)
			m.ID = g.basePublic
			m.ModelID = g.basePublic
			picks = append(picks, picked{index: normalSel.index, model: m})
		}
	}
	sort.SliceStable(picks, func(i, j int) bool { return picks[i].index < picks[j].index })
	out := make([]Model, len(picks))
	for i, p := range picks {
		out[i] = p.model
	}
	return out
}

// ModelAliases 返回公开模型 ID 到真实上游模型 ID 的映射。
// 请求侧用它把 <base>-free / 正常 <base> 翻译成上游实际接受的 ID。
func ModelAliases(list []Model) map[string]string {
	out := make(map[string]string, len(list))
	for _, m := range list {
		publicID := strings.TrimSpace(m.ID)
		if publicID == "" {
			publicID = strings.TrimSpace(m.ModelID)
		}
		rawID := rawModelID(m)
		if publicID != "" && rawID != "" {
			out[publicID] = rawID
		}
	}
	return out
}
