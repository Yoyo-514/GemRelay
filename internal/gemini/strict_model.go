package gemini

import (
	"regexp"
	"strings"
)

// 按协议标识归组，别名与思考档位共用判据。媒体工具可能切换后端，不参与校验。
// 显示名来自响应帧，不是客户端响应中回填的请求模型名。
var strictModelExpect = map[string][]string{
	hexArgon4:    {"4 argon", "4 carbon"},
	hexFlash38:   {"3.8 flash", "3.7 flash", "4 hydrogen"},
	hexFlash36:   {"3.6 flash", "4 hydrogen"},
	hexNeon4:     {"4 neon", "3.1 pro"},
	hexPro31:     {"3.1 pro", "4 neon"},
	hexFlashLite: {"3.5 flash lite"},
}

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

// ModelConfigDowngraded 按协议配置比较模型显示名，别名共用同一模型组。
func ModelConfigDowngraded(mc ModelConfig, upstream string) (bool, string) {
	if mc.Tool != 0 || strings.TrimSpace(upstream) == "" || ReportedMediaTool(upstream) != 0 {
		return false, ""
	}
	want := strictModelExpect[mc.HexID]
	if mc.StrictName != "" {
		want = []string{mc.StrictName}
	}
	hay := " " + normalizeModelName(upstream) + " "
	for _, name := range want {
		if strings.Contains(hay, " "+normalizeModelName(name)+" ") {
			return false, ""
		}
	}
	if len(want) == 0 {
		return false, ""
	}
	return true, want[0]
}
