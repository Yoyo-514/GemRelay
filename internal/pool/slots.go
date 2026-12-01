package pool

import (
	"errors"
	"fmt"
	"time"

	"gemrelay/internal/config"
)

// RateLimitError 表示所有 IP slot 都达到了限流上限。
// HTTP handler 看到这个错时返回 429 给客户端。
type RateLimitError struct {
	Reason  string // "concurrent" / "rpm" / "rph" / "mixed"（代理间存在不同限制）
	ProxyID int64  // 0 = 直连，-1 = 聚合代理池，正值 = 已绑定代理
}

func (e *RateLimitError) Error() string {
	if e.ProxyID > 0 {
		if e.Reason == "cooling" {
			return fmt.Sprintf("bound proxy #%d is in circuit-breaker cooldown", e.ProxyID)
		}
		return fmt.Sprintf("bound proxy #%d slot full: %s limit reached", e.ProxyID, e.Reason)
	}
	if e.ProxyID == 0 {
		return "direct IP slot full: " + e.Reason + " limit reached (configure proxies to scale)"
	}
	return "all proxy slots full: " + e.Reason + " limit reached"
}

// AcquireSlot 选一个有容量的 slot 给本次请求用。
// 优先级：代理池里有容量的代理 → 直连。
// 容量全满返回 *RateLimitError，全部禁用或熔断返回出口不可用错误。
//
// 调用方拿到 (proxy, ok=true) 必须配 deferred releaseSlot()。
func AcquireSlot(preferProxyID int64) (Proxy, bool, error) {
	rt := config.Runtime()
	if rt.StrictProxyBinding && preferProxyID > 0 {
		if p, bound, err := acquireBoundProxy(preferProxyID, rt.ProxyCooldownMin); bound {
			return p, err == nil, err
		}
	}
	// 1. 先试代理池（如果配了）
	proxyMu.RLock()
	hasProxies := len(proxyCache) > 0
	proxyMu.RUnlock()

	if hasProxies {
		if p, ok, reason := pickProxyPreferring(preferProxyID); ok {
			return p, true, nil
		} else if !rt.FallbackDirect {
			if reason == "unavailable" {
				return Proxy{}, false, errors.New("proxy_unavailable: all configured proxies are disabled or in circuit-breaker cooldown")
			}
			return Proxy{}, false, &RateLimitError{Reason: reason, ProxyID: -1}
		}
		// 代理池里有代理但一个都用不上（限流满 / 全禁用 / 全熔断且没过冷却）。
		// 默认**不退回直连** —— 配了代理池就意味着不想让上游看到本机 IP，
		// 悄悄直连等于把这个前提废掉，而且日志上只是几条普通请求，很难发现。
		// 要可用性优先于隐藏 IP 的部署可以打开 fallback_direct。
		if ok, reason := trySlotAcquire(0); ok {
			config.Logf("[proxy] 代理池无可用出口，本次退回直连（fallback_direct 已开）")
			return Proxy{}, true, nil
		} else {
			return Proxy{}, false, &RateLimitError{Reason: reason, ProxyID: 0}
		}
	}

	// 2. 没配代理池 → 用直连 slot（id=0）
	if ok, reason := trySlotAcquire(0); ok {
		return Proxy{}, true, nil // ProxyID=0 表示直连
	} else {
		return Proxy{}, false, &RateLimitError{Reason: reason, ProxyID: 0}
	}
}

// 删除或手动禁用的代理会解除旧绑定；开启且熔断的代理仍属于原账号。
func acquireBoundProxy(id int64, cooldownMin int) (Proxy, bool, error) {
	proxyMu.RLock()
	defer proxyMu.RUnlock()
	for _, p := range proxyCache {
		if p.ID != id || !p.Enabled {
			continue
		}
		if !proxyUsable(p, time.Now().Unix(), cooldownMin) {
			return p, true, &RateLimitError{Reason: "cooling", ProxyID: id}
		}
		if ok, reason := trySlotAcquire(id); !ok {
			return p, true, &RateLimitError{Reason: reason, ProxyID: id}
		}
		return p, true, nil
	}
	return Proxy{}, false, nil
}

// ReleaseSlot 释放占用。proxyID=0 表示直连。
func ReleaseSlot(proxyID int64) {
	slotRelease(proxyID)
}
