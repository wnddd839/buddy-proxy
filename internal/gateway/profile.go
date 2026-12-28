package gateway

import (
	"context"
	"fmt"
	"strings"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/profile"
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
	// Pass the account's own APIEndpoint/BaseURL/Domain through; the profile
	// package applies per-site host allowlists and CodeBuddy portal defaults.
	baseURL := strings.TrimSpace(account.BaseURL)
	apiEndpoint := strings.TrimSpace(account.APIEndpoint)
	client := s.RefreshHTTPFor(account)
	bearer := strutil.First(account.BearerToken, account.APIKey)
	userID := strings.TrimSpace(account.AuthStatus.UserID)
	if account.Profile != nil && strings.TrimSpace(account.Profile.UID) != "" {
		userID = strings.TrimSpace(account.Profile.UID)
	}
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
		Domain:              account.Domain,
		UserAgent:           workBuddyProfileUserAgent(),
		HTTPClient:          client,
		Prior:               profile.Clone(account.Profile),
	})
}

func workBuddyProfileUserAgent() string {
	return fmt.Sprintf("VSCode/%s WorkBuddy/%s", config.DefaultWorkBuddyIDEVersion, config.DefaultWorkBuddyProductVer)
}
