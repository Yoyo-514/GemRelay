package gateway

import (
	"fmt"

	"gemrelay/internal/config"
	"gemrelay/internal/gemini"
)

// ModelDowngradeError 保留模型不匹配的证据，供 HTTP 与流式错误统一分类。
type ModelDowngradeError struct {
	Requested string
	Actual    string
	Expected  string
}

func (e *ModelDowngradeError) Error() string {
	return fmt.Sprintf("strict_model：请求 %s，但上游实际使用 %s（期望 %s）。可能是账号额度耗尽或尚未开放该模型；请检查额度、换号或关闭严格模型校验。", e.Requested, e.Actual, e.Expected)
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
