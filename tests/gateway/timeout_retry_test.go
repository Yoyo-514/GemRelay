package tests

import (
	"context"
	"errors"
	"io"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
)

func TestGenerationRetriesIdleBodyEvenWithTimeoutRetryOff(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	strictAccount(t, proxyID, "idle")
	rt := config.Runtime()
	rt.RetryAttempts, rt.RetryDelaySec, rt.RetryOnTimeout = 2, 0, false
	rt.StreamIdleTimeoutSec = 1
	config.ApplyRuntime(rt)
	reader, writer := io.Pipe()
	defer writer.Close()
	upstream.firstGenerationBody = reader
	text, _, _, err := gateway.CallGemini("test", "test", gemini.Models["gemini-3.6-flash"], nil, nil, nil, nil)
	if err != nil || text != "banana" || upstream.generationCalls != 2 {
		t.Fatalf("text=%q calls=%d err=%v", text, upstream.generationCalls, err)
	}
	if _, err := writer.Write([]byte("late")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("空闲响应体应关闭: %v", err)
	}
}

func TestGenerationTimeoutRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		name           string
		err            error
		retryOnTimeout bool
		multiTurn      bool
		attempts       int
	}{
		{"timeout stops", context.DeadlineExceeded, false, false, 1},
		{"timeout retries", context.DeadlineExceeded, true, false, 2},
		{"multi-turn timeout stops", context.DeadlineExceeded, false, true, 1},
		{"other errors still retry", errors.New("connection reset"), false, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxyID, upstream := withIndexedUpstream(t)
			strictAccount(t, proxyID, "timeout")
			rt := config.Runtime()
			rt.RetryAttempts, rt.RetryDelaySec, rt.RetryOnTimeout = 2, 0, tc.retryOnTimeout
			config.ApplyRuntime(rt)
			upstream.generationError = tc.err
			mc := gemini.Models["gemini-4-hydrogen"]
			var err error
			if tc.multiTurn {
				_, _, _, err = gateway.CallGeminiConv([]map[string]interface{}{{"role": "user", "content": t.Name()}}, mc, nil, nil, nil, nil)
			} else {
				_, _, _, err = gateway.CallGemini("test", "test", mc, nil, nil, nil, nil)
			}
			if !errors.Is(err, tc.err) || upstream.generationCalls != tc.attempts {
				t.Fatalf("err=%v calls=%d, want %v after %d calls", err, upstream.generationCalls, tc.err, tc.attempts)
			}
		})
	}
}
