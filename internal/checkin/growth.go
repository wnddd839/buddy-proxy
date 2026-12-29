package checkin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/wnddd839/codebuddy-proxy/internal/accounts"
	"github.com/wnddd839/codebuddy-proxy/internal/atomicwrite"
	"github.com/wnddd839/codebuddy-proxy/internal/billing"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

const (
	growthCapRedeem    = "growth-redeem"
	growthCapActivity  = "growth-activity"
	growthStateVersion = 1
	growthTickInterval = 30 * time.Minute
)

// 测试可覆盖账号间隔。
var growthAccountPause = 400 * time.Millisecond

type growthDayState struct {
	Day            string   `json:"day"`
	DoneAccountIDs []string `json:"doneAccountIds"`
	ScopeSize      int      `json:"scopeSize"`
	UpdatedAtMs    int64    `json:"updatedAtMs,omitempty"`
}

type growthStateFile struct {
	Version      int                                  `json:"version"`
	Capabilities map[string]map[string]growthDayState `json:"capabilities"`
}

func (r *Runner) GrowthRedeem() bool   { return r.growthRedeem.Load() }
func (r *Runner) GrowthActivity() bool { return r.growthActivity.Load() }

func (r *Runner) SetGrowthRedeem(enabled bool) error {
	return r.setGrowthFlag("CODEBUDDY_PROXY_CHECKIN_GROWTH_REDEEM", &r.growthRedeem, enabled)
}

func (r *Runner) SetGrowthActivity(enabled bool) error {
	return r.setGrowthFlag("CODEBUDDY_PROXY_CHECKIN_GROWTH_ACTIVITY", &r.growthActivity, enabled)
}

func (r *Runner) setGrowthFlag(envKey string, flag *atomic.Bool, enabled bool) error {
	value := strconv.FormatBool(enabled)
	if err := config.UpsertEnvFile(config.ResolveEnvFilePath(), map[string]string{envKey: value}); err != nil {
		return fmt.Errorf("checkin: 保存成长中心开关失败: %w", err)
	}
	_ = os.Setenv(envKey, value)
	flag.Store(enabled)
	if enabled {
		r.kickGrowth()
	}
	return nil
}

func (r *Runner) kickGrowth() {
	if r == nil || r.growthKick == nil {
		return
	}
	select {
	case r.growthKick <- struct{}{}:
	default:
	}
}

func (r *Runner) runGrowth(ctx context.Context) {
	if r == nil {
		return
	}
	if r.growthRedeem.Load() || r.growthActivity.Load() {
		r.growthTick(ctx, time.Now())
	}
	timer := time.NewTimer(growthTickInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			r.growthTick(ctx, time.Now())
			timer.Reset(growthTickInterval)
		case <-r.growthKick:
			r.growthTick(ctx, time.Now())
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(growthTickInterval)
		}
	}
}

func growthAccountSite(account accounts.Account, cfg config.Config) string {
	return config.NormalizeSite(strutil.First(account.Site, cfg.Site, "domestic"))
}

func sleepGrowthContext(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (r *Runner) readGrowthState() (growthStateFile, error) {
	empty := growthStateFile{Version: growthStateVersion, Capabilities: map[string]map[string]growthDayState{}}
	if r == nil || r.growthStatePath == "" {
		return empty, nil
	}
	raw, err := os.ReadFile(r.growthStatePath)
	if err != nil {
		if os.IsNotExist(err) {
			return empty, nil
		}
		return empty, err
	}
	var state growthStateFile
	if err := json.Unmarshal(raw, &state); err != nil {
		return empty, fmt.Errorf("checkin: 解析成长状态失败: %w", err)
	}
	if state.Version != growthStateVersion {
		return empty, nil
	}
	if state.Capabilities == nil {
		state.Capabilities = map[string]map[string]growthDayState{}
	}
	return state, nil
}

func (r *Runner) saveGrowthState(state growthStateFile) error {
	if r == nil || r.growthStatePath == "" {
		return nil
	}
	state.Version = growthStateVersion
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.growthStatePath), 0o700); err != nil {
		return err
	}
	return atomicwrite.Write(r.growthStatePath, append(raw, '\n'), 0o600)
}

// growthTick 串行处理两个成长能力 × 两个站点；每个账号每天最多一次，状态落盘。
func (r *Runner) growthTick(ctx context.Context, now time.Time) {
	if r == nil || r.pool == nil || r.provider == nil {
		return
	}
	r.growthMu.Lock()
	defer r.growthMu.Unlock()
	cfg := r.config()
	caps := []struct {
		name    string
		enabled bool
		label   string
	}{
		{name: growthCapRedeem, enabled: r.growthRedeem.Load(), label: "自动兑换成长奖励"},
		{name: growthCapActivity, enabled: r.growthActivity.Load(), label: "自动点亮今日活跃"},
	}
	for _, cap := range caps {
		if !cap.enabled {
			continue
		}
		for _, site := range []string{"domestic", "global"} {
			if ctx.Err() != nil {
				return
			}
			r.growthTickSite(ctx, cap.name, cap.label, site, now, cfg)
		}
	}
}

