package tests

import (
	"context"
	"errors"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
)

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
