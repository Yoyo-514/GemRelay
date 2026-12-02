package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gemini"
	"gemrelay/internal/storage"
)

// BuildUsage 用 tiktoken 算 token 数，跟 requests 表里记的口径保持一致。
// responsesAPI=true 时用 /v1/responses 的字段名（input_tokens/output_tokens）。
func BuildUsage(prompt, text string, responsesAPI bool) map[string]int {
	return buildUsageWithReasoning(prompt, text, "", responsesAPI)
}

// buildUsageWithReasoning 在 usage 里单列思考链的 token 数。
//
// 思考链**不计入** completion_tokens：它是模型自己的推理过程，客户端默认不展示，
// 算进去等于让用户为看不见的输出买单（下游 newapi 是按 completion_tokens 计费的）。
// 单列在 completion_tokens_details.reasoning_tokens 里，跟 OpenAI 的做法一致，
// 想计费的人自己加。
func buildUsageWithReasoning(prompt, text, reasoning string, responsesAPI bool) map[string]int {
	// 媒体产物是 base64 data URL，上百万字符。不计进 output token：那是二进制内容，
	// 按 token 计费等于让用户为看不见的字节买单，下游 newapi 按 output token 收钱。
	in, out := CountTokens(prompt), CountTokens(gemini.StripDataURLs(text))
	if responsesAPI {
		return map[string]int{
			"input_tokens":  in,
			"output_tokens": out,
			"total_tokens":  in + out,
		}
	}
	u := map[string]int{
		"prompt_tokens":     in,
		"completion_tokens": out,
		"total_tokens":      in + out,
	}
	if reasoning != "" {
		u["reasoning_tokens"] = CountTokens(reasoning)
	}
	return u
}

func CallGemini(prompt, latest string, mc gemini.ModelConfig, tools []map[string]interface{},
	images []pendingUpload, onDelta, onReasoning func(string)) (string, []ToolCall, *gemini.StreamResult, error) {
	return callGemini(context.Background(), prompt, latest, mc, tools, images, onDelta, onReasoning)
}

// CallGeminiRequest 按现有多轮条件分流，并把 HTTP 请求的取消信号传到生成请求。
func CallGeminiRequest(ctx context.Context, prompt, latest string, mc gemini.ModelConfig, messages, tools []map[string]any,
	choice any, caller string, files []pendingUpload, onDelta, onReasoning func(string)) (string, []ToolCall, *gemini.StreamResult, error) {
	if config.Runtime().MultiTurn && len(files) == 0 && mc.Tool == 0 {
		return callGeminiConv(ctx, messages, mc, tools, choice, caller, onDelta, onReasoning)
	}
	return callGemini(ctx, prompt, latest, mc, tools, files, onDelta, onReasoning)
}

func callGemini(ctx context.Context, prompt, latest string, mc gemini.ModelConfig, tools []map[string]any,
	images []pendingUpload, onDelta, onReasoning func(string)) (string, []ToolCall, *gemini.StreamResult, error) {
	res, err := streamGenerateWithFiles(ctx, prompt, latest, mc, images, onDelta, onReasoning, nil)
	if err != nil {
		// res 非 nil：失败时它只带归属（哪个号 / 哪个出口），给 recordRequest 用
		return "", nil, res, err
	}
	text := gemini.ExtractResponseText(res.Raw)
	// 画布：HTML 文档内联在响应里（不像图/乐要下载），从 immersive 结构里抠出来。
	// 标准文本提取只拿到 preamble（"I will generate…"），文档在 inner[4][0][30]…，
	// 用 extractCanvasDoc 单独取。
	if mc.Tool == gemini.ToolCanvas {
		doc := gemini.ExtractCanvasDoc(res.Raw)
		if doc == "" {
			return "", nil, res, fmt.Errorf("canvas generation failed: no HTML document in response (raw %d bytes)", len(res.Raw))
		}
		if text != "" && !strings.Contains(doc, text) {
			return text + "\n\n" + doc, nil, res, nil // preamble + 文档
		}
		return doc, nil, res, nil
	}
	// 媒体模型（生图/音乐）：生成 200 了但产物字节没取回来，直接报错而不是返回一个
	// 只有文字没有图的半成品 —— 客户端要的就是那张图/那段乐。
	if mc.Tool == gemini.ToolImage || mc.Tool == gemini.ToolMusic || mc.Tool == gemini.ToolVideo {
		if len(res.Artifacts) == 0 {
			msg := res.MediaErr
			if msg == "" {
				msg = "媒体产物取回失败"
			}
			return "", nil, res, fmt.Errorf("media generation succeeded but artifact retrieval failed: %s", msg)
		}
		// 产物以 base64 data URL 追加到正文（可能没正文，只有图/乐/视频）。
		text = gemini.AppendArtifactMarkdown(text, res.Artifacts)
		return text, nil, res, nil
	}
	text, toolCalls, err := parseGeneratedResult(text, res, len(tools) > 0)
	return text, toolCalls, res, err
}

