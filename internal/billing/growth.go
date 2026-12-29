package billing

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

const (
	growthRequestTimeout = 30 * time.Second
	growthACPTimeout     = 60 * time.Second
	growthCleanupTimeout = 10 * time.Second
	growthUserAgent      = "WorkBuddy/5.8.3"
)

// 测试可覆盖验证次数/间隔。
var (
	growthVerifyAttempts = 4
	growthVerifyInterval = 1500 * time.Millisecond
)

type GrowthStreak struct {
	Days              int      `json:"days"`
	MonthTotalDays    int      `json:"monthTotalDays"`
	MonthConsumedDays int      `json:"monthConsumedDays"`
	NextTier          string   `json:"nextTier,omitempty"`
	NextTierRemaining int      `json:"nextTierRemaining"`
	AvailableTiers    []string `json:"availableTiers"`
	MakeupCardBalance int      `json:"makeupCardBalance"`
}

type GrowthRedeemResult struct {
	Tier           string `json:"tier"`
	Credit         int    `json:"credit"`
	Energy         int    `json:"energy,omitempty"`
	AlreadyClaimed bool   `json:"alreadyClaimed,omitempty"`
}

type GrowthToday struct {
	Date       string `json:"date"`
	IsActive   bool   `json:"isActive"`
	Score      int    `json:"score"`
	StatusText string `json:"statusText,omitempty"`
}

