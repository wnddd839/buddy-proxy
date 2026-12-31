package gateway

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/models"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

// modelFreeTTL 是免费模型表的有效期：过期后按非免费（fail-closed）处理，
// 等后台编目刷新或懒刷新恢复，避免上游限免结束后长期继续豁免积分保护。
const modelFreeTTL = 5 * time.Minute

// modelCatalogScope 把模型目录的缓存作用域按站点+上游产品隔离：CodeBuddy 与
// WorkBuddy 的模型目录/免费集合不同，切换产品后不能继续使用旧产品的别名/免费表。
func modelCatalogScope(site, product string) string {
	return config.NormalizeSite(site) + "\x1e" + config.NormalizeProduct(product)
}

// storeModelAliases 保存当前产品的公开模型 ID → 上游真实 ID 映射（兼容旧调用）。
func (s *Service) storeModelAliases(site string, list []models.Model) {
	s.storeModelAliasesFor(site, s.ActiveProduct(), list)
}

// storeModelAliasesFor 保存指定站点+产品的公开模型 ID → 上游真实 ID 映射与免费表。
// 编目刷新时调用；请求热路径只读它，不触发额外上游请求。
func (s *Service) storeModelAliasesFor(site, product string, list []models.Model) {
	site = config.NormalizeSite(site)
	if s == nil || site == "" || len(list) == 0 {
		return
	}
	scope := modelCatalogScope(site, product)
	aliases := models.ModelAliases(list)
	free := make(map[string]bool, len(list))
	paidUpstreams := make(map[string]bool, len(list))
	for _, m := range list {
		publicID := strings.TrimSpace(m.ID)
		if publicID == "" {
			publicID = strings.TrimSpace(m.ModelID)
		}
		if publicID != "" {
			free[publicID] = m.IsFree()
		}
		if m.Free != nil && !*m.Free {
			if up := strings.ToLower(strings.TrimSpace(m.UpstreamID)); up != "" {
				paidUpstreams[up] = true
			}
			if publicID != "" {
				paidUpstreams[strings.ToLower(publicID)] = true
			}
		}
	}
	s.modelAliasesMu.Lock()
	if s.modelAliases == nil {
		s.modelAliases = map[string]map[string]string{}
	}
	if s.modelFree == nil {
		s.modelFree = map[string]map[string]bool{}
	}
	if s.modelPaid == nil {
		s.modelPaid = map[string]map[string]bool{}
	}
	if s.modelFreeAt == nil {
		s.modelFreeAt = map[string]int64{}
	}
	// 合并而不是覆盖别名表：一次暂时/局部编目（例如桌面 /v3/config 失败回落）
	// 不应把仍可用的公开名→上游 ID 映射整表抹掉；但若新编目明确将该上游模型
	// 归类为收费，必须删除旧的 -free 别名，防止限免结束后继续静默路由到收费模型。
	mergedAliases := aliases
	if prev := s.modelAliases[scope]; len(prev) > 0 {
		mergedAliases = maps.Clone(prev)
		for k, v := range prev {
			if _, inNew := aliases[k]; !inNew && strings.HasSuffix(k, "-free") &&
				(paidUpstreams[strings.ToLower(v)] || paidUpstreams[strings.ToLower(strings.TrimSuffix(k, "-free"))]) {
				delete(mergedAliases, k)
			}
		}
		for k, v := range aliases {
			mergedAliases[k] = v
		}
	}
	s.modelAliases[scope] = mergedAliases
	// 免费表与收费上游表整体替换（配合 5min TTL fail-closed），避免已结束的限免继续豁免或误路由。
	s.modelFree[scope] = free
	s.modelPaid[scope] = paidUpstreams
	s.modelFreeAt[scope] = time.Now().UnixNano()
	delete(s.modelInitAttemptAt, scope)
	s.modelAliasesMu.Unlock()
}

// noteModelCatalog 在编目加载/缓存命中时同步努力画像与模型别名映射（当前产品）。
func (s *Service) noteModelCatalog(site string, listed models.ListResult) {
	s.noteModelCatalogFor(site, s.ActiveProduct(), listed)
}

// noteModelCatalogFor 使用抓取该编目时的产品快照写入别名/免费表，避免产品切换竞态。
func (s *Service) noteModelCatalogFor(site, product string, listed models.ListResult) {
	if s == nil || !listed.OK || len(listed.Models) == 0 {
		return
	}
	s.noteModelEfforts(site, listed)
	if listed.ModelsSource == "no_credentials" || listed.ModelsSource == "site_catalog" {
		return
	}
	s.storeModelAliasesFor(strutil.First(listed.Site, site), product, listed.Models)
}

// isFreeModel 判断公开模型在指定站点是否已知为 0 credit 免费模型。
// 仅消费编目给出的三态 free（缺失/未知按非免费处理，保持积分保护保守）；
// 未加载编目的冷启动/未知名不豁免。
func (s *Service) isFreeModel(site, model string) bool {
	return s.isFreeModelFor(site, s.ActiveProduct(), model)
}

func (s *Service) isFreeModelFor(site, product, model string) bool {
	model = strings.TrimSpace(model)
	if s == nil || model == "" {
		return false
	}
	scope := modelCatalogScope(site, product)
	s.modelAliasesMu.RLock()
	at := s.modelFreeAt[scope]
	fresh := at > 0 && time.Since(time.Unix(0, at)) <= modelFreeTTL
	free := fresh && s.modelFree[scope][model]
	s.modelAliasesMu.RUnlock()
	return free
}

