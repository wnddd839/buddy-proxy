package gateway

import (
	"context"
	"fmt"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

// FetchAccountProfile calls the WorkBuddy profile API for account using the
// account's bearer token, egress client and endpoint rules. It only returns
// sanitized profile data and never logs raw upstream bodies.
func (s *Service) FetchAccountProfile(ctx context.Context, account accounts.Account) (profile.Profile, error) {
	if s == nil {
		return profile.Profile{}, &profile.Error{Code: profile.CodeInvalidResponse, Message: "gateway service is unavailable"}
	}
	cfg := s.Config()
	site := config.NormalizeSite(strutil.First(account.Site, cfg.Site))
	product := config.NormalizeProduct(cfg.Product)
	// Pass only allowlisted HTTPS endpoints matching the active product; invalid
	// or cross-product account values are cleared so the profile package stays
	// on this product's official defaults.
	baseURL := provider.SanitizeBaseURL(account.BaseURL, site, product)
	apiEndpoint := provider.SanitizeAPIEndpoint(account.APIEndpoint, site, product)
	if baseURL == "" {
		baseURL = config.ProductPortalBaseURL(site, product)
	}
	domain := provider.SanitizeDomain(account.Domain, site)
	if domain != "" && provider.SanitizeBaseURL("https://"+domain, site, product) == "" {
		domain = ""
	}
	client := s.RefreshHTTPFor(account)
	bearer := strutil.First(account.BearerToken, account.APIKey)
	userID := accounts.AccountHeaderUserID(account)
	return profile.Fetch(ctx, profile.FetchRequest{
		Site:                site,
		InternetEnvironment: strutil.First(account.InternetEnvironment, cfg.InternetEnvironment),
		BaseURL:             baseURL,
		APIEndpoint:         apiEndpoint,
		BearerToken:         bearer,
		UserID:              userID,
		EnterpriseID:        account.EnterpriseID,
		TenantID:            account.TenantID,
		DepartmentFullName:  account.DepartmentFullName,
		Domain:              domain,
		UserAgent:           workBuddyProfileUserAgent(),
		HTTPClient:          client,
		Prior:               profile.Clone(account.Profile),
	})
}

func workBuddyProfileUserAgent() string {
	return fmt.Sprintf("VSCode/%s WorkBuddy/%s", config.DefaultWorkBuddyIDEVersion, config.DefaultWorkBuddyProductVer)
}
