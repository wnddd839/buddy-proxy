package models

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/modelprice"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

const upstreamConfigPath = "/v3/config"
const consoleModelsPath = "/console/enterprises/personal/models"

// WorkBuddy 桌面端身份（用于 /v3/config 目录请求）。
// 该端点按客户端身份下发不同目录：CLI 身份可能没有 K3.2/推广信息，
// 桌面身份才给出完整模型列表与真实 credits（国际站限免模型为 x0.00）。
const (
	workbuddyDesktopVersion    = "5.13.4"
	workbuddyDesktopCLIVersion = "2.185.0"
)

var fallbackPaths = []string{
	"/v2/models",
	"/v2/plugin/models",
	"/v1/models",
	"/api/v1/models",
}

type Model struct {
	ID                string         `json:"id"`
	ModelID           string         `json:"modelId"`
	UpstreamID        string         `json:"upstreamId"`
	Name              string         `json:"name"`
	DisplayName       string         `json:"displayName"`
	Object            string         `json:"object"`
	OwnedBy           string         `json:"owned_by"`
	SupportsTools     bool           `json:"supportsTools"`
	SupportsImages    bool           `json:"supportsImages"`
	Tags              []string       `json:"tags,omitempty"`
	SupportsReasoning bool           `json:"supportsReasoning"`
	OnlyReasoning     bool           `json:"onlyReasoning,omitempty"`
	Reasoning         map[string]any `json:"reasoning,omitempty"`
	Credits           string         `json:"credits,omitempty"`
	CreditMultiplier  *float64       `json:"creditMultiplier,omitempty"`
	Free              *bool          `json:"free,omitempty"`
	Description       string         `json:"description,omitempty"`
	MaxInputTokens    int            `json:"maxInputTokens,omitzero"`
	MaxOutputTokens   int            `json:"maxOutputTokens,omitzero"`
	MaxAllowedSize    int            `json:"maxAllowedSize,omitzero"`
	Verified          bool           `json:"verified"`
	Source            string         `json:"source"`
}

// ContextLength 优先用上游 maxInputTokens，缺省回落到 maxAllowedSize。
func (m Model) ContextLength() int {
	return strutil.FirstPositiveInt(m.MaxInputTokens, m.MaxAllowedSize)
}

type ListResult struct {
	OK               bool    `json:"ok"`
	Site             string  `json:"site"`
	Models           []Model `json:"models"`
	ModelsSource     string  `json:"modelsSource"`
	UpstreamEndpoint string  `json:"upstreamEndpoint,omitempty"`
	Message          string  `json:"message,omitempty"`
}

type ListOptions struct {
	Proxy               string
	Site                string
	Product             string
	BaseURL             string
	InternetEnvironment string
	BearerToken         string
	UserID              string
	EnterpriseID        string
	TenantID            string
	DepartmentFullName  string
	Domain              string
	APIEndpoint         string
	// Fresh 忽略 console 失败负缓存，用于管理台「重新拉取」。
	Fresh               bool
	ChatCompletionsPath string
}

func PublicModelID(upstreamID string) string {
	cleaned := strings.TrimSpace(upstreamID)
	lower := strings.ToLower(cleaned)
	if cleaned == "" || lower == "default" || lower == "codebuddy" || lower == "codebuddy/" || lower == "codebuddy:" {
		return "auto"
	}
	// 前缀为 ASCII，len(prefix) 与原大小写输入对齐。
	for _, prefix := range []string{"codebuddy/", "codebuddy:"} {
		if _, ok := strings.CutPrefix(lower, prefix); ok {
			rest := strings.TrimSpace(cleaned[len(prefix):])
			if rest == "" || strings.EqualFold(rest, "default") {
				return "auto"
			}
			return rest
		}
	}
	return cleaned
}

