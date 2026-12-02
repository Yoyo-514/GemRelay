package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
	"gemrelay/tests/testutil"
)

type webChannelFixtureTransport func(*http.Request) (*http.Response, error)

func (f webChannelFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func wcFixtureFrames(items ...[]any) string {
	b, _ := json.Marshal(items)
	return fmt.Sprintf("%d\n%s", len(utf16.Encode([]rune(string(b)))), b)
}

func wcFixtureContent(done int, text string) []any {
	old := []any{nil, []any{"c_fixture", "r_fixture"}, nil, nil, []any{[]any{"rc_fixture", []any{text}}}}
	return []any{[]any{nil, []any{"5", nil, nil, nil, nil, nil,
		[]any{[]any{done, []any{"r_fixture"}, nil, []any{nil, nil, nil, old}}},
	}}}
}

func TestWebChannelSelectedTextRouteAndReconnect(t *testing.T) {
	testutil.ResetState(t)
	prev := config.Runtime()
	rt := prev
	rt.SingleTurnProtocol = config.ProcessSessionProtocol
	rt.WebChannelAckTimeoutMs, rt.WebChannelPromptGapMs = 1500, 25
	rt.GeminiBLAuto, rt.AnonFirst, rt.StrictModel = false, true, false
	rt.RetryAttempts, rt.RequestTimeout, rt.ProxyCooldownMin = 1, 5, 0
	config.ApplyRuntime(rt)
	t.Cleanup(func() { config.ApplyRuntime(prev) })
	const proxy = "http://webchannel-fixture.example:8080"
	if _, err := pool.ProxyCreate("wc", proxy, 1); err != nil {
		t.Fatal(err)
	}
	client := transport.ProxyClient(proxy)
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	seed, prompt, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var posted []string
	var ackAt time.Time
	var controls []string
	record := func(s string) { mu.Lock(); controls = append(controls, s); mu.Unlock() }
	const text = "离线 🐈 WebChannel 正文"
	client.Transport = webChannelFixtureTransport(func(r *http.Request) (*http.Response, error) {
		respond := func(body io.ReadCloser) *http.Response {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: body, Request: r}
		}
		response := func(s string) *http.Response { return respond(io.NopCloser(strings.NewReader(s))) }
		if r.URL.Path == "/app" {
			return response(`{"d2zJAe":"AIzaAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`), nil
		}
		if r.URL.Path != "/v1/processSession" {
			return nil, fmt.Errorf("unexpected transport: %s", r.URL.Path)
		}
		q := r.URL.Query()
		if header := q.Get("$httpHeaders"); header != "" {
			if !strings.Contains(header, "application/json+protobuf") ||
				!strings.Contains(header, "X-Goog-Api-Key:AIza") || strings.Contains(header, "Authorization:") {
				return nil, fmt.Errorf("wrong anonymous handshake headers")
			}
			record("handshake")
			res := response(wcFixtureFrames([]any{0, []any{"c", "fixture-sid"}}))
			res.Header.Set("X-HTTP-Session-Id", "fixture-session")
			return res, nil
		}
		if q.Get("SID") != "fixture-sid" || q.Get("gsessionid") != "fixture-session" {
			return nil, fmt.Errorf("wrong session")
		}
		if r.Method == "GET" {
			var first bool
			switch q.Get("AID") {
			case "0":
				first = true
				record("initial")
			case "5":
				record("reconnect")
			default:
				return nil, fmt.Errorf("unexpected AID=%s", q.Get("AID"))
			}
			pr, pw := io.Pipe()
			context.AfterFunc(r.Context(), func() { pr.Close() })
			go func() {
				defer pw.Close()
				wait := func(ch <-chan struct{}) bool {
					select {
					case <-ch:
						return true
					case <-r.Context().Done():
						return false
					}
				}
				ack := []any{5, []any{[]any{[]any{}}}}
				if first {
					if wait(seed) {
						mu.Lock()
						ackAt = time.Now()
						mu.Unlock()
						io.WriteString(pw, wcFixtureFrames([]any{4, []any{"noop"}})+wcFixtureFrames(ack)+"20\n[[6,")
					}
					return
				}
				if wait(prompt) {
					// AID 5 的另一份帧是重复项，冒充正文可以检测是否错误地再次投递。
					io.WriteString(pw, wcFixtureFrames([]any{5, wcFixtureContent(0, "discard duplicate")},
						[]any{6, wcFixtureContent(0, "离线 🐈")}, []any{7, wcFixtureContent(1, text)}))
				}
				if wait(finish) {
					io.WriteString(pw, wcFixtureFrames([]any{8, []any{[]any{nil, nil, nil, []any{}}}}))
				}
			}()
			return respond(pr), nil
		}
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		payload := r.Form.Get("req0___data__")
		offset := r.Form.Get("ofs")
		mu.Lock()
		posted = append(posted, offset)
		ackTime := ackAt
		mu.Unlock()
		switch offset {
		case "0":
			if strings.Contains(payload, "fixture question") || !strings.Contains(payload, `["",0`) {
				return nil, fmt.Errorf("expected empty prompt slot in seed")
			}
			close(seed)
		case "1":
			if ackTime.IsZero() || time.Since(ackTime) < 25*time.Millisecond || !strings.Contains(payload, "fixture question") {
				return nil, fmt.Errorf("prompt sent before acknowledgement gap or payload missing")
			}
			close(prompt)
		case "2":
			if q.Get("AID") != "7" {
				return nil, fmt.Errorf("finish sent before completion: AID %s", q.Get("AID"))
			}
			close(finish)
		default:
			return nil, fmt.Errorf("unexpected offset %q", offset)
		}
		return response(""), nil
	})
	model := gemini.Models["gemini-3.6-flash"]
	var streamed strings.Builder
	res, err := gateway.StreamGenerate(t.Context(), "fixture question", "fixture question", model, func(s string) { streamed.WriteString(s) }, nil)
	if err != nil || gemini.ExtractResponseText(res.Raw) != text || streamed.String() != text {
		t.Fatalf("generated=%+v streamed=%q error=%v", res, streamed.String(), err)
	}
	if strings.Join(controls, ",") != "handshake,initial,reconnect" || strings.Join(posted, ",") != "0,1,2" {
		t.Fatalf("unexpected processSession flow: controls=%v posts=%v", controls, posted)
	}
}
