package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

type indexedUpstream struct {
	index               int
	frames              []string
	generationCalls     int
	generationForms     []string
	generationError     error
	firstGenerationBody io.ReadCloser
	framesByCookie      map[string][]string
	loginFailures       map[string]bool
	refreshCredentials  bool
	imageDownload       func(*http.Request) (*http.Response, error)
	accountTier         int
	usagePayload        string
	usageCalls          int
}

func (u *indexedUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	if u.imageDownload != nil && r.URL.Host == "lh3.googleusercontent.com" {
		return u.imageDownload(r)
	}
	if r.URL.Host == "accounts.google.com" && u.refreshCredentials {
		resp := &http.Response{StatusCode: 200, Header: make(http.Header), Request: r}
		if r.Method == http.MethodGet {
			resp.Body = io.NopCloser(strings.NewReader(`init('12345', 658.0, 0.0, 0.0, 600.0)`))
		} else {
			resp.Header.Set("Set-Cookie", "__Secure-1PSIDTS=renewed; Path=/; HttpOnly")
			resp.Body = io.NopCloser(strings.NewReader("{}"))
		}
		return resp, nil
	}
	prefix := ""
	if u.index > 0 {
		prefix = fmt.Sprintf("/u/%d", u.index)
	}
	if !strings.HasPrefix(r.URL.Path, prefix+"/") || (u.index == 0 && strings.HasPrefix(r.URL.Path, "/u/")) {
		return nil, fmt.Errorf("wrong account path %s for index %d", r.URL.Path, u.index)
	}
	body := fmt.Sprintf(`{"SNlM0e":"account-%d-token:1234567890"}`, u.index)
	if u.loginFailures[r.Header.Get("Cookie")] {
		body = `{}`
	}
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		if r.Form.Get("at") != fmt.Sprintf("account-%d-token:1234567890", u.index) {
			return nil, fmt.Errorf("request used another account's page token")
		}
		if r.Header.Get("X-Goog-AuthUser") != fmt.Sprint(u.index) {
			return nil, fmt.Errorf("request header used another account")
		}
		body = okRaw
		if strings.Contains(r.URL.Path, "StreamGenerate") {
			u.generationCalls++
			u.generationForms = append(u.generationForms, r.Form.Get("f.req"))
			if u.generationCalls == 1 && u.firstGenerationBody != nil {
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: u.firstGenerationBody, Request: r}, nil
			}
			if u.generationError != nil {
				return nil, u.generationError
			}
			if u.frames != nil {
				body = strings.Join(u.frames, "\n")
			}
			if frames, ok := u.framesByCookie[r.Header.Get("Cookie")]; ok {
				body = strings.Join(frames, "\n")
			}
		}
		if r.URL.Query().Get("rpcids") == "jSf9Qc" {
			u.usageCalls++
			used := "0.25"
			if u.index == 1 {
				used = "0.75"
			}
			payload := "[[[100," + used + ",1,[[1799999999,0]]]]]"
			if u.accountTier > 0 {
				payload = fmt.Sprintf("[%d,%s,false]", u.accountTier, payload)
			}
			if u.usagePayload != "" {
				payload = u.usagePayload
			}
			frame, _ := json.Marshal([]any{[]any{"wrb.fr", "jSf9Qc", payload}})
			body = string(frame)
		}
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func withIndexedUpstream(t *testing.T) (int64, *indexedUpstream) {
	t.Helper()
	testutil.ResetState(t)
	old := config.Runtime()
	rt := old
	rt.RetryAttempts, rt.RequestTimeout = 1, 5
	rt.GeminiBLAuto, rt.QuotaAwarePick, rt.AnonFirst, rt.MultiTurn = false, false, false, false
	rt.FallbackDirect, rt.FallbackAnon = false, false
	rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH, rt.MaxPromptBytes = 0, 0, 0, 0
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(old) })
	proxyURL := "http://" + strings.ToLower(t.Name()) + ".example:8080"
	proxyID, err := pool.ProxyCreate("indexed", proxyURL, 1)
	if err != nil {
		t.Fatal(err)
	}
	upstream := &indexedUpstream{}
	client := transport.ProxyClient(proxyURL)
	original := client.Transport
	client.Transport = upstream
	t.Cleanup(func() { client.Transport = original })
	return proxyID, upstream
}

