package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

type videoQuotaRoundTrip func(*http.Request) (*http.Response, error)

func (f videoQuotaRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func videoQuotaFrame(rpc string, payload any) string {
	inner, _ := json.Marshal(payload)
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", rpc, string(inner)}})
	return string(frame) + "\n"
}

func TestVideoQuotaPreflightReportsEarliestReset(t *testing.T) {
	for _, tc := range []struct {
		name       string
		resetAfter int64
		min, max   int64
	}{
		{"upstream", 300, 290, 300},
		{"estimated", 0, 3590, 3600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.ResetState(t)
			old := config.Runtime()
			rt := old
			rt.GeminiBLAuto, rt.QuotaAwarePick, rt.VideoPollAttempts = false, false, 1
			rt.RetryAttempts = 1
			config.ApplyRuntime(rt)
			t.Cleanup(func() { config.ApplyRuntime(old) })
			proxyURL := "http://video-quota-" + tc.name + ".example:8080"
			proxyID, err := pool.ProxyCreate("video", proxyURL, 1)
			if err != nil {
				t.Fatal(err)
			}
			n := 1
			if tc.resetAfter > 0 {
				n = 2
			}
			for i := range n {
				id, err := pool.AccountAdd("video", fmt.Sprintf("SAPISID=video-quota-%s-%d", tc.name, i), "", 0)
				if err != nil {
					t.Fatal(err)
				}
				pool.BindAccountProxy(id, 0, proxyID)
			}
			now := time.Now().Unix()
			var starts int
			client := transport.ProxyClient(proxyURL)
			prevTransport := client.Transport
			client.Transport = videoQuotaRoundTrip(func(r *http.Request) (*http.Response, error) {
				var body string
				switch {
				case strings.HasSuffix(r.URL.Path, "/app"):
					body = `{"SNlM0e":"fixture-token:12345"}`
				case strings.HasSuffix(r.URL.Path, "/StreamGenerate"):
					starts++
					body = videoQuotaFrame("", []any{nil, []any{"c_quota_test", "r_quota_test"}})
				case r.URL.Query().Get("rpcids") == "hNvQHb":
					candidate := []any{"rc_quota_test", []any{"out of video generation quota"}}
					if tc.resetAfter > 0 {
						// The first account resets later than the second.
						candidate = append(candidate, []any{now + tc.resetAfter + 60*int64(n-starts), 0})
					}
					turn := []any{[]any{"c_quota_test", "r_quota_test"}, nil, nil, []any{[]any{candidate}}, []any{now}}
					body = videoQuotaFrame("hNvQHb", []any{[]any{turn}})
				default:
					return nil, fmt.Errorf("unexpected fixture request: %s", r.URL.Path)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			t.Cleanup(func() { client.Transport = prevTransport })
			h := router(t, false)
			create := func() *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/v1/videos", strings.NewReader(`{"prompt":"test"}`))
				r.Header.Set("Authorization", "Bearer "+apiKey)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			w := create()
			var job struct{ ID string }
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
				t.Fatalf("initial create: %d %s", w.Code, w.Body)
			}
			waitVideoInputJob(t, job.ID)
			if completed := gateway.VideoJobByID(job.ID); completed.Status != "failed" || !strings.Contains(completed.Error, "video_quota_exhausted") {
				t.Fatalf("first job should hit the quota refusal, got: %s %s", completed.Status, completed.Error)
			}
			w = create()
			var result struct {
				Error struct {
					Code      string `json:"code"`
					Retry     int64  `json:"retry_after"`
					Estimated bool   `json:"reset_estimated"`
				}
			}
			retry, err := strconv.ParseInt(w.Header().Get("Retry-After"), 10, 64)
			if w.Code != 429 || err != nil || retry < tc.min || retry > tc.max || starts != n || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
				result.Error.Code != "video_quota_exhausted" || result.Error.Retry != retry || result.Error.Estimated != (tc.resetAfter == 0) {
				t.Fatalf("preflight: status=%d retry=%d starts=%d body=%s", w.Code, retry, starts, w.Body)
			}
		})
	}
}
