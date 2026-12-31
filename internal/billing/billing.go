package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

type Credits struct {
	Remaining      *float64  `json:"remaining"`
	Total          *float64  `json:"total"`
	Used           *float64  `json:"used"`
	Percent        *int      `json:"percent"`
	Unlimited      bool      `json:"unlimited"`
	Unit           string    `json:"unit"`
	Packages       []Package `json:"packages"`
	Label          string    `json:"label"`
	Display        string    `json:"display"`
	PackageName    string    `json:"packageName,omitempty"`
	CycleStartTime string    `json:"cycleStartTime,omitempty"`
	CycleEndTime   string    `json:"cycleEndTime,omitempty"`
}

type Package struct {
	PackageCode        string   `json:"packageCode"`
	PackageName        string   `json:"packageName"`
	ResourceID         string   `json:"resourceId"`
	Status             any      `json:"status"`
	CapacityType       int      `json:"capacityType"`
	Unit               string   `json:"unit"`
	Remaining          *float64 `json:"remaining"`
	Total              *float64 `json:"total"`
	Used               *float64 `json:"used"`
	CycleStartTime     string   `json:"cycleStartTime,omitempty"`
	CycleEndTime       string   `json:"cycleEndTime,omitempty"`
	ExpiresAt          int64    `json:"expiresAt,omitzero"` // 北京时间按绝对时间返回，避免浏览器按本地时区误读
	SlicePeriodEndTime string   `json:"slicePeriodEndTime,omitempty"`
}

type Notify struct {
	DosageNotifyCode int    `json:"dosageNotifyCode"`
	DosageNotifyZh   string `json:"dosageNotifyZh,omitempty"`
	DosageNotifyEn   string `json:"dosageNotifyEn,omitempty"`
	SkipURL          string `json:"skipUrl,omitempty"`
	Level            string `json:"level"`
	Label            string `json:"label"`
	Hint             string `json:"hint"`
}

type UsageResult struct {
	OK               bool           `json:"ok"`
	Provider         string         `json:"provider"`
	AccountID        string         `json:"accountId"`
	Enterprise       bool           `json:"enterprise,omitempty"`
	Site             string         `json:"site"`
	Endpoint         string         `json:"endpoint"`
	OfficialUsageURL string         `json:"officialUsageUrl"`
	Note             string         `json:"note"`
	Credits          Credits        `json:"credits"`
	Notify           *Notify        `json:"notify"`
	Raw              map[string]any `json:"raw,omitempty"`
}

func OfficialUsageURL(site string) string {
	if config.NormalizeSite(site) == "global" {
		return "https://www.codebuddy.ai/profile/plan"
	}
	return "https://www.codebuddy.cn/profile/plan"
}

func BillingBaseURL(site string) string {
	if configured := strings.TrimSpace(os.Getenv("CODEBUDDY_BILLING_BASE_URL")); configured != "" {
		return provider.NormalizeBaseURL(configured)
	}
	if config.NormalizeSite(site) == "global" {
		return "https://www.codebuddy.ai"
	}
	return "https://www.codebuddy.cn"
}

// normalizeEnterpriseID trims an enterprise id and maps upstream's "personal"
// sentinel to an empty value. Enterprise ids are only meaningful when they are
// non-empty and not "personal".
func normalizeEnterpriseID(value string) string {
	v := strings.TrimSpace(value)
	if strings.EqualFold(v, "personal") {
		return ""
	}
	return v
}

// IsEnterpriseAccount reports whether the account belongs to an enterprise
// tenant. Consumer billing/checkin/growth endpoints do not apply to these
// accounts. Account.EnterpriseID is the primary signal; the persisted profile
// is only consulted when the account field is empty (an explicit "personal"
// value always wins and keeps the account on the consumer path).
func IsEnterpriseAccount(account accounts.Account) bool {
	if normalizeEnterpriseID(account.EnterpriseID) != "" {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(account.EnterpriseID), "personal") {
		return false
	}
	if account.Profile != nil && account.Profile.IsEnterprise {
		return normalizeEnterpriseID(account.Profile.EnterpriseID) != ""
	}
	return false
}

