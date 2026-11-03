package tests

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

// 仅替换单个代理客户端的 HTTP 边界，保留实际账号选择和健康度处理。
type appPageUpstream struct {
	status   int
	location string
	body     string
	err      error
}

func (u appPageUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	if u.err != nil {
		return nil, u.err
	}
	header := make(http.Header)
	header.Set("Location", u.location)
	return &http.Response{
		StatusCode: u.status, Header: header,
		Body: io.NopCloser(strings.NewReader(u.body)), Request: r,
	}, nil
}

func withAppPageUpstream(t *testing.T, upstream appPageUpstream) int64 {
	t.Helper()
	testutil.ResetState(t)
	old := config.Runtime()
	rt := old
	rt.GeminiBLAuto, rt.QuotaAwarePick = false, false
	rt.FallbackDirect, rt.FallbackAnon = false, false
	rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH = 0, 0, 0
	rt.RequestTimeout = 5
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(old) })

	proxyURL := "http://" + strings.ToLower(strings.ReplaceAll(t.Name(), "/", "-")) + ".example:8080"
	proxyID, err := pool.ProxyCreate("test", proxyURL, 1)
	if err != nil {
		t.Fatal(err)
	}
	client := transport.ProxyClient(proxyURL)
	original := client.Transport
	client.Transport = upstream
	t.Cleanup(func() { client.Transport = original })

	id, err := pool.AccountAdd("test", "SAPISID="+t.Name()+"; SID=x", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	pool.BindAccountProxy(id, 0, proxyID)
	return id
}

func TestCookieCheckFailureAttribution(t *testing.T) {
	for _, c := range []struct {
		name     string
		upstream appPageUpstream
		login    bool
	}{
		{"network", appPageUpstream{err: io.EOF}, false},
		{"proxy", appPageUpstream{err: errors.New("proxy connection failed")}, false},
		{"rate_limit", appPageUpstream{status: 429}, false},
		{"server", appPageUpstream{status: 503}, false},
		{"sorry", appPageUpstream{status: 302, location: "https://www.google.com/sorry/index?continue=private"}, false},
		{"other_redirect", appPageUpstream{status: 302, location: "https://gemini.google.com/maintenance"}, false},
		{"login_redirect", appPageUpstream{status: 302, location: "https://accounts.google.com/ServiceLogin?continue=private"}, true},
		{"unauthorized", appPageUpstream{status: 401}, true},
		{"forbidden", appPageUpstream{status: 403}, true},
		{"anonymous", appPageUpstream{status: 200}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := withAppPageUpstream(t, c.upstream)
			pool.MarkAccountResult(id, false, "previous login failure")
			before := pool.AccountByID(id)
			result := gateway.CheckAccountCookie(*before)
			if result.OK || result.Detail == "" {
				t.Fatalf("failed upstream must produce a failed check: %+v", result)
			}
			want := before.FailCount
			if c.login {
				want++
			}
			if got := pool.AccountByID(id); got.FailCount != want {
				t.Fatalf("fail_count = %d, want %d for %s", got.FailCount, want, c.name)
			}
			if c.name == "sorry" && (strings.Contains(result.Detail, "登录页") || !strings.Contains(result.Detail, "限流")) {
				t.Fatalf("sorry redirect must identify the exit rate limit: %s", result.Detail)
			}
			if strings.Contains(result.Detail, "continue=") {
				t.Fatalf("redirect diagnostics include query parameters: %s", result.Detail)
			}
		})
	}
}

func TestCookieCheckSuccessClearsFailures(t *testing.T) {
	id := withAppPageUpstream(t, appPageUpstream{
		status: 200, body: `{"SNlM0e":"test-page-token:1234567890"}`,
	})
	pool.MarkAccountResult(id, false, "previous login failure")
	if result := gateway.CheckAccountCookie(*pool.AccountByID(id)); !result.OK {
		t.Fatalf("valid signed-in page failed check: %+v", result)
	}
	if got := pool.AccountByID(id); got.FailCount != 0 || got.LastOkAt == 0 {
		t.Fatalf("successful check did not restore account health: %+v", got)
	}
}

func TestGenerationNetworkFailureKeepsAccountHealth(t *testing.T) {
	id := withAppPageUpstream(t, appPageUpstream{err: io.EOF})
	_, model, err := gateway.ResolveModel("gemini-3.1-pro")
	if err != nil {
		t.Fatal(err)
	}
	_, _, result, err := gateway.CallGemini("hello", "hello", model, nil, nil, nil, nil)
	if err == nil || result == nil || result.AccountID != id {
		t.Fatalf("failed generation must retain account attribution: result=%+v err=%v", result, err)
	}
	if got := pool.AccountByID(id); got.FailCount != 0 || got.Status != "enabled" {
		t.Fatalf("network failure changed account health: %+v", got)
	}
}
