package checkin

import (
	"github.com/wnddd839/codebuddy-proxy/internal/billing"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/strutil"
)

// LockRules 获取规则读改写事务锁，返回解锁函数。
// server 保存规则时需与后台账号自动同步（SyncDomesticRules）共用这把锁，
// 避免管理员保存与自动同步互相覆盖；锁顺序固定为：调用方业务锁 -> Rules 锁 -> File.mu。
func (r *Runner) LockRules() func() {
	if r == nil {
		return func() {}
	}
	r.rulesSyncMu.Lock()
	return r.rulesSyncMu.Unlock
}

// SyncDomesticRules 给尚未配置规则的国内站账号补一条默认启用规则（仿人随机，mode=human），
// 并立即写回 proxy-checkin.json —— 新账号加入后无需用户再手动勾选/保存。
//
// 只新增缺失规则，绝不重新启用用户手动关闭的规则；国际站账号不自动加入自动签到：
// 已有的国际站自动签到规则会被移除（所有账号仍支持账号级手动签到）。
func (r *Runner) SyncDomesticRules() error {
	if r == nil || r.pool == nil || r.file == nil {
		return nil
	}
	r.rulesSyncMu.Lock()
	defer r.rulesSyncMu.Unlock()
	pool, err := r.pool.Read()
	if err != nil {
		return err
	}
	store, err := r.file.Read()
	if err != nil {
		return err
	}
	cfg := r.config()
	sites := make(map[string]string, len(pool.Accounts))
	enterprise := make(map[string]bool, len(pool.Accounts))
	for _, account := range pool.Accounts {
		sites[account.ID] = config.NormalizeSite(strutil.First(account.Site, cfg.Site, "domestic"))
		enterprise[account.ID] = billing.IsEnterpriseAccount(account)
	}
	changed := false
	kept := make([]Rule, 0, len(store.Rules))
	for _, rule := range store.Rules {
		if site, ok := sites[rule.AccountID]; ok && (site != "domestic" || enterprise[rule.AccountID]) {
			changed = true
			continue
		}
		kept = append(kept, rule)
	}
	store.Rules = kept
	existing := make(map[string]struct{}, len(store.Rules))
	for _, rule := range store.Rules {
		existing[rule.AccountID] = struct{}{}
	}
	for _, account := range pool.Accounts {
		if sites[account.ID] != "domestic" || enterprise[account.ID] {
			continue
		}
		if _, ok := existing[account.ID]; ok {
			continue
		}
		store.Rules = append(store.Rules, Rule{AccountID: account.ID, Enabled: true, Mode: "human"})
		existing[account.ID] = struct{}{}
		changed = true
		if r.log != nil {
			r.log.Info("checkin: 新国内账号自动加入自动签到", "accountId", account.ID)
		}
	}
	if !changed {
		return nil
	}
	return r.file.Write(store)
}