func (s *Service) freeStatusFresh(site, product string) bool {
	if s == nil {
		return false
	}
	scope := modelCatalogScope(site, product)
	s.modelAliasesMu.RLock()
	at := s.modelFreeAt[scope]
	s.modelAliasesMu.RUnlock()
	return at > 0 && time.Since(time.Unix(0, at)) <= modelFreeTTL
}

// ensureModelCatalogLoaded 在指定站点+产品的编目尚未初始化时执行一次有界同步加载，
// 确保冷启动或切换产品后的首次聊天/出图请求都能拿到公开名→上游真实 ID 映射
// （例如 hy4.1-flash → hy4.1-flash-paid、deepseek-v4.1-flash → -sg）。
// 加载失败或无凭证时退避 30s，避免异常上游持续拖慢正常请求。
func (s *Service) ensureModelCatalogLoaded(ctx context.Context, site, product string) {
	if s == nil {
		return
	}
	scope := modelCatalogScope(site, product)
	s.modelAliasesMu.RLock()
	loaded := s.modelFreeAt[scope] > 0
	lastAttempt := s.modelInitAttemptAt[scope]
	s.modelAliasesMu.RUnlock()
	if loaded {
		return
	}
	if lastAttempt > 0 && time.Since(time.Unix(0, lastAttempt)) < 30*time.Second {
		return
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, _ = s.ListModelsForSite(refreshCtx, site, false)
	s.modelAliasesMu.Lock()
	if s.modelFreeAt[scope] == 0 {
		if s.modelInitAttemptAt == nil {
			s.modelInitAttemptAt = map[string]int64{}
		}
		s.modelInitAttemptAt[scope] = time.Now().UnixNano()
	}
	s.modelAliasesMu.Unlock()
}

// isRevokedFreeModelFor 判断带 -free 后缀的公开模型是否在新鲜编目中已明确转为收费。
// 仅当编目新鲜且对应上游模型已明确标注非免费时返回 true，不误伤局部缺失或未知定价。
func (s *Service) isRevokedFreeModelFor(site, product, model string) bool {
	model = strings.TrimSpace(model)
	if s == nil || !strings.HasSuffix(model, "-free") {
		return false
	}
	scope := modelCatalogScope(site, product)
	s.modelAliasesMu.RLock()
	at := s.modelFreeAt[scope]
	fresh := at > 0 && time.Since(time.Unix(0, at)) <= modelFreeTTL
	if !fresh || s.modelFree[scope][model] {
		s.modelAliasesMu.RUnlock()
		return false
	}
	paid := s.modelPaid[scope]
	base := strings.ToLower(strings.TrimSuffix(model, "-free"))
	revoked := paid[strings.ToLower(model)] || paid[base]
	s.modelAliasesMu.RUnlock()
	return revoked
}

// modelIsFreeWithRefresh 是请求热路径的免费判定与编目兜底刷新：
//   - 冷启动/切换站点产品/免费表过期（!freeStatusFresh）时，任何模型都先做一次
//     有界同步编目刷新，确保调用方随后能解析公开名→真实上游 ID；
//   - 免费表新鲜但带 -free 的公开模型查不到时，强制 fresh=1 回源一次（按模型
//     30s 节流），避免暂时/局部编目缺失导致把公开名直接发给上游报 11102。
//
// 后缀只用于触发刷新，是否免费仍以编目权威分类为准。
func (s *Service) modelIsFreeWithRefresh(ctx context.Context, site, product, model string) bool {
	model = strings.TrimSpace(model)
	if s.isFreeModelFor(site, product, model) {
		return true
	}
	if !strings.HasSuffix(model, "-free") {
		return false
	}
	forceFresh := false
	if s.freeStatusFresh(site, product) {
		if !s.allowFreeMissRefresh(site, product, model) {
			return false
		}
		forceFresh = true
	}
	// 清单拉取冷调用可能 6s+（console/CLI/桌面/IDE 多身份）；超时过短会取消
	// singleflight，导致公开名未映射就发给上游报 11102。
	refreshCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := s.ListModelsForSite(refreshCtx, site, forceFresh); err != nil {
		return false
	}
	return s.isFreeModelFor(site, product, model)
}

func (s *Service) allowFreeMissRefresh(site, product, model string) bool {
	key := modelCatalogScope(site, product) + "\x1e" + strings.TrimSpace(model)
	now := time.Now().UnixNano()
	s.modelAliasesMu.Lock()
	defer s.modelAliasesMu.Unlock()
	if s.modelMissAt == nil {
		s.modelMissAt = map[string]int64{}
	}
	if last := s.modelMissAt[key]; last > 0 && time.Since(time.Unix(0, last)) < 30*time.Second {
		return false
	}
	s.modelMissAt[key] = now
	return true
}

// resolveUpstreamModel 把公开目录模型名翻译成实际发给上游的模型 ID。
// 未命中映射（如 auto、旧 raw 变体、自定义模型）原样传给上游。
func (s *Service) resolveUpstreamModel(site, model string) string {
	return s.resolveUpstreamModelFor(site, s.ActiveProduct(), model)
}

func (s *Service) resolveUpstreamModelFor(site, product, model string) string {
	model = strings.TrimSpace(model)
	if s == nil || model == "" {
		return model
	}
	s.modelAliasesMu.RLock()
	aliases := s.modelAliases[modelCatalogScope(site, product)]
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