func enterpriseAccountID(account accounts.Account) string {
	if id := normalizeEnterpriseID(account.EnterpriseID); id != "" {
		return id
	}
	if account.Profile != nil {
		return normalizeEnterpriseID(account.Profile.EnterpriseID)
	}
	return ""
}

func enterpriseAccountUID(account accounts.Account) string {
	return accounts.AccountHeaderUserID(account)
}

func FetchAccountUsage(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config) (UsageResult, error) {
	return fetchAccountUsage(ctx, client, account, cfg, true)
}

// FetchAccountCredits 只打套餐额度接口，跳过 notify。换号选最大时用，避免多一次上游往返。
func FetchAccountCredits(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config) (UsageResult, error) {
	return fetchAccountUsage(ctx, client, account, cfg, false)
}

func fetchAccountUsage(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config, includeNotify bool) (UsageResult, error) {
	site := strutil.First(account.Site, cfg.Site, "domestic")
	billingBase := BillingBaseURL(site)

	bearer := strings.TrimSpace(account.BearerToken)
	if bearer == "" {
		bearer = strings.TrimSpace(account.APIKey)
	}
	if bearer == "" {
		return UsageResult{}, fmt.Errorf("CodeBuddy account has no credentials: %s", account.ID)
	}

	// 企业成员调用个人积分端点会得到 HTTP 200 + 空 Accounts（或 10001），
	// 必须走企业用量端点；企业号也没有消费者用量通知。
	if IsEnterpriseAccount(account) {
		return fetchEnterpriseAccountUsage(ctx, client, account, cfg, site, bearer)
	}

	billingHeaders := http.Header{}
	billingHeaders.Set("Accept", "application/json")
	billingHeaders.Set("Content-Type", "application/json")
	billingHeaders.Set("Authorization", "Bearer "+bearer)
	billingHeaders.Set("X-Requested-With", "XMLHttpRequest")
	if ent := normalizeEnterpriseID(account.EnterpriseID); ent != "" {
		billingHeaders.Set("X-Enterprise-Id", ent)
	}

	resourceEndpoint := strings.TrimRight(billingBase, "/") + "/billing/meter/get-user-resource"
	resourceBody := map[string]any{
		"PageNumber":      1,
		"PageSize":        200,
		"ProductCode":     "p_tcaca",
		"Status":          []int{0, 3},
		"OnlyValidPeriod": true,
	}
	resourcePayload, err := postJSON(ctx, client.For(account.Proxy), resourceEndpoint, billingHeaders, resourceBody)
	if err != nil {
		return UsageResult{}, fmt.Errorf("CodeBuddy credits query failed: %w", err)
	}
	if code, ok := asNumber(resourcePayload["code"]); ok && code != 0 {
		return UsageResult{}, fmt.Errorf("CodeBuddy credits query failed (code %d)", int(code))
	}

	accountsRaw := digSlice(resourcePayload, "data", "Response", "Data", "Accounts")
	if accountsRaw == nil {
		accountsRaw = digSlice(resourcePayload, "data", "Accounts")
	}
	if accountsRaw == nil {
		accountsRaw = digSlice(resourcePayload, "Accounts")
	}
	// 上游 200 但缺资源字段/列表为空时，绝不能把余额当成 0：那会被当作
	// 「额度耗尽」写回账号池并冷却 5 小时，导致整池被封锁。
	if accountsRaw == nil {
		return UsageResult{}, fmt.Errorf("CodeBuddy credits query failed: response missing resource accounts")
	}
	if len(accountsRaw) == 0 {
		return UsageResult{}, fmt.Errorf("CodeBuddy credits query failed: response has no resource accounts")
	}
	credits := summarizeResourceAccounts(accountsRaw)
	if !credits.Unlimited && len(credits.Packages) == 0 && credits.Remaining == nil && credits.Total == nil && credits.Used == nil {
		return UsageResult{}, fmt.Errorf("CodeBuddy credits query failed: response has no usable resource packages")
	}
	if !credits.Unlimited && credits.Remaining == nil && credits.Total == nil && credits.Used == nil {
		return UsageResult{}, fmt.Errorf("CodeBuddy credits query failed: response missing resource balance fields")
	}

	var notify *Notify
	if includeNotify && client != nil {
		protocolBase := provider.ResolveProtocolDirectBaseURL(provider.ChatOptions{
			Site:                site,
			Product:             config.NormalizeProduct(cfg.Product),
			InternetEnvironment: strutil.First(account.InternetEnvironment, cfg.InternetEnvironment),
			BaseURL:             strutil.First(account.BaseURL, cfg.BaseURL),
			APIEndpoint:         provider.AlignAPIEndpoint(config.NormalizeProduct(cfg.Product), strutil.First(account.APIEndpoint, cfg.APIEndpoint)),
		})
		notifyEndpoint := strings.TrimRight(protocolBase, "/") + "/v2/billing/meter/get-dosage-notify"
		notifyHeaders, _ := client.BuildProtocolDirectHeaders(provider.ChatOptions{
			Site:                site,
			Product:             config.NormalizeProduct(cfg.Product),
			InternetEnvironment: strutil.First(account.InternetEnvironment, cfg.InternetEnvironment),
			BaseURL:             strutil.First(account.BaseURL, cfg.BaseURL),
			APIEndpoint:         provider.AlignAPIEndpoint(config.NormalizeProduct(cfg.Product), strutil.First(account.APIEndpoint, cfg.APIEndpoint)),
			BearerToken:         bearer,
			UserID:              strutil.First(accounts.AccountHeaderUserID(account), "anonymous"),
			EnterpriseID:        account.EnterpriseID,
			TenantID:            account.TenantID,
			DepartmentFullName:  account.DepartmentFullName,
			Domain:              account.Domain,
		})
		if notifyPayload, notifyErr := postJSON(ctx, client.For(account.Proxy), notifyEndpoint, notifyHeaders, map[string]any{}); notifyErr == nil {
			if code, ok := asNumber(notifyPayload["code"]); !ok || code == 0 {
				data, _ := notifyPayload["data"].(map[string]any)
				if data == nil {
					data = notifyPayload
				}
				n := mapDosageNotify(data)
				notify = &n
			}
		}
	}

	remainingLabel := "-"
	totalLabel := "-"
	if credits.Unlimited {
		remainingLabel = "不限量"
		totalLabel = "不限量"
	} else {
		if credits.Remaining != nil {
			remainingLabel = formatNumber(*credits.Remaining)
		}
		if credits.Total != nil {
			totalLabel = formatNumber(*credits.Total)
		}
	}
	primary := Package{}
	if len(credits.Packages) > 0 {
		primary = credits.Packages[0]
	}
	credits.Label = remainingLabel + " / " + totalLabel
	if credits.Unlimited {
		credits.Display = "剩余 不限量 Credits"
	} else {
		credits.Display = "剩余 " + remainingLabel + " / " + totalLabel + " Credits"
	}
	credits.PackageName = primary.PackageName
	credits.CycleStartTime = primary.CycleStartTime
	credits.CycleEndTime = primary.CycleEndTime

	raw := map[string]any{}
	if data, ok := resourcePayload["data"]; ok {
		raw["resource"] = data
	} else {
		raw["resource"] = resourcePayload
	}
	if notify != nil {
		raw["notify"] = notify
	}

	return UsageResult{
		OK:               true,
		Provider:         "codebuddy",
		AccountID:        account.ID,
		Site:             config.NormalizeSite(site),
		Endpoint:         resourceEndpoint,
		OfficialUsageURL: OfficialUsageURL(site),
		Note:             "剩余 Credits 来自官网套餐接口 /billing/meter/get-user-resource。",
		Credits:          credits,
		Notify:           notify,
		Raw:              raw,
	}, nil
}