func ToAdminModels(rows []map[string]any, source string) []Model {
	out := make([]Model, 0, len(rows))
	allVerified := source == "upstream" || source == "v3_config" || source == "console" || source == "probe"
	for _, row := range rows {
		upstreamID := strutil.First(fmt.Sprint(row["id"]), fmt.Sprint(row["modelId"]))
		if upstreamID == "" || upstreamID == "<nil>" {
			continue
		}
		name := strutil.First(fmt.Sprint(row["name"]), fmt.Sprint(row["displayName"]), upstreamID)
		credits := strings.TrimSpace(fmt.Sprint(row["credits"]))
		if credits == "<nil>" {
			credits = ""
		}
		model := Model{
			ID:                PublicModelID(upstreamID),
			ModelID:           upstreamID,
			UpstreamID:        upstreamID,
			Name:              name,
			DisplayName:       name,
			Object:            "model",
			OwnedBy:           "codebuddy",
			SupportsTools:     truthy(row["supportsTools"]) || truthy(row["supportsToolCall"]),
			SupportsImages:    truthy(row["supportsImages"]) || truthy(row["supportsImage"]),
			Tags:              stringTags(row["tags"]),
			SupportsReasoning: truthy(row["supportsReasoning"]),
			OnlyReasoning:     truthy(row["onlyReasoning"]),
			Credits:           credits,
			Description:       strutil.First(fmt.Sprint(row["description"]), fmt.Sprint(row["descriptionZh"]), fmt.Sprint(row["descriptionEn"])),
			MaxInputTokens:    strutil.PositiveInt(row["maxInputTokens"]),
			MaxOutputTokens:   strutil.PositiveInt(row["maxOutputTokens"]),
			MaxAllowedSize:    strutil.PositiveInt(row["maxAllowedSize"]),
			Verified:          allVerified || upstreamID == "auto",
			Source:            source,
		}
		if reasoning, ok := row["reasoning"].(map[string]any); ok && len(reasoning) > 0 {
			model.Reasoning = reasoning
		}
		if model.Description == "<nil>" {
			model.Description = ""
		}
		if credits != "" {
			if mult, free, ok := modelprice.Classify(credits); ok {
				model.CreditMultiplier = &mult
				model.Free = &free
			}
		}
		out = append(out, model)
	}
	return out
}

// canonicalListResult 把上游目录收敛成公开模型命名（零消耗 <base>-free，
// 其他正常 <base>，隐藏 -paid/-sg 等副本后缀），并保留真实 UpstreamID。
func canonicalListResult(res ListResult) ListResult {
	if len(res.Models) > 0 {
		res.Models = CanonicalizeModels(res.Models)
	}
	return res
}

