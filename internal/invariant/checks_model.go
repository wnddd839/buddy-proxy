package invariant

import (
	"fmt"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/decision"
)

// 模型偷换检测 I8。
//
// 与其它断言的区别：这条**不改请求行为**，只记录事实 ——
// 上游说它跑了哪个模型，与我们发出去的对比。
//
// 之所以重要：一旦模型被替换，所有基于「这个模型在想什么」的
// 分析（思考 token 占比、档位效果、缓存命中率）全部失效，
// 而且失效得悄无声息。
func registerModel(r *Registry) {
	r.Add("I8", "上游跑的就是我们发的模型",
		"模型被替换后，所有按模型做的分析（思考占比/档位/缓存）全部失效，而且不会有任何报错",
		SeverityViolation, checkModelSubstitution)
	r.Add("I8b", "上游回显的模型（观测）",
		"只记录上游声明跑了哪个模型；auto 一族由上游解析，不算替换",
		SeverityInfo, checkModelEcho)
}

// sitePrefixes 是客户端可显式指定的站点前缀（见 05 模型页的「区域怎么定的」）。
// 它们是**语法前缀**，不属于模型名。
var sitePrefixes = []string{"cn:", "global:"}

// stripSitePrefix 剥掉开头的站点前缀。
//
// 只在开头、只认已知的两个值：模型名里若真有冒号（自定义名），
// 不能当成前缀削掉，否则会掩盖真正的替换。
func stripSitePrefix(model string) string {
	for _, p := range sitePrefixes {
		if len(model) > len(p) && model[:len(p)] == p {
			return model[len(p):]
		}
	}
	return model
}

// modelNameNormalized 去掉站点前缀、大小写与分隔符差异。
//
// 实测：我们发 hy4flash-free，上游回显 hy4-flash-free —— 只差一个连字符，
// 是同一个模型。直接相等比较会把它当成偷换。
func modelNameNormalized(name string) string {
	name = stripSitePrefix(name)
	var b []rune
	for _, r := range name {
		switch r {
		case '-', '_', '.', ' ', '/', ':':
			continue
		}
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		b = append(b, r)
	}
	return string(b)
}

// modelVariantBase 去掉目录变体后缀（-paid / -sg / -free）后的归一化基础名。
// 公开目录把同族变体收敛成一个公开名（如 hy4.1-flash-free → 上游 hy4.1-flash），
// 上游可能回显其中任一名字；只有同族才视为同一模型。
func modelVariantBase(name string) string {
	name = strings.ToLower(strings.TrimSpace(stripSitePrefix(strings.TrimSpace(name))))
	for {
		trimmed := false
		for _, suffix := range []string{"-paid", "-sg", "-free"} {
			if strings.HasSuffix(name, suffix) && len(name) > len(suffix) {
				name = strings.TrimSuffix(name, suffix)
				trimmed = true
				break
			}
		}
		if !trimmed {
			break
		}
	}
	return modelNameNormalized(name)
}

// sameModelAliasFamily 判断发送名与回显名是否同属一个模型（含目录别名变体）。
func sameModelAliasFamily(a, b string) bool {
	na, nb := modelNameNormalized(a), modelNameNormalized(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	return modelVariantBase(a) == modelVariantBase(b)
}

// isAutoModel：auto / auto-* 由上游选模型，不判偷换。
func isAutoModel(name string) bool {
	// 先剥站点前缀：cn:auto / global:auto 同样是 auto 一族。
	// 实测（2026-11-22）：不剥的话 cn:auto 会被判成「被换成 glm-5.3-flash」。
	name = stripSitePrefix(name)
	return name == "auto" || len(name) > 5 && name[:5] == "auto-"
}

// checkModelSubstitution 判定「上游真的跑了另一个模型」。
func checkModelSubstitution(rec decision.Record, _ *State) []decision.Finding {
	if rec.Kind != decision.KindRequest || !rec.Ok || rec.Canceled {
		return nil
	}
	upstream := rec.UpstreamModel
	if upstream == "" {
		return nil // 未观测
	}
	sent := rec.RoutedModel
	if sent == "" {
		sent = rec.Model
	}
	if sent == "" || isAutoModel(sent) {
		return nil
	}
	// 目录别名翻译（公开名 <-> 真实上游名）不是模型替换：发送名与回显名
	// 归一化相等，或剥掉 -paid/-sg/-free 变体后缀后同族时才放行。真正的
	// 跨模型路由/标题改写即使上游回显原请求名，也说明跑的不是我们发的模型。
	if sameModelAliasFamily(sent, upstream) {
		return nil
	}
	return []decision.Finding{{
		Subject: rec.RequestID,
		Detail:  fmt.Sprintf("发出去 %q，上游回显 %q（模型被替换）", sent, upstream),
		Evidence: map[string]any{
			"requested":     rec.Model,
			"routedModel":   rec.RoutedModel,
			"upstreamModel": upstream,
			"accountId":     rec.AccountID,
		},
	}}
}

// checkModelEcho 只记录「auto 一族被上游解析成了什么」，供面板展示。
func checkModelEcho(rec decision.Record, _ *State) []decision.Finding {
	if rec.Kind != decision.KindRequest || !rec.Ok || rec.Canceled {
		return nil
	}
	if rec.UpstreamModel == "" {
		return nil
	}
	sent := rec.RoutedModel
	if sent == "" {
		sent = rec.Model
	}
	if !isAutoModel(sent) {
		return nil // 非 auto 的对照在 I8 里做
	}
	return []decision.Finding{{
		Subject: rec.RequestID,
		Detail:  fmt.Sprintf("请求 %q 被上游解析为 %q", sent, rec.UpstreamModel),
		Evidence: map[string]any{
			"requested": sent, "upstreamModel": rec.UpstreamModel,
		},
	}}
}
