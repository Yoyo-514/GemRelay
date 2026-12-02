package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// 先解析原文，仅在失败时按上游 #121 的规则尝试修复一次。
func decodeToolCallObject(body string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	original := json.Unmarshal([]byte(body), &fields)
	if original == nil {
		return fields, nil
	}
	fields = nil
	if json.Unmarshal([]byte(repairToolJSON(body)), &fields) == nil && fields != nil {
		return fields, nil
	}
	return nil, original
}

func toolJSONError(err error) string {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Sprintf("%s at offset %d", syntax.Error(), syntax.Offset)
	}
	return "not a JSON object"
}

// JSON 修复规则移植自 gemini-web2api-go（62f7f92）；见仓库 LICENSE。
// citeMarkerRe 匹配网页端的引用标记：[cite_start] / [cite_end] / [cite: 1, 2]。
// 历史转成附件（message.txt）后，上游引用附件内容时会把它们插进回复，落在
// 工具调用 JSON 的外面就让整个围栏解析失败（#121）。
var citeMarkerRe = regexp.MustCompile(`^\[cite(?:_start|_end|:[^\]\n]*)\]`)

// repairToolJSON 修模型写工具调用 JSON 时的几种常见错，只在严格解析失败后调用：
//   - 字符串外面的引用标记删掉；字符串里面的不动（那是参数内容，严格解析本来就能过）
//   - 字符串里的裸换行 / 制表符等控制字符转义
//   - 字符串里的 \' 改成 '（JSON 没有这个转义，是照 JS / shell 习惯写的）
//   - 其余不合法的转义（\$、\x、不够 4 位十六进制的 \u）把反斜杠保留成字面值
func repairToolJSON(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !inStr {
			if c == '[' {
				if m := citeMarkerRe.FindString(s[i:]); m != "" {
					i += len(m) - 1
					continue
				}
			}
			if c == '"' {
				inStr = true
			}
			b.WriteByte(c)
			continue
		}
		switch {
		case c == '"':
			inStr = false
			b.WriteByte(c)
		case c == '\\':
			var n byte
			if i+1 < len(s) {
				n = s[i+1]
			}
			switch {
			case n != 0 && strings.IndexByte(`"\/bfnrt`, n) >= 0:
				b.WriteByte(c)
				b.WriteByte(n)
				i++
			case n == 'u' && i+6 <= len(s) && isHex4(s[i+2:i+6]):
				b.WriteString(s[i : i+6])
				i += 5
			case n == '\'':
				b.WriteByte('\'')
				i++
			default:
				b.WriteString(`\\`)
			}
		case c < 0x20:
			switch c {
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				fmt.Fprintf(&b, `\u%04x`, c)
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isHex4(s string) bool {
	if len(s) != 4 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}