func (c *Lister) List(ctx context.Context, client *provider.Client, opts ListOptions) ListResult {
	site := config.NormalizeSite(opts.Site)
	if strings.TrimSpace(opts.BearerToken) == "" {
		return ListResult{
			OK:           false,
			Site:         site,
			Models:       ToAdminModels([]map[string]any{{"id": "auto", "name": "Auto"}}, "fallback"),
			ModelsSource: "no_credentials",
			Message:      "Complete CodeBuddy OAuth login before listing models.",
		}
	}

	// All catalog sources and fallbacks share this account's bound transport.
	client = &provider.Client{HTTP: client.For(opts.Proxy), IDEVersion: client.IDEVersion, Log: client.Log}
	chatOpts := provider.ChatOptions{
		Proxy:               opts.Proxy,
		BearerToken:         opts.BearerToken,
		UserID:              opts.UserID,
		BaseURL:             opts.BaseURL,
		Site:                site,
		Product:             config.NormalizeProduct(opts.Product),
		InternetEnvironment: opts.InternetEnvironment,
		APIEndpoint:         opts.APIEndpoint,
		ChatCompletionsPath: opts.ChatCompletionsPath,
		Domain:              opts.Domain,
		EnterpriseID:        opts.EnterpriseID,
		TenantID:            opts.TenantID,
		DepartmentFullName:  opts.DepartmentFullName,
	}

	consoleResult, consoleErr := c.fetchConsole(ctx, client, chatOpts, opts.Fresh)
	if consoleErr == nil && len(consoleResult.Models) > 0 {
		msg := fmt.Sprintf("Loaded %d model(s) from %s.", len(consoleResult.Models), consoleModelsPath)
		if note := strings.TrimSpace(consoleResult.Note); note != "" {
			msg += " " + note
		}
		return canonicalListResult(ListResult{
			OK:               true,
			Site:             site,
			Models:           ToAdminModels(consoleResult.Models, "console"),
			ModelsSource:     "console",
			UpstreamEndpoint: consoleModelsPath,
			Message:          msg,
		})
	}

	if result, err := c.fetchV3(ctx, client, chatOpts); err == nil && len(result.Models) > 0 {
		msg := fmt.Sprintf("Loaded %d model(s) from %s.", len(result.Models), upstreamConfigPath)
		if consoleErr != nil {
			msg += " Console catalog unavailable: " + consoleErr.Error()
		}
		return canonicalListResult(ListResult{
			OK:               true,
			Site:             site,
			Models:           ToAdminModels(result.Models, "v3_config"),
			ModelsSource:     "v3_config",
			UpstreamEndpoint: upstreamConfigPath,
			Message:          msg,
		})
	}

	base := provider.ResolveProtocolDirectBaseURL(chatOpts)
	headers, _ := client.BuildProtocolDirectHeaders(chatOpts)
	headers.Set("Accept", "application/json")
	for _, path := range fallbackPaths {
		rows, err := c.fetchJSONModels(ctx, client.HTTP, base+path, headers)
		if err != nil || len(rows) == 0 {
			continue
		}
		return canonicalListResult(ListResult{
			OK:               true,
			Site:             site,
			Models:           ToAdminModels(rows, "upstream"),
			ModelsSource:     "upstream",
			UpstreamEndpoint: path,
		})
	}

	return canonicalListResult(ListResult{
		OK:           true,
		Site:         site,
		Models:       ToAdminModels([]map[string]any{{"id": "auto", "name": "Auto"}}, "site_catalog"),
		ModelsSource: "site_catalog",
		Message:      "CodeBuddy model config unavailable; showing auto only.",
	})
}

const consoleFailTTL = 10 * time.Minute

type Lister struct {
	mu       sync.Mutex
	badUntil map[string]time.Time
}

func NewLister() *Lister { return &Lister{badUntil: map[string]time.Time{}} }

// consoleCacheKey 把负缓存隔离到「目标 host + 账号/凭据/区域/出口」维度，
// 避免单个账号目录请求失败冻结同 host 上其它账号。
func consoleCacheKey(host string, opts provider.ChatOptions) string {
	h := sha256.New()
	for _, field := range []string{
		host,
		opts.BearerToken,
		opts.UserID,
		opts.EnterpriseID,
		opts.TenantID,
		opts.DepartmentFullName,
		opts.Domain,
		opts.BaseURL,
		opts.APIEndpoint,
		opts.ChatCompletionsPath,
		opts.Site,
		opts.Product,
		opts.InternetEnvironment,
		opts.Proxy,
	} {
		_, _ = h.Write([]byte(field))
		_, _ = h.Write([]byte{0})
	}
	return host + "\x00" + fmt.Sprintf("%x", h.Sum(nil))
}

func (c *Lister) consoleBlocked(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	until, ok := c.badUntil[key]
	return ok && time.Now().Before(until)
}

func (c *Lister) markConsoleBad(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.badUntil == nil {
		c.badUntil = map[string]time.Time{}
	}
	c.badUntil[key] = time.Now().Add(consoleFailTTL)
}

func (c *Lister) clearConsoleBad(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.badUntil, key)
}

// fetchHosts 并发拉取同一路径的多个 host，结果按 bases 顺序返回。
func (c *Lister) fetchHosts(ctx context.Context, httpClient *http.Client, bases []string, path string, headers http.Header) ([][]map[string]any, []error) {
	rows := make([][]map[string]any, len(bases))
	errs := make([]error, len(bases))
	var wg sync.WaitGroup
	for i, base := range bases {
		wg.Go(func() {
			rows[i], errs[i] = c.fetchJSONModels(ctx, httpClient, provider.NormalizeBaseURL(base)+path, headers)
		})
	}
	wg.Wait()
	return rows, errs
}

