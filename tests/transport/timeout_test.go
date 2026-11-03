package tests

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"

	"gemrelay/internal/config"
	"gemrelay/internal/transport"
)

func TestTLSClientFollowsRuntimeTimeout(t *testing.T) {
	old := config.Runtime()
	t.Cleanup(func() { config.ApplyRuntime(old) })
	next := old
	next.RequestTimeout = 0
	config.ApplyRuntime(next)
	transport.TLSClient()

	next.RequestTimeout = 1
	config.ApplyRuntime(next)

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := fhttp.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.TLSClient().Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	var timeout net.Error
	if ctx.Err() != nil || !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("expected runtime timeout before request deadline, got %v (context: %v)", err, ctx.Err())
	}
}

func TestTimeoutUpdateKeepsInflightRequest(t *testing.T) {
	old := config.Runtime()
	t.Cleanup(func() { config.ApplyRuntime(old) })
	next := old
	next.RequestTimeout = 30
	config.ApplyRuntime(next)

	started, release := make(chan struct{}), make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			fmt.Fprint(w, "completed")
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := transport.ProxyClient(server.URL)
	result := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if err == nil {
			defer resp.Body.Close()
			var body []byte
			body, err = io.ReadAll(resp.Body)
			if err == nil && string(body) != "completed" {
				err = fmt.Errorf("response = %q, want completed", body)
			}
		}
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	next.RequestTimeout = 1
	config.ApplyRuntime(next)
	transport.ProxyClient(server.URL)
	release <- struct{}{}
	if err := <-result; err != nil {
		t.Fatalf("inflight request interrupted by timeout update: %v", err)
	}
}

func TestProxyClientFollowsRuntimeTimeout(t *testing.T) {
	old := config.Runtime()
	t.Cleanup(func() { config.ApplyRuntime(old) })

	for _, seconds := range []int{20, 180, 20} {
		next := config.Runtime()
		next.RequestTimeout = seconds
		config.ApplyRuntime(next)

		client := transport.ProxyClient("http://127.0.0.1:1")
		if want := time.Duration(seconds) * time.Second; client.Timeout != want {
			t.Fatalf("timeout = %v, want %v", client.Timeout, want)
		}
	}
}
