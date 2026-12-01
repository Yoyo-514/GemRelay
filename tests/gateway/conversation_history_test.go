package tests

import (
	"encoding/json"
	"strings"
	"testing"

	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
)

func TestConversationConsumesToolHistoryAndSendsWholeTail(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	strictAccount(t, proxyID, "tool-history")
	mc := gemini.Models["gemini-4-hydrogen"]
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "weather"}}}
	root := []map[string]any{{"role": "user", "content": "old weather question"}}
	upstream.frames = []string{modelFrame("Checking.\n```tool_call\n{\"name\":\"weather\",\"arguments\":{\"city\":\"Oslo\",\"id\":9007199254740993}}\n```", "", "4 Hydrogen")}
	text, calls, _, err := gateway.CallGeminiConvScoped(root, mc, tools, nil, "caller-A", nil, nil)
	if err != nil || len(calls) != 1 {
		t.Fatalf("first reply: %q, calls=%+v, err=%v", text, calls, err)
	}
	id := calls[0].ID
	messages := func(args string) []map[string]any {
		return []map[string]any{root[0],
			{"role": "assistant", "content": text},
			{"role": "assistant", "tool_calls": []any{map[string]any{"id": id, "type": "function", "function": map[string]any{"name": "weather", "arguments": args}}}},
			{"role": "tool", "tool_call_id": id, "content": "eight degrees"},
			{"role": "user", "content": "give a short answer"},
		}
	}
	upstream.frames = []string{modelFrame("complete", "", "4 Hydrogen")}
	const matching = `{"id":9007199254740993, "city":"Oslo"}`
	const changed = `{"id":9007199254740992, "city":"Oslo"}`
	for _, tc := range []struct {
		name, caller, args string
		continued          bool
	}{
		{"caller isolation", "caller-B", matching, false},
		{"distinct tool arguments", "caller-A", changed, false},
		{"whole tail", "caller-A", matching, true},
		{"old head already consumed", "caller-A", matching, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := gateway.CallGeminiConvScoped(messages(tc.args), mc, tools, nil, tc.caller, nil, nil); err != nil {
				t.Fatal(err)
			}
			form := upstream.generationForms[len(upstream.generationForms)-1]
			prompt, cid := conversationRequestFields(t, form)
			if (cid != "") != tc.continued || strings.Contains(prompt, "old weather question") == tc.continued {
				t.Fatalf("unexpected continuation cid=%q prompt=%q", cid, prompt)
			}
			if !strings.Contains(prompt, "[Tool result for weather]: eight degrees") || !strings.Contains(prompt, "give a short answer") {
				t.Fatalf("tool result and user instruction must both reach upstream: %s", prompt)
			}
		})
	}
}

func conversationRequestFields(t *testing.T, form string) (prompt, cid string) {
	t.Helper()
	var outer, inner, content, ref []json.RawMessage
	var body string
	if json.Unmarshal([]byte(form), &outer) != nil || len(outer) < 2 || json.Unmarshal(outer[1], &body) != nil ||
		json.Unmarshal([]byte(body), &inner) != nil || len(inner) < 3 || json.Unmarshal(inner[0], &content) != nil || len(content) == 0 ||
		json.Unmarshal(inner[2], &ref) != nil || len(ref) == 0 || json.Unmarshal(content[0], &prompt) != nil || json.Unmarshal(ref[0], &cid) != nil {
		t.Fatalf("invalid conversation request form: %s", form)
	}
	return prompt, cid
}
