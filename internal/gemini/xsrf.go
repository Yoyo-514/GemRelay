package gemini

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"

	"gemrelay/internal/cookies"
	"gemrelay/internal/transport"
)

// Gemini 在带登录 cookie 时要求 batchexecute 请求多带一个表单字段 at（XSRF token），
// 不带就直接 400，响应体形如 [["er",...,400,...,[{"48448350":["xsrf", ...]}]]]。
// 匿名请求不需要它，所以这个坑一直没暴露——一挂上有效 cookie，所有请求立刻全挂。
//
// token 来自 /app 页面 HTML 里的 "SNlM0e":"<token>:<毫秒时间戳>"，跟 cookie 会话
// 绑定，所以按 cookie 分别缓存。实测同一 token 可以复用，过期后服务端还是回 xsrf
// 错误，调用方拿到这个错要 invalidate 再取一次。
var (
	xsrfMu    sync.Mutex
	xsrfCache = map[string]xsrfEntry{}
)

type xsrfEntry struct {
	token      string
	pushID     string // 上传文件用的 Push-ID 头
	pctx       string // 上传文件用的 X-Client-Pctx 头
	fetched    time.Time
	refreshing bool
}

// 命中快过期的登录态缓存时提前刷新，缓存过期后同步抓取。
const (
	xsrfTTL        = 20 * time.Minute
	xsrfRefreshAge = 15 * time.Minute
)

var snlm0eRe = regexp.MustCompile(`"SNlM0e":"([^"]{10,200})"`)

var errNotSignedIn = errors.New("no SNlM0e in page (cookie expired or not signed in)")

// AppPageStatusError 保留页面状态与重定向 host/path，查询参数不进入诊断信息。
type AppPageStatusError struct {
	Status      int
	Location    string
	MissingOSID bool
}

func (e *AppPageStatusError) Error() string {
	msg := fmt.Sprintf("fetch /app: HTTP %d", e.Status)
	if e.Location != "" {
		msg += " -> " + e.Location
	}
	if e.MissingOSID {
		msg += " (cookie 缺 OSID)"
	}
	return msg
}

func newAppPageStatusError(status int, location, cookie string) *AppPageStatusError {
	e := &AppPageStatusError{Status: status}
	if u, err := url.Parse(location); err == nil {
		e.Location = u.Host + u.Path
		e.MissingOSID = status >= 300 && status < 400 && u.Hostname() == "accounts.google.com" && cookie != "" && cookies.Value(cookie, "OSID") == ""
	}
	return e
}

// IsLoginError 识别账号登录失效，供生成与检测统一回写健康度。
func IsLoginError(err error) bool {
	if errors.Is(err, errNotSignedIn) {
		return true
	}
	var status *AppPageStatusError
	if !errors.As(err, &status) {
		return false
	}
	host, _, _ := strings.Cut(status.Location, "/")
	return status.Status == 401 || status.Status == 403 ||
		(status.Status >= 300 && status.Status < 400 && host == "accounts.google.com")
}

// 上传要的两个页面参数，跟 XSRF token 同页取，省一次页面请求。
var pushIDRe = regexp.MustCompile(`"qKIAYe":"([^"]{4,400})"`)

var pctxRe = regexp.MustCompile(`"Ylro7b":"([^"]{4,400})"`)

// cookieKey 用 cookie 的短摘要当缓存键，避免把整串凭证塞进 map key。
func cookieKey(cookie string) string {
	sum := sha1.Sum([]byte(cookie))
	return hex.EncodeToString(sum[:8])
}

func xsrfKey(cookie string, authUser int) string {
	return cookieKey(cookie) + "/" + strconv.Itoa(authUser)
}

// InvalidateXSRF 丢掉某个 cookie 的缓存 token，下次取会重新抓页面。
func InvalidateXSRF(cookie string) {
	if cookie == "" {
		return
	}
	xsrfMu.Lock()
	for index := 0; index <= 9; index++ {
		delete(xsrfCache, xsrfKey(cookie, index))
	}
	xsrfMu.Unlock()
}

// GetXSRF 取该 cookie 对应的 XSRF token；命中缓存且没过期就直接返回。
// cookie 为空（匿名）时返回空串——匿名请求不需要这个字段。
func GetXSRF(cookie, proxyURL string, authUser int) (string, error) {
	if cookie == "" {
		return "", nil
	}
	return getXSRF(xsrfKey(cookie, authUser), func() (xsrfEntry, error) {
		return fetchAppTokens(cookie, proxyURL, authUser)
	})
}

