package tests

import (
	"encoding/json"
	"strings"
	"testing"

	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
)

// feed 按给定的切法把整段文本喂进闸门，返回实际发给客户端的内容。
// 切法要能任意变化：上游帧边界落在哪儿完全不由我们决定，闸门的结果不能因此不同。
func feed(t *testing.T, chunks []string) string {
	t.Helper()
	var got strings.Builder
	g := gateway.NewToolFenceGate(func(s string) { got.WriteString(s) })
	for _, c := range chunks {
		g.Push(c)
	}
	if got.String() != g.Sent() {
		t.Fatalf("Sent() 和实际发出的对不上: %q vs %q", g.Sent(), got.String())
	}
	return got.String()
}

// 逐字节喂是最狠的切法：每个字符都是一个新帧，半截围栏必然出现在帧边界上。
func chars(s string) []string {
	var out []string
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}

func TestToolFenceGate(t *testing.T) {
	cases := []struct {
		name string
		full string
		want string
	}{
		{"没有围栏就原样发", "你好，今天天气不错。", "你好，今天天气不错。"},
		{
			"围栏前后的正文都要发，围栏本身扣住",
			"让我查一下。\n```tool_call\n{\"name\": \"get_weather\", \"arguments\": {}}\n```\n查完了。",
			"让我查一下。\n\n查完了。",
		},
		{
			"整段都是围栏则一个字都不发",
			"```tool_call\n{\"name\": \"f\", \"arguments\": {}}\n```",
			"",
		},
		{
			"连着两个围栏",
			"a\n```tool_call\n{\"name\":\"f\"}\n```\nb\n```tool_call\n{\"name\":\"g\"}\n```\nc",
			"a\n\nb\n\nc",
		},
		{
			"无效 JSON 围栏及后文等收尾再切分",
			"a\n```tool_call\n{\"name\": f}\n```\nb",
			"a\n",
		},
		{
			// 普通代码块不是 tool_call，不能扣住
			"普通代码块照常发",
			"看这段：\n```python\nprint(1)\n```\n就这样。",
			"看这段：\n```python\nprint(1)\n```\n就这样。",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 三种切法结果必须一致
			if got := feed(t, []string{c.full}); got != c.want {
				t.Errorf("整段喂: 得到 %q，期望 %q", got, c.want)
			}
			if got := feed(t, chars(c.full)); got != c.want {
				t.Errorf("逐字符喂: 得到 %q，期望 %q", got, c.want)
			}
			mid := len(c.full) / 2
			for mid < len(c.full) && !isRuneStart(c.full[mid]) {
				mid++
			}
			if got := feed(t, []string{c.full[:mid], c.full[mid:]}); got != c.want {
				t.Errorf("对半喂: 得到 %q，期望 %q", got, c.want)
			}
		})
	}
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// 闸门发出去的内容 + parseToolCalls 的最终文本，必须能拼回同一份正文 ——
// 这是流式和非流式结果一致的判据。
func TestToolFenceGateMatchesParse(t *testing.T) {
	full := "让我查一下。\n```tool_call\n{\"name\": \"get_weather\", \"arguments\": {\"city\": \"London\"}}\n```\n查完了。"

	streamed := feed(t, chars(full))
	final, calls := gateway.ParseToolCalls(full)

	if len(calls) != 1 || calls[0].Function.Name != "get_weather" {
		t.Fatalf("工具调用没解析出来: %+v", calls)
	}
	// 流式发出的可能比最终文本多首尾空白（parseToolCalls 收尾会 TrimSpace）。
	if strings.TrimSpace(streamed) != final {
		t.Errorf("流式发出 %q，最终文本 %q", strings.TrimSpace(streamed), final)
	}
}

