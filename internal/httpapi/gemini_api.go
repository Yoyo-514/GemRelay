package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
)

func handleV1GeminiAction(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(strings.TrimPrefix(r.URL.Path, "/v1/models/"), ":") {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	handleGeminiAPI(w, r)
}

func handleGeminiAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	key := requestAPIKey(r)
	if !validAPIKey(key) {
		writeJSON(w, 401, geminiError(401, "Invalid API key"))
		return
	}
	fail := func(code int, message string) { writeJSON(w, code, geminiError(code, message)) }
	if r.URL.Path == "/v1beta/models" {
		if r.Method != http.MethodGet {
			fail(405, "method not allowed")
			return
		}
		all := gateway.AvailableModels()
		names := make([]string, 0, len(all))
		for model := range all {
			names = append(names, model)
		}
		sort.Strings(names)
		models := make([]map[string]any, 0, len(names))
		for _, model := range names {
			models = append(models, geminiModel(model, all[model]))
		}
		writeJSON(w, 200, map[string]any{"models": models})
		return
	}

	resource := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/v1beta/models/"), "/v1/models/")
	model, action := resource, ""
	if i := strings.LastIndexByte(resource, ':'); i >= 0 {
		model, action = resource[:i], resource[i+1:]
	}
	if action == "" && r.Method == http.MethodGet {
		name, mc, err := gateway.ResolveModel(model)
		if err != nil {
			fail(404, err.Error())
			return
		}
		writeJSON(w, 200, geminiModel(name, mc))
		return
	}
	if r.Method != http.MethodPost {
		fail(405, "method not allowed")
		return
	}
	switch action {
	case "generateContent", "streamGenerateContent", "countTokens":
	default:
		fail(404, fmt.Sprintf("unsupported method %q", action))
		return
	}
	body, status, err := readGenerationBody(w, r)
	if err != nil {
		fail(status, err.Error())
		return
	}
	var req geminiRequest
	if action == "countTokens" {
		var count struct {
			Generate *geminiRequest `json:"generateContentRequest"`
		}
		if err := json.Unmarshal(body, &count); err == nil && count.Generate != nil {
			req = *count.Generate
			body = nil
		}
	}
	if body != nil {
		if err := json.Unmarshal(body, &req); err != nil {
			fail(400, "invalid JSON: "+err.Error())
			return
		}
	}
	messages, err := geminiMessages(req)
	if err != nil {
		fail(400, err.Error())
		return
	}
	tools, choice := geminiFunctions(req)
	prompt, latest := gateway.MessagesToPrompt(messages, tools, choice)
	if action == "countTokens" {
		writeJSON(w, 200, map[string]int{"totalTokens": gateway.CountTokens(prompt)})
		return
	}
	name, mc, err := gateway.ResolveModel(model)
	if err != nil {
		fail(400, err.Error())
		return
	}
	if req.GenerationConfig.CandidateCount > 1 {
		fail(400, "candidateCount must be 1")
		return
	}
	if err := rejectUnsupported(nil, messages); err != nil {
		fail(400, err.Error())
		return
	}
	images, err := gateway.CollectImages(messages, "")
	if err != nil {
		fail(400, err.Error())
		return
	}

	wantsThought := req.GenerationConfig.ThinkingConfig.IncludeThoughts
	streaming := action == "streamGenerateContent"
	responseID := gateway.RandHex(16)
	var stream *geminiStream
	var ka *keepalive
	var onDelta, onThought func(string)
	var gate *gateway.ToolFenceGate
	if streaming {
		stream = &geminiStream{w: w, sse: r.URL.Query().Get("alt") == "sse"}
		if stream.sse {
			ka = startKeepalive(stream.ping)
			defer ka.stop()
		}
		emit := func(text string, thought bool) {
			stream.write(geminiResponse(name, responseID, []map[string]any{geminiText(text, thought)}, "", nil))
		}
		onDelta = ka.guard(func(text string) { emit(text, false) })
		if len(tools) != 0 {
			gate = gateway.NewToolFenceGate(onDelta)
			onDelta = gate.Push
		}
		if wantsThought {
			onThought = ka.guard(func(text string) { emit(text, true) })
		}
	}
	// 原生接口共用同一调用方作用域，模型由会话键单独区分。
	text, calls, res, err := gateway.CallGeminiRequest(r.Context(), prompt, latest, mc, messages, tools,
		choice, "gemini:"+key, images, onDelta, onThought)
	ka.stop()
	if r.Context().Err() != nil {
		return
	}
	endpoint := "gemini." + action
	if err != nil {
		status := generationErrorStatus(err)
		gateway.RecordRequest(endpoint, name, prompt, "", res, status, err.Error(), streaming)
		if stream != nil && stream.written {
			stream.write(geminiError(status, err.Error()))
			stream.finish()
		} else {
			setGenerationRetryAfter(w, err)
			fail(status, err.Error())
		}
		return
	}
	if len(res.Artifacts) != 0 {
		text = gemini.ExtractResponseText(res.Raw)
	}
	gateway.RecordRequest(endpoint, name, prompt, text, res, 200, "", streaming)
	usage := gateway.UsageOf(prompt, text, res)
	meta := map[string]int{
		"promptTokenCount": usage["prompt_tokens"], "candidatesTokenCount": usage["completion_tokens"],
		"totalTokenCount": usage["total_tokens"] + usage["reasoning_tokens"],
	}
	if n := usage["reasoning_tokens"]; n > 0 {
		meta["thoughtsTokenCount"] = n
	}
	parts := make([]map[string]any, 0)
	thought := res.Reasoning
	if streaming {
		thought = gateway.RemainingOf(thought, res.EmittedReasoning)
		text = gateway.RemainingOf(text, sentText(res, gate))
	}
	if wantsThought && thought != "" {
		part := geminiText(thought, true)
		if stream == nil {
			parts = append(parts, part)
		} else {
			stream.write(geminiResponse(name, responseID, []map[string]any{part}, "", nil))
		}
	}
	if text != "" {
		parts = append(parts, geminiText(text, false))
	}
	for _, call := range calls {
		args := map[string]any{}
		_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
		parts = append(parts, map[string]any{"functionCall": map[string]any{
			"id": call.ID, "name": call.Function.Name, "args": args,
		}})
	}
	for _, artifact := range res.Artifacts {
		parts = append(parts, map[string]any{"inlineData": map[string]string{
			"mimeType": artifact.Mime, "data": base64.StdEncoding.EncodeToString(artifact.Data),
		}})
	}
	if len(parts) == 0 {
		parts = append(parts, geminiText("", false))
	}
	response := geminiResponse(name, responseID, parts, "STOP", meta)
	if stream == nil {
		writeJSON(w, 200, response)
	} else {
		stream.write(response)
		stream.finish()
	}
}