func TestGenerationUsesSelectedAccountIndex(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	for _, index := range []int{0, 1} {
		upstream.index = index
		id, err := pool.AccountAdd("indexed", "SAPISID=shared-indexed; SID=x", "", index)
		if err != nil {
			t.Fatal(err)
		}
		pool.BindAccountProxy(id, 0, proxyID)
		_, model, err := gateway.ResolveModel("gemini-3.6-flash")
		if err != nil {
			t.Fatal(err)
		}
		text, _, result, err := gateway.CallGemini("hello", "hello", model, nil, nil, nil, nil)
		if err != nil || text != "banana" || result.AccountID != id {
			t.Fatalf("index %d generation = %q, result=%+v, error=%v", index, text, result, err)
		}
		if err := pool.AccountSetStatus(id, "disabled"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQuotaCacheTracksAccountIndex(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	id, err := pool.AccountAdd("indexed", "SAPISID=quota-indexed; SID=x", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	pool.BindAccountProxy(id, 0, proxyID)
	first := gateway.GetQuota(false, id)
	if !first.OK || first.FiveHour == nil || first.FiveHour.RemainPct != 75 {
		t.Fatalf("initial quota: %+v", first)
	}
	index := 1
	if err := pool.AccountUpdate(id, pool.AccountPatch{AuthUser: &index}); err != nil {
		t.Fatal(err)
	}
	upstream.index = 1
	next := gateway.GetQuota(false, id)
	if !next.OK || next.Cached || next.FiveHour == nil || next.FiveHour.RemainPct != 25 {
		t.Fatalf("edited identity reused previous account quota: %+v", next)
	}
}

func TestFreshConversationRefreshesExpiredCredentialBeforeChangingAccount(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	id := strictAccount(t, proxyID, "needs-refresh")
	spare := strictAccount(t, proxyID, "spare")
	upstream.loginFailures = map[string]bool{pool.AccountByID(id).Cookie: true}
	upstream.refreshCredentials = true
	pool.MarkCookieByStatus(id, 401, "previous login failure")
	pool.MarkCookieByStatus(spare, 401, "previous login failure")
	mc := gemini.Models["gemini-3.6-flash"]
	text, _, res, err := gateway.CallGeminiConv([]map[string]any{{"role": "user", "content": t.Name()}}, mc, nil, nil, nil, nil)
	if err != nil || text != "banana" || res.AccountID != id || upstream.generationCalls != 1 {
		t.Fatalf("expected recoverable account to stay in use: text=%q res=%+v err=%v", text, res, err)
	}
	a := pool.AccountByID(id)
	if !strings.Contains(a.Cookie, "__Secure-1PSIDTS=renewed") || a.FailCount != 0 {
		t.Fatalf("successful refresh did not update account health: %d", a.FailCount)
	}
}

func TestConversationRebindsAfterAccountIndexEdit(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	rt := config.Runtime()
	rt.MultiTurn = true
	config.ApplyRuntime(rt)
	upstream.index = 1
	id, err := pool.AccountAdd("indexed", "SAPISID=conversation-indexed; SID=x", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	pool.BindAccountProxy(id, 0, proxyID)
	_, model, err := gateway.ResolveModel("gemini-3.6-flash")
	if err != nil {
		t.Fatal(err)
	}
	messages := []map[string]interface{}{{"role": "user", "content": t.Name()}}
	text, _, _, err := gateway.CallGeminiConv(messages, model, nil, nil, nil, nil)
	if err != nil || text != "banana" {
		t.Fatalf("first turn: %q %v", text, err)
	}
	index := 0
	if err := pool.AccountUpdate(id, pool.AccountPatch{AuthUser: &index}); err != nil {
		t.Fatal(err)
	}
	upstream.index = 0
	messages = append(messages, map[string]interface{}{"role": "assistant", "content": text}, map[string]interface{}{"role": "user", "content": "next"})
	text, _, result, err := gateway.CallGeminiConv(messages, model, nil, nil, nil, nil)
	if err != nil || text != "banana" || result.AccountID != id {
		t.Fatalf("edited identity conversation: %q %+v %v", text, result, err)
	}
}