const enterpriseUsageBarePath = "/billing/meter/get-enterprise-user-usage"

// fetchEnterpriseAccountUsage 调用企业成员积分接口。不同部署对 /v2 前缀的
// 支持不一致：先试 /v2，仅 404/405 回退无前缀；401/403/429/5xx/网络错误不跨路径
// 重试，避免重复请求或把鉴权失败当成路径问题。企业号不调用 get-dosage-notify。
func fetchEnterpriseAccountUsage(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config, site, bearer string) (UsageResult, error) {
	enterpriseID := enterpriseAccountID(account)
	if enterpriseID == "" {
		return UsageResult{}, fmt.Errorf("CodeBuddy enterprise credits query failed: missing enterprise id")
	}
	tenantID := normalizeEnterpriseID(account.TenantID)
	if tenantID == "" {
		tenantID = enterpriseID
	}

	headers := http.Header{}
	headers.Set("Accept", "application/json")
	headers.Set("Content-Type", "application/json")
	headers.Set("Authorization", "Bearer "+bearer)
	headers.Set("X-Requested-With", "XMLHttpRequest")
	headers.Set("X-Enterprise-Id", enterpriseID)
	headers.Set("X-Tenant-Id", tenantID)
	if uid := enterpriseAccountUID(account); uid != "" {
		headers.Set("X-User-Id", uid)
	}
	if dept := strings.TrimSpace(account.DepartmentFullName); dept != "" {
		headers.Set("X-Department-Info", dept)
	}

	base := strings.TrimRight(BillingBaseURL(site), "/")
	paths := []string{"/v2" + enterpriseUsageBarePath, enterpriseUsageBarePath}
	var payload map[string]any
	endpoint := ""
	var lastErr error
	for i, path := range paths {
		candidate := base + path
		status, body, err := postJSONStatus(ctx, client.For(account.Proxy), candidate, headers, map[string]any{})
		if err != nil && status == 0 {
			return UsageResult{}, fmt.Errorf("CodeBuddy enterprise credits query failed: %w", err)
		}
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			lastErr = err
			if lastErr == nil {
				lastErr = fmt.Errorf("HTTP %d", status)
			}
			if i < len(paths)-1 {
				continue
			}
			return UsageResult{}, fmt.Errorf("CodeBuddy enterprise credits query failed: %w", lastErr)
		}
		if status < 200 || status >= 300 {
			if err == nil {
				err = fmt.Errorf("HTTP %d", status)
			}
			return UsageResult{}, fmt.Errorf("CodeBuddy enterprise credits query failed: %w", err)
		}
		payload = body
		endpoint = candidate
		break
	}
	if payload == nil {
		if lastErr == nil {
			lastErr = fmt.Errorf("enterprise usage endpoint unavailable")
		}
		return UsageResult{}, fmt.Errorf("CodeBuddy enterprise credits query failed: %w", lastErr)
	}

	credits, data, err := parseEnterpriseUsagePayload(payload)
	if err != nil {
		return UsageResult{}, err
	}

	primary := credits.Packages[0]
	credits.PackageName = primary.PackageName
	credits.CycleStartTime = primary.CycleStartTime
	credits.CycleEndTime = primary.CycleEndTime
	remainingLabel := formatNumber(*credits.Remaining)
	totalLabel := formatNumber(*credits.Total)
	if credits.Unlimited {
		remainingLabel = "不限量"
		totalLabel = "不限量"
	}
	credits.Label = remainingLabel + " / " + totalLabel
	if credits.Unlimited {
		credits.Display = "剩余 不限量 Credits"
	} else {
		credits.Display = "剩余 " + remainingLabel + " / " + totalLabel + " Credits"
	}

	raw := map[string]any{"enterprise": data}
	return UsageResult{
		OK:               true,
		Enterprise:       true,
		Provider:         "codebuddy",
		AccountID:        account.ID,
		Site:             config.NormalizeSite(site),
		Endpoint:         endpoint,
		OfficialUsageURL: OfficialUsageURL(site),
		Note:             "企业积分来自官网企业用量接口 /billing/meter/get-enterprise-user-usage。",
		Credits:          credits,
		Notify:           nil,
		Raw:              raw,
	}, nil
}

