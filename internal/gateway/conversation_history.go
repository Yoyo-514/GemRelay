package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"strings"

	"gemrelay/internal/gemini"
)

type convKey [sha256.Size]byte

// 前缀指纹绑定模型、工具策略与调用方；历史的每一个逻辑轮次只参与一次哈希。
func convPrefixKeys(messages []map[string]any, mc gemini.ModelConfig, tools []map[string]any, choice any, caller string) []convKey {
	mode, forced := parseToolChoice(choice)
	if len(tools) == 0 {
		tools = nil
	}
	scope, _ := json.Marshal(struct {
		Caller, Model, Upstream             string
		UpstreamAliases                     []string
		Mode, AnonMode, Thinking, MediaTool int
		Tools                               []map[string]any
		ToolMode, ForcedTool                string
	}{caller, mc.HexID, mc.Upstream, mc.UpstreamAliases, mc.Mode, mc.AnonMode, gemini.ModelThinkingValue(mc), mc.Tool, tools, mode, forced})
	h := sha256.New()
	h.Write(scope)
	h.Write([]byte{'\n'})
	keys := make([]convKey, len(messages))
	for i, m := range messages {
		encoded, _ := json.Marshal(m)
		h.Write(encoded)
		h.Write([]byte{'\n'})
		h.Sum(keys[i][:0])
	}
	return keys
}

// Responses 和 Chat 回放同一条助手回复时，可能把文字和工具调用拆成多条。
func normalizeConvMessages(messages []map[string]any) []map[string]any {
	normalized := make([]map[string]any, 0, len(messages)+1)
	names := map[string]string{}
	for _, source := range messages {
		role := GetStr(source, "role")
		if role == "" {
			role = "user"
		}
		m := map[string]any{"role": role, "content": ContentToString(source["content"])}
		if role == "assistant" {
			raw, _ := source["tool_calls"].([]any)
			var calls []any
			for _, v := range raw {
				call, _ := v.(map[string]any)
				fn, _ := call["function"].(map[string]any)
				name := GetStr(fn, "name")
				if name == "" {
					continue
				}
				id := GetStr(call, "id")
				calls = append(calls, convToolCall(id, GetStr(call, "type"), name, GetStr(fn, "arguments")))
				if id != "" {
					names[id] = name
				}
			}
			if len(calls) > 0 {
				m["tool_calls"] = calls
			}
		}
		if id := GetStr(source, "tool_call_id"); id != "" {
			m["tool_call_id"] = id
		}
		name := GetStr(source, "name")
		if role == "tool" && name == "" {
			name = names[GetStr(source, "tool_call_id")]
		}
		if name != "" {
			m["name"] = name
		}
		normalized = appendConvMessage(normalized, m)
	}
	return normalized
}

func appendConvMessage(messages []map[string]any, m map[string]any) []map[string]any {
	if GetStr(m, "role") == "assistant" && len(messages) > 0 {
		previous := messages[len(messages)-1]
		if GetStr(previous, "role") == "assistant" {
			previous["content"] = GetStr(previous, "content") + GetStr(m, "content")
			if calls, _ := m["tool_calls"].([]any); len(calls) > 0 {
				existing, _ := previous["tool_calls"].([]any)
				previous["tool_calls"] = append(existing, calls...)
			}
			return messages
		}
	}
	return append(messages, m)
}

func convReply(text string, calls []ToolCall) map[string]any {
	m := map[string]any{"role": "assistant", "content": text}
	if len(calls) > 0 {
		items := make([]any, 0, len(calls))
		for _, call := range calls {
			items = append(items, convToolCall(call.ID, call.Type, call.Function.Name, call.Function.Arguments))
		}
		m["tool_calls"] = items
	}
	return m
}

func convToolCall(id, kind, name, args string) map[string]any {
	if kind == "" {
		kind = "function"
	}
	return map[string]any{
		"id": id, "type": kind,
		"function": map[string]any{"name": name, "arguments": canonicalConvArguments(args)},
	}
}

func canonicalConvArguments(args string) string {
	if args == "" {
		return "{}"
	}
	// 工具参数中的大整数不能经过 float64；无效 JSON 则按原值比对。
	d := json.NewDecoder(strings.NewReader(args))
	d.UseNumber()
	var value, extra any
	if d.Decode(&value) != nil || d.Decode(&extra) != io.EOF {
		return args
	}
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
