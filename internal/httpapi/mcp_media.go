package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"gemrelay/internal/gateway"
)

func mcpMediaTools() []map[string]any {
	tool := func(name, description, required string, props map[string]any) map[string]any {
		return map[string]any{"name": name, "description": description, "inputSchema": map[string]any{
			"type": "object", "properties": props, "required": []string{required},
		}}
	}
	str := map[string]any{"type": "string"}
	return []map[string]any{
		tool("generate_image", "Generate or edit an image and attach the result.", "prompt", map[string]any{
			"prompt": str, "image_urls": map[string]any{"type": "array", "items": str, "description": "Optional reference images as data URLs or HTTP(S) links."},
		}),
		tool("generate_music", "Generate music and attach the result.", "prompt", map[string]any{"prompt": str}),
		tool("create_video_task", "Start a video job and return its ID for polling.", "prompt", map[string]any{
			"prompt": str, "size": map[string]any{"type": "string", "enum": []string{"1280x720", "720x1280"}}, "input_reference": str,
		}),
		tool("get_video_status", "Read a video job; include_video attaches the completed MP4.", "id", map[string]any{
			"id": str, "include_video": map[string]any{"type": "boolean"},
		}),
	}
}

func callMCPMedia(ctx context.Context, name string, raw json.RawMessage) (map[string]any, error, bool) {
	var result map[string]any
	var err error
	switch name {
	case "generate_image", "generate_music":
		var args struct {
			Prompt string   `json:"prompt"`
			Images []string `json:"image_urls"`
		}
		if err = decodeMCPArgs(raw, &args); err == nil {
			model := "gemini-image"
			if name == "generate_music" {
				model, args.Images = "gemini-music", nil
			}
			result, err = mcpGenerateMedia(ctx, model, strings.TrimSpace(args.Prompt), args.Images)
		}
	case "create_video_task":
		var args struct {
			Prompt    string `json:"prompt"`
			Size      string `json:"size"`
			Reference string `json:"input_reference"`
		}
		if err = decodeMCPArgs(raw, &args); err == nil {
			result, err = mcpCreateVideo(strings.TrimSpace(args.Prompt), args.Size, strings.TrimSpace(args.Reference))
		}
	case "get_video_status":
		var args struct {
			ID      string `json:"id"`
			Include bool   `json:"include_video"`
		}
		if err = decodeMCPArgs(raw, &args); err == nil {
			if job := gateway.VideoJobByID(strings.TrimSpace(args.ID)); job != nil {
				result = mcpVideoResult(job, args.Include)
			} else {
				err = fmt.Errorf("video job not found")
			}
		}
	default:
		return nil, nil, false
	}
	return result, err, true
}

func decodeMCPArgs(raw json.RawMessage, dst any) error {
	if len(raw) > 0 && json.Unmarshal(raw, dst) != nil {
		return fmt.Errorf("invalid tool arguments")
	}
	return nil
}

func mcpGenerateMedia(ctx context.Context, model, prompt string, refs []string) (map[string]any, error) {
	if prompt == "" {
		return nil, fmt.Errorf("missing prompt")
	}
	_, mc, err := gateway.ResolveModel(model)
	if err != nil {
		return nil, err
	}
	parts := make([]any, 0, len(refs))
	for _, src := range refs {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": strings.TrimSpace(src)})
	}
	images, err := gateway.CollectImages([]map[string]any{{"content": parts}}, "")
	if err != nil {
		return nil, err
	}
	_, _, res, err := gateway.CallGeminiRequest(ctx, prompt, prompt, mc, nil, nil, nil, "", images, nil, nil)
	if err != nil {
		return nil, err
	}
	content := []map[string]any{{"type": "text", "text": fmt.Sprintf("Generated %d file(s).", len(res.Artifacts))}}
	for _, artifact := range res.Artifacts {
		content = append(content, mcpArtifact(artifact.Mime, artifact.Data))
	}
	return map[string]any{"content": content}, nil
}

func mcpCreateVideo(prompt, dimension, reference string) (map[string]any, error) {
	if prompt == "" {
		return nil, fmt.Errorf("missing prompt")
	}
	size, err := videoSize(map[string]any{"size": dimension})
	if err != nil {
		return nil, err
	}
	var source any
	if reference != "" {
		source = reference
	}
	job, quota, err := startVideoJob(prompt, "gemini-video", size, source, nil, "")
	if err != nil {
		return nil, err
	}
	if quota != nil {
		return nil, quota
	}
	return mcpVideoResult(job, false), nil
}

func mcpVideoResult(job *gateway.VideoJob, include bool) map[string]any {
	state, _ := json.Marshal(job)
	content := []map[string]any{{"type": "text", "text": string(state)}}
	if include && job.Status == "completed" {
		data, mime := job.Content()
		content = append(content, mcpArtifact(mime, data))
	}
	return map[string]any{"content": content}
}

func mcpArtifact(mime string, data []byte) map[string]any {
	encoded := base64.StdEncoding.EncodeToString(data)
	kind, _, _ := strings.Cut(mime, "/")
	if kind == "image" || kind == "audio" {
		return map[string]any{"type": kind, "mimeType": mime, "data": encoded}
	}
	return map[string]any{"type": "resource", "resource": map[string]any{
		"uri": "gemini://artifact/" + gateway.RandHex(8), "mimeType": mime, "blob": encoded,
	}}
}