type GrowthActivateResult struct {
	Status         string `json:"status"`
	Score          int    `json:"score,omitempty"`
	ConversationID string `json:"conversationId,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// DefaultGrowthACPModel 返回用于点亮今日活跃的保守模型（与 dsh-connect-workbuddy 一致）。
func DefaultGrowthACPModel(site string) string {
	if config.NormalizeSite(site) == "domestic" {
		return "hy3"
	}
	return "deepseek-v4.1-flash"
}

func growthSite(account accounts.Account, cfg config.Config) string {
	return config.NormalizeSite(strutil.First(account.Site, cfg.Site, "domestic"))
}

func growthBearer(account accounts.Account) string {
	return strings.TrimSpace(strutil.First(account.BearerToken, account.APIKey))
}

func growthBaseURL(account accounts.Account, cfg config.Config) string {
	if configured := strings.TrimSpace(os.Getenv("CODEBUDDY_BILLING_BASE_URL")); configured != "" {
		return provider.NormalizeBaseURL(configured)
	}
	site := growthSite(account, cfg)
	domain := strings.ToLower(strings.TrimSpace(account.Domain))
	switch {
	case strings.HasSuffix(domain, "workbuddy.ai"):
		return "https://www.workbuddy.ai"
	case strings.HasSuffix(domain, "codebuddy.ai"):
		return "https://www.codebuddy.ai"
	case site == "global":
		return "https://www.codebuddy.ai"
	default:
		return "https://www.codebuddy.cn"
	}
}

func growthDomain(account accounts.Account, base string) string {
	if d := strings.TrimSpace(account.Domain); d != "" {
		return d
	}
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		return u.Host
	}
	return ""
}

func growthHeaders(account accounts.Account, base string) (http.Header, error) {
	bearer := growthBearer(account)
	if bearer == "" {
		return nil, fmt.Errorf("account has no credentials: %s", account.ID)
	}
	h := http.Header{}
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Bearer "+bearer)
	h.Set("X-Requested-With", "XMLHttpRequest")
	h.Set("User-Agent", growthUserAgent)
	uid := strings.TrimSpace(strutil.First(account.AuthStatus.UserID, account.AuthStatus.UserName, account.ID))
	if uid != "" {
		h.Set("X-User-Id", uid)
	}
	if domain := growthDomain(account, base); domain != "" {
		h.Set("X-Domain", domain)
	}
	if account.EnterpriseID != "" {
		h.Set("X-Enterprise-Id", account.EnterpriseID)
		h.Set("X-Tenant-Id", strutil.First(account.TenantID, account.EnterpriseID))
	}
	return h, nil
}

func growthHTTPGet(ctx context.Context, httpClient *http.Client, endpoint string, headers http.Header) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, growthRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, raw, err
}

// fetchGrowthData 尝试 `/v2<path>` 再尝试裸路径，返回 envelope.data；非 2xx/业务错误报错。
func fetchGrowthData(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config, barePath string) (map[string]any, error) {
	base := growthBaseURL(account, cfg)
	headers, err := growthHeaders(account, base)
	if err != nil {
		return nil, err
	}
	httpClient := client.For(account.Proxy)
	var lastErr error
	for _, path := range []string{"/v2" + barePath, barePath} {
		status, raw, err := growthHTTPGet(ctx, httpClient, strings.TrimRight(base, "/")+path, headers)
		if err != nil {
			lastErr = err
			continue
		}
		if status == http.StatusNotFound {
			lastErr = fmt.Errorf("HTTP %d", status)
			continue
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("growth request failed: HTTP %d", status)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, fmt.Errorf("growth response parse: %w", err)
		}
		if code, ok := asNumber(payload["code"]); ok && code != 0 {
			msg := strutil.First(fmt.Sprint(payload["msg"]), fmt.Sprint(payload["message"]), fmt.Sprint(payload["error"]), "unknown error")
			return nil, fmt.Errorf("growth request failed: %s", strutil.Truncate(msg, 240))
		}
		data, _ := payload["data"].(map[string]any)
		if data == nil {
			data = map[string]any{}
		}
		return data, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("growth endpoint unavailable")
	}
	return nil, lastErr
}

func FetchGrowthStreak(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config) (GrowthStreak, error) {
	if IsEnterpriseAccount(account) {
		return GrowthStreak{}, fmt.Errorf("企业账号无消费者成长任务")
	}
	data, err := fetchGrowthData(ctx, client, account, cfg, "/activity/growth/streak")
	if err != nil {
		return GrowthStreak{}, err
	}
	streak, _ := data["streak"].(map[string]any)
	redemption, _ := data["redemption_status"].(map[string]any)
	cards, _ := data["makeup_cards"].(map[string]any)
	out := GrowthStreak{
		Days:              int(asNumberOr(streak["days"], 0)),
		MonthTotalDays:    int(asNumberOr(streak["month_total_days"], 0)),
		MonthConsumedDays: int(asNumberOr(streak["month_consumed_days"], 0)),
		NextTierRemaining: int(asNumberOr(streak["next_tier_remaining"], 0)),
		MakeupCardBalance: int(asNumberOr(cards["balance"], 0)),
		AvailableTiers:    []string{},
	}
	if next := strings.TrimSpace(fmt.Sprint(streak["next_tier"])); next != "" && next != "<nil>" {
		out.NextTier = next
	}
	for _, tier := range []string{"7d", "14d", "28d"} {
		if strings.TrimSpace(fmt.Sprint(redemption["tier_"+tier+"_status"])) == "available" {
			out.AvailableTiers = append(out.AvailableTiers, tier)
		}
	}
	return out, nil
}

func FetchGrowthToday(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config) (GrowthToday, error) {
	if IsEnterpriseAccount(account) {
		return GrowthToday{}, fmt.Errorf("企业账号无消费者成长任务")
	}
	data, err := fetchGrowthData(ctx, client, account, cfg, "/activity/growth/heatmap")
	if err != nil {
		return GrowthToday{}, err
	}
	today, ok := data["today"].(map[string]any)
	if !ok {
		return GrowthToday{}, fmt.Errorf("growth heatmap missing today")
	}
	out := GrowthToday{
		IsActive: today["is_active"] == true,
		Score:    int(asNumberOr(today["score"], 0)),
	}
	if d := strings.TrimSpace(fmt.Sprint(today["date"])); d != "" && d != "<nil>" {
		out.Date = d
	}
	if s := strings.TrimSpace(fmt.Sprint(today["status_text"])); s != "" && s != "<nil>" {
		out.StatusText = s
	}
	return out, nil
}

func RedeemGrowthTier(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config, tier string) (GrowthRedeemResult, error) {
	if IsEnterpriseAccount(account) {
		return GrowthRedeemResult{}, fmt.Errorf("企业账号无消费者成长任务")
	}
	base := growthBaseURL(account, cfg)
	headers, err := growthHeaders(account, base)
	if err != nil {
		return GrowthRedeemResult{}, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, growthRequestTimeout)
	defer cancel()
	payload, err := postJSON(reqCtx, client.For(account.Proxy), strings.TrimRight(base, "/")+"/activity/growth/redeem", headers, map[string]any{
		"tier":         tier,
		"client_token": newGrowthUUID(),
	})
	if err != nil {
		return GrowthRedeemResult{}, err
	}
	if code, ok := asNumber(payload["code"]); ok && code != 0 {
		msg := strutil.First(fmt.Sprint(payload["msg"]), fmt.Sprint(payload["message"]), fmt.Sprint(payload["error"]), "unknown error")
		return GrowthRedeemResult{}, fmt.Errorf("growth redeem failed: %s", strutil.Truncate(msg, 240))
	}
	data, _ := payload["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	out := GrowthRedeemResult{
		Tier:   tier,
		Credit: int(asNumberOr(data["credit_granted"], data["credit"], 0)),
		Energy: int(asNumberOr(data["energy_granted"], data["energy"], 0)),
	}
	if v, ok := data["already_claimed"].(bool); ok {
		out.AlreadyClaimed = v
	}
	return out, nil
}

func newGrowthUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func sleepGrowthVerify(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ActivateGrowthToday 通过控制台 ACP 会话点亮今日活跃；已活跃不发会话。
func ActivateGrowthToday(ctx context.Context, client *provider.Client, account accounts.Account, cfg config.Config, model string) GrowthActivateResult {
	if IsEnterpriseAccount(account) {
		return GrowthActivateResult{Status: "unsupported", Reason: "企业账号无消费者成长任务"}
	}
	site := growthSite(account, cfg)
	base := growthBaseURL(account, cfg)
	bearer := growthBearer(account)
	if bearer == "" {
		return GrowthActivateResult{Status: "failed", Reason: fmt.Sprintf("account has no credentials: %s", account.ID)}
	}
	if strings.TrimSpace(model) == "" {
		model = DefaultGrowthACPModel(site)
	}
	if today, err := FetchGrowthToday(ctx, client, account, cfg); err == nil && today.IsActive {
		return GrowthActivateResult{Status: "already-active", Score: today.Score}
	}
	conversationID, err := sendGrowthAcpSession(ctx, client.For(account.Proxy), base, bearer, model, "你好")
	if err != nil {
		return GrowthActivateResult{Status: "failed", Reason: err.Error()}
	}
	attempts := growthVerifyAttempts
	if attempts <= 0 {
		attempts = 1
	}
	for i := 0; i < attempts; i++ {
		if i > 0 && !sleepGrowthVerify(ctx, growthVerifyInterval) {
			break
		}
		today, err := FetchGrowthToday(ctx, client, account, cfg)
		if err == nil && today.IsActive {
			return GrowthActivateResult{Status: "activated", Score: today.Score, ConversationID: conversationID}
		}
	}
	return GrowthActivateResult{Status: "failed", ConversationID: conversationID, Reason: "ACP session sent but heatmap today.is_active stayed false"}
}

func growthConsoleHeaders(token, origin, ua string) http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Content-Type", "application/json")
	h.Set("X-CodeBuddy-Request", "1")
	h.Set("X-Client-Platform", "web")
	h.Set("User-Agent", ua)
	h.Set("Authorization", "Bearer "+token)
	h.Set("Origin", origin)
	h.Set("Referer", strings.TrimRight(origin, "/")+"/")
	return h
}

func growthDo(ctx context.Context, httpClient *http.Client, method, endpoint string, headers http.Header, body []byte, timeout time.Duration, maxBytes int64) (int, http.Header, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, endpoint, rdr)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	if maxBytes <= 0 {
		maxBytes = 2 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	return resp.StatusCode, resp.Header, raw, err
}

func growthFirstString(values ...any) string {
	for _, v := range values {
		if v == nil {
			continue
		}
		s := strings.TrimSpace(fmt.Sprint(v))
		if s != "" && s != "<nil>" {
			return s
		}
	}
	return ""
}

func resolveGrowthAcpEndpoint(link string) string {
	v := strings.TrimSpace(link)
	v = strings.Replace(v, "http://", "https://", 1)
	if strings.HasPrefix(v, "https://127.0.0.1") || strings.HasPrefix(v, "https://localhost") {
		v = "http://" + strings.TrimPrefix(v, "https://")
	}
	v = strings.TrimRight(v, "/")
	if v == "" {
		return ""
	}
	if strings.HasSuffix(v, "/api/v1/acp") || strings.HasSuffix(v, "/acp") {
		return v
	}
	return v + "/api/v1/acp"
}

func growthRPCResultFromSSE(text string, id int) error {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		var message map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(trimmed[5:])), &message); err != nil {
			continue
		}
		if got, ok := asNumber(message["id"]); !ok || int(got) != id {
			continue
		}
		if message["error"] != nil {
			return fmt.Errorf("ACP RPC error: %s", strutil.Truncate(fmt.Sprint(message["error"]), 200))
		}
		return nil
	}
	return nil
}

func sendGrowthAcpSession(ctx context.Context, httpClient *http.Client, base, accessToken, model, prompt string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return "", fmt.Errorf("growth console base is empty")
	}
	origin := base
	ua := growthUserAgent
	jsonHeaders := growthConsoleHeaders(accessToken, origin, ua)
	createURL := base + "/console/as/conversations/"
	var created map[string]any
	lastError := ""
	for _, withPlugins := range []bool{true, false} {
		body := map[string]any{"prompt": prompt, "model": model}
		if withPlugins {
			body["plugins"] = []any{}
		}
		raw, _ := json.Marshal(body)
		status, _, respRaw, err := growthDo(ctx, httpClient, http.MethodPost, createURL, jsonHeaders, raw, growthACPTimeout, 2<<20)
		if err != nil {
			lastError = err.Error()
			break
		}
		if status >= 200 && status < 300 {
			if err := json.Unmarshal(respRaw, &created); err != nil {
				lastError = err.Error()
				break
			}
			break
		}
		lastError = fmt.Sprintf("HTTP %d", status)
		if status != http.StatusBadRequest && status != http.StatusNotFound {
			break
		}
	}
	if created == nil {
		return "", fmt.Errorf("ACP create conversation failed: %s", lastError)
	}
	data, _ := created["data"].(map[string]any)
	if data == nil {
		data = created
	}
	info, _ := data["info"].(map[string]any)
	id := growthFirstString(data["id"], data["conversationId"], info["id"])
	if id == "" {
		return "", fmt.Errorf("ACP create response had no conversation id")
	}
	session, _ := data["session"].(map[string]any)
	if session == nil || growthFirstString(session["link"], session["endpoint"]) == "" || growthFirstString(session["token"], session["accessToken"]) == "" {
		status, _, respRaw, err := growthDo(ctx, httpClient, http.MethodGet, base+"/console/as/conversations/"+url.PathEscape(id)+"/session", jsonHeaders, nil, growthACPTimeout, 2<<20)
		if err != nil {
			return "", fmt.Errorf("ACP fetch session failed: %w", err)
		}
		if status < 200 || status >= 300 {
			return "", fmt.Errorf("ACP fetch session failed: HTTP %d", status)
		}
		var parsed map[string]any
		if err := json.Unmarshal(respRaw, &parsed); err != nil {
			return "", fmt.Errorf("ACP fetch session parse: %w", err)
		}
		session, _ = parsed["data"].(map[string]any)
		if session == nil {
			session = parsed
		}
	}
	link := resolveGrowthAcpEndpoint(growthFirstString(session["link"], session["endpoint"]))
	sessionToken := growthFirstString(session["token"], session["accessToken"])
	sessionID := growthFirstString(session["sessionId"], session["session_id"])
	if link == "" || sessionToken == "" || sessionID == "" {
		return "", fmt.Errorf("ACP session response missing link/token/sessionId")
	}
	sseHeaders := growthConsoleHeaders(sessionToken, origin, ua)
	sseHeaders.Set("Accept", "text/event-stream")
	sseCtx, sseCancel := context.WithTimeout(ctx, growthACPTimeout)
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, link, nil)
	if err != nil {
		sseCancel()
		return "", err
	}
	for k, vals := range sseHeaders {
		for _, v := range vals {
			sseReq.Header.Add(k, v)
		}
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	sseResp, err := httpClient.Do(sseReq)
	if err != nil {
		sseCancel()
		return "", err
	}
	connectionID := strings.TrimSpace(sseResp.Header.Get("Acp-Connection-Id"))
	_ = sseResp.Body.Close()
	sseCancel()
	if sseResp.StatusCode < 200 || sseResp.StatusCode >= 300 {
		return "", fmt.Errorf("ACP SSE failed: HTTP %d", sseResp.StatusCode)
	}
	if connectionID == "" {
		return "", fmt.Errorf("ACP SSE response missing acp-connection-id")
	}
	cleanup := func() {
		cleanupHeaders := growthConsoleHeaders(sessionToken, origin, ua)
		cleanupHeaders.Set("Acp-Connection-Id", connectionID)
		_, _, _, _ = growthDo(ctx, httpClient, http.MethodDelete, link, cleanupHeaders, nil, growthCleanupTimeout, 1024)
	}
	rpc := func(method string, params map[string]any, rpcID int) error {
		payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpcID, "method": method, "params": params})
		rpcHeaders := growthConsoleHeaders(sessionToken, origin, ua)
		rpcHeaders.Set("Accept", "application/json, text/event-stream")
		rpcHeaders.Set("Acp-Connection-Id", connectionID)
		status, _, raw, err := growthDo(ctx, httpClient, http.MethodPost, link, rpcHeaders, payload, growthACPTimeout, 4<<20)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("ACP RPC %s failed: HTTP %d", method, status)
		}
		return growthRPCResultFromSSE(string(raw), rpcID)
	}
	if err := rpc("initialize", map[string]any{
		"protocolVersion": 1,
		"clientInfo":      map[string]any{"name": "dsh-connect-workbuddy", "version": "1.0"},
		"clientCapabilities": map[string]any{
			"fs":    map[string]any{"readTextFile": false, "writeTextFile": false},
			"_meta": map[string]any{"codebuddy.ai": map[string]any{"question": false, "terminalOutput": false}},
		},
	}, 1); err != nil {
		cleanup()
		return "", err
	}
	if err := rpc("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": prompt}},
	}, 2); err != nil {
		cleanup()
		return "", err
	}
	cleanup()
	return id, nil
}
