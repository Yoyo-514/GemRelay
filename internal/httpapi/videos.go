package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
)

func handleAdminVideoQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	report := gateway.GetVideoQuotaHistory(r.Context(), hours)
	if r.Context().Err() == nil {
		writeJSON(w, 200, report)
	}
}

func handleCreateVideo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]any{"error": map[string]string{"message": "method not allowed"}})
		return
	}
	req, data, contentType, err := readVideoRequest(r)
	if err != nil {
		writeVideoInputError(w, err.Error())
		return
	}
	prompt, _ := req["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		writeVideoInputError(w, "missing prompt")
		return
	}
	model, _ := req["model"].(string)
	if model == "" {
		model = "gemini-video"
	}
	if base, ok := gemini.Models[model]; !ok || base.Tool != gemini.ToolVideo {
		writeVideoInputError(w, "model must be a video model (gemini-video)")
		return
	}
	size, err := videoSize(req)
	if err != nil {
		writeVideoInputError(w, err.Error())
		return
	}
	job, quota, err := startVideoJob(prompt, model, size, req["input_reference"], data, contentType)
	if err != nil {
		writeVideoInputError(w, err.Error())
		return
	}
	if quota != nil {
		retryAfter := max(1, quota.ResetAt-time.Now().Unix())
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
		writeJSON(w, 429, map[string]any{"error": map[string]any{
			"message": quota.Error(), "type": "insufficient_quota", "code": "video_quota_exhausted",
			"retry_after": retryAfter, "reset_estimated": quota.Estimated,
		}})
		return
	}
	writeJSON(w, 200, job)
}

func startVideoJob(prompt, model, size string, reference any, data []byte, mime string) (*gateway.VideoJob, *gemini.VideoQuotaError, error) {
	images, err := gateway.PrepareVideoReference(reference, data, mime)
	if err != nil {
		return nil, nil, err
	}
	if quota := gateway.VideoPoolQuotaError(); quota != nil {
		return nil, quota, nil
	}
	return gateway.StartVideoWithInput(prompt, model, size, images), nil, nil
}

func writeVideoInputError(w http.ResponseWriter, message string) {
	writeJSON(w, 400, map[string]any{"error": map[string]string{"message": message, "type": "invalid_request_error"}})
}

// readVideoRequest 流式读取 multipart，参考图复用图片大小上限，文件保留在内存中。
func readVideoRequest(r *http.Request) (map[string]any, []byte, string, error) {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, nil, "", fmt.Errorf("bad json body")
		}
		return req, nil, "", nil
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, nil, "", fmt.Errorf("bad multipart body: %w", err)
	}
	req := map[string]any{}
	var reference []byte
	var referenceType string
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, "", fmt.Errorf("bad multipart body: %w", err)
		}
		name := part.FormName()
		if part.FileName() != "" {
			if name != "input_reference" || reference != nil {
				return nil, nil, "", fmt.Errorf("one input_reference image file is supported")
			}
			reference, err = io.ReadAll(io.LimitReader(part, gateway.MaxImageBytes+1))
			if err != nil {
				return nil, nil, "", err
			}
			if len(reference) > gateway.MaxImageBytes {
				return nil, nil, "", fmt.Errorf("input_reference exceeds %d bytes", gateway.MaxImageBytes)
			}
			if header := part.Header.Get("Content-Type"); header != "" {
				referenceType, _, err = mime.ParseMediaType(header)
				if err != nil {
					return nil, nil, "", err
				}
			}
			if referenceType == "" || referenceType == "application/octet-stream" {
				referenceType = http.DetectContentType(reference)
			}
		} else {
			value, err := io.ReadAll(part)
			if err != nil {
				return nil, nil, "", err
			}
			req[name] = string(value)
		}
		part.Close()
	}
	return req, reference, referenceType, nil
}

func videoSize(req map[string]any) (string, error) {
	size, ok := req["size"].(string)
	if req["size"] != nil && !ok {
		return "", fmt.Errorf("size must be a string")
	}
	if size == "" {
		size, ok = req["aspect_ratio"].(string)
		if req["aspect_ratio"] != nil && !ok {
			return "", fmt.Errorf("aspect_ratio must be a string")
		}
	}
	switch strings.ToLower(strings.TrimSpace(size)) {
	case "", "16:9", "landscape", "1280x720", "1920x1080":
		return "1280x720", nil
	case "9:16", "portrait", "720x1280", "1080x1920":
		return "720x1280", nil
	}
	return "", fmt.Errorf("unsupported size %q: use 1280x720 (16:9) or 720x1280 (9:16)", size)
}

func handleExtendVideo(w http.ResponseWriter, r *http.Request, parentID string) {
	req, data, contentType, err := readVideoRequest(r)
	if err != nil {
		writeVideoInputError(w, err.Error())
		return
	}
	prompt, _ := req["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		writeVideoInputError(w, "missing prompt")
		return
	}
	images, err := gateway.PrepareVideoReference(req["input_reference"], data, contentType)
	if err != nil {
		writeVideoInputError(w, err.Error())
		return
	}
	job, err := gateway.ExtendVideo(parentID, prompt, images)
	if errors.Is(err, gateway.ErrVideoNotFound) {
		writeJSON(w, 404, map[string]any{"error": map[string]string{"message": err.Error(), "type": "not_found"}})
		return
	}
	if err != nil {
		writeJSON(w, 409, map[string]any{"error": map[string]string{"message": err.Error(), "type": "invalid_request_error"}})
		return
	}
	writeJSON(w, 200, job)
}

func handleVideoItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/videos/")
	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	if r.Method == http.MethodPost && len(parts) == 2 && (parts[1] == "extend" || parts[1] == "remix") {
		handleExtendVideo(w, r, id)
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, 405, map[string]any{"error": map[string]string{"message": "method not allowed"}})
		return
	}
	j := gateway.VideoJobByID(id)
	if j == nil {
		writeJSON(w, 404, map[string]any{"error": map[string]string{"message": "video job not found", "type": "not_found"}})
		return
	}
	if len(parts) == 2 && parts[1] == "content" {
		status := j.Status
		mp4, mime := j.Content()
		if status != "completed" || len(mp4) == 0 {
			writeJSON(w, 404, map[string]any{"error": map[string]string{
				"message": "video not ready (status=" + status + ")", "type": "not_found"}})
			return
		}
		w.Header().Set("Content-Type", mime)
		w.WriteHeader(200)
		_, _ = w.Write(mp4)
		return
	}
	writeJSON(w, 200, j)
}
