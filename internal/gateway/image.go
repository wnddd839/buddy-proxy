package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/billing"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

// ImageFromPool 选号并调用出图接口；鉴权失败可刷新同号一次，临时故障可换号。
// 固定账号 Key 禁止换号；普通出图请求不使用会话钉号。
func (s *Service) ImageFromPool(ctx context.Context, opts ImageOptions) (ImageResult, error) {
	if !opts.explicitAccountSet {
		opts.explicitAccount = opts.AccountID != ""
		opts.explicitAccountSet = true
	}
	if opts.FixedAccount && opts.AccountID == "" {
		return ImageResult{}, errors.New("固定账号请求缺少账号约束")
	}
	if opts.RetryDepth >= defaultMaxAccountRetries {
		return ImageResult{}, fmt.Errorf("%w（max=%d）", errRetryDepthExceeded, defaultMaxAccountRetries)
	}
	site := s.requestSite(CompleteOptions{Site: opts.Site})
	product := s.ActiveProduct()
	if m := strings.TrimSpace(opts.Model); m != "" && !strings.EqualFold(m, "auto") {
		s.ensureModelCatalogLoaded(ctx, site, product)
	}
	upstreamModel := s.resolveUpstreamModelFor(site, product, opts.Model)
	// 出图接口不接受“免费聊天模型名”来豁免积分保护：图片计费口径独立，
	// 客户端可控 body.model 若指向免费聊天模型会绕过 quota floor/耗尽保护。
	freeModel := false
	if !freeModel && opts.AccountID == "" && opts.RetryDepth == 0 && s.needsQuotaRefresh(opts.ExcludeIDs, site) {
		s.refreshCandidateQuotas(ctx, opts.ExcludeIDs, true, site)
	}
	selection, err := s.Pool.Select(accounts.SelectOptions{
		AccountID:   opts.AccountID,
		Site:        site,
		ExcludeIDs:  opts.ExcludeIDs,
		PreferQuota: opts.AccountID == "",
		Model:       strings.TrimSpace(opts.Model),
		RequestID:   opts.RequestID,
		FreeModel:   freeModel,
	})
	if err != nil {
		return ImageResult{}, err
	}
	selection, err = s.refreshSelected(ctx, selection, false)
	if err != nil {
		return ImageResult{}, err
	}
	if selection.Account.IdentityGuard.DriftAt > 0 {
		driftedID := selection.Account.ID
		fields := selection.Account.IdentityGuard.DriftFields
		if opts.FixedAccount || opts.explicitAccount {
			return ImageResult{}, driftError(driftedID, fields)
		}
		s.Log.Warn("account identity drift detected after token refresh; skipping account",
			"accountId", driftedID, "fields", joinDriftFields(fields), "site", site)
		opts.ExcludeIDs = append(append([]string{}, opts.ExcludeIDs...), driftedID)
		opts.AccountID = ""
		opts.RetryDepth++
		return s.ImageFromPool(ctx, opts)
	}
	account := selection.Account
	chatOpts := s.chatOptionsFromAccount(account, CompleteOptions{Model: opts.Model, UpstreamModel: upstreamModel, Site: site})
	endFlight := s.Concurrency.Begin(account.ID, account.Label)
	result, err := s.Provider.Image(ctx, chatOpts, provider.ImageRequest{
		Model:     upstreamModel,
		Prompt:    opts.Prompt,
		ImageURLs: opts.ImageURLs,
		ImageData: opts.ImageData,
	})
	if err != nil {
		s.recordRateLimit(account, err)
	}
	endFlight(err == nil)
	if err != nil {
		if errors.Is(err, context.Canceled) || strings.Contains(strings.ToLower(err.Error()), "context canceled") {
			s.Log.Info("codebuddy image request canceled by client", "accountId", account.ID, "model", opts.Model)
			return ImageResult{}, err
		}
		selection.ModelRateLimited = billing.IsModelRateLimitError(err)
		if !opts.RefreshRetry && s.shouldRefreshAfterFailure(err, selection) {
			if refreshed, refreshErr := s.refreshSelected(ctx, selection, true); refreshErr == nil && refreshed.Account.BearerToken != account.BearerToken {
				s.Log.Info("retrying codebuddy image request after oauth refresh", "accountId", refreshed.Account.ID)
				opts.AccountID = refreshed.Account.ID
				opts.RefreshRetry = true
				opts.RetryDepth++
				return s.ImageFromPool(ctx, opts)
			}
		}
		_ = s.Pool.MarkResult(selection, false, err.Error(), s.resolveFailureCooldown(ctx, account, err), 0)
		return ImageResult{}, err
	}
	_ = s.Pool.MarkResult(selection, true, "", 0, creditOf(result.Usage))
	return ImageResult{
		ImageResult: result,
		Account:     accounts.SummarizeAccount(account),
		AccountID:   account.ID,
	}, nil
}
