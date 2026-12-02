package transport

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"

	"gemrelay/internal/config"
)

var (
	clientCache struct {
		profile string
		timeout int
		client  tls_client.HttpClient
	}
	clientCacheMu sync.Mutex
)

// ResolveProfile maps a config string to a tls-client ClientProfile.
// Defaults to Chrome_146 (matches Python v2's curl_cffi chrome146).
func ResolveProfile(name string) profiles.ClientProfile {
	switch strings.ToLower(name) {
	case "chrome_120":
		return profiles.Chrome_120
	case "chrome_124":
		return profiles.Chrome_124
	case "chrome_131":
		return profiles.Chrome_131
	case "chrome_133":
		return profiles.Chrome_133
	case "chrome_144":
		return profiles.Chrome_144
	case "chrome_146", "chrome146":
		return profiles.Chrome_146
	case "firefox_120":
		return profiles.Firefox_120
	case "firefox_123":
		return profiles.Firefox_123
	case "firefox", "firefox_147", "firefox147", "zen":
		return profiles.Firefox_147
	case "safari_16_0":
		return profiles.Safari_16_0
	case "safari_ios_17_0":
		return profiles.Safari_IOS_17_0
	default:
		return profiles.Chrome_146
	}
}

// getTLSClient returns a tls-client (Chrome 146 fingerprint) for direct connections only.
// For proxied connections we use stdlib (see getStdlibClient) — tls-client's SOCKS5
// implementation is fragile compared to net/http.
func TLSClient() tls_client.HttpClient {
	clientCacheMu.Lock()
	defer clientCacheMu.Unlock()

	runtime := config.Runtime()
	if clientCache.client != nil {
		if clientCache.profile == runtime.Impersonate && clientCache.timeout == runtime.RequestTimeout {
			return clientCache.client
		}
		clientCache.client.CloseIdleConnections()
	}
	opts := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(runtime.RequestTimeout),
		tls_client.WithClientProfile(ResolveProfile(runtime.Impersonate)),
		tls_client.WithNotFollowRedirects(),
	}
	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), opts...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[client] tls-client init failed: %v\n", err)
		os.Exit(1)
	}
	clientCache.profile = runtime.Impersonate
	clientCache.timeout = runtime.RequestTimeout
	clientCache.client = client
	return client
}

var (
	stdlibClientCache   = map[string]*http.Client{}
	stdlibClientCacheMu sync.Mutex
)

// getStdlibClient returns an http.Client routed through proxyURL.
// proxyURL must not be empty (caller checks).
func ProxyClient(proxyURL string) *http.Client {
	stdlibClientCacheMu.Lock()
	defer stdlibClientCacheMu.Unlock()

	timeout := time.Duration(config.Runtime().RequestTimeout) * time.Second
	if cached := stdlibClientCache[proxyURL]; cached != nil {
		if cached.Timeout == timeout {
			return cached
		}
		cached.CloseIdleConnections()
	}
	t := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 20,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  false,
		// 走代理时不强求 HTTP/2，部分代理不支持。
		ForceAttemptHTTP2: false,
	}
	if u, err := url.Parse(proxyURL); err == nil {
		t.Proxy = http.ProxyURL(u)
	}
	c := &http.Client{
		Timeout:   timeout,
		Transport: t,
		// 跟 tls-client 一致：不自动跟随重定向（302 是诊断信号）
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	stdlibClientCache[proxyURL] = c
	return c
}

// ChromeUA 是默认 Chrome 146 的应用层 UA 模板。
const ChromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Safari/537.36"

// ApplyBrowserHeaders 同时供 stdlib / fhttp 使用，浏览器家族和版本取自实际解析的 TLS 配置。
// 走代理仍使用 stdlib TLS；这里只统一应用层标识，不宣称能改变代理路径的 TLS 指纹。
func ApplyBrowserHeaders(headers map[string][]string) {
	applyBrowserHeaders(headers, "same-origin")
}

// ApplyBrowserRequestHeaders 按从 Gemini 页面发出的请求计算目标站点关系。
func ApplyBrowserRequestHeaders(target *url.URL, headers map[string][]string) {
	site := "cross-site"
	if target.Scheme == "https" {
		host := strings.ToLower(target.Hostname())
		switch {
		case host == "gemini.google.com" && (target.Port() == "" || target.Port() == "443"):
			site = "same-origin"
		case host == "google.com" || strings.HasSuffix(host, ".google.com"):
			site = "same-site"
		}
	}
	applyBrowserHeaders(headers, site)
}

// ApplyAppNavigationHeaders 用于从浏览器地址栏打开 Gemini /app 的页面请求。
func ApplyAppNavigationHeaders(target *url.URL, headers map[string][]string) {
	ApplyBrowserRequestHeaders(target, headers)
	h := http.Header(headers)
	h.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	h.Set("Accept-Language", "en-US,en;q=0.9")
	h.Set("Upgrade-Insecure-Requests", "1")
	h.Set("Sec-Fetch-Dest", "document")
	h.Set("Sec-Fetch-Mode", "navigate")
	h.Set("Sec-Fetch-Site", "none")
}

func applyBrowserHeaders(headers map[string][]string, site string) {
	h := http.Header(headers)
	id := ResolveProfile(config.Runtime().Impersonate).GetClientHelloId()
	for _, key := range []string{"Sec-CH-UA", "Sec-CH-UA-Mobile", "Sec-CH-UA-Platform"} {
		h.Del(key)
	}
	switch id.Client {
	case "Firefox":
		h.Set("User-Agent", fmt.Sprintf("Mozilla/5.0 (X11; Linux x86_64; rv:%s.0) Gecko/20100101 Firefox/%s.0", id.Version, id.Version))
	case "Safari":
		h.Set("User-Agent", fmt.Sprintf("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/%s Safari/605.1.15", id.Version))
	case "iOS":
		osVersion := strings.ReplaceAll(id.Version, ".", "_")
		h.Set("User-Agent", fmt.Sprintf("Mozilla/5.0 (iPhone; CPU iPhone OS %s like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/%s Mobile/15E148 Safari/604.1", osVersion, id.Version))
	default:
		h.Set("User-Agent", strings.Replace(ChromeUA, "Chrome/146.", "Chrome/"+id.Version+".", 1))
		h.Set("Sec-CH-UA", fmt.Sprintf(`"Chromium";v="%s", "Google Chrome";v="%s", "Not?A_Brand";v="24"`, id.Version, id.Version))
		h.Set("Sec-CH-UA-Mobile", "?0")
		h.Set("Sec-CH-UA-Platform", `"Windows"`)
	}
	// 页面导航、保活 iframe 等调用方已有的上下文头不能被默认值覆盖。
	for key, value := range map[string]string{
		"Sec-Fetch-Dest": "empty", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Site": site,
	} {
		if h.Get(key) == "" {
			h.Set(key, value)
		}
	}
}
