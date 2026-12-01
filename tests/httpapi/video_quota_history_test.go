package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

func TestAdminVideoQuotaReadsCachedHistoryFromAccountExit(t *testing.T) {
	testutil.ResetState(t)
	old := config.Runtime()
	rt := old
	rt.GeminiBLAuto, rt.TemporaryChat, rt.MultiTurn = false, true, false
	rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH = 1, 0, 0
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(old) })
	const proxyURL = "http://video-history.example:8080"
	proxyID, err := pool.ProxyCreate("history", proxyURL, 1)
	if err != nil {
		t.Fatal(err)
	}
	id, err := pool.AccountAdd("video history", "SAPISID=video-history", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	pool.BindAccountProxy(id, 0, proxyID)
	gemini.InvalidateXSRF("SAPISID=video-history")
	disabledID, err := pool.AccountAdd("disabled", "SAPISID=video-history-disabled", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.AccountSetStatus(disabledID, "disabled"); err != nil {
		t.Fatal(err)
	}

	const dataURL = "https://contribution.usercontent.google.com/download?c=cmVzcG9uc2VfZGF0YQ"
	now := time.Now().Unix()
	updatedAt, reset := now-120, now+1200
	var appCalls, listCalls, historyCalls int
	var pending bool
	client := transport.ProxyClient(proxyURL)
	previous := client.Transport
	client.Transport = videoQuotaRoundTrip(func(r *http.Request) (*http.Response, error) {
		if !strings.HasPrefix(r.URL.Path, "/u/2/") || r.Header.Get("Cookie") != "SAPISID=video-history" {
			return nil, fmt.Errorf("unexpected history identity on %s", r.URL.Path)
		}
		rpc := r.URL.Query().Get("rpcids")
		if rpc != "" && r.Header.Get("X-Goog-AuthUser") != "2" {
			return nil, fmt.Errorf("unexpected authuser header for %s", rpc)
		}
		var body string
		switch rpc {
		case "":
			appCalls++
			body = `{"SNlM0e":"fixture-history-token:12345"}`
		case "MaZiqc":
			listCalls++
			body = videoQuotaFrame(rpc, []any{nil, nil, []any{
				[]any{"c_video_history", "Video conversation", nil, nil, nil, []any{updatedAt, 0}},
				[]any{"c_old_history", "Older conversation", nil, nil, nil, []any{now - 48*3600, 0}},
			}})
		case "hNvQHb":
			historyCalls++
			if err := r.ParseForm(); err != nil || !strings.Contains(r.Form.Get("f.req"), "c_video_history") {
				return nil, fmt.Errorf("unexpected history form: %v", err)
			}
			turn := func(rid string, at int64, message string, extra any) []any {
				candidate := []any{"rc_" + rid, []any{message}, nil, extra}
				return []any{[]any{"c_video_history", rid}, nil, nil, []any{[]any{candidate}}, []any{at, 0}}
			}
			turns := []any{
				turn("r_video_1", now-2*3600, "", []string{dataURL}),
				turn("r_refusal", now-180, "out of video generation quota", []any{reset, 0}),
				turn("r_text", now-120, "plain text reply", nil),
			}
			if pending {
				turns = append(turns, turn("r_pending", now-60, "video_generation", nil))
			}
			body = videoQuotaFrame(rpc, []any{turns})
		default:
			return nil, fmt.Errorf("unexpected RPC %s", rpc)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	t.Cleanup(func() { client.Transport = previous })
	h := router(t, true)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/admin/api/video-quota", nil))
	if w.Code != 405 || appCalls != 0 || listCalls != 0 {
		t.Fatalf("wrong method made a history request: status=%d app=%d list=%d", w.Code, appCalls, listCalls)
	}
	read := func() gateway.VideoQuotaHistory {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/admin/api/video-quota?hours=1", nil))
		var got gateway.VideoQuotaHistory
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("video history: %d %s", w.Code, w.Body)
		}
		return got
	}
	for range 2 {
		report := read()
		if report.WindowSeconds != 18000 || len(report.Accounts) != 1 || !strings.Contains(report.HistoryIncomplete, "temporary_chat") {
			t.Fatalf("history meta: %+v", report)
		}
		q := report.Accounts[0]
		if q.ID != id || q.Status != "exhausted" || q.VideosInWindow != 1 || q.ResetAt != reset || q.ResetSource != "google" ||
			len(q.Events) != 1 || q.Events[0].Kind != "quota_refused" || q.Events[0].Title != "Video conversation" {
			t.Fatalf("quota estimate: %+v", q)
		}
	}
	if appCalls != 1 || listCalls != 2 || historyCalls != 1 {
		t.Fatalf("requested the wrong history: app=%d list=%d detail=%d", appCalls, listCalls, historyCalls)
	}
	updatedAt++
	pending = true
	for range 2 {
		q := read().Accounts[0]
		if len(q.Events) != 2 || q.Events[1].Kind != "pending" {
			t.Fatalf("pending event missing after sidebar update: %+v", q)
		}
	}
	if historyCalls != 3 {
		t.Fatalf("in-flight turns should not be cached, history=%d", historyCalls)
	}
}
