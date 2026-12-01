package gateway

import (
	"sync"
	"time"

	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

const (
	videoQuotaWindow           = 5 * time.Hour
	videoQuotaFallbackCooldown = time.Hour
	videoQuotaMaxCooldown      = videoQuotaWindow + time.Hour
)

type videoQuotaKey struct {
	accountID int64
	authUser  int
	identity  videoCookieIdentity
}

var videoCooldowns = struct {
	sync.Mutex
	entries map[videoQuotaKey]gemini.VideoQuotaError
}{entries: map[videoQuotaKey]gemini.VideoQuotaError{}}

func videoCooldownKey(a pool.CookieAccount) videoQuotaKey {
	return videoQuotaKey{a.ID, a.AuthUser, videoIdentity(a.Cookie)}
}

// markVideoQuota 记录本轮额度拒绝，区分网页给出的时间与本地估算。
func markVideoQuota(accountID int64, authUser int, cookie string, reset int64) *gemini.VideoQuotaError {
	now := time.Now()
	entry := gemini.VideoQuotaError{ResetAt: reset}
	if reset <= now.Unix() || reset > now.Add(videoQuotaMaxCooldown).Unix() {
		entry.ResetAt, entry.Estimated = now.Add(videoQuotaFallbackCooldown).Unix(), true
	}
	key := videoQuotaKey{accountID, authUser, videoIdentity(cookie)}
	videoCooldowns.Lock()
	defer videoCooldowns.Unlock()
	for k, v := range videoCooldowns.entries {
		if v.ResetAt <= now.Unix() {
			delete(videoCooldowns.entries, k)
		}
	}
	if old, ok := videoCooldowns.entries[key]; ok && !old.Estimated && entry.Estimated {
		return &old
	}
	videoCooldowns.entries[key] = entry
	return &entry
}

func videoAccountCooling(a pool.CookieAccount) bool {
	key := videoCooldownKey(a)
	videoCooldowns.Lock()
	defer videoCooldowns.Unlock()
	return videoCooldowns.entries[key].ResetAt > time.Now().Unix()
}

// VideoPoolQuotaError 仅在所有启用的登录身份都进入视频冷却时报告最早恢复时间。
func VideoPoolQuotaError() *gemini.VideoQuotaError {
	accounts := pool.AccountList()
	now := time.Now().Unix()
	var soonest gemini.VideoQuotaError
	videoCooldowns.Lock()
	defer videoCooldowns.Unlock()
	for _, a := range accounts {
		if a.Status != "enabled" {
			continue
		}
		entry := videoCooldowns.entries[videoCooldownKey(a)]
		if entry.ResetAt <= now {
			return nil
		}
		if soonest.ResetAt == 0 || entry.ResetAt < soonest.ResetAt || (entry.ResetAt == soonest.ResetAt && soonest.Estimated) {
			soonest = entry
		}
	}
	if soonest.ResetAt == 0 {
		return nil
	}
	soonest.PoolExhausted = true
	return &soonest
}