func geminiError(code int, message string) map[string]any {
	status := "UNAVAILABLE"
	switch code {
	case 400:
		status = "INVALID_ARGUMENT"
	case 401:
		status = "UNAUTHENTICATED"
	case 404:
		status = "NOT_FOUND"
	case 405:
		status = "METHOD_NOT_ALLOWED"
	case 429:
		status = "RESOURCE_EXHAUSTED"
	}
	return map[string]any{"error": map[string]any{"code": code, "status": status, "message": message}}
}

func geminiModel(name string, mc gemini.ModelConfig) map[string]any {
	return map[string]any{"name": "models/" + name, "baseModelId": name, "displayName": name,
		"version": config.Version, "description": mc.Desc,
		"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent", "countTokens"},
	}
}

func geminiText(text string, thought bool) map[string]any {
	part := map[string]any{"text": text}
	if thought {
		part["thought"] = true
	}
	return part
}

func geminiResponse(model, id string, parts []map[string]any, finish string, usage map[string]int) map[string]any {
	candidate := map[string]any{"index": 0, "content": map[string]any{"role": "model", "parts": parts}}
	if finish != "" {
		candidate["finishReason"] = finish
	}
	out := map[string]any{"modelVersion": model, "responseId": id, "candidates": []any{candidate}}
	if usage != nil {
		out["usageMetadata"] = usage
	}
	return out
}

type geminiStream struct {
	w            http.ResponseWriter
	sse, written bool
}

func (s *geminiStream) write(frame map[string]any) {
	data, _ := json.Marshal(frame)
	if s.sse {
		if !s.written {
			s.w.Header().Set("Content-Type", "text/event-stream")
			s.w.Header().Set("Cache-Control", "no-cache")
			s.w.Header().Set("X-Accel-Buffering", "no")
		}
		fmt.Fprintf(s.w, "data: %s\n\n", data)
	} else {
		if !s.written {
			s.w.Header().Set("Content-Type", "application/json; charset=utf-8")
			io.WriteString(s.w, "[\n")
		} else {
			io.WriteString(s.w, ",\n")
		}
		s.w.Write(data)
	}
	s.written = true
	if flusher, ok := s.w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (s *geminiStream) ping() {
	if s.written {
		flusher, _ := s.w.(http.Flusher)
		writeSSEPing(s.w, flusher)
	}
}

func (s *geminiStream) finish() {
	if !s.sse {
		io.WriteString(s.w, "\n]\n")
	}
}
