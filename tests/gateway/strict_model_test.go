package tests

import (
	"errors"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/storage"
	"gemrelay/tests/testutil"
)

func TestStrictModelViolation(t *testing.T) {
	old := config.Runtime()
	t.Cleanup(func() { config.ApplyRuntime(old) })
	result := &gemini.StreamResult{UpstreamModel: "3.5 Flash-Lite"}
	rt := old
	rt.StrictModel = false
	config.ApplyRuntime(rt)
	if err := gateway.StrictModelViolation("gemini-4-argon", result); err != nil {
		t.Fatal("默认关闭不能改变响应", err)
	}
	rt.StrictModel = true
	config.ApplyRuntime(rt)
	err := gateway.StrictModelViolation("gemini-4-argon-thinking", result)
	var mismatch *gateway.ModelDowngradeError
	if !errors.As(err, &mismatch) {
		t.Fatalf("没有可分类的模型不匹配错误: %v", err)
	}
	if got := storage.ClassifyError(err.Error()); got != "model_downgraded" {
		t.Fatalf("真实模型校验错误被统计成 %q", got)
	}
	for _, want := range []string{"gemini-4-argon-thinking", "3.5 Flash-Lite", "4 Argon"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误缺少证据 %q: %v", want, err)
		}
	}
	for _, result := range []*gemini.StreamResult{nil, {}, {UpstreamModel: "4 Argon High"}} {
		if err := gateway.StrictModelViolation("gemini-4-argon-thinking", result); err != nil {
			t.Errorf("缺失证据或匹配时不应失败: %v", err)
		}
	}
}

func TestStrictModelRuntimePersistence(t *testing.T) {
	testutil.ResetState(t)
	old, startup := config.Runtime(), *config.Startup()
	t.Cleanup(func() { *config.Startup() = startup; config.ApplyRuntime(old) })
	config.Startup().StrictModel = true
	gateway.InitRuntimeConfig()
	if !config.Runtime().StrictModel {
		t.Fatal("启动配置没有进入运行时")
	}
	if err := storage.SetValue(config.RuntimeConfigKey, `{"strict_model":false}`); err != nil {
		t.Fatal(err)
	}
	// 测试进程启动配置不保证完整，使用实际模板补齐合法基线。
	if err := config.Load("../../configs/config.example.json"); err != nil {
		t.Fatal(err)
	}
	config.Startup().DBPath = startup.DBPath
	config.Startup().StrictModel = true
	gateway.InitRuntimeConfig()
	if config.Runtime().StrictModel {
		t.Fatal("持久化关闭值应覆盖启动开启值")
	}
	next := config.Runtime()
	next.StrictModel = true
	if err := gateway.SaveRuntimeConfig(next); err != nil {
		t.Fatal(err)
	}
	if !config.Runtime().StrictModel || !strings.Contains(storage.GetValue(config.RuntimeConfigKey), `"strict_model":true`) {
		t.Fatal("保存后必须持久化并发布严格模型开关")
	}
}

func TestModelCooldownRuntimePersistence(t *testing.T) {
	testutil.ResetState(t)
	old, startup := config.Runtime(), *config.Startup()
	t.Cleanup(func() { *config.Startup() = startup; config.ApplyRuntime(old) })
	if err := config.Load("../../configs/config.example.json"); err != nil {
		t.Fatal(err)
	}
	config.Startup().DBPath = startup.DBPath
	if err := storage.SetValue(config.RuntimeConfigKey, `{"strict_model":true}`); err != nil {
		t.Fatal(err)
	}
	gateway.InitRuntimeConfig()
	if config.Runtime().StrictModelCooldownMin != 300 {
		t.Fatal("old settings lost startup cooldown default")
	}
	for _, minutes := range []int{0, 10080} {
		next := config.Runtime()
		next.StrictModelCooldownMin = minutes
		if err := gateway.SaveRuntimeConfig(next); err != nil {
			t.Fatal(err)
		}
		gateway.InitRuntimeConfig()
		if config.Runtime().StrictModelCooldownMin != minutes {
			t.Fatal("cooldown value did not survive restart")
		}
	}
	for _, minutes := range []int{-1, 10081} {
		before := config.Runtime()
		stored := storage.GetValue(config.RuntimeConfigKey)
		next := before
		next.StrictModelCooldownMin = minutes
		if err := gateway.SaveRuntimeConfig(next); err == nil {
			t.Fatalf("accepted cooldown %d", minutes)
		}
		if config.Runtime() != before || storage.GetValue(config.RuntimeConfigKey) != stored {
			t.Fatal("invalid cooldown changed configuration")
		}
	}
}
