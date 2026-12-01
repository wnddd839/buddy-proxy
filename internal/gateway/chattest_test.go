package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func TestAccountChatTestResultJSONOmitsZero(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(AccountChatTestResult{
		AccountID: "a1",
		Site:      "domestic",
		Model:     "auto",
		Message:   "fail",
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["ok"]; ok {
		t.Fatalf("false ok should be omitted: %s", raw)
	}
	if _, ok := decoded["latencyMs"]; ok {
		t.Fatalf("zero latencyMs should be omitted: %s", raw)
	}
}

// 探测固定账号：请求必须打到所选账号，绝不落到其它账号上；失败时该账号移入冷却。
func TestTestAccountChatPinsAccountAndCoolsOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/accounts.json"
	svc := New(config.Config{Site: "domestic", AccountsPath: path}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })

	bad, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "bad", Site: "domestic", BearerToken: "token-bad", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "u-bad"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "good", Site: "domestic", BearerToken: "token-good", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "u-good"},
	}))
	if err != nil {
		t.Fatal(err)
	}

	transport := &scriptedChatTransport{byAuth: map[string]int{
		"token-bad":  http.StatusTooManyRequests,
		"token-good": http.StatusOK,
	}}
	svc.Provider.HTTP = &http.Client{Transport: transport}

	out := svc.TestAccountChat(context.Background(), bad, "auto")
	if out.OK {
		t.Fatalf("expected failure, got %+v", out)
	}
	if out.AccountID != bad.ID {
		t.Fatalf("accountId=%q want %q", out.AccountID, bad.ID)
	}
	if out.Model != "auto" {
		t.Fatalf("model=%q", out.Model)
	}
	if !strings.Contains(out.Message, "429") && !strings.Contains(strings.ToLower(out.Message), "too many") {
		t.Fatalf("message=%q", out.Message)
	}

	chat, _ := transport.snapshot()
	if len(chat) != 1 || chat[0] != "token-bad" {
		t.Fatalf("expected only pinned account call, got %v", chat)
	}

	store, err := svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, acc := range store.Accounts {
		if acc.ID != bad.ID {
			// 未被探测的账号不得受影响。
			if acc.FailedRequests != 0 || acc.CooldownUntil != 0 {
				t.Fatalf("unprobed account must be untouched: %+v", acc)
			}
			continue
		}
		// 2026-11-30 起失败的探测会把账号移入冷却（与正常请求失败同口径），
		// 否则管理员看到测试报错后，号池仍把流量派给这个账号。
		if acc.FailedRequests != 1 {
			t.Fatalf("failed probe should be recorded once: failedRequests=%d", acc.FailedRequests)
		}
		if acc.CooldownUntil <= time.Now().UnixMilli() {
			t.Fatalf("failed probe should cool the account down: cooldownUntil=%d", acc.CooldownUntil)
		}
	}
}

func TestTestAccountChatSuccessReportsLatency(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "domestic", AccountsPath: dir + "/accounts.json"}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })

	acc, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "ok", Site: "domestic", BearerToken: "token-ok", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "u1"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.Provider.HTTP = &http.Client{Transport: &scriptedChatTransport{}}

	out := svc.TestAccountChat(context.Background(), acc, "cheap-model")
	if !out.OK {
		t.Fatalf("expected ok: %+v", out)
	}
	if out.LatencyMs < 0 {
		t.Fatalf("latencyMs=%d", out.LatencyMs)
	}
	if out.Model != "cheap-model" {
		t.Fatalf("model=%q", out.Model)
	}
	if out.Message == "" {
		t.Fatal("expected success message")
	}
}

func TestRunPoolChatTestSerialSummaryAndSkip(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "domestic", AccountsPath: dir + "/accounts.json"}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })

	_, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "a", Site: "domestic", BearerToken: "token-a", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "ua"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "b", Site: "domestic", BearerToken: "token-b", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "ub"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	disabled, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "disabled", Site: "domestic", BearerToken: "token-d", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "ud"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Pool.SetEnabled(disabled.ID, false); err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "other-site", Site: "global", BearerToken: "token-g", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "ug"},
	}))
	if err != nil {
		t.Fatal(err)
	}

	transport := &scriptedChatTransport{byAuth: map[string]int{
		"token-a": http.StatusOK,
		"token-b": http.StatusUnauthorized,
	}}
	svc.Provider.HTTP = &http.Client{Transport: transport}

	// Gap < 0 disables the production 350ms spacing.
	out := svc.RunPoolChatTest(context.Background(), "domestic", "auto", RunPoolChatTestOptions{Gap: -1})
	if out.OK {
		t.Fatalf("batch should fail when any account fails: %+v", out)
	}
	if out.PoolSite != "domestic" {
		t.Fatalf("poolSite=%q", out.PoolSite)
	}
	if out.Model != "auto" {
		t.Fatalf("model=%q", out.Model)
	}
	if out.Summary.Total != 2 || out.Summary.Passed != 1 || out.Summary.Failed != 1 {
		t.Fatalf("summary=%+v", out.Summary)
	}
	chat, _ := transport.snapshot()
	if len(chat) != 2 {
		t.Fatalf("expected 2 chat calls, got %v", chat)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(2 * time.Millisecond)
	skipped := svc.RunPoolChatTest(ctx, "domestic", "auto", RunPoolChatTestOptions{Gap: -1})
	if skipped.Summary.Skipped == 0 {
		t.Fatalf("expected skipped when deadline exhausted: %+v", skipped)
	}
}

