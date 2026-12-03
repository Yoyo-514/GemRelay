package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
)

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	body, _ := json.Marshal(data)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(status)
	w.Write(body)
}

func handleModels(w http.ResponseWriter, r *http.Request) {
	var data []map[string]interface{}
	for name, c := range gateway.AvailableModels() {
		data = append(data, map[string]interface{}{
			"id":          name,
			"object":      "model",
			"created":     1700000000,
			"owned_by":    "google",
			"description": c.Desc,
		})
	}
	writeJSON(w, 200, map[string]interface{}{"object": "list", "data": data})
}

func handleRoot(w http.ResponseWriter, r *http.Request) {
	var modelNames []string
	for n := range gateway.AvailableModels() {
		modelNames = append(modelNames, n)
	}
	writeJSON(w, 200, map[string]interface{}{
		"status":  "ok",
		"version": config.Version,
		"models":  modelNames,
	})
}

func handleOptions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.WriteHeader(204)
}

// rejectUnsupported 检查客户端传了但我们兑现不了的字段。
//
// 只拦"静默忽略会让客户端拿到错误结果"的：n>1 少给候选、图片输入被丢掉会
// 让模型答非所问。采样类参数（temperature/top_p/max_tokens/...）上游根本
// 没有对应旋钮，收下忽略即可，报错反而会挡住正常客户端。
func rejectUnsupported(req map[string]interface{}, messages []map[string]interface{}) error {
	if n, ok := req["n"].(float64); ok && n > 1 {
		return fmt.Errorf("n=%d not supported: upstream returns a single candidate", int(n))
	}
	for _, m := range messages {
		parts, ok := m["content"].([]interface{})
		if !ok {
			continue
		}
		for _, c := range parts {
			cm, ok := c.(map[string]interface{})
			if !ok {
				continue
			}
			switch gateway.GetStr(cm, "type") {
			case "image_url", "input_image":
				// 有 cookie 就能收：图会被上传成附件再引用。匿名不行 —— 传得上去，
				// 但一引用就被服务端拒，收下只会让客户端拿到一个看不懂的失败。
				if !gateway.HasCookie() {
					return fmt.Errorf("image input needs a Google account cookie: anonymous " +
						"uploads succeed but referencing them in a conversation is rejected " +
						"upstream. Add a cookie in the admin panel (Cookie pool)")
				}
			case "video_url", "input_video":
				// 视频跟图片同理：登录态才能引用，匿名一引用就 1100。
				if !gateway.HasCookie() {
					return fmt.Errorf("video input needs a Google account cookie: anonymous " +
						"uploads succeed but referencing them in a conversation is rejected " +
						"upstream. Add a cookie in the admin panel (Cookie pool)")
				}
			case "file", "input_file", "input_audio":
				if !gateway.HasCookie() {
					return fmt.Errorf("file and audio input needs a Google account cookie: add a cookie in the admin panel (Cookie pool)")
				}
			}
		}
	}
	return nil
}

// 50 MiB 附件经 base64 编码约为 67 MiB，再为 JSON 和文本预留空间。
const maxGenerationBodyBytes = 80 * 1024 * 1024

func readGenerationBody(w http.ResponseWriter, r *http.Request) ([]byte, int, error) {
	tooLarge := func() ([]byte, int, error) {
		return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d MiB", maxGenerationBodyBytes>>20)
	}
	if r.ContentLength > maxGenerationBodyBytes {
		return tooLarge()
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxGenerationBodyBytes))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return tooLarge()
		}
		return nil, http.StatusBadRequest, err
	}
	return body, 0, nil
}

func handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	body, status, err := readGenerationBody(w, r)
	if err != nil {
		writeJSON(w, status, map[string]interface{}{"error": map[string]string{"message": err.Error()}})
		return
	}
	var req map[string]interface{}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{"message": "invalid JSON"}})
		return
	}

	modelInput := gateway.GetStr(req, "model")
	if modelInput == "" {
		modelInput = config.Runtime().DefaultModel
	}
	modelName, modelCfg, err := gateway.ResolveModel(modelInput)
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{"message": err.Error()}})
		return
	}

	messagesRaw, _ := req["messages"].([]interface{})
	var messages []map[string]interface{}
	for _, m := range messagesRaw {
		if mm, ok := m.(map[string]interface{}); ok {
			messages = append(messages, mm)
		}
	}

	toolsRaw, _ := req["tools"].([]interface{})
	var tools []map[string]interface{}
	for _, t := range toolsRaw {
		if tm, ok := t.(map[string]interface{}); ok {
			tools = append(tools, tm)
		}
	}

	if err := rejectUnsupported(req, messages); err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{
			"message": err.Error(), "type": "invalid_request_error"}})
		return
	}

	// 附件先解码，等选号和确定出口后再上传。
	images, err := gateway.CollectImages(messages, "")
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{
			"message": err.Error(), "type": "invalid_request_error"}})
		return
	}

	prompt, latest := gateway.MessagesToPrompt(messages, tools, req["tool_choice"])
	if strings.TrimSpace(prompt) == "" && len(images) == 0 {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{"message": "empty prompt"}})
		return
	}

	stream, _ := req["stream"].(bool)
	includeUsage := false
	if so, ok := req["stream_options"].(map[string]interface{}); ok {
		includeUsage, _ = so["include_usage"].(bool)
	}

	cid := "chatcmpl-" + gateway.RandHex(12)
	created := time.Now().Unix()

	// 带 tools 时正文过一道围栏闸门：```tool_call``` 块要完整文本才能解析，
	// 直接转发会把围栏原文推给客户端，所以只放行确定不在围栏里的部分。
	// 思考链跟围栏无关，两种情况都直接流。
	var sse *ChatStream
	var gate *gateway.ToolFenceGate
	var onDelta, onReasoning func(string)
	var ka *keepalive
	if stream {
		sse = NewChatStream(w, cid, created, modelName)
		ka = startKeepalive(sse.ping)
		defer ka.stop()
		onReasoning = ka.guard(sse.SendReasoning)
		if len(tools) == 0 {
			onDelta = ka.guard(sse.SendContent)
		} else {
			gate = gateway.NewToolFenceGate(ka.guard(sse.SendContent))
			onDelta = gate.Push
		}
	}

	text, toolCalls, res, err := gateway.CallGeminiRequest(r.Context(), prompt, latest, modelCfg, messages, tools,
		req["tool_choice"], conversationCaller(r, req), images, onDelta, onReasoning)
	ka.stop()
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		gateway.RecordRequest("chat.completions", modelName, prompt, "", res, generationErrorStatus(err), err.Error(), stream)
		if sse != nil && sse.Started() {
			sse.Fail(err) // 已经开流，HTTP 状态码改不了了
			return
		}
		WriteGenerationError(w, err)
		return
	}

	msg := map[string]interface{}{"role": "assistant"}
	if text != "" {
		msg["content"] = text
	} else {
		msg["content"] = nil
	}
	// 思考链走 reasoning_content —— DeepSeek-R1 带起来的事实标准，newapi 和
	// 主流客户端都认，会渲染成可折叠的「思考过程」。只有 3.1 Pro 有，其余为空。
	if res != nil && res.Reasoning != "" {
		msg["reasoning_content"] = res.Reasoning
	}
	finish := "stop"
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
		finish = "tool_calls"
	}

	gateway.RecordRequest("chat.completions", modelName, prompt, text, res, 200, "", stream)
	if stream {
		var usage map[string]int
		if includeUsage {
			usage = gateway.UsageOf(prompt, text, res)
		}
		// 真流式已发出的不重发，只补尾巴；有 tools 时没走真流式，这里发全量。
		// 思考链同理，且要在正文之前补——保持「先思考后回答」的顺序。
		if res != nil && res.Reasoning != "" {
			if rest := gateway.RemainingOf(res.Reasoning, res.EmittedReasoning); rest != "" {
				sse.SendReasoning(rest)
			}
		}
		// 补尾巴要跟**实际发给客户端的内容**比。走了闸门时 res.Emitted 含围栏
		// 原文，拿它比前缀会对不上，尾巴会整段丢掉。
		if rest := gateway.RemainingOf(text, sentText(res, gate)); rest != "" {
			sse.SendContent(rest)
		}
		if len(toolCalls) > 0 {
			sse.SendToolCalls(toolCalls)
		}
		sse.Finish(finish, usage)
		return
	}

	writeJSON(w, 200, map[string]interface{}{
		"id":      cid,
		"object":  "chat.completion",
		"created": created,
		"model":   modelName,
		"choices": []map[string]interface{}{{
			"index":         0,
			"message":       msg,
			"finish_reason": finish,
		}},
		"usage": gateway.UsageOf(prompt, text, res),
	})
}

// sentText 返回本次实际发给客户端的正文。
// 没走围栏闸门时就是 deltaTracker 发出的那些；走了闸门时以闸门为准 ——
// 闸门扣掉了围栏，跟 res.Emitted 不是同一份文本。
func sentText(res *gemini.StreamResult, gate *gateway.ToolFenceGate) string {
	if gate != nil {
		return gate.Sent()
	}
	if res == nil {
		return ""
	}
	return res.Emitted
}

