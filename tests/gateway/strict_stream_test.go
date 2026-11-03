package tests

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

func modelFrame(text, reasoning, model string) string {
	part := make([]any, 38)
	part[0], part[1], part[37] = "rc_test123", []any{text}, []any{[]any{reasoning}}
	inner := make([]any, 43)
	inner[1], inner[4], inner[42] = []any{"c_test123", "r_test123"}, []any{part}, []any{"95a4c0abcba24364", nil, nil, model, true}
	payload, _ := json.Marshal(inner)
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
	return string(frame)
}

func TestStrictModelChecksBeforeForwarding(t *testing.T) {
	for _, entry := range []string{"single", "fresh conversation"} {
		for _, scenario := range []struct {
			name      string
			streaming bool
			frames    []string
			want      string
			bad       bool
		}{
			{"reject first", true, []string{modelFrame("rejected", "rejected reasoning", "3.5 Flash-Lite")}, "", true},
			{"reject buffered", false, []string{modelFrame("rejected", "", "3.5 Flash-Lite")}, "", true},
			{"stop after output", true, []string{modelFrame("accepted", "", "4 Argon"), modelFrame("accepted rejected", "rejected reasoning", "3.5 Flash-Lite")}, "accepted", true},
			{"matching", true, []string{modelFrame("accepted", "", "4 Argon")}, "accepted", false},
		} {
			t.Run(entry+"/"+scenario.name, func(t *testing.T) {
				proxyID, upstream := withIndexedUpstream(t)
				rt := config.Runtime()
				rt.StrictModel = true
				rt.RetryAttempts = 3
				rt.RetryDelaySec = 0
				config.ApplyRuntime(rt)
				id, err := pool.AccountAdd("strict", "SAPISID="+strings.ReplaceAll(t.Name(), "/", "-")+"; SID=x", "", 0)
				if err != nil {
					t.Fatal(err)
				}
				pool.BindAccountProxy(id, 0, proxyID)
				upstream.frames = scenario.frames
				mc := gemini.Models["gemini-4-argon-high"]
				var emitted, reasoning strings.Builder
				var delta, reason func(string)
				if scenario.streaming {
					delta = func(s string) { emitted.WriteString(s) }
					reason = func(s string) { reasoning.WriteString(s) }
				}
				var res *gemini.StreamResult
				if entry == "single" {
					_, _, res, err = gateway.CallGemini("test", "", mc, nil, nil, delta, reason)
				} else {
					_, _, res, err = gateway.CallGeminiConv([]map[string]interface{}{{"role": "user", "content": t.Name()}}, mc, nil, nil, delta, reason)
				}
				var mismatch *gateway.ModelDowngradeError
				if errors.As(err, &mismatch) != scenario.bad {
					t.Fatalf("model result: %+v error=%v", res, err)
				}
				if scenario.streaming && emitted.String() != scenario.want || reasoning.Len() != 0 {
					t.Fatalf("forwarded rejected frame: text=%q reasoning=%q", emitted.String(), reasoning.String())
				}
				if upstream.generationCalls != 1 {
					t.Fatalf("same downgraded identity retried %d times", upstream.generationCalls)
				}
				if res == nil || res.AccountID != id {
					t.Fatalf("failure attribution: %+v", res)
				}
				if scenario.bad && res.UpstreamModel != "3.5 Flash-Lite" {
					t.Fatalf("missing model evidence: %+v", res)
				}
			})
		}
	}
}
