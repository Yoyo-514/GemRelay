package tests

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/pool"
	"gemrelay/tests/testutil"
)

func TestProxyFailureHTTPStatus(t *testing.T) {
	for _, state := range []string{"unavailable", "capacity"} {
		t.Run(state, func(t *testing.T) {
			testutil.ResetState(t)
			old := config.Runtime()
			rt := old
			rt.FallbackDirect, rt.GeminiBLAuto = false, false
			rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH = 1, 0, 0
			config.ApplyRuntime(rt)
			t.Cleanup(func() { config.ApplyRuntime(old) })
			id, err := pool.ProxyCreate("test", "http://127.0.0.1:1", 1)
			if err != nil {
				t.Fatal(err)
			}
			status := http.StatusBadGateway
			if state == "unavailable" {
				enabled := false
				if err := pool.ProxyUpdate(id, "", "", &enabled, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				status = http.StatusTooManyRequests
				if _, ok, err := pool.AcquireSlot(id); !ok {
					t.Fatal(err)
				}
				defer pool.ReleaseSlot(id)
			}
			handler := router(t, false)
			for _, route := range []struct{ path, input string }{
				{"/v1/chat/completions", `"messages":[{"role":"user","content":"hello"}]`},
				{"/v1/responses", `"input":"hello"`},
			} {
				for _, stream := range []bool{false, true} {
					body := fmt.Sprintf(`{"model":"gemini-3.5-flash-lite","stream":%t,%s}`, stream, route.input)
					req := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(body))
					req.Header.Set("Authorization", "Bearer "+apiKey)
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, req)
					want := status
					if stream && route.path == "/v1/responses" {
						want = http.StatusOK // Responses 已发出 response.created，错误沿失败事件结束。
						if !strings.Contains(w.Body.String(), "event: response.failed") {
							t.Errorf("stream missing failure event: %s", w.Body.String())
						}
					}
					if w.Code != want {
						t.Errorf("%s stream=%t status=%d, want %d: %s", route.path, stream, w.Code, want, w.Body.String())
					}
					if state == "capacity" && !strings.Contains(w.Body.String(), `"code":"ip_slot_full"`) {
						t.Errorf("capacity failure missing public error code: %s", w.Body.String())
					}
				}
			}
		})
	}
}