type fetchResult struct {
	Models []map[string]any
	Note   string
}

func v3ConfigCandidateBases(opts provider.ChatOptions) []string {
	primary := provider.ResolveProtocolDirectBaseURL(opts)
	if config.NormalizeProduct(opts.Product) == "workbuddy" || provider.RegionOf(opts) != "global" {
		return []string{primary}
	}
	// 国际站：www.codebuddy.ai/v3/config 有 Gemini/GPT 等，但不含 hy4；
	// copilot.tencent.com/v3/config 用同一 token 可读且含 hy4/glm 等，需合并。
	if strings.Contains(primary, "copilot.tencent.com") {
		return []string{primary}
	}
	return []string{primary, "https://copilot.tencent.com"}
}

func mergeModelsByID(batches ...[]map[string]any) []map[string]any {
	return mergeModelsByKey(modelRowID, batches...)
}

func mergeModelsByPublicID(batches ...[]map[string]any) []map[string]any {
	return mergeModelsByKey(func(row map[string]any) string {
		return PublicModelID(modelRowID(row))
	}, batches...)
}

// mergeSupplementByPublicID 只补缺：base 里已出现的 public id 一律保留 base 那一整行。
// 不能用 mergeModelsByPublicID：它按 catalogRowRank 让后一批覆盖前一批，
// CLI /v3/config 的 auto 行会顶掉 console 的 default 行，连带丢掉 console 独有的 credits。
func mergeSupplementByPublicID(base, supplement []map[string]any) []map[string]any {
	seen := make(map[string]struct{}, len(base))
	out := make([]map[string]any, 0, len(base)+len(supplement))
	for _, row := range base {
		if id := PublicModelID(modelRowID(row)); id != "" {
			seen[id] = struct{}{}
		}
		out = append(out, row)
	}
	for _, row := range supplement {
		id := PublicModelID(modelRowID(row))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, row)
	}
	return out
}

func mergeModelsByKey(keyFn func(map[string]any) string, batches ...[]map[string]any) []map[string]any {
	index := make(map[string]int)
	out := make([]map[string]any, 0)
	for _, rows := range batches {
		for _, row := range rows {
			id := keyFn(row)
			if id == "" {
				continue
			}
			if i, ok := index[id]; ok {
				if catalogRowRank(modelRowID(row)) < catalogRowRank(modelRowID(out[i])) {
					out[i] = row
				}
				continue
			}
			index[id] = len(out)
			out = append(out, row)
		}
	}
	return out
}

// catalogRowRank 越小越优先。auto 优于 default，避免对外 id 同为 auto 时留下 default 那一行的字段。
func catalogRowRank(id string) int {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "auto":
		return 0
	case "default":
		return 2
	default:
		return 1
	}
}

func modelRowID(row map[string]any) string {
	id := strings.TrimSpace(fmt.Sprint(row["id"]))
	if id == "" || id == "<nil>" {
		id = strings.TrimSpace(fmt.Sprint(row["modelId"]))
	}
	if id == "" || id == "<nil>" {
		return ""
	}
	return id
}

func (c *Lister) fetchV3(ctx context.Context, client *provider.Client, opts provider.ChatOptions) (fetchResult, error) {
	candidates := v3ConfigCandidateBases(opts)
	headers, _ := client.BuildProtocolDirectHeaders(opts)
	headers.Set("Accept", "application/json")
	rowsByHost, errs := c.fetchHosts(ctx, client.HTTP, candidates, upstreamConfigPath, headers)
	var (
		batches [][]map[string]any
		lastErr error
	)
	for i, rows := range rowsByHost {
		if errs[i] != nil {
			lastErr = errs[i]
			continue
		}
		if len(rows) == 0 {
			lastErr = fmt.Errorf("empty models")
			continue
		}
		batches = append(batches, rows)
	}
	merged := mergeModelsByID(batches...)
	if len(merged) == 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("v3 config unavailable")
		}
		return fetchResult{}, lastErr
	}
	if config.NormalizeProduct(opts.Product) == "workbuddy" {
		return fetchResult{Models: merged}, nil
	}
	ideRows := c.fetchIDECatalog(ctx, client, opts, candidates)
	return fetchResult{Models: enrichModelsWithIDEReasoning(merged, ideRows)}, nil
}

