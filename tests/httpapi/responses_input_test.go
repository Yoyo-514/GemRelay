package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

type responsesRoundTrip func(*http.Request) (*http.Response, error)

func (f responsesRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestResponsesReplaysTopLevelCallsAndAssociatesResults(t *testing.T) {
	testutil.ResetState(t)
	prev := config.Runtime()
	rt := prev
	rt.GeminiBLAuto, rt.AnonFirst, rt.MultiTurn, rt.StrictModel = false, true, false, false
	rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH, rt.RetryAttempts = 0, 0, 0, 1
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(prev) })
	const proxyURL = "http://responses-input.example:8080"
	if _, err := pool.ProxyCreate("responses", proxyURL, 1); err != nil {
		t.Fatal(err)
	}
	client := transport.ProxyClient(proxyURL)
	original := client.Transport
	var prompt string
	client.Transport = responsesRoundTrip(func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		var form []json.RawMessage
		var body string
		var inner, params []json.RawMessage
		if json.Unmarshal([]byte(r.Form.Get("f.req")), &form) != nil || len(form) < 2 ||
			json.Unmarshal(form[1], &body) != nil || json.Unmarshal([]byte(body), &inner) != nil || len(inner) == 0 ||
			json.Unmarshal(inner[0], &params) != nil || len(params) == 0 || json.Unmarshal(params[0], &prompt) != nil {
			return nil, fmt.Errorf("invalid upstream form")
		}
		payload, _ := json.Marshal([]any{nil, nil, nil, nil, []any{[]any{"rc_fixture", []any{"complete"}}}})
		frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(frame) + "\n")), Request: r}, nil
	})
	t.Cleanup(func() { client.Transport = original })
	const input = `{"model":"gemini-3.6-flash","input":[
	  {"role":"user","content":[{"type":"input_text","text":"Weather?"}]},
	  {"type":"function_call","id":"fc1","call_id":"call_a","name":"weather","arguments":{"city":"Oslo"}},
	  {"type":"reasoning","content":[{"type":"output_text","text":"hidden plan"}]},
	  {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking."}]},
	  {"type":"function_call_output","call_id":"call_a","output":{"degrees":8}},
	  {"type":"unknown","content":"ignored item"},
	  "Summarize." ]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(input))
	r.Header.Set("Authorization", "Bearer "+apiKey)
	w := httptest.NewRecorder()
	router(t, false).ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "complete") {
		t.Fatalf("status=%d: %s", w.Code, w.Body)
	}
	previous := -1
	for _, part := range []string{"Weather?", "[Assistant]: Checking.", `{"name": "weather", "arguments": {"city":"Oslo"}}`, `[Tool result for weather]: {"degrees":8}`, "Summarize."} {
		index := strings.Index(prompt, part)
		if index <= previous {
			t.Fatalf("missing or reordered part %q in %s", part, prompt)
		}
		previous = index
	}
	if strings.Contains(prompt, "hidden plan") || strings.Contains(prompt, "ignored item") {
		t.Fatalf("non-message items reached the prompt: %s", prompt)
	}
}

func TestResponsesAudioRequiresSignedInAccount(t *testing.T) {
	testutil.ResetState(t)
	r := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gemini-3.6-flash","input":[{"role":"user","content":[{"type":"input_text","text":"listen"},{"type":"input_audio","input_audio":{}}]}]}`))
	r.Header.Set("Authorization", "Bearer "+apiKey)
	w := httptest.NewRecorder()
	router(t, false).ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Google account cookie") {
		t.Fatalf("status=%d: %s", w.Code, w.Body)
	}
}
