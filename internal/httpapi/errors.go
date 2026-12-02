package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

func generationErrorBody(err error) map[string]string {
	body := map[string]string{"message": err.Error(), "type": "upstream_error"}
	var mismatch *gateway.ModelDowngradeError
	var limited *pool.RateLimitError
	var tooLong *gateway.PromptTooLongError
	var videoQuota *gemini.VideoQuotaError
	var videoRefusal *gemini.VideoRefusalError
	switch {
	case errors.As(err, &videoQuota):
		body["type"], body["code"] = "insufficient_quota", "video_quota_exhausted"
	case errors.As(err, &videoRefusal):
		body["code"] = "video_refused"
	case errors.As(err, &tooLong):
		body["type"] = "invalid_request_error"
		body["code"] = "context_length_exceeded"
	case errors.As(err, &mismatch):
		body["type"] = "insufficient_quota"
		body["code"] = "model_downgraded"
	case errors.As(err, &limited):
		body["type"] = "rate_limit_exceeded"
		body["code"] = "ip_slot_full"
	}
	return body
}

// WriteGenerationError 在响应尚未开始时写入生成错误，保留模型与容量限流分类。
func generationErrorStatus(err error) int {
	var tooLong *gateway.PromptTooLongError
	if errors.As(err, &tooLong) {
		return http.StatusBadRequest
	}
	var mismatch *gateway.ModelDowngradeError
	var limited *pool.RateLimitError
	var videoQuota *gemini.VideoQuotaError
	if errors.As(err, &mismatch) || errors.As(err, &limited) || errors.As(err, &videoQuota) {
		return http.StatusTooManyRequests
	}
	return http.StatusBadGateway
}

// WriteGenerationError 在开流前保留业务错误的状态与分类。
func WriteGenerationError(w http.ResponseWriter, err error) {
	setGenerationRetryAfter(w, err)
	writeJSON(w, generationErrorStatus(err), map[string]interface{}{"error": generationErrorBody(err)})
}

func setGenerationRetryAfter(w http.ResponseWriter, err error) {
	var mismatch *gateway.ModelDowngradeError
	if errors.As(err, &mismatch) {
		if remaining := time.Until(mismatch.RetryAt); remaining > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(remaining.Seconds()))))
		}
	}
}

// WriteResponseFailure 为已经打开的 Responses 流写失败终态，不发送成功终态。
func WriteResponseFailure(w http.ResponseWriter, id, model string, err error) {
	body, _ := json.Marshal(map[string]interface{}{
		"type": "response.failed",
		"response": map[string]interface{}{
			"id": id, "object": "response", "status": "failed", "model": model,
			"error": generationErrorBody(err),
		},
	})
	fmt.Fprintf(w, "event: response.failed\ndata: %s\n\n", body)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}
