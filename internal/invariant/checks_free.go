package invariant

import (
	"fmt"

	"github.com/wnddd839/codebuddy-proxy/internal/decision"
)

// 免费模型守卫（见 internal/freeguard）。
//
// 背景：上游编目的 credits 是实时值。一个零倍率模型被改成收费后，
// 网关以前会静默继续转发 —— 请求成功、账单开始涨，运维没有任何信号。
// 模型被下线时也只得到上游的 4xx，看不出「这个模型以前是免费的」。
//
// 所以这里断言的是**状态变化**，不是单条请求：只有「曾经免费、
// 现在不免费或不存在」才算 violation。收费模型变贵、未知模型出现
// 都不归这条管。
const invariantFreeModelID = "I13"

func registerFreeCheck(r *Registry) {
	r.Add(
		invariantFreeModelID,
		"免费模型被撤销或下线",
		"零倍率模型改成收费后请求会静默变成扣费；从编目消失则只剩上游 4xx。两种都必须显式告警，否则「免费」这个前提会在无人察觉的情况下失效。",
		SeverityViolation,
		checkFreeModel,
	)
}

// checkFreeModel 只处理 kind=free_model 且「原本免费」的记录。
func checkFreeModel(rec decision.Record, _ *State) []decision.Finding {
	if rec.Kind != decision.KindFreeModel {
		return nil
	}
	if rec.FreeFrom != "free" || rec.FreeTo == "" || rec.FreeTo == "free" {
		return nil
	}
	subject := rec.Site + "/" + rec.Model
	var detail string
	switch rec.FreeTo {
	case "gone":
		detail = fmt.Sprintf("%s 已从上游编目消失（此前为零倍率/free）", subject)
	case "paid":
		detail = fmt.Sprintf("%s 从免费变为收费（上游倍率不再是 0）", subject)
	default:
		detail = fmt.Sprintf("%s 免费状态变化：%s → %s", subject, rec.FreeFrom, rec.FreeTo)
	}
	return []decision.Finding{{
		Invariant: invariantFreeModelID,
		Severity:  SeverityViolation,
		Subject:   subject,
		At:        rec.At,
		Detail:    detail,
		Why:       "零倍率模型改为收费或下线后，依赖它「不花钱」的调用方会在无人察觉时开始产生费用，或直接失败。",
		Evidence: map[string]any{
			"site":     rec.Site,
			"model":    rec.Model,
			"freeFrom": rec.FreeFrom,
			"freeTo":   rec.FreeTo,
		},
	}}
}
