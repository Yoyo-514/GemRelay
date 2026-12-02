package tests

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	fhttp "github.com/bogdanfinn/fhttp"

	"gemrelay/internal/config"
	"gemrelay/internal/transport"
)

func TestBrowserAppNavigationHeaders(t *testing.T) {
	stdReq, err := http.NewRequest(http.MethodGet, "https://gemini.google.com/app", nil)
	if err != nil {
		t.Fatal(err)
	}
	tlsReq, err := fhttp.NewRequest(http.MethodGet, "https://gemini.google.com/u/1/app", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct {
		url    *url.URL
		header http.Header
	}{{stdReq.URL, stdReq.Header}, {tlsReq.URL, http.Header(tlsReq.Header)}} {
		transport.ApplyAppNavigationHeaders(request.url, request.header)
		for key, want := range map[string]string{
			"Sec-Fetch-Dest": "document", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "none", "Upgrade-Insecure-Requests": "1",
		} {
			if got := request.header.Get(key); got != want {
				t.Errorf("%s %s=%q want %q", request.url, key, got, want)
			}
		}
	}
}

func TestBrowserFetchSiteFollowsTarget(t *testing.T) {
	for target, want := range map[string]string{
		"https://gemini.google.com/app":      "same-origin",
		"https://gemini.google.com:9443/app": "same-site",
		"https://accounts.google.com":        "same-site",
		"https://lh3.googleusercontent.com":  "cross-site",
		"https://google.com.example.test":    "cross-site",
		"http://gemini.google.com":           "cross-site",
	} {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		h := make(http.Header)
		transport.ApplyBrowserRequestHeaders(u, h)
		if got := h.Get("Sec-Fetch-Site"); got != want {
			t.Errorf("%s: got %s want %s", target, got, want)
		}
	}
}

func withBrowserProfile(t *testing.T, name string) {
	t.Helper()
	old := config.Runtime()
	{
		nextRuntime := config.Runtime()
		nextRuntime.Impersonate = name
		config.ApplyRuntime(nextRuntime)
	}
	t.Cleanup(func() {
		config.ApplyRuntime(old)
	})
}

func TestBrowserHeadersProfiles(t *testing.T) {
	cases := []struct {
		name, client, version, ua string
	}{
		{"chrome_120", "Chrome", "120", "Chrome/120.0.0.0"},
		{"chrome_124", "Chrome", "124", "Chrome/124.0.0.0"},
		{"chrome_131", "Chrome", "131", "Chrome/131.0.0.0"},
		{"chrome_133", "Chrome", "133", "Chrome/133.0.0.0"},
		{"chrome_144", "Chrome", "144", "Chrome/144.0.0.0"},
		{"chrome_146", "Chrome", "146", "Chrome/146.0.0.0"},
		{"chrome146", "Chrome", "146", "Chrome/146.0.0.0"},
		{"firefox_120", "Firefox", "120", "Firefox/120.0"},
		{"firefox_123", "Firefox", "123", "Firefox/123.0"},
		{"firefox_147", "Firefox", "147", "Firefox/147.0"},
		{"firefox147", "Firefox", "147", "Firefox/147.0"},
		{"firefox", "Firefox", "147", "Firefox/147.0"},
		{"zen", "Firefox", "147", "Firefox/147.0"},
		{"FIREFOX_147", "Firefox", "147", "Firefox/147.0"},
		{"safari_16_0", "Safari", "16.0", "Version/16.0 Safari/"},
		{"safari_ios_17_0", "iOS", "17.0", "Version/17.0 Mobile/"},
		// 未支持的名称继续回退默认 Chrome，不能仅凭 firefox 前缀发 Firefox 头。
		{"firefox_157", "Chrome", "146", "Chrome/146.0.0.0"},
		{"firefox_unknown", "Chrome", "146", "Chrome/146.0.0.0"},
		{"unknown", "Chrome", "146", "Chrome/146.0.0.0"},
		{"", "Chrome", "146", "Chrome/146.0.0.0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withBrowserProfile(t, c.name)
			id := transport.ResolveProfile(c.name).GetClientHelloId()
			if id.Client != c.client || id.Version != c.version {
				t.Fatalf("TLS 配置=%s/%s want %s/%s", id.Client, id.Version, c.client, c.version)
			}
			standard, err := http.NewRequest("GET", "https://gemini.google.com/app", nil)
			if err != nil {
				t.Fatal(err)
			}
			fingerprinted, err := fhttp.NewRequest("GET", "https://gemini.google.com/app", nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, header := range []map[string][]string{standard.Header, fingerprinted.Header} {
				h := http.Header(header)
				h.Set("Sec-CH-UA", "stale-chromium")
				h.Set("Sec-CH-UA-Mobile", "?0")
				h.Set("Sec-CH-UA-Platform", `"Windows"`)
				transport.ApplyBrowserHeaders(header)
				if !strings.Contains(h.Get("User-Agent"), c.ua) {
					t.Errorf("User-Agent=%q want containing %q", h.Get("User-Agent"), c.ua)
				}
				if c.client == "Chrome" {
					if !strings.Contains(h.Get("Sec-CH-UA"), `"Chromium";v="`+c.version+`"`) ||
						h.Get("Sec-CH-UA-Mobile") != "?0" || h.Get("Sec-CH-UA-Platform") != `"Windows"` {
						t.Errorf("Chrome 客户端提示不匹配版本: %v", h)
					}
				} else {
					for _, key := range []string{"Sec-CH-UA", "Sec-CH-UA-Mobile", "Sec-CH-UA-Platform"} {
						if h.Get(key) != "" {
							t.Errorf("%s 不应携带 %s", c.client, key)
						}
					}
				}
				if h.Get("Sec-Fetch-Dest") != "empty" || h.Get("Sec-Fetch-Mode") != "cors" || h.Get("Sec-Fetch-Site") != "same-origin" {
					t.Errorf("缺少默认请求上下文: %v", h)
				}
			}
		})
	}
}

func TestBrowserHeadersKeepRequestContext(t *testing.T) {
	withBrowserProfile(t, "firefox")
	header := http.Header{
		"Cookie": {"SID=dummy"}, "Authorization": {"keep-auth"},
		"Accept": {"text/html"}, "Origin": {"https://accounts.google.com"},
		"Sec-Fetch-Dest": {"iframe"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Site": {"cross-site"},
	}
	want := header.Clone()
	transport.ApplyBrowserHeaders(header)
	for key := range want {
		if header.Get(key) != want.Get(key) {
			t.Errorf("调用方请求头 %s 被改写: got %q want %q", key, header.Get(key), want.Get(key))
		}
	}
	if !strings.Contains(header.Get("User-Agent"), "Firefox/147.0") {
		t.Errorf("浏览器标识未应用: %v", header)
	}
}
