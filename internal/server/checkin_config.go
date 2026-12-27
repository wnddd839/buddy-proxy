package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/wnddd839/codebuddy-proxy/internal/checkin"
	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/gateway"
	"github.com/wnddd839/codebuddy-proxy/internal/httputil"
)

type checkinConfigUpdate struct {
	Auto                bool            `json:"auto"`
	Rules               *[]checkin.Rule `json:"rules"`
	AllowDirectFallback *bool           `json:"allowDirectFallback"`
	CheckinRetryMin     *int            `json:"checkinRetryMin"`
	CheckinRetryMax     *int            `json:"checkinRetryMax"`
	GrowthRedeem        *bool           `json:"growthRedeem"`
	GrowthActivity      *bool           `json:"growthActivity"`
}

// handleCheckinConfigUpdate saves the check-in config as one serialized
// transaction: auto-sync/save cannot interleave, and any mid-way failure rolls
// the earlier steps (rules file, .env, in-memory flags) back.
func (s *Server) handleCheckinConfigUpdate(w http.ResponseWriter, r *http.Request) {
	var body checkinConfigUpdate
	if err := httputil.ReadJSONLimited(r, &body, s.maxJSONBodyBytes); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// 空 {} 或缺 rules 字段绝不能静默清空整张规则表；要清空请显式传 "rules":[]。
	if body.Rules == nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 rules（清空规则请显式传 rules: []）"})
		return
	}
	b := s.Checkin
	if b == nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "checkin runner unavailable"})
		return
	}

	// Serialize with server-triggered SyncDomesticRules calls.
	s.checkinMu.Lock()
	defer s.checkinMu.Unlock()
	// Hold the .env lock across all env writes + rollback so other admin
	// endpoints cannot observe or interleave with a partially applied save.
	s.envMu.Lock()
	defer s.envMu.Unlock()

	priorRules, err := b.Rules()
	if err != nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "error": "读取现有签到规则失败，已拒绝保存：" + err.Error(),
		})
		return
	}
	envPath := config.ResolveEnvFilePath()
	priorEnv, envErr := os.ReadFile(envPath)
	envExisted := true
	if envErr != nil {
		if os.IsNotExist(envErr) {
			envExisted = false
		} else {
			httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{
				"ok": false, "error": "读取 .env 失败，已拒绝保存：" + envErr.Error(),
			})
			return
		}
	}
	priorAuto := b.Auto()
	priorGrowthRedeem := b.GrowthRedeem()
	priorGrowthActivity := b.GrowthActivity()
	priorCfg := s.Svc.Config()
	priorSwitches := gateway.BehaviorSwitches{
		CheckinAllowDirectFallback: priorCfg.CheckinAllowDirectFallback,
		QuotaFloorCredits:          priorCfg.QuotaFloorCredits,
		CheckinRetryInterval:       priorCfg.CheckinRetryInterval,
		CheckinRetryMax:            priorCfg.CheckinRetryMax,
	}

	rulesApplied := false
	autoApplied := false
	behaviorApplied := false
	redeemApplied := false
	activityApplied := false

	rollback := func() {
		if activityApplied {
			if err := b.SetGrowthActivity(priorGrowthActivity); err != nil {
				s.Svc.Log.Warn("checkin: 回滚 growthActivity 失败", "error", err)
			}
		}
		if redeemApplied {
			if err := b.SetGrowthRedeem(priorGrowthRedeem); err != nil {
				s.Svc.Log.Warn("checkin: 回滚 growthRedeem 失败", "error", err)
			}
		}
		if behaviorApplied {
			s.Svc.SetBehaviorSwitches(priorSwitches)
			_ = os.Setenv("CODEBUDDY_PROXY_CHECKIN_ALLOW_DIRECT_FALLBACK", strconv.FormatBool(priorSwitches.CheckinAllowDirectFallback))
			_ = os.Setenv("CODEBUDDY_PROXY_CHECKIN_RETRY_INTERVAL_MS", strconv.FormatInt(priorSwitches.CheckinRetryInterval.Milliseconds(), 10))
			_ = os.Setenv("CODEBUDDY_PROXY_CHECKIN_RETRY_MAX", strconv.Itoa(priorSwitches.CheckinRetryMax))
		}
		if autoApplied {
			if err := b.SetAuto(priorAuto); err != nil {
				s.Svc.Log.Warn("checkin: 回滚 auto 失败", "error", err)
			}
		}
		if rulesApplied {
			if err := b.SetRules(priorRules); err != nil {
				s.Svc.Log.Warn("checkin: 回滚签到规则失败", "error", err)
			}
		}
		// Restore the exact previous .env bytes after best-effort in-memory rollback.
		if envExisted {
			if err := os.MkdirAll(filepath.Dir(envPath), 0o755); err == nil {
				if err := os.WriteFile(envPath, priorEnv, 0o600); err != nil {
					s.Svc.Log.Warn("checkin: 回滚 .env 失败", "error", err)
				}
			} else {
				s.Svc.Log.Warn("checkin: 回滚 .env 目录失败", "error", err)
			}
		} else if err := os.Remove(envPath); err != nil && !os.IsNotExist(err) {
			s.Svc.Log.Warn("checkin: 回滚 .env 删除失败", "error", err)
		}
	}

	fail := func(status int, step string, err error) {
		rollback()
		if s.Svc != nil && s.Svc.Log != nil {
			s.Svc.Log.Warn("checkin: 保存配置失败，已回滚", "step", step, "error", err)
		}
		httputil.WriteJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
	}

	if err := b.SetRules(checkin.Store{Rules: *body.Rules}); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	rulesApplied = true
	if err := b.SetAuto(body.Auto); err != nil {
		fail(http.StatusInternalServerError, "auto", err)
		return
	}
	autoApplied = true
	if err := s.saveBehaviorSwitchesLocked(body.AllowDirectFallback, body.CheckinRetryMin, body.CheckinRetryMax); err != nil {
		fail(http.StatusInternalServerError, "behavior", err)
		return
	}
	behaviorApplied = body.AllowDirectFallback != nil || body.CheckinRetryMin != nil || body.CheckinRetryMax != nil
	if body.GrowthRedeem != nil {
		if err := b.SetGrowthRedeem(*body.GrowthRedeem); err != nil {
			fail(http.StatusInternalServerError, "growthRedeem", err)
			return
		}
		redeemApplied = true
	}
	if body.GrowthActivity != nil {
		if err := b.SetGrowthActivity(*body.GrowthActivity); err != nil {
			fail(http.StatusInternalServerError, "growthActivity", err)
			return
		}
		activityApplied = true
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"auto":           body.Auto,
		"growthRedeem":   b.GrowthRedeem(),
		"growthActivity": b.GrowthActivity(),
	})
}

// syncDomesticCheckinRules serializes admin-triggered auto-sync with saves so
// a stale sync snapshot cannot overwrite a concurrent user save.
func (s *Server) syncDomesticCheckinRules() error {
	if s.Checkin == nil {
		return nil
	}
	s.checkinMu.Lock()
	defer s.checkinMu.Unlock()
	return s.Checkin.SyncDomesticRules()
}
