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
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

func TestNativeAttachmentUploadAcrossGenerationAPIs(t *testing.T) {
	testutil.ResetState(t)
	prev := config.Runtime()
	rt := prev
	rt.GeminiBLAuto, rt.AnonFirst, rt.MultiTurn, rt.StrictModel, rt.QuotaAwarePick = false, false, false, false, false
	rt.PerIPConcurrent, rt.PerIPRPM, rt.PerIPRPH, rt.RetryAttempts = 0, 0, 0, 1
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(prev) })

	const proxyURL = "http://attachments.example:8080"
	const cookie = "SAPISID=native-attachment-fixture; SID=fixture"
	proxyID, err := pool.ProxyCreate("attachments", proxyURL, 1)
	if err != nil {
		t.Fatal(err)
	}
	accountID, err := pool.AccountAdd("attachments", cookie, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	pool.BindAccountProxy(accountID, 0, proxyID)
	gemini.InvalidateXSRF(cookie)
	t.Cleanup(func() { gemini.InvalidateXSRF(cookie) })

	handler := router(t, false)
	client := transport.ProxyClient(proxyURL)
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	openAI := func(field, input string) string {
		return fmt.Sprintf(`{"model":"gemini-3.6-flash",%q:[{"role":"user","content":[%s]}]}`, field, input)
	}
	for _, tc := range []struct {
		name, path, body, filename, mime string
		kind                             int
	}{
		{"chat", "/v1/chat/completions", openAI("messages", `{"type":"file","file":{"filename":"notes.csv","file_data":"aGk="}}`), "notes.csv", "text/csv", 3},
		{"audio", "/v1/chat/completions", openAI("messages", `{"type":"input_audio","input_audio":{"format":"mp3","data":"aGk="}}`), "audio1.mp3", "audio/mpeg", 4},
		{"responses", "/v1/responses", openAI("input", `{"type":"input_file","filename":"notes.md","file_data":"data:text/markdown;base64,aGk="}`), "notes.md", "text/markdown", 3},
		{"gemini", "/v1beta/models/gemini-3.6-flash:generateContent", `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/pdf","data":"aGk="}}]}]}`, "attachment.pdf", "application/pdf", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			client.Transport = responsesRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Cookie") != cookie {
					return nil, fmt.Errorf("request did not use the generation cookie")
				}
				response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: r}
				var body string
				switch {
				case r.URL.Path == "/app":
					body = `{"SNlM0e":"attachment-token:1234567890","qKIAYe":"push-id-fixture","Ylro7b":"pctx-fixture"}`
				case r.Header.Get("X-Goog-Upload-Command") == "start":
					calls = append(calls, "start")
					data, _ := io.ReadAll(r.Body)
					if string(data) != "File name: "+tc.filename || r.Header.Get("X-Goog-Upload-Header-Content-Type") != tc.mime || r.Header.Get("Push-ID") != "push-id-fixture" {
						return nil, fmt.Errorf("invalid upload start: %q, content type %q", data, r.Header.Get("X-Goog-Upload-Header-Content-Type"))
					}
					response.Header.Set("X-Goog-Upload-Url", "https://upload.example/final")
				case r.Header.Get("X-Goog-Upload-Command") == "upload, finalize":
					calls = append(calls, "finalize")
					data, _ := io.ReadAll(r.Body)
					if string(data) != "hi" || r.Header.Get("Content-Type") != tc.mime {
						return nil, fmt.Errorf("invalid upload bytes or MIME: %q, %q", data, r.Header.Get("Content-Type"))
					}
					body = "/contrib_service/ttl_1d/file-fixture"
				case strings.Contains(r.URL.Path, "StreamGenerate"):
					calls = append(calls, "generate")
					if err := r.ParseForm(); err != nil {
						return nil, err
					}
					var form []json.RawMessage
					var inner string
					if json.Unmarshal([]byte(r.Form.Get("f.req")), &form) != nil || len(form) < 2 || json.Unmarshal(form[1], &inner) != nil {
						return nil, fmt.Errorf("invalid generate form")
					}
					want := fmt.Sprintf(`["/contrib_service/ttl_1d/file-fixture",%d,null,%q],%q`, tc.kind, tc.mime, tc.filename)
					if !strings.Contains(inner, want) {
						return nil, fmt.Errorf("generate form missing attachment tuple %s", want)
					}
					payload, _ := json.Marshal([]any{nil, nil, nil, nil, []any{[]any{"rc_fixture", []any{"complete"}}}})
					frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
					body = string(frame) + "\n"
				default:
					return nil, fmt.Errorf("unexpected upstream request: %s", r.URL)
				}
				response.Body = io.NopCloser(strings.NewReader(body))
				return response, nil
			})
			r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer "+apiKey)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "complete") || strings.Join(calls, ",") != "start,finalize,generate" {
				t.Fatalf("status=%d calls=%v body=%s", w.Code, calls, w.Body)
			}
		})
	}
}

func TestGenerationEndpointsRejectOversizedJSON(t *testing.T) {
	handler := router(t, false)
	for _, path := range []string{
		"/v1/chat/completions", "/v1/responses", "/v1beta/models/gemini-3.6-flash:generateContent",
	} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.ContentLength = 80*1024*1024 + 1
		r.Header.Set("Authorization", "Bearer "+apiKey)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), "80 MiB") {
			t.Errorf("%s: status=%d body=%s", path, w.Code, w.Body)
		}
	}
}
