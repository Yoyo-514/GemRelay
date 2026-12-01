package tests

import (
	"errors"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

func TestStrictBindingSelectsAnotherAccountWithoutMovingIt(t *testing.T) {
	for _, entry := range []string{"single", "new conversation"} {
		t.Run(entry, func(t *testing.T) {
			ready, upstream := withIndexedUpstream(t)
			busy, err := pool.ProxyCreate("busy", "http://strict-busy.example:8080", 1)
			if err != nil {
				t.Fatal(err)
			}
			first := strictAccount(t, busy, "busy")
			second := strictAccount(t, ready, "ready")
			rt := config.Runtime()
			rt.StrictProxyBinding, rt.FallbackDirect, rt.FallbackAnon = true, true, true
			rt.PerIPConcurrent = 1
			config.ApplyRuntime(rt)
			p, ok, err := pool.AcquireSlot(busy)
			if !ok || p.ID != busy {
				t.Fatalf("reserve bound proxy: got %d, %v", p.ID, err)
			}
			defer pool.ReleaseSlot(busy)
			mc := gemini.Models["gemini-3.6-flash"]
			generate := func() (*gemini.StreamResult, error) {
				if entry == "single" {
					_, _, res, err := gateway.CallGemini(t.Name(), t.Name(), mc, nil, nil, nil, nil)
					return res, err
				}
				_, _, res, err := gateway.CallGeminiConv([]map[string]any{{"role": "user", "content": t.Name()}}, mc, nil, nil, nil, nil)
				return res, err
			}
			res, err := generate()
			if err != nil || res.AccountID != second || res.ProxyID != ready || upstream.generationCalls != 1 {
				t.Fatalf("expected second account on its own proxy: %+v, %v", res, err)
			}
			firstAccount := pool.AccountByID(first)
			if firstAccount.ProxyID != busy || firstAccount.FailCount != 0 {
				t.Fatalf("capacity should preserve binding and health: %+v", firstAccount)
			}
			if err := pool.AccountSetStatus(second, "disabled"); err != nil {
				t.Fatal(err)
			}
			_, err = generate()
			var limited *pool.RateLimitError
			if !errors.As(err, &limited) || limited.ProxyID != busy || upstream.generationCalls != 1 {
				t.Fatalf("expected original bound proxy capacity error, calls=%d: %v", upstream.generationCalls, err)
			}
		})
	}
}
