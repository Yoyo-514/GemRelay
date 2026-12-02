package gemini

import (
	"context"
	"math"
	"sync"
	"time"
)

const (
	accountTierTTL      = 12 * time.Hour
	accountTierRetryTTL = 10 * time.Minute
)

type accountTierEntry struct {
	tier    int
	expires time.Time
}

var (
	accountTierMu    sync.Mutex
	accountTierCache = map[string]accountTierEntry{}
)

// ApplyPaidAccountSlot 补齐已确认付费的 mode 1/6 普通 StreamGenerate 请求。
// 已登记的媒体工具及 mode 3/8 保留基础 payload 的行为。
func ApplyPaidAccountSlot(ctx context.Context, inner []any, mc ModelConfig, cookie, xsrf, proxyURL string, authUser int) {
	if cookie == "" || xsrf == "" || mc.Tool != 0 || ModelThinkingValue(mc) != thinkingNormal {
		return
	}
	mode := mc.WireMode(true)
	if (mode == 1 || mode == 6) && lookupAccountTier(ctx, cookie, xsrf, proxyURL, authUser) > 1 {
		inner[49] = PersistentConversationTool
	}
}

func lookupAccountTier(ctx context.Context, cookie, xsrf, proxyURL string, authUser int) int {
	key := xsrfKey(cookie, authUser)
	now := time.Now()
	accountTierMu.Lock()
	if entry, ok := accountTierCache[key]; ok && now.Before(entry.expires) {
		accountTierMu.Unlock()
		return entry.tier
	}
	for k, entry := range accountTierCache {
		if !now.Before(entry.expires) {
			delete(accountTierCache, k)
		}
	}
	accountTierMu.Unlock()

	raw, err := fetchUsageBody(ctx, cookie, xsrf, proxyURL, authUser)
	if ctx.Err() != nil {
		return 0
	}
	entry := accountTierEntry{expires: time.Now().Add(accountTierRetryTTL)}
	if err == nil {
		if tier := parseAccountTier(raw); tier > 0 {
			entry = accountTierEntry{tier: tier, expires: time.Now().Add(accountTierTTL)}
		}
	}
	accountTierMu.Lock()
	// 并发查询失败时保留同一凭据已经成功写入的档位。
	if newer := accountTierCache[key]; newer.tier > 0 && entry.tier == 0 {
		entry = newer
	} else {
		accountTierCache[key] = entry
	}
	accountTierMu.Unlock()
	return entry.tier
}

// 用量 RPC 的顶层第一个整数是账号档位；额度窗口内的数字不参与判断。
func parseAccountTier(raw string) int {
	for _, payload := range usagePayloads(raw) {
		if tier, ok := payload[0].(float64); ok && tier > 0 && tier <= math.MaxInt32 && tier == math.Trunc(tier) {
			return int(tier)
		}
	}
	return 0
}
