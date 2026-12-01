package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"

	"gemrelay/internal/gateway"
)

// responsesMessages folds replayed assistant text and function calls into Chat messages.
// User content stays structured so attachment validation and uploads see the original parts.
func responsesMessages(req map[string]any) []map[string]any {
	var messages []map[string]any
	if instructions := gateway.GetStr(req, "instructions"); instructions != "" {
		messages = append(messages, map[string]any{"role": "system", "content": instructions})
	}
	if input, ok := req["input"].(string); ok {
		return append(messages, map[string]any{"role": "user", "content": input})
	}
	input, _ := req["input"].([]any)
	names := map[string]string{}
	rememberName := func(call map[string]any) {
		if id, name := responseCallID(call), gateway.GetStr(call, "name"); id != "" && name != "" {
			names[id] = name
		}
	}
	for _, raw := range input {
		item, _ := raw.(map[string]any)
		if gateway.GetStr(item, "type") == "function_call" {
			rememberName(item)
		}
		if gateway.GetStr(item, "role") == "assistant" {
			parts, _ := item["content"].([]any)
			for _, rawPart := range parts {
				part, _ := rawPart.(map[string]any)
				if gateway.GetStr(part, "type") == "function_call" {
					rememberName(part)
				}
			}
		}
	}

	callIndex := 0
	makeCall := func(item map[string]any) map[string]any {
		id := responseCallID(item)
		if id == "" {
			id = fmt.Sprintf("call_%d", callIndex)
		}
		callIndex++
		args := responseStringOrJSON(item["arguments"])
		if args == "" {
			args = "{}"
		}
		return map[string]any{
			"id": id, "type": "function",
			"function": map[string]any{"name": gateway.GetStr(item, "name"), "arguments": args},
		}
	}
	appendAssistant := func(text string, calls []any) {
		var assistant map[string]any
		if len(messages) > 0 && gateway.GetStr(messages[len(messages)-1], "role") == "assistant" {
			assistant = messages[len(messages)-1]
		} else {
			assistant = map[string]any{"role": "assistant", "content": ""}
			messages = append(messages, assistant)
		}
		assistant["content"] = gateway.GetStr(assistant, "content") + text
		if len(calls) != 0 {
			existing, _ := assistant["tool_calls"].([]any)
			assistant["tool_calls"] = append(existing, calls...)
		}
	}
	for _, raw := range input {
		if text, ok := raw.(string); ok {
			messages = append(messages, map[string]any{"role": "user", "content": text})
			continue
		}
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch gateway.GetStr(item, "type") {
		case "function_call":
			appendAssistant("", []any{makeCall(item)})
			continue
		case "function_call_output":
			id, name := gateway.GetStr(item, "call_id"), gateway.GetStr(item, "name")
			if name == "" {
				name = names[id]
			}
			output := gateway.ContentToString(item["output"])
			if output == "" {
				output = responseStringOrJSON(item["output"])
			}
			messages = append(messages, map[string]any{"role": "tool", "tool_call_id": id, "name": name, "content": output})
			continue
		case "", "message":
		default:
			continue
		}
		role := gateway.GetStr(item, "role")
		if role == "assistant" {
			var text strings.Builder
			text.WriteString(gateway.GetStr(item, "content"))
			var calls []any
			parts, _ := item["content"].([]any)
			for _, rawPart := range parts {
				part, _ := rawPart.(map[string]any)
				switch gateway.GetStr(part, "type") {
				case "output_text", "input_text", "text":
					text.WriteString(gateway.GetStr(part, "text"))
				case "function_call":
					calls = append(calls, makeCall(part))
				}
			}
			appendAssistant(text.String(), calls)
			continue
		}
		if role == "" {
			if _, ok := item["content"]; !ok {
				continue
			}
			role = "user"
		}
		messages = append(messages, map[string]any{"role": role, "content": item["content"]})
	}
	return messages
}

func responseCallID(item map[string]any) string {
	if id := gateway.GetStr(item, "call_id"); id != "" {
		return id
	}
	return gateway.GetStr(item, "id")
}

func responseStringOrJSON(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if value == nil {
		return ""
	}
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
