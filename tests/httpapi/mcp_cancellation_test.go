package tests

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

func TestMCPClientCancellationReachesGeneration(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		signedIn   bool
	}{
		{"web_search", `{"query":"fixture"}`, false},
		{"generate_image", `{"prompt":"fixture"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, client := geminiAPITestHandler(t)
			if tc.signedIn {
				const cookie = "SAPISID=mcp-cancellation-fixture; SID=fixture"
				gemini.InvalidateXSRF(cookie)
				t.Cleanup(func() { gemini.InvalidateXSRF(cookie) })
				if _, err := pool.AccountAdd("media fixture", cookie, "", 0); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			upstreamCancelled := false
			client.Transport = responsesRoundTrip(func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/StreamGenerate") {
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: r,
						Body: io.NopCloser(strings.NewReader(`{"SNlM0e":"fixture-csrf:1234567890"}`))}, nil
				}
				cancel()
				select {
				case <-r.Context().Done():
					upstreamCancelled = true
					return nil, r.Context().Err()
				case <-time.After(100 * time.Millisecond):
					return nil, fmt.Errorf("upstream context remained active")
				}
			})
			request := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tc.name, tc.args)
			r := httptest.NewRequest("POST", "/mcp", strings.NewReader(request)).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer "+apiKey)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if !upstreamCancelled || w.Body.Len() != 0 {
				t.Fatalf("upstream cancelled=%v body=%s", upstreamCancelled, w.Body)
			}
		})
	}
}