// fetchConsole 拉控制台对话目录（可打 /v2/chat/completions 的那一份，带 credits）。
// 国际站与 fetchV3 一样合并多个 host；成功后再用同一套 CLI 头拉 /v3/config 补缺
// （glm-5.0-turbo / minimax-m2.7 / hunyuan-image-alpha-edit 等只出现在 CLI 目录）。
// console 行元数据优先，v3 仅补新 id；v3 失败按最佳努力忽略。
// CodeBuddy 产品再套 IDE /v3/config 的 reasoning enrich。
// 单独把 IDE /v3/config 当目录会混进 codewise-*（请求即 11102）并漏掉 hy4-preview 等。
// 失败则 List 回落到 fetchV3，并在 Message 里带上控制台错误。
func (c *Lister) fetchConsole(ctx context.Context, client *provider.Client, opts provider.ChatOptions, fresh bool) (fetchResult, error) {
	candidates := v3ConfigCandidateBases(opts)
	cliOpts := withCLIIdentity(opts)
	headers, _ := client.BuildProtocolDirectHeaders(cliOpts)
	headers.Set("Accept", "application/json")

	var (
		batches  [][]map[string]any
		lastErr  error
		hostErrs []string
	)
	active := make([]string, 0, len(candidates))
	activeKeys := make([]string, 0, len(candidates))
	for _, base := range candidates {
		host := provider.NormalizeBaseURL(base)
		key := consoleCacheKey(host, opts)
		if !fresh && c.consoleBlocked(key) {
			hostErrs = append(hostErrs, host+": skipped (recent failure)")
			continue
		}
		active = append(active, base)
		activeKeys = append(activeKeys, key)
	}
	rowsByHost, errs := c.fetchHosts(ctx, client.HTTP, active, consoleModelsPath, headers)
	for i, base := range active {
		host := provider.NormalizeBaseURL(base)
		key := activeKeys[i]
		if errs[i] != nil {
			// 调用方主动取消/超时不代表 host 故障，不能据此冻结负缓存。
			if ctx.Err() == nil {
				c.markConsoleBad(key)
			}
			lastErr = errs[i]
			hostErrs = append(hostErrs, host+": "+errs[i].Error())
			continue
		}
		if len(rowsByHost[i]) == 0 {
			lastErr = fmt.Errorf("empty models")
			hostErrs = append(hostErrs, host+": empty models")
			continue
		}
		c.clearConsoleBad(key)
		batches = append(batches, rowsByHost[i])
	}
	merged := mergeModelsByPublicID(batches...)
	if len(merged) == 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("console catalog unavailable")
		}
		return fetchResult{}, lastErr
	}
	cliV3 := c.fetchCLIV3Supplement(ctx, client, cliOpts, candidates)
	if len(cliV3) > 0 {
		merged = mergeSupplementByPublicID(merged, cliV3)
	}
	// 国际站：桌面身份 /v3/config 的 credits 才是推广后的真实倍率（如限免 x0.00）。
	// console/CLI 行只做补充，不能覆盖桌面行；失败按最佳努力忽略。
	if config.NormalizeSite(opts.Site) == "global" {
		if desktopRows := c.fetchDesktopV3(ctx, client, opts); len(desktopRows) > 0 {
			merged = mergeDesktopOverlay(merged, desktopRows)
		}
	}
	for _, row := range merged {
		ensureCanDisableThinking(row)
	}
	note := ""
	if len(hostErrs) > 0 {
		note = "Partial console host errors: " + strings.Join(hostErrs, "; ")
	}
	if config.NormalizeProduct(opts.Product) == "workbuddy" {
		return fetchResult{Models: merged, Note: note}, nil
	}
	ideRows := c.fetchIDECatalog(ctx, client, opts, candidates)
	return fetchResult{Models: enrichModelsWithIDEReasoning(merged, ideRows), Note: note}, nil
}

