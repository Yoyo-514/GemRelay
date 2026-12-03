package httpapi

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"gemrelay/internal/gateway"
)

type geminiRequest struct {
	Contents          []geminiContent `json:"contents"`
	SystemInstruction json.RawMessage `json:"systemInstruction"`
	Tools             []struct {
		FunctionDeclarations []struct {
			Name                 string `json:"name"`
			Description          string `json:"description"`
			Parameters           any    `json:"parameters"`
			ParametersJSONSchema any    `json:"parametersJsonSchema"`
		} `json:"functionDeclarations"`
	} `json:"tools"`
	ToolConfig struct {
		FunctionCallingConfig struct {
			Mode                 string   `json:"mode"`
			AllowedFunctionNames []string `json:"allowedFunctionNames"`
		} `json:"functionCallingConfig"`
	} `json:"toolConfig"`
	GenerationConfig struct {
		CandidateCount int `json:"candidateCount"`
		ThinkingConfig struct {
			IncludeThoughts bool `json:"includeThoughts"`
		} `json:"thinkingConfig"`
	} `json:"generationConfig"`
}

type geminiContent struct {
	Role  string       `json:"role"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text       string `json:"text"`
	Thought    bool   `json:"thought"`
	InlineData *struct {
		MimeType string `json:"mimeType"`
		Data     string `json:"data"`
	} `json:"inlineData"`
	FileData *struct {
		MimeType string `json:"mimeType"`
		FileURI  string `json:"fileUri"`
	} `json:"fileData"`
	FunctionCall *struct {
		ID   string         `json:"id"`
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"functionCall"`
	FunctionResponse *struct {
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Response json.RawMessage `json:"response"`
	} `json:"functionResponse"`
}

// geminiMessages 把原生 Part 转为已有消息契约，工具历史沿用同一套会话归一化。
func geminiMessages(req geminiRequest) ([]map[string]any, error) {
	var messages []map[string]any
	if len(req.SystemInstruction) > 0 {
		var text string
		if json.Unmarshal(req.SystemInstruction, &text) != nil {
			var instruction geminiContent
			if err := json.Unmarshal(req.SystemInstruction, &instruction); err != nil {
				return nil, fmt.Errorf("invalid systemInstruction: %w", err)
			}
			var lines []string
			for _, part := range instruction.Parts {
				lines = append(lines, part.Text)
			}
			text = strings.Join(lines, "\n")
		}
		if text != "" {
			messages = append(messages, map[string]any{"role": "system", "content": text})
		}
	}
	type pendingCall struct{ id, name string }
	var pending []pendingCall
	sequence := 0
	userInput := false
	for _, content := range req.Contents {
		role := "user"
		switch content.Role {
		case "", "user", "function", "tool":
		case "model":
			role = "assistant"
		default:
			return nil, fmt.Errorf("unsupported contents role %q", content.Role)
		}
		var parts, calls []any
		flush := func() {
			if len(parts) == 0 && len(calls) == 0 {
				return
			}
			msg := map[string]any{"role": role, "content": parts}
			if len(calls) != 0 {
				msg["tool_calls"] = calls
			}
			messages = append(messages, msg)
			userInput = userInput || role == "user"
			parts, calls = nil, nil
		}
		for _, part := range content.Parts {
			switch {
			case part.Thought:
				continue
			case part.FunctionCall != nil:
				call := part.FunctionCall
				if role != "assistant" || call.Name == "" {
					return nil, fmt.Errorf("functionCall needs a name and model role")
				}
				sequence++
				id := call.ID
				if id == "" {
					id = "call_" + strconv.Itoa(sequence)
				}
				pending = append(pending, pendingCall{id, call.Name})
				args := call.Args
				if args == nil {
					args = map[string]any{}
				}
				encoded, _ := json.Marshal(args)
				calls = append(calls, map[string]any{"id": id, "type": "function", "function": map[string]any{
					"name": call.Name, "arguments": string(encoded),
				}})
			case part.FunctionResponse != nil:
				flush()
				response := part.FunctionResponse
				id, name := response.ID, response.Name
				for i, call := range pending {
					if (id != "" && id == call.id) || (id == "" && name == call.name) {
						id, name = call.id, call.name
						pending = append(pending[:i], pending[i+1:]...)
						break
					}
				}
				if name == "" {
					return nil, fmt.Errorf("functionResponse needs a name or matching call ID")
				}
				result := string(response.Response)
				if len(response.Response) > 0 {
					var text string
					if json.Unmarshal(response.Response, &text) == nil {
						result = text
					}
				}
				messages = append(messages, map[string]any{"role": "tool", "tool_call_id": id, "name": name, "content": result})
				userInput = true
			case part.InlineData != nil || part.FileData != nil:
				media, err := geminiInputMedia(part)
				if err != nil {
					return nil, err
				}
				parts = append(parts, media)
			case strings.TrimSpace(part.Text) != "":
				parts = append(parts, map[string]any{"type": "text", "text": part.Text})
			}
		}
		flush()
	}
	if !userInput {
		return nil, fmt.Errorf("contents is empty")
	}
	return messages, nil
}

func geminiInputMedia(part geminiPart) (map[string]any, error) {
	var mime, src string
	if p := part.InlineData; p != nil {
		if p.Data == "" {
			return nil, fmt.Errorf("inlineData.data is empty")
		}
		var err error
		mime, err = gateway.NormalizeAttachmentMIME(p.MimeType)
		if err != nil {
			return nil, err
		}
		kind, _, _ := strings.Cut(mime, "/")
		if kind != "image" && kind != "video" {
			return map[string]any{"type": "input_file", "filename": gateway.InlineAttachmentName(mime), "file_data": p.Data, "mime_type": mime}, nil
		}
		src = "data:" + mime + ";base64," + p.Data
	} else {
		mime, src = part.FileData.MimeType, part.FileData.FileURI
		u, err := url.Parse(src)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("fileData.fileUri must be an HTTP(S) URL")
		}
	}
	kind, _, _ := strings.Cut(mime, "/")
	if kind != "image" && kind != "video" {
		return nil, fmt.Errorf("fileData supports image/* or video/*; use inlineData for %q", mime)
	}
	field := kind + "_url"
	return map[string]any{"type": field, field: map[string]any{"url": src}}, nil
}

func geminiFunctions(req geminiRequest) ([]map[string]any, any) {
	fc := req.ToolConfig.FunctionCallingConfig
	if strings.EqualFold(fc.Mode, "NONE") {
		return nil, "none"
	}
	allowed := make(map[string]bool, len(fc.AllowedFunctionNames))
	for _, name := range fc.AllowedFunctionNames {
		allowed[name] = true
	}
	var tools []map[string]any
	for _, input := range req.Tools {
		for _, d := range input.FunctionDeclarations {
			if len(allowed) != 0 && !allowed[d.Name] {
				continue
			}
			params := d.Parameters
			if params == nil {
				params = d.ParametersJSONSchema
			}
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": d.Name, "description": d.Description, "parameters": params,
			}})
		}
	}
	if strings.EqualFold(fc.Mode, "ANY") {
		if len(fc.AllowedFunctionNames) == 1 {
			return tools, map[string]any{"type": "function", "function": map[string]any{"name": fc.AllowedFunctionNames[0]}}
		}
		return tools, "required"
	}
	return tools, "auto"
}
