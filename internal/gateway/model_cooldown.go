package gateway

import (
	"errors"
	"sync"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

type modelCooldownKey struct {
	accountID int64
	authUser  int
	group     string
}

var modelCooldowns = struct {
	sync.Mutex
	entries map[modelCooldownKey]ModelDowngradeError
}{entries: map[modelCooldownKey]ModelDowngradeError{}}

func coolAccountModel(mc gemini.ModelConfig, res *gemini.StreamResult, mismatch *ModelDowngradeError) {
	minutes := config.Runtime().StrictModelCooldownMin
	if res.AccountID == 0 || minutes == 0 {
		return
	}
	now := time.Now()
	mismatch.RetryAt = now.Add(time.Duration(minutes) * time.Minute)
	key := modelCooldownKey{res.AccountID, res.AuthUser, mc.ModelGroup()}
	modelCooldowns.Lock()
	defer modelCooldowns.Unlock()
	for k, v := range modelCooldowns.entries {
		if !v.RetryAt.After(now) {
			delete(modelCooldowns.entries, k)
		}
	}
	modelCooldowns.entries[key] = *mismatch
}

// 冷却过滤先于额度评分；全被排除时返回最早的已知恢复时间。
func pickModelAccount(skip map[int64]bool, mc gemini.ModelConfig) (*pool.CookieAccount, error) {
	if mc.Tool == gemini.ToolVideo {
		a, ok := pickCookieAccount(skip, func(a pool.CookieAccount) bool { return !videoAccountCooling(a) })
		if !ok {
			if exhausted := VideoPoolQuotaError(); exhausted != nil {
				return nil, exhausted
			}
		}
		return a, nil
	}
	rt := config.Runtime()
	if !rt.StrictModel || rt.StrictModelCooldownMin == 0 || mc.Tool != 0 {
		a, _ := PickCookieAccount(skip)
		return a, nil
	}
	now := time.Now()
	group := mc.ModelGroup()
	cooling := map[modelCooldownKey]ModelDowngradeError{}
	modelCooldowns.Lock()
	for key, entry := range modelCooldowns.entries {
		if !entry.RetryAt.After(now) {
			delete(modelCooldowns.entries, key)
			continue
		}
		if key.group == group {
			cooling[key] = entry
		}
	}
	modelCooldowns.Unlock()
	var earliest *ModelDowngradeError
	a, ok := pickCookieAccount(skip, func(a pool.CookieAccount) bool {
		key := modelCooldownKey{a.ID, a.AuthUser, group}
		entry, found := cooling[key]
		if !found {
			return true
		}
		if earliest == nil || entry.RetryAt.Before(earliest.RetryAt) {
			entry.Requested = mc.Desc
			earliest = &entry
		}
		return false
	})
	if ok {
		return a, nil
	}
	if earliest != nil {
		return nil, earliest
	}
	return nil, nil
}

// 只有全部启用账号的目标模型都冷却时才建议等待；预算用尽而仍有候选时可立即重试。
func finishModelError(mc gemini.ModelConfig, err error) {
	var mismatch *ModelDowngradeError
	if !errors.As(err, &mismatch) {
		return
	}
	mismatch.RetryAt = time.Time{}
	rt := config.Runtime()
	if !rt.StrictModel || rt.StrictModelCooldownMin == 0 {
		return
	}
	accounts := pool.AccountList()
	now := time.Now()
	var earliest time.Time
	modelCooldowns.Lock()
	defer modelCooldowns.Unlock()
	for _, a := range accounts {
		if a.Status != "enabled" {
			continue
		}
		entry, ok := modelCooldowns.entries[modelCooldownKey{a.ID, a.AuthUser, mc.ModelGroup()}]
		if !ok || !entry.RetryAt.After(now) {
			return
		}
		if earliest.IsZero() || entry.RetryAt.Before(earliest) {
			earliest = entry.RetryAt
		}
	}
	mismatch.RetryAt = earliest
}

// 一个请求共享账号预算，XSRF 与模型降级换号都使用 tried。
type accountAttempts struct {
	tried           map[int64]bool
	lastErr         error
	retryVideoQuota bool
}

func (a *accountAttempts) pick(mc gemini.ModelConfig) (*pool.CookieAccount, error) {
	next, err := pickModelAccount(a.tried, mc)
	if err != nil {
		if boundProxyLimited(a.lastErr) {
			return nil, a.lastErr
		}
		return nil, err
	}
	if next == nil && a.lastErr != nil {
		var mismatch *ModelDowngradeError
		if mc.Tool == gemini.ToolVideo || errors.As(a.lastErr, &mismatch) || boundProxyLimited(a.lastErr) || !config.Runtime().FallbackAnon {
			return nil, a.lastErr
		}
	}
	return next, nil
}
func (a *accountAttempts) retry(mc gemini.ModelConfig, res *gemini.StreamResult, err error) bool {
	var mismatch *ModelDowngradeError
	var quota *gemini.VideoQuotaError
	if errors.As(err, &mismatch) {
		coolAccountModel(mc, res, mismatch)
	} else if !(a.retryVideoQuota && errors.As(err, &quota)) && !gemini.IsLoginError(err) && !boundProxyLimited(err) {
		return false
	}
	a.lastErr = err
	return res.AccountID > 0 && res.Emitted == "" && res.EmittedReasoning == "" && len(a.tried) < gemini.MaxCookieTries
}

func boundProxyLimited(err error) bool {
	var limited *pool.RateLimitError
	return errors.As(err, &limited) && limited.ProxyID > 0
}