func (r *Runner) growthTickSite(ctx context.Context, capability, label, site string, now time.Time, cfg config.Config) {
	store, err := r.pool.Read()
	if err != nil {
		r.log.Warn("growth: 号池读取失败", "capability", capability, "site", site, "error", err)
		return
	}
	all := make([]accounts.Account, 0)
	for _, account := range store.Accounts {
		if !account.Enabled || !accounts.HasCredentials(account) {
			continue
		}
		if growthAccountSite(account, cfg) != site {
			continue
		}
		// 企业账号没有消费者成长任务，直接跳过，避免无意义的上游请求。
		if billing.IsEnterpriseAccount(account) {
			continue
		}
		all = append(all, account)
	}
	day := now.In(beijing).Format("2006-01-02")
	stateFile, err := r.readGrowthState()
	if err != nil {
		r.log.Warn("growth: 状态读取失败，按今日未处理继续", "capability", capability, "site", site, "error", err)
		stateFile = growthStateFile{Version: growthStateVersion, Capabilities: map[string]map[string]growthDayState{}}
	}
	if stateFile.Capabilities[capability] == nil {
		stateFile.Capabilities[capability] = map[string]growthDayState{}
	}
	state := stateFile.Capabilities[capability][site]
	if state.Day != day {
		state = growthDayState{Day: day, DoneAccountIDs: []string{}, ScopeSize: len(all)}
	}
	done := make(map[string]struct{}, len(state.DoneAccountIDs))
	for _, id := range state.DoneAccountIDs {
		done[id] = struct{}{}
	}
	settled := make([]string, 0)
	for _, account := range all {
		if ctx.Err() != nil {
			break
		}
		if _, ok := done[account.ID]; ok {
			continue
		}
		switch capability {
		case growthCapRedeem:
			streak, err := billing.FetchGrowthStreak(ctx, r.provider, account, cfg)
			if err != nil {
				r.log.Warn("growth: 读取连签失败", "accountId", account.ID, "site", site, "error", err)
				continue
			}
			if len(streak.AvailableTiers) == 0 {
				r.log.Info("growth: 暂无可兑换档位", "accountId", account.ID, "site", site, "days", streak.Days)
				continue
			}
			credit, doneTiers := 0, make([]string, 0, len(streak.AvailableTiers))
			failure := ""
			for _, tier := range streak.AvailableTiers {
				res, err := billing.RedeemGrowthTier(ctx, r.provider, account, cfg, tier)
				if err != nil {
					failure = err.Error()
					break
				}
				credit += res.Credit
				doneTiers = append(doneTiers, tier)
			}
			if len(doneTiers) == 0 && failure != "" {
				r.log.Warn("growth: 兑换成长档位失败", "accountId", account.ID, "site", site, "error", failure)
				continue
			}
			if failure == "" {
				settled = append(settled, account.ID)
				r.log.Info("growth: 成长奖励已兑换", "accountId", account.ID, "site", site, "tiers", doneTiers, "credits", credit)
			} else {
				r.log.Warn("growth: 成长奖励部分兑换，稍后重试", "accountId", account.ID, "site", site, "tiers", doneTiers, "credits", credit, "error", failure)
			}
			sleepGrowthContext(ctx, growthAccountPause)
		case growthCapActivity:
			model := billing.DefaultGrowthACPModel(site)
			res := billing.ActivateGrowthToday(ctx, r.provider, account, cfg, model)
			switch res.Status {
			case "already-active":
				settled = append(settled, account.ID)
				r.log.Info("growth: 今日活跃已点亮", "accountId", account.ID, "site", site, "status", res.Status)
			case "activated":
				settled = append(settled, account.ID)
				r.log.Info("growth: 今日活跃点亮成功", "accountId", account.ID, "site", site, "score", res.Score)
				sleepGrowthContext(ctx, growthAccountPause)
			default:
				r.log.Warn("growth: 点亮今日活跃失败", "accountId", account.ID, "site", site, "error", res.Reason)
			}
		}
	}
	for _, id := range settled {
		if _, ok := done[id]; ok {
			continue
		}
		done[id] = struct{}{}
		state.DoneAccountIDs = append(state.DoneAccountIDs, id)
	}
	sort.Strings(state.DoneAccountIDs)
	state.ScopeSize = len(all)
	state.UpdatedAtMs = now.UnixMilli()
	stateFile.Capabilities[capability][site] = state
	if err := r.saveGrowthState(stateFile); err != nil {
		r.log.Warn("growth: 状态落盘失败", "capability", capability, "site", site, "error", err)
	}
}