func parseEnterpriseUsagePayload(payload map[string]any) (Credits, map[string]any, error) {
	candidates := enterpriseUsageMaps(payload)
	for _, item := range candidates {
		if code, ok := asNumber(item["code"]); ok && code != 0 {
			return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed (code %d)", int(code))
		}
	}

	sawUsed, sawLimit, invalidUsed, invalidLimit := false, false, false, false
	for _, data := range candidates {
		used, okUsed := enterpriseNumberField(data, "credit", "used_num", "usedNum")
		limit, okLimit := enterpriseNumberField(data, "limitNum", "limit_num", "limit")
		if okUsed {
			sawUsed = true
		} else if enterpriseHasField(data, "credit", "used_num", "usedNum") {
			invalidUsed = true
		}
		if okLimit {
			sawLimit = true
		} else if enterpriseHasField(data, "limitNum", "limit_num", "limit") {
			invalidLimit = true
		}
		if !okUsed || !okLimit {
			continue
		}
		if used < 0 {
			return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: invalid credit/used_num")
		}
		if limit < 0 && limit != -1 {
			return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: invalid limitNum/limit_num")
		}
		unlimited := limit == -1
		remaining := math.Max(0, limit-used)
		var percent *int
		if !unlimited && limit > 0 {
			pct := int(math.Min(100, math.Round((used/limit)*100)))
			percent = &pct
		}
		cycleStart := enterpriseTimeString(firstAny(data, "cycleStartTime", "cycle_start_time"))
		cycleEnd := enterpriseTimeString(firstAny(data,
			"cycleEndTime", "cycle_end_time", "cycleResetTime", "cycle_reset_time"))
		pkg := Package{
			PackageCode:    "enterprise",
			PackageName:    "企业积分",
			CapacityType:   1,
			Status:         "active",
			Unit:           "credits",
			Remaining:      floatPtr(remaining),
			Total:          floatPtr(limit),
			Used:           floatPtr(used),
			CycleStartTime: cycleStart,
			CycleEndTime:   cycleEnd,
			ExpiresAt:      ParseBillingTimeMillis(cycleEnd),
		}
		return Credits{
			Remaining: floatPtr(remaining),
			Total:     floatPtr(limit),
			Used:      floatPtr(used),
			Percent:   percent,
			Unlimited: unlimited,
			Unit:      "credits",
			Packages:  []Package{pkg},
		}, data, nil
	}
	if sawUsed && !sawLimit {
		if invalidLimit {
			return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: invalid limitNum/limit_num")
		}
		return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: response missing limitNum/limit_num")
	}
	if sawLimit && !sawUsed {
		if invalidUsed {
			return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: invalid credit/used_num")
		}
		return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: response missing credit/used_num")
	}
	if invalidUsed || invalidLimit {
		return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: invalid enterprise usage fields")
	}
	return Credits{}, nil, fmt.Errorf("CodeBuddy enterprise credits query failed: response missing enterprise usage fields")
}

