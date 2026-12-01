package gateway

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/cookies"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

// RotateAccount 给一个账号做一次保活：先刷 1PSIDTS，再刷 SIDCC。
// 返回服务端建议的下次间隔，以及这一轮实际刷新的 cookie 名。
func RotateAccount(a pool.CookieAccount) (time.Duration, []string, error) {
	p, ok, err := pool.AcquireSlot(a.ProxyID)
	if !ok {
		return 0, nil, fmt.Errorf("保活拿不到出口: %w", err)
	}
	defer pool.ReleaseSlot(p.ID)
	interval, names, err := rotateAccountOnProxy(a, p)
	if rotateAuthError(err) {
		if probeErr := checkAccountLogin(a, p); probeErr != nil {
			config.Logf("[rotate] 账号 #%d 保活登录态复核: %v", a.ID, probeErr)
		}
	}
	return interval, names, err
}

// rotateAccountOnProxy 复用调用方已占用的出口，避免请求内自愈再次占用限流名额。
func rotateAccountOnProxy(a pool.CookieAccount, p pool.Proxy) (time.Duration, []string, error) {
	proxyURL := p.URL

	cookie := a.Cookie
	var names []string
	var psidtsErr, sidccErr error
	interval := gemini.DefaultRotateInterval

	c2, n, err := gemini.TryRotate1PSIDTS(a.ID, cookie, proxyURL)
	if err != nil {
		psidtsErr = err
		config.Logf("[rotate] 账号 #%d 刷新 1PSIDTS 失败: %v", a.ID, err)
	} else {
		cookie = c2
		names = append(names, n...)
	}

	c3, iv, n2, err := rotateAccountSIDCC(a, cookie, proxyURL)
	if err != nil {
		sidccErr = err
		if !sidccRateLimited(err) {
			config.Logf("[rotate] 账号 #%d SIDCC 保活失败: %v", a.ID, err)
		}
	} else {
		cookie = c3
		names = append(names, n2...)
		if iv > 0 {
			interval = iv
		}
	}

	names = gemini.UniqueKeepOrder(names)
	if cookie != a.Cookie {
		old := a.Cookie
		pool.UpdateAccountCookie(a.ID, cookie)
		gemini.InvalidateXSRF(old)
	}
	if len(names) > 0 {
		config.Logf("[rotate] 账号 #%d 刷新了 %s", a.ID, strings.Join(names, ", "))
	}
	// 一路拿到新凭据就算续命成功；两路都没有刷新时优先返回需要复核的认证错误。
	if cookie == a.Cookie && len(names) == 0 {
		if rotateAuthError(sidccErr) {
			return 0, nil, sidccErr
		}
		if psidtsErr != nil {
			return 0, nil, psidtsErr
		}
		if sidccErr != nil {
			return 0, nil, sidccErr
		}
	}
	pool.BindAccountProxy(a.ID, a.ProxyID, p.ID)
	return interval, names, nil
}

func rotateAuthError(err error) bool {
	var status *gemini.RotationStatusError
	return errors.As(err, &status) && (status.Status == http.StatusUnauthorized || status.Status == http.StatusForbidden)
}

type sidccAccountKey struct {
	id       int64
	authUser int
	identity [sha256.Size]byte
}

var (
	sidccMu         sync.Mutex
	sidccResumeAt   = map[sidccAccountKey]time.Time{}
	errSIDCCBackoff = errors.New("SIDCC 正在退避")
)

func sidccRateLimited(err error) bool {
	var status *gemini.RotationStatusError
	return errors.Is(err, errSIDCCBackoff) || (errors.As(err, &status) && status.Status == http.StatusTooManyRequests)
}

func rotateAccountSIDCC(a pool.CookieAccount, cookie, proxyURL string) (string, time.Duration, []string, error) {
	key := sidccAccountKey{a.ID, a.AuthUser, sha256.Sum256([]byte(cookies.CookieIdentity(a.Cookie)))}
	sidccMu.Lock()
	remaining := time.Until(sidccResumeAt[key])
	sidccMu.Unlock()
	if remaining > 0 {
		return cookie, 0, nil, fmt.Errorf("%w（%s 后再试）", errSIDCCBackoff, remaining.Round(time.Second))
	}
	updated, interval, names, err := gemini.RotateSIDCC(cookie, proxyURL)
	var status *gemini.RotationStatusError
	if errors.As(err, &status) && status.Status == http.StatusTooManyRequests {
		now := time.Now()
		sidccMu.Lock()
		for k, until := range sidccResumeAt {
			if !until.After(now) {
				delete(sidccResumeAt, k)
			}
		}
		until := now.Add(status.RetryAfter)
		if until.After(sidccResumeAt[key]) {
			sidccResumeAt[key] = until
		}
		sidccMu.Unlock()
		config.Logf("[rotate] 账号 #%d SIDCC 限流，%s 后再试", a.ID, status.RetryAfter)
	}
	return updated, interval, names, err
}

// RotateAllAccounts 给池子里每个启用的账号做一次保活，返回下次该等多久。
func RotateAllAccounts() time.Duration {
	next := gemini.DefaultRotateInterval
	for _, a := range pool.AccountList() {
		if a.Status != "enabled" {
			continue
		}
		iv, _, err := RotateAccount(a)
		if err != nil {
			if !sidccRateLimited(err) {
				config.Logf("[rotate] 账号 #%d 保活失败: %v", a.ID, err)
			}
			continue
		}
		if iv > 0 {
			next = iv
		}
	}
	return next
}