func parseGeneratedResult(text string, res *gemini.StreamResult, withTools bool) (string, []ToolCall, error) {
	if len(res.Artifacts) > 0 && text == "" {
		return gemini.AppendArtifactMarkdown(text, res.Artifacts), nil, nil
	}
	text, calls, err := parseGeneratedText(text, withTools, len(res.Raw))
	if err == nil && len(res.Artifacts) > 0 {
		text = gemini.AppendArtifactMarkdown(text, res.Artifacts)
	}
	return text, calls, err
}

// fetchImplicitMedia 复用生成账号及原出口取回文本模型自动生成的媒体。
func fetchImplicitMedia(mc gemini.ModelConfig, result *gemini.StreamResult, cookie, sapisid, xsrf, proxyURL string) {
	if mc.Tool != 0 || cookie == "" || xsrf == "" {
		return
	}
	tool := gemini.ReportedMediaTool(result.UpstreamModel)
	if tool == 0 {
		return
	}
	mime := "image/png"
	if tool == gemini.ToolMusic {
		mime = "audio/mpeg"
	}
	artifacts, err := gemini.FetchMediaArtifacts(tool, result.Raw, gemini.ExtractConversationID(result.Raw), cookie, sapisid, xsrf, proxyURL, mime, result.AuthUser)
	if err != nil {
		config.Logf("[media] 取回自动生成的产物失败: %v", err)
		result.MediaErr = err.Error()
		return
	}
	result.Artifacts = artifacts
}

func parseGeneratedText(text string, withTools bool, rawSize int) (string, []ToolCall, error) {
	// 正常的结束帧也可能含 BardErrorInfo；是否有可返回内容才是判据。
	if text == "" {
		return "", nil, fmt.Errorf("upstream returned no content frame (raw %d bytes)", rawSize)
	}
	if !withTools {
		return text, nil, nil
	}
	clean, calls, diagnostic := parseToolCallsWithDiagnostic(text)
	if clean == "" && len(calls) == 0 {
		return "", nil, fmt.Errorf("upstream reply had only an unparseable tool_call block (%s; raw %d bytes)", diagnostic, rawSize)
	}
	return clean, calls, nil
}

// RecordRequest writes one row of metadata to the requests table.
// Privacy: the prompt/response strings themselves are never persisted —
// only their length, model name, latency, status, and proxy info.
func RecordRequest(endpoint, model, prompt, response string, res *gemini.StreamResult, status int, errStr string, stream bool) {
	// 媒体产物是超长 base64，剥掉再算 token/长度：既不让它污染统计，也免得在请求线程里
	// 对上百万字符跑 tiktoken 白白拖慢。
	response = gemini.StripDataURLs(response)
	r := &storage.RequestRow{
		TS:            time.Now().Unix(),
		Model:         model,
		Status:        status,
		Error:         errStr,
		PromptChars:   len(prompt),
		ResponseChars: len(response),
		PromptTokens:  CountTokens(prompt),
		OutputTokens:  CountTokens(response),
		Endpoint:      endpoint,
	}
	if stream {
		r.Stream = 1
	}
	if res != nil {
		r.UpstreamModel = res.UpstreamModel
		r.TotalMs = res.TotalMs
		r.TTFBMs = &res.TTFBMs
		if res.ProxyID > 0 {
			r.ProxyID = &res.ProxyID
		}
		r.ProxyName = res.ProxyName
		if res.AccountID > 0 {
			r.AccountID = &res.AccountID
		}
		r.AccountLabel = res.AccountLabel
	}
	go storage.InsertRequest(r)
}

// UsageOf 是 buildUsageWithReasoning 的便捷包装，res 可能为 nil。
func UsageOf(prompt, text string, res *gemini.StreamResult) map[string]int {
	r := ""
	if res != nil {
		r = res.Reasoning
	}
	return buildUsageWithReasoning(prompt, text, r, false)
}

// RemainingOf 返回 full 里还没发出去的尾巴。emitted 为空时返回全文。
func RemainingOf(full, emitted string) string {
	if emitted == "" {
		return full
	}
	if strings.HasPrefix(full, emitted) {
		return full[len(emitted):]
	}
	// 前缀对不上（上游中途改写过），已发的收不回，不再补发以免重复。
	return ""
}
