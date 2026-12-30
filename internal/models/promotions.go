package models

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/modelprice"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

// 以下是 /v3/config 中影响模型目录/免费判定的搜索维度（对齐 magpie /
// workbuddy2api-panel 的实测）：
//   - data.modelPromotions：当前生效的整日折扣（factor=0 / discountedCredits=0x 即限免）；
//     带 daily 的分时/夜间促销不标免费（避免列表在白天过时）；
//   - productFeaturesConfig.ModelTrialBanner：只出现在试用横幅、不在 data.models 的模型；
//   - modelPromotions 中夹带的纯模型定义（出图/视频类，可能不在 data.models）。
type promoDailyWindow struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

type promoSchedule struct {
	ValidFrom  string             `json:"validFrom"`
	ValidUntil string             `json:"validUntil"`
	Daily      []promoDailyWindow `json:"daily"`
}

type promoDiscount struct {
	DiscountedCredits string   `json:"discountedCredits"`
	Factor            *float64 `json:"factor"`
}

type modelPromotion struct {
	Enabled  *bool          `json:"enabled"`
	Priority int            `json:"priority"`
	ModelIDs []string       `json:"modelIds"`
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Tags     []string       `json:"tags"`
	Kind     string         `json:"kind"`
	Discount *promoDiscount `json:"discount"`
	Schedule *promoSchedule `json:"schedule"`
}

type trialBanner struct {
	ModelID       string `json:"modelId"`
	TargetModelID string `json:"targetModelId"`
}

type desktopDimensions struct {
	ModelPromotions       []modelPromotion `json:"modelPromotions"`
	ProductFeaturesConfig struct {
		ModelTrialBanner struct {
			Banners []trialBanner `json:"banners"`
		} `json:"ModelTrialBanner"`
	} `json:"productFeaturesConfig"`
}

type desktopConfigEnvelope struct {
	Data desktopDimensions `json:"data"`
}

func promoActive(p *modelPromotion, now time.Time) bool {
	if p == nil || p.Discount == nil {
		return false
	}
	if p.Enabled != nil && !*p.Enabled {
		return false
	}
	if strings.TrimSpace(p.Kind) != "" && !strings.EqualFold(strings.TrimSpace(p.Kind), "discount") {
		return false
	}
	if sc := p.Schedule; sc != nil {
		if len(sc.Daily) > 0 {
			return false // 分时/夜间促销不标免费
		}
		if sc.ValidFrom != "" {
			if t, err := time.Parse(time.RFC3339, sc.ValidFrom); err == nil && now.Before(t) {
				return false
			}
		}
		if sc.ValidUntil != "" {
			if t, err := time.Parse(time.RFC3339, sc.ValidUntil); err == nil && !now.Before(t) {
				return false
			}
		}
	}
	return true
}

func parsePromoRate(raw string) (float64, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, false
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, "credits"))
	s = strings.TrimPrefix(s, "x")
	s = strings.TrimSuffix(s, "x")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func promoEffectiveRate(p *modelPromotion, base float64, baseKnown bool) (float64, bool) {
	if p == nil || p.Discount == nil {
		return 0, false
	}
	if strings.TrimSpace(p.Discount.DiscountedCredits) != "" {
		if r, ok := parsePromoRate(p.Discount.DiscountedCredits); ok {
			return r, true
		}
	}
	if p.Discount.Factor != nil {
		f := *p.Discount.Factor
		if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
			return 0, false
		}
		if f == 0 {
			return 0, true
		}
		if baseKnown {
			return base * f, true
		}
	}
	return 0, false
}

// applyDesktopDimensions 在桌面 /v3/config 行上应用促销/试用横幅/内嵌模型维度。
func applyDesktopDimensions(rows []map[string]any, dims desktopDimensions, now time.Time) []map[string]any {
	if len(rows) == 0 && len(dims.ModelPromotions) == 0 && len(dims.ProductFeaturesConfig.ModelTrialBanner.Banners) == 0 {
		return rows
	}
	out := make([]map[string]any, 0, len(rows)+4)
	byRaw := make(map[string]int, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		clone := make(map[string]any, len(row))
		for k, v := range row {
			clone[k] = v
		}
		id := modelRowID(clone)
		if _, dup := byRaw[id]; id != "" && dup {
			continue
		}
		if id != "" {
			byRaw[id] = len(out)
		}
		out = append(out, clone)
	}
	// 同模型多条生效促销按 priority 最高者；折扣后倍率为 0 时把 effective credits
	// 写成 x0.00，后续 canonical/FreeModelIDs 自然归并为 <base>-free。
	best := map[string]modelPromotion{}
	for _, p := range dims.ModelPromotions {
		if !promoActive(&p, now) {
			continue
		}
		for _, id := range p.ModelIDs {
			id = strings.TrimSpace(id)
			if _, ok := byRaw[id]; !ok {
				continue
			}
			if old, seen := best[id]; !seen || p.Priority > old.Priority {
				best[id] = p
			}
		}
	}
	for id, p := range best {
		i := byRaw[id]
		row := out[i]
		credits := strings.TrimSpace(fmt.Sprint(row["credits"]))
		if credits == "<nil>" {
			credits = ""
		}
		base, baseKnown := func() (float64, bool) {
			if credits == "" {
				return 0, false
			}
			m, _, ok := modelprice.Classify(credits)
			return m, ok
		}()
		if rate, ok := promoEffectiveRate(&p, base, baseKnown); ok && rate == 0 {
			row["credits"] = "x0.00"
		}
	}
	// 夹在 modelPromotions 里的纯模型定义：上游可能只把出图/视频模型放这里。
	for _, p := range dims.ModelPromotions {
		id := strings.TrimSpace(p.ID)
		if id == "" || p.Discount != nil || p.Kind != "" {
			continue
		}
		if _, exists := byRaw[id]; exists {
			continue
		}
		if !generationPromoModel(p.Tags) {
			continue
		}
		row := map[string]any{"id": id, "name": strutil.First(strings.TrimSpace(p.Name), id)}
		if len(p.Tags) > 0 {
			row["tags"] = p.Tags
		}
		byRaw[id] = len(out)
		out = append(out, row)
	}
	// 试用横幅模型（如 hy4-preview-f）：从 target 模型继承能力，但清空牌价/标签，
	// 定价保持未知（不按免费处理，避免把账号级试用当成无门槛 0 credit）。
	for _, b := range dims.ProductFeaturesConfig.ModelTrialBanner.Banners {
		id := strings.TrimSpace(b.ModelID)
		if id == "" {
			continue
		}
		if _, exists := byRaw[id]; exists {
			continue
		}
		row := map[string]any{"id": id, "name": id}
		if tgt := strings.TrimSpace(b.TargetModelID); tgt != "" {
			if ti, ok := byRaw[tgt]; ok {
				for k, v := range out[ti] {
					row[k] = v
				}
				row["id"] = id
				row["name"] = id
			}
		}
		delete(row, "credits")
		delete(row, "tags")
		byRaw[id] = len(out)
		out = append(out, row)
	}
	return out
}

func generationPromoModel(tags []string) bool {
	for _, tag := range tags {
		t := strings.ToLower(strings.TrimSpace(tag))
		if strings.Contains(t, "image") || strings.Contains(t, "video") {
			return true
		}
	}
	return false
}

func (c *Lister) fetchRawJSONBody(ctx context.Context, httpClient *http.Client, endpoint string, headers http.Header) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header = headers.Clone()
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

func decodeDesktopDimensions(raw []byte) desktopDimensions {
	var env desktopConfigEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return desktopDimensions{}
	}
	return env.Data
}