// enterpriseUsageMaps 返回响应中可能承载用量字段的对象：根、data/信封、
// 以及 data.Data 之类的双层/多层包裹（最多 4 层）。
func enterpriseUsageMaps(payload map[string]any) []map[string]any {
	out := make([]map[string]any, 0, 4)
	var walk func(map[string]any, int)
	walk = func(m map[string]any, depth int) {
		if m == nil || depth > 4 {
			return
		}
		out = append(out, m)
		for _, key := range []string{"data", "Data", "Response", "Result", "result", "response", "body", "Body"} {
			if child, ok := m[key].(map[string]any); ok {
				walk(child, depth+1)
			}
		}
	}
	walk(payload, 0)
	return out
}

func enterpriseNumberField(data map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		value, ok := data[key]
		if !ok || value == nil {
			continue
		}
		num, ok := asNumber(value)
		if !ok || math.IsNaN(num) || math.IsInf(num, 0) {
			return 0, false
		}
		return num, true
	}
	return 0, false
}

func enterpriseHasField(data map[string]any, keys ...string) bool {
	for _, key := range keys {
		if value, ok := data[key]; ok && value != nil {
			return true
		}
	}
	return false
}

func enterpriseTimeString(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return strings.TrimSpace(v.String())
	case float64:
		return formatNumber(v)
	case float32:
		return formatNumber(float64(v))
	case int:
		return fmt.Sprintf("%d", v)
	case int64:
		return fmt.Sprintf("%d", v)
	default:
		return ""
	}
}

