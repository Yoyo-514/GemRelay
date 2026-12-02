package tests

import (
	"encoding/json"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

func TestPaidCompatibilitySlotInStreamGenerate(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		tier        int
		wantRPC     int
		wantSlot    string
	}{
		{"paid-mode-1", "gemini-4-hydrogen", 6, 1, "40"},
		{"paid-mode-6", "gemini-3.5-flash-lite", 6, 1, "40"},
		{"free-account", "gemini-4-hydrogen", 1, 1, "null"},
		{"unknown-tier", "gemini-4-hydrogen", 0, 1, "null"},
		{"extended-thinking", "gemini-4-hydrogen-thinking", 6, 0, "null"},
		{"neon-baseline", "gemini-4-neon", 6, 0, "40"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxyID, upstream := withIndexedUpstream(t)
			upstream.index, upstream.accountTier = 1, tc.tier
			mc := gemini.Models[tc.model]
			rt := config.Runtime()
			rt.TemporaryChat, rt.AutoDeleteConversation, rt.StrictModel = false, false, false
			rt.SingleTurnProtocol = config.StreamGenerateProtocol
			config.ApplyRuntime(rt)
			// 独立凭据，避免跨用例或 -count 复用缓存。
			id, err := pool.AccountAdd("tier", "SAPISID="+t.TempDir()+"; SID=fixture", "", 1)
			if err != nil {
				t.Fatal(err)
			}
			pool.BindAccountProxy(id, 0, proxyID)
			upstream.frames = []string{modelFrame("reply", "", mc.Upstream)}
			if _, _, _, err := gateway.CallGemini("first", "first", mc, nil, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			messages := []map[string]any{{"role": "user", "content": "start"}}
			if _, _, _, err := gateway.CallGeminiConv(messages, mc, nil, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			messages = append(messages, map[string]any{"role": "assistant", "content": "reply"}, map[string]any{"role": "user", "content": "continue"})
			if _, _, _, err := gateway.CallGeminiConv(messages, mc, nil, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			if upstream.usageCalls != tc.wantRPC || len(upstream.generationForms) != 3 {
				t.Fatalf("usage calls=%d want=%d, generation calls=%d", upstream.usageCalls, tc.wantRPC, len(upstream.generationForms))
			}
			if _, cid := conversationRequestFields(t, upstream.generationForms[2]); cid == "" {
				t.Fatal("第三次生成应复用第二次建立的会话")
			}
			for _, form := range upstream.generationForms {
				var outer, inner []json.RawMessage
				var raw string
				if json.Unmarshal([]byte(form), &outer) != nil || len(outer) != 2 || json.Unmarshal(outer[1], &raw) != nil ||
					json.Unmarshal([]byte(raw), &inner) != nil || len(inner) <= 49 {
					t.Fatal("无效的 StreamGenerate payload")
				}
				if got := string(inner[49]); got != tc.wantSlot {
					t.Fatalf("inner[49]=%s, want=%s", got, tc.wantSlot)
				}
			}
		})
	}
}
