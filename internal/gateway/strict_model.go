package gateway

import (
	"fmt"
	"math"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/gemini"
)

// ModelDowngradeError 保留模型不匹配的证据，供 HTTP 与流式错误统一分类。
type ModelDowngradeError struct {
	Requested string
	Actual    string
	Expected  string
	RetryAt   time.Time
}

func (e *ModelDowngradeError) Error() string {
	message := fmt.Sprintf("strict_model：请求 %s，上游模型 %s，期望 %s。", e.Requested, e.Actual, e.Expected)
	if remaining := time.Until(e.RetryAt); remaining > 0 {
		return fmt.Sprintf("%s 模型冷却最早在 %d 秒后结束。", message, int(math.Ceil(remaining.Seconds())))
	}
	return message
}

// StrictModelViolation 根据请求模型与生成证据返回统一的模型错误。
func StrictModelViolation(model string, res *gemini.StreamResult) error {
	if !config.Runtime().StrictModel || res == nil {
		return nil
	}
	mc, ok := gemini.Models[model]
	if !ok {
		return nil
	}
	return modelViolation(mc, model, res.UpstreamModel)
}
