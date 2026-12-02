package tests

import (
	"testing"

	"gemrelay/internal/gemini"
)

func TestModelDowngraded(t *testing.T) {
	for _, c := range []struct {
		model, upstream string
		want            bool
	}{
		{"gemini-4-argon", "4 Argon High", false},
		{"gemini-4-argon-thinking", "4 Carbon", false},
		{"gemini-4-carbon", "4 Hydrogen", true},
		{"gemini-4-neon", "3.1 Pro", false},
		{"gemini-4-neon", "4 Hydrogen", true},
		{"gemini-4-hydrogen", "3.8 Flash", true},
		{"gemini-3.1-pro", "4 Neon", false},
		{"gemini-3.6-flash", "4 Hydrogen", false},
		{"gemini-4-argon-thinking-medium", "4 Argon High", false},
		{"gemini-4-argon-thinking", "3.5 Flash-Lite", true},
		{"gemini-3.5-flash-lite", "3.5 FLASH-LITE High", false},
		{"gemini-3.5-flash-lite", "Gemini 3.5 FLASH-LITE", true},
		{"gemini-3.8-flash", "3.7 Flash", true},
		{"gemini-3.8-flash", "4 Hydrogen High", false},
		{"gemini-3.7-flash-thinking", "3.8 Flash", false},
		{"gemini-3.8-flash-thinking", "3.5 Flash-Lite", true},
		{"gemini-3.1-pro-thinking", "3.1 Pro", false},
		{"gemini-3.1-pro", "13.1 Pro", true},
		{"gemini-3.1-pro", "3.1 Professional", true},
		{"gemini-3.1-pro", "3.5 Flash-Lite", true},
		{"gemini-3.6-flash", "3.6 Flash", false},
		{"gemini-4-argon", "", false},
		{"gemini-4-argon", "  \t ", false},
		{"unknown", "3.5 Flash-Lite", false},
		{"gemini-image", "Nano Banana", false},
		{"gemini-video", "3.5 Flash-Lite", false},
	} {
		t.Run(c.model+"/"+c.upstream, func(t *testing.T) {
			got, expected := gemini.ModelDowngraded(c.model, c.upstream)
			if got != c.want {
				t.Fatalf("got=%v want=%v expected=%q", got, c.want, expected)
			}
			if got && expected != gemini.Models[c.model].Upstream {
				t.Fatalf("不匹配应报告主显示名，得到 %q", expected)
			}
		})
	}
}

func TestStrictModelCoversTextModels(t *testing.T) {
	for name, mc := range gemini.Models {
		if mc.Tool != 0 {
			continue
		}
		if bad, want := gemini.ModelDowngraded(name, "unrelated model"); !bad || want == "" {
			t.Errorf("文本模型缺少判据: %s", name)
		}
	}
}