func TestTestAccountChatSendsSystemFirst(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "global", AccountsPath: dir + "/accounts.json"}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })

	acc, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "g", Site: "global", BearerToken: "token-g", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "ug"},
	}))
	if err != nil {
		t.Fatal(err)
	}

	transport := &scriptedChatTransport{byAuth: map[string]int{"token-g": http.StatusOK}}
	svc.Provider.HTTP = &http.Client{Transport: transport}

	out := svc.TestAccountChat(context.Background(), acc, "auto")
	if !out.OK {
		t.Fatalf("expected ok: %+v", out)
	}

	bodies := transport.snapshotBodies()
	if len(bodies) != 1 {
		t.Fatalf("expected 1 chat body, got %d", len(bodies))
	}
	var payload struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &payload); err != nil {
		t.Fatalf("decode body: %v (%s)", err, bodies[0])
	}
	if len(payload.Messages) != 2 {
		t.Fatalf("expected exactly 2 messages, got %d: %s", len(payload.Messages), bodies[0])
	}
	if payload.Messages[0].Role != "system" {
		t.Fatalf("first message role=%q want system: %s", payload.Messages[0].Role, bodies[0])
	}
	if payload.Messages[1].Role != "user" {
		t.Fatalf("second message role=%q want user: %s", payload.Messages[1].Role, bodies[0])
	}
	// The upstream filter folds the client system into the first user message
	// (see provider.EnsureUpstreamMessages); the probe payload must survive.
	if !strings.Contains(payload.Messages[1].Content, chatTestPrompt) {
		t.Fatalf("user message lost the probe payload: %s", bodies[0])
	}
}

// 管理台点「测试」失败后，账号必须进入冷却 —— 否则号池会继续把真实流量
// 派给这个已知有问题的账号。时长与正常请求失败同口径（429 → 2 分钟）。
func TestTestAccountChatFailureCoolsAccountDown(t *testing.T) {
	dir := t.TempDir()
	svc := New(config.Config{Site: "global", AccountsPath: dir + "/accounts.json"}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { _ = svc.Close() })

	bad, _, err := svc.Pool.Upsert(accounts.CreateAccount(accounts.Account{
		Label: "bad", Site: "global", BearerToken: "token-bad", Enabled: true,
		AuthStatus: accounts.AuthStatus{UserID: "u-bad"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	transport := &scriptedChatTransport{byAuth: map[string]int{
		"token-bad": http.StatusTooManyRequests,
	}}
	svc.Provider.HTTP = &http.Client{Transport: transport}

	out := svc.TestAccountChat(context.Background(), bad, "auto")
	if out.OK {
		t.Fatalf("expected failure, got %+v", out)
	}
	if out.CooldownFor == "" {
		t.Fatalf("失败结果应带 cooldownFor: %+v", out)
	}

	store, err := svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	var cooled *accounts.Account
	for i := range store.Accounts {
		if store.Accounts[i].ID == bad.ID {
			cooled = &store.Accounts[i]
		}
	}
	if cooled == nil {
		t.Fatal("account missing from store")
	}
	if cooled.CooldownUntil <= time.Now().UnixMilli() {
		t.Fatalf("测试失败后账号应在冷却中，cooldownUntil=%d now=%d", cooled.CooldownUntil, time.Now().UnixMilli())
	}
	if cooled.FailedRequests != 1 || cooled.LastError == "" {
		t.Fatalf("失败应被记账: failed=%d lastError=%q", cooled.FailedRequests, cooled.LastError)
	}

	// 账号恢复后再次测试成功：冷却应被清掉。
	transport.byAuth["token-bad"] = http.StatusOK
	if ok := svc.TestAccountChat(context.Background(), *cooled, "auto"); !ok.OK {
		t.Fatalf("expected ok: %+v", ok)
	}
	store, err = svc.Pool.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range store.Accounts {
		if account.ID == bad.ID && account.CooldownUntil > time.Now().UnixMilli() {
			t.Fatalf("测试成功后冷却应清除，cooldownUntil=%d", account.CooldownUntil)
		}
	}
}
