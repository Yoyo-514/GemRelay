package tests

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/storage"
)

func modelFrame(text, reasoning, model string) string {
	return modelFrameWithFlag(text, reasoning, model, nil)
}

func modelFrameWithFlag(text, reasoning, model string, failure any) string {
	part := make([]any, 38)
	part[0], part[1], part[37] = "rc_test123", []any{text}, []any{[]any{reasoning}}
	inner := make([]any, 43)
	inner[31] = failure
	inner[1], inner[4], inner[42] = []any{"c_test123", "r_test123"}, []any{part}, []any{"95a4c0abcba24364", nil, nil, model, true}
	payload, _ := json.Marshal(inner)
	frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
	return string(frame)
}

func TestUpstreamFailureFrameRetriesOnlyBeforeOutput(t *testing.T) {
	for _, tc := range []struct {
		name      string
		native    bool
		frames    []string
		wantText  string
		wantCalls int
	}{
		{"single", false, []string{modelFrameWithFlag("error wording", "hidden", "4 Hydrogen", true)}, "", 2},
		{"multi-turn", true, []string{modelFrameWithFlag("error wording", "hidden", "4 Hydrogen", 1)}, "", 2},
		{"after output", false, []string{modelFrame("safe", "", "4 Hydrogen"), modelFrameWithFlag("safe error wording", "hidden", "4 Hydrogen", true)}, "safe", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxyID, upstream := withIndexedUpstream(t)
			strictAccount(t, proxyID, "flag")
			rt := config.Runtime()
			rt.RetryAttempts, rt.RetryDelaySec = 2, 0
			config.ApplyRuntime(rt)
			upstream.frames = tc.frames
			mc := gemini.Models["gemini-4-hydrogen"]
			var text, reason strings.Builder
			delta := func(s string) { text.WriteString(s) }
			reasoning := func(s string) { reason.WriteString(s) }
			var err error
			if tc.native {
				_, _, _, err = gateway.CallGeminiConv([]map[string]interface{}{{"role": "user", "content": t.Name()}}, mc, nil, nil, delta, reasoning)
			} else {
				_, _, _, err = gateway.CallGemini("test", "test", mc, nil, nil, delta, reasoning)
			}
			if err == nil || text.String() != tc.wantText || reason.Len() != 0 || upstream.generationCalls != tc.wantCalls {
				t.Fatalf("text=%q reasoning=%q calls=%d err=%v", text.String(), reason.String(), upstream.generationCalls, err)
			}
		})
	}
}

func TestImplicitImageKeepsAccountAndRendersWidget(t *testing.T) {
	for _, entry := range []string{"single", "conversation"} {
		t.Run(entry, func(t *testing.T) {
			proxyID, upstream := withIndexedUpstream(t)
			rt := config.Runtime()
			rt.StrictModel, rt.ImageUpscale = true, false
			config.ApplyRuntime(rt)
			id, err := pool.AccountAdd("media", "SAPISID=implicit-media; SID=x", "", 1)
			if err != nil {
				t.Fatal(err)
			}
			pool.BindAccountProxy(id, 0, proxyID)
			upstream.index = 1
			upstream.imageDownload = func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/gg-dl/fixture=s0" || r.URL.Query().Get("authuser") != "1" || !strings.Contains(r.Header.Get("Cookie"), "SAPISID=implicit-media") {
					return nil, fmt.Errorf("download request has wrong path, account, or cookie")
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(strings.NewReader("image")), Request: r}, nil
			}
			widget := "Here you go\n<FollowUp label=\"More ideas\"/>"
			inner := make([]any, 43)
			inner[1], inner[4] = []any{"c_test123", "r_test123"}, []any{[]any{"rc_test123", []any{widget + "\nhttp://googleusercontent.com/image_generation_content/0_480"}, "https://lh3.googleusercontent.com/gg-dl/fixture"}}
			inner[42] = []any{"95a4c0abcba24364", nil, nil, "Nano Banana 2.1", true}
			payload, _ := json.Marshal(inner)
			frame, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(payload)}})
			upstream.frames = []string{modelFrame("Here you go\n<Follo", "", "4 Hydrogen"), string(frame)}
			mc := gemini.Models["gemini-4-hydrogen"]
			var emitted strings.Builder
			delta := func(s string) { emitted.WriteString(s) }
			var text string
			var result *gemini.StreamResult
			if entry == "single" {
				text, _, result, err = gateway.CallGemini("draw", "draw", mc, nil, nil, delta, nil)
			} else {
				text, _, result, err = gateway.CallGeminiConv([]map[string]any{{"role": "user", "content": "draw"}}, mc, nil, nil, delta, nil)
			}
			if err != nil || upstream.generationCalls != 1 || result.AccountID != id || result.UpstreamModel != "Nano Banana 2.1" || len(result.Artifacts) != 1 {
				t.Fatalf("implicit image result: %+v; calls=%d error=%v", result, upstream.generationCalls, err)
			}
			if emitted.String() != "Here you go\nMore ideas" || !strings.HasPrefix(text, emitted.String()) || !strings.Contains(text, "data:image/png;base64,aW1hZ2U=") || strings.Contains(text, "image_generation_content") {
				t.Fatalf("stream=%q final=%q", emitted.String(), text)
			}
		})
	}
}

func TestUnparseableToolOutputReportsSafeDiagnostic(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	id, err := pool.AccountAdd("tools", "SAPISID=bad-tool-diagnostic; SID=fixture", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	pool.BindAccountProxy(id, 0, proxyID)
	mc := gemini.Models["gemini-4-hydrogen"]
	upstream.frames = []string{modelFrame("```tool_call\n{\"name\":\"fixture\",\"arguments\":{\"sample\":\"sensitive-fixture\",}}\n```", "", "4 Hydrogen")}
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "fixture"}}}
	_, _, _, err = gateway.CallGemini("prompt", "prompt", mc, tools, nil, nil, nil)
	if err == nil || storage.ClassifyError(err.Error()) != "bad_tool_output" || !strings.Contains(err.Error(), "at offset") ||
		!strings.Contains(err.Error(), "tool_call body ") || strings.Contains(err.Error(), "sensitive-fixture") {
		t.Fatalf("invalid tool output diagnostic: %v", err)
	}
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
				mc := gemini.Models["gemini-4-argon-thinking"]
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
