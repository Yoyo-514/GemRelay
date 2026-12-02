package gemini

import (
	"regexp"
	"strings"
)

var modelNameSeparators = regexp.MustCompile(`[^a-z0-9.]+`)

func normalizeModelName(value string) string {
	return strings.TrimSpace(modelNameSeparators.ReplaceAllString(strings.ToLower(value), " "))
}

// ReportedMediaTool 根据上游名称识别文本会话自动切换的媒体后端。
func ReportedMediaTool(upstream string) int {
	name := normalizeModelName(upstream)
	switch {
	case name == "nano banana" || strings.HasPrefix(name, "nano banana "):
		return ToolImage
	case name == "lyria" || strings.HasPrefix(name, "lyria "):
		return ToolMusic
	default:
		return 0
	}
}

// ModelDowngraded 只报告已知模型与上游显示名的不匹配；缺失证据或未知模型时放行。
// 不根据显示名推断思考级别，也不把不匹配等同于已证实的额度耗尽。
func ModelDowngraded(model, upstream string) (bool, string) {
	mc, ok := Models[model]
	if !ok {
		return false, ""
	}
	return ModelConfigDowngraded(mc, upstream)
}

// ModelConfigDowngraded 比较模型登记的显示名和别名，允许思考之类的整词后缀。
func ModelConfigDowngraded(mc ModelConfig, upstream string) (bool, string) {
	want, got := normalizeModelName(mc.Upstream), normalizeModelName(upstream)
	if want == "" || got == "" || ReportedMediaTool(upstream) != 0 {
		return false, ""
	}
	matches := func(name string) bool {
		return name != "" && (got == name || strings.HasPrefix(got, name+" "))
	}
	if matches(want) {
		return false, ""
	}
	for _, alias := range mc.UpstreamAliases {
		if matches(normalizeModelName(alias)) {
			return false, ""
		}
	}
	return true, mc.Upstream
}