// withCLIIdentity 复制 ChatOptions 并换成 CLI 头，避免改到调用方 map。
func withCLIIdentity(opts provider.ChatOptions) provider.ChatOptions {
	out := opts
	if opts.ExtraHeaders == nil {
		out.ExtraHeaders = map[string]string{}
	} else {
		out.ExtraHeaders = maps.Clone(opts.ExtraHeaders)
	}
	if opts.TrustedExtraHeaders == nil {
		out.TrustedExtraHeaders = map[string]string{}
	} else {
		out.TrustedExtraHeaders = maps.Clone(opts.TrustedExtraHeaders)
	}
	out.ExtraHeaders["X-IDE-Type"] = "CLI"
	out.ExtraHeaders["X-IDE-Name"] = "CLI"
	out.ExtraHeaders["X-IDE-Version"] = config.DefaultIDEVersion
	out.ExtraHeaders["User-Agent"] = fmt.Sprintf("CLI/%s CodeBuddy/%s", config.DefaultIDEVersion, config.DefaultIDEVersion)
	delete(out.ExtraHeaders, "X-Product-Version")
	delete(out.ExtraHeaders, "X-Env-ID")
	out.TrustedExtraHeaders["X-IDE-Type"] = "CLI"
	out.TrustedExtraHeaders["X-IDE-Name"] = "CLI"
	out.TrustedExtraHeaders["X-IDE-Version"] = config.DefaultIDEVersion
	out.TrustedExtraHeaders["User-Agent"] = fmt.Sprintf("CLI/%s CodeBuddy/%s", config.DefaultIDEVersion, config.DefaultIDEVersion)
	delete(out.TrustedExtraHeaders, "X-Product-Version")
	delete(out.TrustedExtraHeaders, "X-Env-ID")
	return out
}

// withDesktopIdentity 复制 ChatOptions 并换成 WorkBuddy 桌面客户端身份。
// /v3/config 按 UA/客户端形态下发不同模型表与 credits：桌面身份才带限免档。
func withDesktopIdentity(opts provider.ChatOptions) provider.ChatOptions {
	out := opts
	if opts.ExtraHeaders == nil {
		out.ExtraHeaders = map[string]string{}
	} else {
		out.ExtraHeaders = maps.Clone(opts.ExtraHeaders)
	}
	if opts.TrustedExtraHeaders == nil {
		out.TrustedExtraHeaders = map[string]string{}
	} else {
		out.TrustedExtraHeaders = maps.Clone(opts.TrustedExtraHeaders)
	}
	brand := "WorkBuddy"
	if config.NormalizeSite(opts.Site) == "global" {
		brand = "workbuddy-ai"
	}
	out.ExtraHeaders["X-IDE-Type"] = "WorkBuddy"
	out.ExtraHeaders["X-IDE-Name"] = "WorkBuddy"
	out.ExtraHeaders["X-IDE-Version"] = workbuddyDesktopVersion
	out.ExtraHeaders["X-Product-Version"] = workbuddyDesktopVersion
	out.ExtraHeaders["X-Env-ID"] = "production"
	out.ExtraHeaders["User-Agent"] = fmt.Sprintf("WorkBuddy/%s %s/%s CLI/%s",
		workbuddyDesktopVersion, brand, workbuddyDesktopVersion, workbuddyDesktopCLIVersion)
	out.TrustedExtraHeaders["X-IDE-Type"] = "WorkBuddy"
	out.TrustedExtraHeaders["X-IDE-Name"] = "WorkBuddy"
	out.TrustedExtraHeaders["X-IDE-Version"] = workbuddyDesktopVersion
	out.TrustedExtraHeaders["X-Product-Version"] = workbuddyDesktopVersion
	out.TrustedExtraHeaders["X-Env-ID"] = "production"
	out.TrustedExtraHeaders["User-Agent"] = out.ExtraHeaders["User-Agent"]
	return out
}

