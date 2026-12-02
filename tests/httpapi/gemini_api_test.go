package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

const geminiTestRoute = "/v1beta/models/gemini-3.6-flash"

func TestGeminiAPIAuthenticationAndMetadata(t *testing.T) {
	testutil.ResetState(t)
	h := router(t, false)
	for _, tc := range []struct {
		name, path string
		headers    map[string]string
		status     int
		body       string
	}{
		{"google", geminiTestRoute, map[string]string{"x-goog-api-key": apiKey}, 200, `"name":"models/gemini-3.6-flash"`},
		{"query", "/v1beta/models?key=" + apiKey, nil, 200, `"supportedGenerationMethods"`},
		{"legacy", geminiTestRoute, map[string]string{"x-api-key": apiKey}, 200, `"baseModelId"`},
		{"bearer wins", geminiTestRoute, map[string]string{"Authorization": "Bearer " + apiKey, "x-api-key": "wrong", "x-goog-api-key": "wrong"}, 200, `"displayName"`},
		{"legacy wins", geminiTestRoute + "?key=" + apiKey, map[string]string{"x-api-key": "wrong", "x-goog-api-key": apiKey}, 401, "UNAUTHENTICATED"},
		{"google wins", geminiTestRoute + "?key=" + apiKey, map[string]string{"x-goog-api-key": "wrong"}, 401, "UNAUTHENTICATED"},
		{"unknown", "/v1beta/models/unknown?key=" + apiKey, nil, 404, "NOT_FOUND"},
		{"OpenAI accepts the shared query key", "/v1/models?key=" + apiKey, nil, 200, `"object":"list"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", tc.path, nil)
			for key, value := range tc.headers {
				r.Header.Set(key, value)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
		})
	}
	for _, path := range []string{geminiTestRoute, "/v1/models/gemini-3.6-flash"} {
		r := httptest.NewRequest("POST", path+":countTokens", strings.NewReader(`{"generateContentRequest":{"contents":[{"parts":[{"text":"Hello, world"}]}]}}`))
		r.Header.Set("x-goog-api-key", apiKey)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var result struct{ TotalTokens int }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.TotalTokens < 1 {
			t.Fatalf("countTokens status=%d body=%s", w.Code, w.Body)
		}
	}
}

func TestGeminiAPIStreamAndFunctionHistory(t *testing.T) {
	h, client := geminiAPITestHandler(t)
	var prompt string
	client.Transport = responsesRoundTrip(func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		var outer []json.RawMessage
		var body string
		var inner []json.RawMessage
		var head []json.RawMessage
		if json.Unmarshal([]byte(r.Form.Get("f.req")), &outer) != nil || len(outer) < 2 ||
			json.Unmarshal(outer[1], &body) != nil || json.Unmarshal([]byte(body), &inner) != nil || len(inner) == 0 ||
			json.Unmarshal(inner[0], &head) != nil || len(head) == 0 || json.Unmarshal(head[0], &prompt) != nil {
			return nil, fmt.Errorf("invalid upstream form")
		}
		var out strings.Builder
		for _, text := range []string{"Checking.\n", "Checking.\n```tool_call\n{\"name\":\"clock\",\"arguments\":{\"zone\":\"UTC\"}}\n```"} {
			payload, _ := json.Marshal([]any{nil, nil, nil, nil, []any{[]any{"rc_fixture", []any{text}}}})
			frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
			fmt.Fprintln(&out, string(frame))
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(out.String())), Request: r}, nil
	})
	const input = `{"systemInstruction":{"parts":[{"text":"Keep answers short."}]},"contents":[
		{"role":"user","parts":[{"text":"What is the weather?"}]},
		{"role":"model","parts":[{"text":"hidden thought","thought":true}, {"functionCall":{"id":"a","name":"weather","args":{"city":"Oslo"}}},{"functionCall":{"name":"weather","args":{"city":"Paris"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"weather","id":"a","response":{"value":12}}},{"functionResponse":{"name":"weather","response":{"value":20}}}]},
		{"role":"user","parts":[{"text":"Now check time."}]}],
		"tools":[{"functionDeclarations":[{"name":"clock","parameters":{"type":"object"}}]}]}`
	for _, tc := range []struct{ action, contentType string }{
		{"generateContent", "application/json"},
		{"streamGenerateContent", "application/json"},
		{"streamGenerateContent?alt=sse", "text/event-stream"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			r := httptest.NewRequest("POST", geminiTestRoute+":"+tc.action, strings.NewReader(input))
			r.Header.Set("x-goog-api-key", apiKey)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			body := w.Body.String()
			if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.contentType) ||
				!strings.Contains(body, `"name":"clock"`) || !strings.Contains(body, `"zone":"UTC"`) ||
				!strings.Contains(body, `"finishReason":"STOP"`) || !strings.Contains(body, `"usageMetadata"`) ||
				strings.Count(body, "Checking.") != 1 || strings.Contains(body, "tool_call") {
				t.Fatalf("status=%d headers=%v: %s", w.Code, w.Header(), body)
			}
			if tc.contentType == "application/json" && !json.Valid(w.Body.Bytes()) {
				t.Fatalf("invalid JSON framing: %s", body)
			}
			previous := -1
			for _, part := range []string{"Keep answers short.", "What is the weather?", `"city":"Oslo"`, `"city":"Paris"`, `{"value":12}`, `{"value":20}`, "Now check time."} {
				index := strings.Index(prompt, part)
				if index <= previous {
					t.Fatalf("missing or reordered %q in %s", part, prompt)
				}
				previous = index
			}
			if strings.Contains(prompt, "hidden thought") {
				t.Fatalf("replayed hidden thought: %s", prompt)
			}
		})
	}
}

func TestGeminiAPICancellationReachesGenerationTransport(t *testing.T) {
	h, client := geminiAPITestHandler(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	upstreamCancelled := false
	client.Transport = responsesRoundTrip(func(r *http.Request) (*http.Response, error) {
		cancel()
		select {
		case <-r.Context().Done():
			upstreamCancelled = true
			return nil, r.Context().Err()
		case <-time.After(100 * time.Millisecond):
			return nil, fmt.Errorf("upstream context remained active")
		}
	})
	r := httptest.NewRequest("POST", geminiTestRoute+":generateContent", strings.NewReader(`{"contents":[{"parts":[{"text":"hi"}]}]}`)).WithContext(ctx)
	r.Header.Set("x-goog-api-key", apiKey)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !upstreamCancelled || w.Body.Len() != 0 {
		t.Fatalf("upstreamCancelled=%v body=%s", upstreamCancelled, w.Body)
	}
}

func geminiAPITestHandler(t *testing.T) (http.Handler, *http.Client) {
	t.Helper()
	testutil.ResetState(t)
	prev := config.Runtime()
	rt := prev
	rt.GeminiBLAuto, rt.AnonFirst, rt.MultiTurn, rt.StrictModel = false, true, false, false
	rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH, rt.RetryAttempts = 0, 0, 0, 1
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(prev) })
	const proxyURL = "http://gemini-api-fixture.example:8080"
	if _, err := pool.ProxyCreate("gemini-api", proxyURL, 1); err != nil {
		t.Fatal(err)
	}
	client := transport.ProxyClient(proxyURL)
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	return router(t, false), client
}