func TestToolCallRepairsJSONWithoutLeakingFence(t *testing.T) {
	body := "[cite_start]{\"name\":\"write_file\",\"arguments\":{\"text\":\"[cite: 1]\n```text\nquote\\' and \\$\n```\"}}[cite_end]"
	full := "前文\n```tool_call\n" + body + "\n```\n后文"
	streamed := feed(t, chars(full))
	clean, calls := gateway.ParseToolCalls(full)
	if strings.TrimSpace(streamed) != clean || clean != "前文\n\n后文" || len(calls) != 1 || calls[0].Function.Name != "write_file" {
		t.Fatalf("stream=%q clean=%q calls=%+v", streamed, clean, calls)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil || args["text"] != "[cite: 1]\n```text\nquote' and \\$\n```" {
		t.Fatalf("arguments=%q error=%v", calls[0].Function.Arguments, err)
	}
}

func TestToolCallPreservesMarkdownArguments(t *testing.T) {
	const content = "# Foo\n\n```bash\npip install foo\n```\n\n```python\nprint(\"hi\")\n```\n"
	payload, err := json.Marshal(map[string]any{
		"name": "write_file", "arguments": map[string]string{"path": "README.md", "content": content},
	})
	if err != nil {
		t.Fatal(err)
	}
	full := "写文件。\n```tool_call\n" + string(payload) + "\n```\n写好了。"
	clean, calls := gateway.ParseToolCalls(full)
	if len(calls) != 1 || calls[0].Function.Name != "write_file" {
		t.Fatalf("expected one complete write_file call, got %+v", calls)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatal(err)
	}
	if args["path"] != "README.md" || args["content"] != content {
		t.Fatalf("tool arguments were truncated or changed: %+v", args)
	}
	const want = "写文件。\n\n写好了。"
	if clean != want {
		t.Fatalf("body = %q, want %q", clean, want)
	}
	for _, chunks := range [][]string{{full}, chars(full)} {
		if streamed := feed(t, chunks); streamed != want {
			t.Errorf("streamed body = %q, want %q", streamed, want)
		}
	}
}

func TestToolFenceGateUnclosed(t *testing.T) {
	full := "开始了。\n```tool_call\n{\"name\": \"f\"}"
	streamed := feed(t, chars(full))
	final, calls := gateway.ParseToolCalls(full)
	if strings.TrimSpace(streamed) != "开始了。" || final != "开始了。" || len(calls) != 0 {
		t.Fatalf("stream=%q final=%q calls=%+v", streamed, final, calls)
	}
}

func TestToolFenceGateBrokenArgumentsKeepFinalProse(t *testing.T) {
	full := "前文\n```tool_call\n{\"name\":\"write\",\"arguments\":\"```text\nhi\n```\" oops}\n```\n后文"
	streamed := feed(t, chars(full))
	final, calls := gateway.ParseToolCalls(full)
	if final != "前文\n\n后文" || len(calls) != 0 || gateway.RemainingOf(final, streamed) != "\n后文" {
		t.Fatalf("stream=%q final=%q calls=%+v", streamed, final, calls)
	}
}

func TestToolArgumentsAreJSONObject(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"name":"find","arguments":null}`, `{}`},
		{`{"tool":"find","parameters":"{\"id\":9007199254740993}"}`, `{"id":9007199254740993}`},
		{`{"function":{"name":"find","arguments":{"id":7}}}`, `{"id":7}`},
		{`{"tool_name":"find","arguments":[],"id":9,"city":"Oslo"}`, `{"city":"Oslo"}`},
	} {
		text, calls := gateway.ParseToolCalls("```tool_call\n" + tc.body + "\n```")
		if text != "" || len(calls) != 1 || calls[0].Function.Name != "find" || calls[0].Function.Arguments != tc.want {
			t.Errorf("%s : text=%q calls=%+v, want find(%s)", tc.body, text, calls, tc.want)
		}
	}
	if text, calls := gateway.ParseToolCalls("```tool_call\n{\"arguments\":{}}\n```"); text != "" || len(calls) != 0 {
		t.Fatalf("缺工具名的围栏不应生成调用: text=%q calls=%+v", text, calls)
	}
}

func TestGenerationRejectsInvalidToolOnlyReply(t *testing.T) {
	proxyID, upstream := withIndexedUpstream(t)
	strictAccount(t, proxyID, "tools")
	upstream.frames = []string{modelFrame("```tool_call\n{\"arguments\":{}}\n```", "", "4 Hydrogen")}
	mc := gemini.Models["gemini-4-hydrogen"]
	tools := []map[string]interface{}{{"type": "function", "function": map[string]interface{}{"name": "find"}}}
	text, calls, _, err := gateway.CallGemini("find", "find", mc, tools, nil, nil, nil)
	if err == nil || text != "" || len(calls) != 0 {
		t.Fatalf("无效工具回复应报错：text=%q calls=%v err=%v", text, calls, err)
	}
}

func TestPartialPrefixLen(t *testing.T) {

	for _, c := range []struct {
		s    string
		want int
	}{
		{"abc", 0},
		{"abc`", 1},
		{"abc``", 2},
		{"abc```", 3},
		{"abc```tool_c", 9},
		{"", 0},
		{"中文`", 1}, // 切点必须落在 ASCII 上，不能劈开多字节字符
		{"中文", 0},
	} {
		got := feed(t, []string{c.s})
		if want := c.s[:len(c.s)-c.want]; got != want {
			t.Errorf("流式围栏前缀 %q: got %q want %q", c.s, got, want)
		}
	}
}
