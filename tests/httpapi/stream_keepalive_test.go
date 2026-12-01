package tests

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

type keepaliveRecorder struct {
	*httptest.ResponseRecorder
	ping chan struct{}
	once sync.Once
}

func (w *keepaliveRecorder) WriteString(s string) (int, error) {
	n, err := w.ResponseRecorder.WriteString(s)
	if s == ": ping\n\n" {
		w.once.Do(func() { close(w.ping) })
	}
	return n, err
}

type waitForKeepalive struct{ ping <-chan struct{} }

func (u waitForKeepalive) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case <-u.ping:
		return nil, errors.New("upstream failed after keepalive")
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

func TestChatAndResponsesKeepaliveBeforeUpstreamFailure(t *testing.T) {
	for _, tc := range []struct{ path, input, terminal string }{
		{"/v1/chat/completions", `"messages":[{"role":"user","content":"hello"}]`, "data: [DONE]"},
		{"/v1/responses", `"input":"hello"`, "event: response.failed"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			testutil.ResetState(t)
			prev := config.Runtime()
			rt := prev
			rt.StreamKeepaliveSec, rt.RequestTimeout, rt.RetryAttempts = 1, 4, 1
			rt.MultiTurn, rt.GeminiBLAuto, rt.AnonFirst = false, false, true
			rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH = 0, 0, 0
			config.ApplyRuntime(rt)
			t.Cleanup(func() { config.ApplyRuntime(prev) })
			const proxyURL = "http://keepalive.example:8080"
			if _, err := pool.ProxyCreate("keepalive", proxyURL, 1); err != nil {
				t.Fatal(err)
			}
			w := &keepaliveRecorder{ResponseRecorder: httptest.NewRecorder(), ping: make(chan struct{})}
			client := transport.ProxyClient(proxyURL)
			original := client.Transport
			client.Transport = waitForKeepalive{ping: w.ping}
			t.Cleanup(func() { client.Transport = original })
			r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"model":"gemini-3.6-flash","stream":true,`+tc.input+`}`))
			r.Header.Set("Authorization", "Bearer "+apiKey)
			router(t, false).ServeHTTP(w, r)
			body := w.Body.String()
			ping, terminal := strings.Index(body, ": ping\n\n"), strings.Index(body, tc.terminal)
			if w.Code != http.StatusOK || ping < 0 || terminal <= ping || !strings.Contains(body, "upstream failed after keepalive") {
				t.Fatalf("status=%d, expected ping followed by a stream failure: %s", w.Code, body)
			}
		})
	}
}