// handleResponses implements OpenAI's /v1/responses (Codex CLI format).
func conversationCaller(r *http.Request, req map[string]interface{}) string {
	scope, _ := json.Marshal([4]string{r.URL.Path, requestAPIKey(r), gateway.GetStr(req, "user"), gateway.GetStr(req, "prompt_cache_key")})
	return string(scope)
}

func handleResponses(w http.ResponseWriter, r *http.Request) {
	body, status, err := readGenerationBody(w, r)
	if err != nil {
		writeJSON(w, status, map[string]interface{}{"error": map[string]string{"message": err.Error()}})
		return
	}
	var req map[string]interface{}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{"message": "invalid JSON"}})
		return
	}

	modelInput := gateway.GetStr(req, "model")
	if modelInput == "" {
		modelInput = config.Runtime().DefaultModel
	}
	modelName, modelCfg, err := gateway.ResolveModel(modelInput)
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{"message": err.Error()}})
		return
	}

	messages := responsesMessages(req)

	toolsRaw, _ := req["tools"].([]interface{})
	var tools []map[string]interface{}
	for _, t := range toolsRaw {
		tm, ok := t.(map[string]interface{})
		if !ok {
			continue
		}
		// Normalize Responses API tool shape to Chat Completions shape.
		if gateway.GetStr(tm, "type") == "function" && tm["function"] == nil {
			tools = append(tools, map[string]interface{}{
				"type": "function",
				"function": map[string]interface{}{
					"name":        gateway.GetStr(tm, "name"),
					"description": gateway.GetStr(tm, "description"),
					"parameters":  tm["parameters"],
				},
			})
		} else {
			tools = append(tools, tm)
		}
	}

	if err := rejectUnsupported(req, messages); err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{
			"message": err.Error(), "type": "invalid_request_error"}})
		return
	}

	images, err := gateway.CollectImages(messages, "")
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{
			"message": err.Error(), "type": "invalid_request_error"}})
		return
	}

	prompt, latest := gateway.MessagesToPrompt(messages, tools, req["tool_choice"])
	if strings.TrimSpace(prompt) == "" && len(images) == 0 {
		writeJSON(w, 400, map[string]interface{}{"error": map[string]string{"message": "empty input"}})
		return
	}

	stream, _ := req["stream"].(bool)
	rid := "resp_" + gateway.RandHex(16)
	mid := "msg_" + gateway.RandHex(12)

	// Responses 流式协议要求先 response.output_item.added 声明 item，才能对它发
	// output_text.delta；漏了 Codex 这类严格客户端会报 "OutputTextDelta without active
	// item"。msgIndex/nextIdx 给每个 output item 分配序号，ensureMsg 惰性声明 message
	// item（首个 delta 时才发，纯工具调用轮不发空 message）。
	msgIndex := -1
	nextIdx := 0
	var ensureMsg func()

	// 流式要先把头和 response.created 发出去，才能边收边推 delta。
	// 代价是一旦开了流 HTTP 状态码就改不了了，上游失败只能用 response.failed
	// 事件告知 —— 跟 /v1/chat/completions 那条路的取舍一致。
	var writeEvent func(string, interface{})
	var emitDelta func(string)
	var gate *gateway.ToolFenceGate
	var onDelta func(string)
	var ka *keepalive
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no") // 关掉反代对 SSE 的缓冲，见 sse.go
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		writeEvent = func(eventType string, payload interface{}) {
			pj, _ := json.Marshal(payload)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, pj)
			if flusher != nil {
				flusher.Flush()
			}
		}
		writeEvent("response.created", map[string]interface{}{
			"type": "response.created",
			"response": map[string]interface{}{
				"id":     rid,
				"object": "response",
				"status": "in_progress",
				"model":  modelName,
				"output": []interface{}{},
			},
		})
		ensureMsg = func() {
			if msgIndex >= 0 {
				return
			}
			msgIndex = nextIdx
			nextIdx++
			writeEvent("response.output_item.added", map[string]interface{}{
				"type":         "response.output_item.added",
				"output_index": msgIndex,
				"item": map[string]interface{}{
					"id": mid, "type": "message", "role": "assistant",
					"status": "in_progress", "content": []interface{}{},
				},
			})
			writeEvent("response.content_part.added", map[string]interface{}{
				"type": "response.content_part.added", "item_id": mid,
				"output_index": msgIndex, "content_index": 0,
				"part": map[string]interface{}{"type": "output_text", "text": "", "annotations": []interface{}{}},
			})
		}
		emitDelta = func(d string) {
			ensureMsg()
			writeEvent("response.output_text.delta", map[string]interface{}{
				"type":          "response.output_text.delta",
				"item_id":       mid,
				"output_index":  msgIndex,
				"content_index": 0,
				"delta":         d,
			})
		}
		ka = startKeepalive(func() { writeSSEPing(w, flusher) })
		defer ka.stop()
		emitDelta = ka.guard(emitDelta)
		// 跟 chat 那条路同一套围栏闸门：带 tools 时只放行确定不在围栏里的部分。
		if len(tools) == 0 {
			onDelta = emitDelta
		} else {
			gate = gateway.NewToolFenceGate(emitDelta)
			onDelta = gate.Push
		}
	}

	// onReasoning 传 nil：Responses API 有自己的 reasoning 事件形状，跟 chat 的
	// reasoning_content 不通用，这条路目前不暴露思考链。
	text, toolCalls, res, err := gateway.CallGeminiRequest(r.Context(), prompt, latest, modelCfg, messages, tools,
		req["tool_choice"], conversationCaller(r, req), images, onDelta, nil)
	ka.stop()
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		gateway.RecordRequest("responses", modelName, prompt, "", res, generationErrorStatus(err), err.Error(), stream)
		if stream {
			WriteResponseFailure(w, rid, modelName, err)
			return
		}
		WriteGenerationError(w, err)
		return
	}

	var output []map[string]interface{}
	for _, tc := range toolCalls {
		output = append(output, map[string]interface{}{
			"type":      "function_call",
			"id":        tc.ID,
			"call_id":   tc.ID,
			"name":      tc.Function.Name,
			"arguments": tc.Function.Arguments,
			"status":    "completed",
		})
	}
	if text != "" || len(toolCalls) == 0 {
		output = append(output, map[string]interface{}{
			"type":   "message",
			"id":     mid,
			"role":   "assistant",
			"status": "completed",
			"content": []map[string]interface{}{{
				"type":        "output_text",
				"text":        text,
				"annotations": []interface{}{},
			}},
		})
	}

	gateway.RecordRequest("responses", modelName, prompt, text, res, 200, "", stream)
	if stream {
		// 补上闸门扣住、或前缀 diff 跳过的尾巴，再发终态事件。
		if rest := gateway.RemainingOf(text, sentText(res, gate)); rest != "" {
			emitDelta(rest)
		}
		for _, item := range output {
			switch item["type"] {
			case "function_call":
				// 工具调用 item 也要 added → done 包起来，Codex 才认。
				idx := nextIdx
				nextIdx++
				writeEvent("response.output_item.added", map[string]interface{}{
					"type": "response.output_item.added", "output_index": idx, "item": item,
				})
				writeEvent("response.function_call_arguments.done", map[string]interface{}{
					"type":      "response.function_call_arguments.done",
					"item_id":   item["id"],
					"call_id":   item["call_id"],
					"name":      item["name"],
					"arguments": item["arguments"],
				})
				writeEvent("response.output_item.done", map[string]interface{}{
					"type": "response.output_item.done", "output_index": idx, "item": item,
				})
			case "message":
				ensureMsg() // 没有 delta 但有正文时，这里补声明 message item
				if cps, ok := item["content"].([]map[string]interface{}); ok {
					for ci, cp := range cps {
						writeEvent("response.output_text.done", map[string]interface{}{
							"type":          "response.output_text.done",
							"item_id":       item["id"],
							"output_index":  msgIndex,
							"content_index": ci,
							"text":          cp["text"],
						})
						writeEvent("response.content_part.done", map[string]interface{}{
							"type": "response.content_part.done", "item_id": item["id"],
							"output_index": msgIndex, "content_index": ci,
							"part": map[string]interface{}{"type": "output_text", "text": cp["text"], "annotations": []interface{}{}},
						})
					}
				}
				writeEvent("response.output_item.done", map[string]interface{}{
					"type": "response.output_item.done", "output_index": msgIndex, "item": item,
				})
			}
		}
		respObj := map[string]interface{}{
			"id":     rid,
			"object": "response",
			"status": "completed",
			"model":  modelName,
			"output": output,
			"usage":  gateway.BuildUsage(prompt, text, true),
		}
		writeEvent("response.completed", map[string]interface{}{
			"type":     "response.completed",
			"response": respObj,
		})
		return
	}

	writeJSON(w, 200, map[string]interface{}{
		"id":         rid,
		"object":     "response",
		"created_at": time.Now().Unix(),
		"status":     "completed",
		"model":      modelName,
		"output":     output,
		"usage":      gateway.BuildUsage(prompt, text, true),
	})
}