func summarizeResourceAccounts(items []any) Credits {
	packages := make([]Package, 0, len(items))
	var remaining, total, used float64
	hasUnlimited := false
	hasMeasure := false
	hasNonCredit := false

	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		if !isCreditResource(item) {
			hasNonCredit = true
			continue
		}
		capacityType := int(asNumberOr(item["CapacityType"], item["capacityType"], 0))
		var left, size, usedAmount *float64
		slicePeriodEnd := ""
		if capacityType == 4 {
			if details, ok := item["SlicePeriodUsageDetails"].([]any); ok && len(details) > 0 {
				if slice, ok := details[0].(map[string]any); ok {
					left = toFinitePtr(firstAny(slice, "SlicePeriodCapacityRemainPrecise", "SlicePeriodCapacityRemain"))
					size = toFinitePtr(firstAny(slice, "SlicePeriodCapacitySizePrecise", "SlicePeriodCapacitySize"))
					usedAmount = toFinitePtr(firstAny(slice, "SlicePeriodCapacityUsedPrecise", "SlicePeriodCapacityUsed"))
					slicePeriodEnd = strings.TrimSpace(fmt.Sprint(firstAny(
						slice,
						"SlicePeriodEndTime", "slicePeriodEndTime",
						"PeriodEndTime", "periodEndTime",
						"EndTime", "endTime",
					)))
					if slicePeriodEnd == "<nil>" {
						slicePeriodEnd = ""
					}
				}
			}
		}
		if left == nil && size == nil && usedAmount == nil {
			left = toFinitePtr(firstAny(item, "CycleCapacityRemainPrecise", "CycleCapacityRemain", "CapacityRemainPrecise", "CapacityRemain"))
			size = toFinitePtr(firstAny(item, "CycleCapacitySizePrecise", "CycleCapacitySize", "CapacitySizePrecise", "CapacitySize"))
			usedAmount = toFinitePtr(firstAny(item, "CycleCapacityUsedPrecise", "CycleCapacityUsed", "CapacityUsedPrecise", "CapacityUsed"))
		}
		if (size != nil && *size == -1) || (left != nil && *left == -1) {
			hasUnlimited = true
		}
		if left != nil && *left >= 0 {
			hasMeasure = true
			remaining += *left
		}
		if size != nil && *size >= 0 {
			hasMeasure = true
			total += *size
		}
		if usedAmount != nil && *usedAmount >= 0 {
			hasMeasure = true
			used += *usedAmount
		} else if left != nil && size != nil && *size >= 0 && *left >= 0 {
			hasMeasure = true
			used += math.Max(0, *size-*left)
		}
		packages = append(packages, Package{
			PackageCode:        strings.TrimSpace(fmt.Sprint(firstAny(item, "PackageCode", "packageCode"))),
			PackageName:        strings.TrimSpace(fmt.Sprint(firstAny(item, "PackageName", "packageName"))),
			ResourceID:         strings.TrimSpace(fmt.Sprint(firstAny(item, "ResourceId", "resourceId"))),
			Status:             firstAny(item, "Status", "status"),
			CapacityType:       capacityType,
			Unit:               resourceUnit(item),
			Remaining:          left,
			Total:              size,
			Used:               usedAmount,
			CycleStartTime:     strings.TrimSpace(fmt.Sprint(firstAny(item, "CycleStartTime", "cycleStartTime"))),
			CycleEndTime:       strings.TrimSpace(fmt.Sprint(firstAny(item, "CycleEndTime", "cycleEndTime"))),
			ExpiresAt:          ParseBillingTimeMillis(strings.TrimSpace(fmt.Sprint(firstAny(item, "CycleEndTime", "cycleEndTime")))),
			SlicePeriodEndTime: slicePeriodEnd,
		})
	}

	if used <= 0 && total > 0 && remaining >= 0 {
		used = math.Max(0, total-remaining)
	}
	out := Credits{
		Unlimited: hasUnlimited,
		Unit:      "credits",
		Packages:  packages,
	}
	// 没有任何有效余额字段时保持未知（nil），不能伪造 0 余额；
	// 但若上游明确返回了非 credits 资源包（如仅 point 资源点包）且无 credits 套餐，
	// 说明该账号有效对话积分为 0。
	if !hasUnlimited && (hasMeasure || (hasNonCredit && len(packages) == 0)) {
		out.Remaining = floatPtr(remaining)
		out.Total = floatPtr(total)
		out.Used = floatPtr(used)
		if total > 0 {
			pct := int(math.Min(100, math.Round((used/total)*100)))
			out.Percent = &pct
		}
	}
	return out
}

