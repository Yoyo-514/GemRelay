package tests

import (
	"errors"
	"gemrelay/internal/gemini"
	"gemrelay/internal/transport"
	"io"
	"net/http"
	"strings"
	"testing"
)

type stoppableBody struct {
	first     *strings.Reader
	tailReads int
	closed    bool
}

func (b *stoppableBody) Read(p []byte) (int, error) {
	if b.first.Len() > 0 {
		return b.first.Read(p)
	}
	b.tailReads++
	return 0, io.ErrUnexpectedEOF
}
func (b *stoppableBody) Close() error { b.closed = true; return nil }

type abortUpstream struct{ body *stoppableBody }

func (u abortUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: u.body, Header: http.Header{"Set-Cookie": []string{"SIDCC=renewed; Path=/"}}, Request: r}, nil
}

func TestProtocolStopsAndClosesOnCallbackFailure(t *testing.T) {
	const proxy = "http://stream-abort.example:8080"
	client := transport.ProxyClient(proxy)
	original := client.Transport
	body := &stoppableBody{first: strings.NewReader("first frame\n")}
	client.Transport = abortUpstream{body}
	t.Cleanup(func() { client.Transport = original })
	stopped := errors.New("stop forwarding")
	calls := 0
	status, raw, ttfb, setCookie, err := gemini.DoGeminiRequest("https://gemini.google.com/generate", "", nil, proxy, func(line string) error { calls++; return stopped })
	if !errors.Is(err, stopped) || status != 200 || string(raw) != "first frame\n" || ttfb < 0 || len(setCookie) != 1 {
		t.Fatalf("abort lost response metadata: %d %q %d %v %v", status, raw, ttfb, setCookie, err)
	}
	if calls != 1 || body.tailReads != 0 || !body.closed {
		t.Fatalf("abort continued reading or retained body: calls=%d tail=%d closed=%v", calls, body.tailReads, body.closed)
	}
}