// fetchDesktopV3 用桌面身份只读主站 /v3/config，返回完整的模型行（含 credits）。
// 仅使用当前区域主站，不混入另一站点的目录。
func (c *Lister) fetchDesktopV3(ctx context.Context, client *provider.Client, opts provider.ChatOptions) []map[string]any {
	base := strings.TrimSpace(provider.ResolveProtocolDirectBaseURL(opts))
	if base == "" {
		return nil
	}
	headers, _ := client.BuildProtocolDirectHeaders(withDesktopIdentity(opts))
	headers.Set("Accept", "application/json")
	raw, err := c.fetchRawJSONBody(ctx, client.HTTP, provider.NormalizeBaseURL(base)+upstreamConfigPath, headers)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	rows := provider.NormalizeModels(payload)
	if len(rows) == 0 {
		return nil
	}
	return applyDesktopDimensions(rows, decodeDesktopDimensions(raw), time.Now())
}

// mergeDesktopOverlay 用桌面目录覆盖同 ID 的 console/CLI 行（credits/reasoning 等以桌面为准），
// 同时保留 console/CLI 独有的模型，并追加桌面目录新增的模型。
func mergeDesktopOverlay(base, desktop []map[string]any) []map[string]any {
	desktopByID := make(map[string]map[string]any, len(desktop))
	for _, row := range desktop {
		if id := PublicModelID(modelRowID(row)); id != "" {
			desktopByID[id] = row
		}
	}
	seen := make(map[string]struct{}, len(base)+len(desktop))
	out := make([]map[string]any, 0, len(base)+len(desktop))
	for _, row := range base {
		id := PublicModelID(modelRowID(row))
		if id == "" {
			out = append(out, row)
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if d, ok := desktopByID[id]; ok {
			merged := maps.Clone(row)
			for k, v := range d {
				merged[k] = v
			}
			out = append(out, merged)
			continue
		}
		out = append(out, row)
	}
	for _, row := range desktop {
		id := PublicModelID(modelRowID(row))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, row)
	}
	return out
}

// fetchCLIV3Supplement 用 CLI 身份拉 /v3/config，给 console 目录补缺。
// 不用 IDE 头：VSCode/WorkBuddy 目录会混入 codewise-* / completion-gf。
func (c *Lister) fetchCLIV3Supplement(ctx context.Context, client *provider.Client, cliOpts provider.ChatOptions, bases []string) []map[string]any {
	headers, _ := client.BuildProtocolDirectHeaders(cliOpts)
	headers.Set("Accept", "application/json")
	rowsByHost, errs := c.fetchHosts(ctx, client.HTTP, bases, upstreamConfigPath, headers)
	batches := make([][]map[string]any, 0, len(bases))
	for i, rows := range rowsByHost {
		if errs[i] != nil || len(rows) == 0 {
			continue
		}
		batches = append(batches, rows)
	}
	return mergeModelsByPublicID(batches...)
}

