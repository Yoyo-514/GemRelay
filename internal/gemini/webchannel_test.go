package gemini

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/transport"
)

func TestWebChannelFrameErrorsAndHeaders(t *testing.T) {
	for _, fixture := range []struct{ wire, want string }{
		{"20\n[[2,", "unexpected EOF"},
		{"99999999\n", "frame length"},
		{"1\n🐈", "surrogate pair"},
	} {
		if err := wcReadFrames(strings.NewReader(fixture.wire), func(wcItem) bool { return true }); err == nil || !strings.Contains(err.Error(), fixture.want) {
			t.Errorf("%q yielded %v, want %s", fixture.wire, err, fixture.want)
		}
	}
	for _, fixture := range []struct {
		payload string
		status  int
	}{
		{`{"__sm__":{"status":[[[16,"missing cookie"]]]}}`, 401},
		{`{"__sm__":{"status":[[[7,"API key rejected"]]]}}`, 502},
		{`{"__sm__":{"status":[[ {"error":{"code":400,"message":"invalid frame"}} ]]}}`, 400},
	} {
		event := wcClassify([]byte(fixture.payload))
		if event.Err == nil || event.Err.httpStatus() != fixture.status {
			t.Errorf("%s mapped to %+v", fixture.payload, event)
		}
	}
	if got := wcModelHeaderBin("fbb127bbb056c959", 1, 1); got != "CAEqEGZiYjEyN2JiYjA1NmM5NTl4AYABAQ==" {
		t.Errorf("wrong model header: %s", got)
	}
	mc := Models["gemini-3.6-flash"]
	if h := wcHeaders("public-fixture", mc, "SAPISID=fixture", "fixture", 2); !strings.Contains(h, "X-Goog-AuthUser:2\r\n") ||
		!strings.Contains(h, "Authorization:SAPISIDHASH ") || !strings.Contains(h, "application/json+protobuf") {
		t.Error("signed-in handshake is missing its account or content type")
	}
	if value := wcRedactErr(&url.Error{Op: "Post", URL: wcEndpoint + "?secret=value", Err: context.DeadlineExceeded}); strings.Contains(value.Error(), "secret") || !errors.Is(value, context.DeadlineExceeded) {
		t.Error("transport wrapper must redact the URL while preserving the cause")
	}
}

type wcOfflineTransport func(*http.Request) (*http.Response, error)

func (f wcOfflineTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebChannelCancellationClosesDownlink(t *testing.T) {
	const proxy = "http://webchannel-cancel-fixture.example:8080"
	beforeRuntime := config.Runtime()
	rt := beforeRuntime
	rt.RequestTimeout, rt.WebChannelAckTimeoutMs = 3, 2000
	config.ApplyRuntime(rt)
	client := transport.ProxyClient(proxy)
	before := client.Transport
	t.Cleanup(func() { client.Transport = before; config.ApplyRuntime(beforeRuntime) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seeded, closed := make(chan struct{}), make(chan struct{})
	client.Transport = wcOfflineTransport(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: 200, Header: make(http.Header), Request: r}
		switch {
		case r.URL.Path == "/app":
			response.Body = io.NopCloser(strings.NewReader(`{"d2zJAe":"AIzaAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`))
		case r.URL.Query().Get("$httpHeaders") != "":
			response.Header.Set("X-HTTP-Session-Id", "gsid")
			const sid = `[[0,["c","sid"]]]`
			response.Body = io.NopCloser(strings.NewReader("17\n" + sid))
		case r.Method == "GET":
			pr, pw := io.Pipe()
			go func() {
				<-r.Context().Done()
				pw.CloseWithError(r.Context().Err())
				close(closed)
			}()
			response.Body = pr
		default:
			if err := r.ParseForm(); err != nil {
				return nil, err
			}
			if r.Form.Get("ofs") != "0" {
				return nil, errors.New("prompt sent before acknowledgement")
			}
			close(seeded)
			response.Body = io.NopCloser(strings.NewReader(""))
		}
		return response, nil
	})
	go func() {
		select {
		case <-seeded:
			cancel()
		case <-ctx.Done():
		}
	}()
	_, _, _, _, err := DoWebChannelRequest(ctx, []any{[]any{"cancel"}}, "cancel", Models["gemini-3.6-flash"], "", "", proxy, 0, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("generation returned %v, want context cancellation", err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("downlink did not release on cancel")
	}
}
