package gateway

import (
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/models"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

// storeModelAliases 保存某站点的公开模型 ID → 上游真实 ID 映射。
// 编目刷新时调用；请求热路径只读它，不触发额外上游请求。
func (s *Service) storeModelAliases(site string, list []models.Model) {
	site = config.NormalizeSite(site)
	if s == nil || site == "" || len(list) == 0 {
		return
	}
	aliases := models.ModelAliases(list)
	free := make(map[string]bool, len(list))
	for _, m := range list {
		publicID := strings.TrimSpace(m.ID)
		if publicID == "" {
			publicID = strings.TrimSpace(m.ModelID)
		}
		if publicID != "" {
			free[publicID] = m.IsFree()
		}
	}
	s.modelAliasesMu.Lock()
	if s.modelAliases == nil {
		s.modelAliases = map[string]map[string]string{}
	}
	if s.modelFree == nil {
		s.modelFree = map[string]map[string]bool{}
	}
	s.modelAliases[site] = aliases
	s.modelFree[site] = free
	s.modelAliasesMu.Unlock()
}

// noteModelCatalog 在编目加载/缓存命中时同步努力画像与模型别名映射。
func (s *Service) noteModelCatalog(site string, listed models.ListResult) {
	if s == nil || !listed.OK || len(listed.Models) == 0 {
		return
	}
	s.noteModelEfforts(site, listed)
	if listed.ModelsSource == "no_credentials" || listed.ModelsSource == "site_catalog" {
		return
	}
	s.storeModelAliases(strutil.First(listed.Site, site), listed.Models)
}

// isFreeModel 判断公开模型在指定站点是否已知为 0 credit 免费模型。
// 仅消费编目给出的三态 free（缺失/未知按非免费处理，保持积分保护保守）；
// 未加载编目的冷启动/未知名不豁免。
func (s *Service) isFreeModel(site, model string) bool {
	model = strings.TrimSpace(model)
	if s == nil || model == "" {
		return false
	}
	s.modelAliasesMu.RLock()
	free := s.modelFree[config.NormalizeSite(site)][model]
	s.modelAliasesMu.RUnlock()
	return free
}

// resolveUpstreamModel 把公开目录模型名翻译成实际发给上游的模型 ID。
// 未命中映射（如 auto、旧 raw 变体、自定义模型）原样传给上游。
func (s *Service) resolveUpstreamModel(site, model string) string {
	model = strings.TrimSpace(model)
	if s == nil || model == "" {
		return model
	}
	s.modelAliasesMu.RLock()
	aliases := s.modelAliases[config.NormalizeSite(site)]
	raw := ""
	if aliases != nil {
		raw = strings.TrimSpace(aliases[model])
	}
	s.modelAliasesMu.RUnlock()
	if raw != "" {
		return raw
	}
	return model
}

// routedModelFor 返回需要记录到 routedModel 的真实上游模型名：
// 路由/标题改写命中，或公开模型名经别名映射成不同上游 ID 时非空。
func routedModelFor(opts CompleteOptions) string {
	sent := strings.TrimSpace(opts.UpstreamModel)
	if sent != "" && sent != strings.TrimSpace(opts.Model) {
		return sent
	}
	if opts.RoutedFrom != "" {
		if sent != "" {
			return sent
		}
		return strings.TrimSpace(opts.Model)
	}
	return ""
}