// resourceUnit 返回套餐的计费单位。旧响应可能没有 CapacityUnit/OriginUnit，
// 此时按 credits 兼容；空字符串不能遮蔽下一个候选字段。
func resourceUnit(item map[string]any) string {
	for _, key := range []string{"CapacityUnit", "capacityUnit", "OriginUnit", "originUnit"} {
		value, ok := item[key]
		if !ok || value == nil {
			continue
		}
		unit := strings.TrimSpace(fmt.Sprint(value))
		if unit == "" || unit == "<nil>" {
			continue
		}
		return strings.ToLower(unit)
	}
	return "credits"
}

// isCreditResource 只把积分套餐计入 Credits 余额。资源点包
// （CapacityUnit=point）属于云服务资源，不参与对话积分汇总。
func isCreditResource(item map[string]any) bool {
	return resourceUnit(item) == "credits"
}

func mapDosageNotify(data map[string]any) Notify {
	code := int(asNumberOr(data["dosageNotifyCode"], data["code"], 0))
	preset := map[int]Notify{
		0: {Level: "ok", Label: "用量正常", Hint: "当前未触发用量告警"},
		1: {Level: "warn", Label: "用量提醒", Hint: "接近额度，建议关注官网套餐与用量"},
		2: {Level: "bad", Label: "用量不足", Hint: "额度可能不足，请到官网查看套餐与用量"},
		3: {Level: "bad", Label: "用量耗尽", Hint: "额度可能已耗尽，请到官网充值或升级"},
	}
	mapped, ok := preset[code]
	if !ok {
		mapped = Notify{
			Level: "warn",
			Label: fmt.Sprintf("通知码 %d", code),
			Hint:  strutil.First(fmt.Sprint(data["dosageNotifyZh"]), fmt.Sprint(data["dosageNotifyEn"]), "已收到用量通知"),
		}
		if code == 0 {
			mapped.Level = "ok"
		}
	}
	mapped.DosageNotifyCode = code
	mapped.DosageNotifyZh = strings.TrimSpace(fmt.Sprint(data["dosageNotifyZh"]))
	mapped.DosageNotifyEn = strings.TrimSpace(fmt.Sprint(data["dosageNotifyEn"]))
	mapped.SkipURL = strings.TrimSpace(fmt.Sprint(data["skipUrl"]))
	return mapped
}

func postJSON(ctx context.Context, httpClient *http.Client, endpoint string, headers http.Header, body any) (map[string]any, error) {
	_, payload, err := postJSONStatus(ctx, httpClient, endpoint, headers, body)
	return payload, err
}

func postJSONStatus(ctx context.Context, httpClient *http.Client, endpoint string, headers http.Header, body any) (int, map[string]any, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	var payload map[string]any
	if len(text) > 0 {
		if err := json.Unmarshal(text, &payload); err != nil {
			payload = map[string]any{"raw": string(text)}
		}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return res.StatusCode, payload, fmt.Errorf("upstream HTTP %d", res.StatusCode)
	}
	return res.StatusCode, payload, nil
}

func digSlice(root map[string]any, keys ...string) []any {
	var cur any = root
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[key]
	}
	out, _ := cur.([]any)
	return out
}

func firstAny(m map[string]any, keys ...string) any {
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			return v
		}
	}
	return nil
}

func toFinitePtr(value any) *float64 {
	if value == nil {
		return nil
	}
	switch v := value.(type) {
	case string:
		if strings.TrimSpace(v) == "" || v == "-" {
			return nil
		}
	}
	num, ok := asNumber(value)
	if !ok || math.IsNaN(num) || math.IsInf(num, 0) {
		return nil
	}
	return &num
}

func asNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case string:
		var f float64
		_, err := fmt.Sscanf(strings.TrimSpace(v), "%f", &f)
		return f, err == nil
	default:
		return 0, false
	}
}

func asNumberOr(values ...any) float64 {
	for _, value := range values[:len(values)-1] {
		if n, ok := asNumber(value); ok {
			return n
		}
	}
	if n, ok := asNumber(values[len(values)-1]); ok {
		return n
	}
	return 0
}

func floatPtr(v float64) *float64 { return new(v) }

func formatNumber(v float64) string {
	if math.Mod(v, 1) == 0 {
		return fmt.Sprintf("%.0f", v)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", v), "0"), ".")
}