func getXSRF(key string, fetch func() (xsrfEntry, error)) (string, error) {
	xsrfMu.Lock()
	if e, ok := xsrfCache[key]; ok && time.Since(e.fetched) < xsrfTTL {
		if !e.refreshing && time.Since(e.fetched) >= xsrfRefreshAge {
			e.refreshing = true
			xsrfCache[key] = e
			go refreshXSRF(key, e.fetched, fetch)
		}
		xsrfMu.Unlock()
		return e.token, nil
	}
	xsrfMu.Unlock()
	e, err := fetch()
	if err != nil {
		return "", err
	}
	if e.token == "" {
		return "", errNotSignedIn
	}
	xsrfMu.Lock()
	xsrfCache[key] = e
	xsrfMu.Unlock()
	return e.token, nil
}

func refreshXSRF(key string, started time.Time, fetch func() (xsrfEntry, error)) {
	fresh, err := fetch()
	xsrfMu.Lock()
	defer xsrfMu.Unlock()
	current, ok := xsrfCache[key]
	if !ok || !current.fetched.Equal(started) {
		return // 失效或已替换的条目不能被旧刷新写回。
	}
	if err == nil && fresh.token != "" {
		xsrfCache[key] = fresh
		return
	}
	current.refreshing = false
	xsrfCache[key] = current
}

// getUploadTokens 只要求页面提供上传凭据，不要求 XSRF；不完整的登录态条目不写入缓存。
func getUploadTokens(cookie, proxyURL string, authUser int) (pushID, pctx string, err error) {
	key := xsrfKey(cookie, authUser)
	xsrfMu.Lock()
	if e, ok := xsrfCache[key]; ok && e.pushID != "" && time.Since(e.fetched) < xsrfTTL {
		xsrfMu.Unlock()
		return e.pushID, e.pctx, nil
	}
	xsrfMu.Unlock()
	e, err := fetchAppTokens(cookie, proxyURL, authUser)
	if err != nil {
		return "", "", err
	}
	if e.pushID == "" {
		return "", "", fmt.Errorf("页面里没有 push_id，无法上传")
	}
	if e.token != "" || cookie == "" {
		xsrfMu.Lock()
		xsrfCache[key] = e
		xsrfMu.Unlock()
	}
	return e.pushID, e.pctx, nil
}

// fetchAppPage 抓 gemini.google.com/app 的 HTML。
// 走跟主请求相同的出口：配了代理走 stdlib，没配走 tls-client，
// 免得页面里取到的 token 和后续请求来自两个不同 IP。
// cookie 传空串就是匿名抓（页面照样返回，只是没有登录态字段）。
func fetchAppPage(cookie, proxyURL string, authUser int) ([]byte, error) {
	pageURL := AccountBase(authUser) + "/app"
	applyHeaders := func(target *url.URL, headers map[string][]string) {
		transport.ApplyAppNavigationHeaders(target, headers)
		if cookie != "" {
			http.Header(headers).Set("Cookie", cookie)
		}
	}

	var body []byte
	if proxyURL != "" {
		req, err := http.NewRequest("GET", pageURL, nil)
		if err != nil {
			return nil, err
		}
		applyHeaders(req.URL, req.Header)
		resp, err := transport.ProxyClient(proxyURL).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, newAppPageStatusError(resp.StatusCode, resp.Header.Get("Location"), cookie)
		}
		body, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
	} else {
		req, err := fhttp.NewRequest("GET", pageURL, nil)
		if err != nil {
			return nil, err
		}
		applyHeaders(req.URL, req.Header)
		resp, err := transport.TLSClient().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, newAppPageStatusError(resp.StatusCode, resp.Header.Get("Location"), cookie)
		}
		body, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

// fetchAppTokens 抓一次 /app 页面，把三个 token 一起抠出来。
func fetchAppTokens(cookie, proxyURL string, authUser int) (xsrfEntry, error) {
	body, err := fetchAppPage(cookie, proxyURL, authUser)
	if err != nil {
		return xsrfEntry{}, err
	}
	e := xsrfEntry{fetched: time.Now()}
	if m := snlm0eRe.FindSubmatch(body); m != nil {
		e.token = string(m[1])
	}
	if p := pushIDRe.FindSubmatch(body); p != nil {
		e.pushID = string(p[1])
	}
	if p := pctxRe.FindSubmatch(body); p != nil {
		e.pctx = string(p[1])
	}
	return e, nil
}

// IsXSRFError 判断上游 400 是不是 XSRF token 的问题。
// 响应体形如：[["er",null,...,400,...,[{"48448350":["xsrf","<新token>",...]}]]]
func IsXSRFError(raw string) bool {
	return strings.Contains(raw, `"xsrf"`)
}