func (c *Lister) fetchIDECatalog(ctx context.Context, client *provider.Client, opts provider.ChatOptions, bases []string) []map[string]any {
	if len(bases) == 0 {
		return nil
	}
	ideOpts := opts
	if ideOpts.ExtraHeaders == nil {
		ideOpts.ExtraHeaders = map[string]string{}
	} else {
		cloned := make(map[string]string, len(opts.ExtraHeaders)+8)
		for k, v := range opts.ExtraHeaders {
			cloned[k] = v
		}
		ideOpts.ExtraHeaders = cloned
	}
	if ideOpts.TrustedExtraHeaders == nil {
		ideOpts.TrustedExtraHeaders = map[string]string{}
	} else {
		ideOpts.TrustedExtraHeaders = maps.Clone(ideOpts.TrustedExtraHeaders)
	}
	domain := "www.codebuddy.cn"
	if provider.RegionOf(opts) == "global" {
		domain = "www.codebuddy.ai"
	}
	ideOpts.ExtraHeaders["X-IDE-Type"] = "VSCode"
	ideOpts.ExtraHeaders["X-IDE-Name"] = "VSCode"
	ideOpts.ExtraHeaders["X-IDE-Version"] = "1.119.0"
	ideOpts.ExtraHeaders["X-Product-Version"] = "4.9.29177644"
	ideOpts.ExtraHeaders["X-Env-ID"] = "production"
	ideOpts.ExtraHeaders["User-Agent"] = "VSCode/1.119.0 CodeBuddy/4.9.29177644"
	ideOpts.ExtraHeaders["X-Domain"] = domain
	ideOpts.TrustedExtraHeaders["X-IDE-Type"] = "VSCode"
	ideOpts.TrustedExtraHeaders["X-IDE-Name"] = "VSCode"
	ideOpts.TrustedExtraHeaders["X-IDE-Version"] = "1.119.0"
	ideOpts.TrustedExtraHeaders["X-Product-Version"] = "4.9.29177644"
	ideOpts.TrustedExtraHeaders["X-Env-ID"] = "production"
	ideOpts.TrustedExtraHeaders["User-Agent"] = "VSCode/1.119.0 CodeBuddy/4.9.29177644"
	ideOpts.TrustedExtraHeaders["X-Domain"] = domain
	headers, _ := client.BuildProtocolDirectHeaders(ideOpts)
	headers.Set("Accept", "application/json")
	rows, err := c.fetchJSONModels(ctx, client.HTTP, provider.NormalizeBaseURL(bases[0])+upstreamConfigPath, headers)
	if err != nil || len(rows) == 0 {
		return nil
	}
	return rows
}

// enrichModelsWithIDEReasoning copies WorkBuddy/IDE /v3/config reasoning fields onto the
// CLI catalog. CLI omits canDisableThinking / supportedEfforts, which makes clients treat
// DeepSeek Flash as "thinking always on" and reserve ~30% of the 1M window.
func enrichModelsWithIDEReasoning(cli, ide []map[string]any) []map[string]any {
	ideByID := make(map[string]map[string]any, len(ide))
	for _, row := range ide {
		if id := modelRowID(row); id != "" {
			ideByID[id] = row
		}
	}
	for _, row := range cli {
		if src, ok := ideByID[modelRowID(row)]; ok {
			copyReasoningMetadata(row, src)
		}
		ensureCanDisableThinking(row)
	}
	return cli
}

func copyReasoningMetadata(dst, src map[string]any) {
	srcReasoning, _ := src["reasoning"].(map[string]any)
	if len(srcReasoning) == 0 {
		return
	}
	dstReasoning, _ := dst["reasoning"].(map[string]any)
	if dstReasoning == nil {
		cloned := make(map[string]any, len(srcReasoning))
		for k, v := range srcReasoning {
			cloned[k] = v
		}
		dst["reasoning"] = cloned
		return
	}
	for _, key := range []string{"canDisableThinking", "supportedEfforts", "defaultEffort"} {
		if _, exists := dstReasoning[key]; exists {
			continue
		}
		if v, ok := srcReasoning[key]; ok {
			dstReasoning[key] = v
		}
	}
}

func ensureCanDisableThinking(row map[string]any) {
	reasoning, _ := row["reasoning"].(map[string]any)
	if len(reasoning) == 0 {
		return
	}
	if _, exists := reasoning["canDisableThinking"]; !exists {
		reasoning["canDisableThinking"] = true
	}
}

func (c *Lister) fetchJSONModels(ctx context.Context, httpClient *http.Client, endpoint string, headers http.Header) ([]map[string]any, error) {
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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return provider.NormalizeModels(payload), nil
}

func truthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v == "1" || strings.EqualFold(v, "true")
	case float64:
		return v != 0
	default:
		return false
	}
}

func stringTags(value any) []string {
	switch v := value.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			text := strings.TrimSpace(fmt.Sprint(item))
			if text != "" && text != "<nil>" {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

// IsImageModel reports whether the catalog row is a text-to-image model.
// Upstream marks these with tags:["text-to-image"] and omits chat capability fields.
func IsImageModel(tags []string) bool {
	return slices.ContainsFunc(tags, func(tag string) bool {
		return strings.EqualFold(strings.TrimSpace(tag), "text-to-image")
	})
}
