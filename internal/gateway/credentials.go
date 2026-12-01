package gateway

import (
	"fmt"

	"gemrelay/internal/config"
	"gemrelay/internal/cookies"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

// loadCookie reads the cookie file (Netscape one-line format or JSON).
// loadCookie 返回 (cookie 串, SAPISID)。只有旁路探测在用 —— 正式请求那条路
// 在 streamGenerate 里自己挑号，因为它还要挨个换号和绑定出口。
//
// cookie 只有 cookie 池一个来源：挑一个 enabled 账号（最久未用优先，自动轮转
// 分散单 IP 上限）。池空 = 匿名。原来那条「池空回落单 cookie」的路径已经取消，
// 它的值在启动时被 seedCookiesFromConfig 并进池子了。
//
// 第三个返回值是池里那条记录的 ID，请求结束后拿它调 markCookieByStatus 回写健康度。
func loadCookie() (cookie, sapisid string, authUser int) {
	if a, ok := PickCookieAccount(nil); ok {
		return a.Cookie, cookies.SAPISID(a.Cookie), a.AuthUser
	}
	return "", "", 0
}

// accountXSRF 在账号确实失去登录态时才尝试原出口刷新，避免把网络错误记成死号。
func accountXSRF(account pool.CookieAccount, proxy pool.Proxy) (pool.CookieAccount, string, error) {
	token, err := gemini.GetXSRF(account.Cookie, proxy.URL, account.AuthUser)
	if err == nil || !gemini.IsLoginError(err) {
		return account, token, err
	}
	if _, _, rotateErr := rotateAccountOnProxy(account, proxy); rotateErr != nil {
		return account, "", err
	}
	fresh := pool.AccountByID(account.ID)
	if fresh == nil || fresh.Status != "enabled" || fresh.AuthUser != account.AuthUser ||
		cookies.CookieIdentity(fresh.Cookie) != cookies.CookieIdentity(account.Cookie) {
		return account, "", fmt.Errorf("account #%d changed during credential refresh", account.ID)
	}
	token, err = gemini.GetXSRF(fresh.Cookie, proxy.URL, fresh.AuthUser)
	if err == nil {
		config.Logf("[cookie] 账号 #%d 轮转后恢复可用", fresh.ID)
	}
	return *fresh, token, err
}
