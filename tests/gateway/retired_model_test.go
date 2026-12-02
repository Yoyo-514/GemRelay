package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/gateway"
	"gemrelay/internal/gemini"
	"gemrelay/internal/storage"
	"gemrelay/tests/testutil"
)

const retiredModelFixture = "gemini-retired-fixture"

func installRetiredModel(t *testing.T) {
	t.Helper()
	model := gemini.Models[config.DefaultModelName]
	model.Retired = "use gemini-3.6-flash instead"
	gemini.Models[retiredModelFixture] = model
	t.Cleanup(func() { delete(gemini.Models, retiredModelFixture) })
}

func TestRetiredModelsAreHiddenAndReturnReason(t *testing.T) {
	installRetiredModel(t)
	for _, login := range []bool{false, true} {
		t.Run(map[bool]string{false: "anonymous", true: "signed-in"}[login], func(t *testing.T) {
			if login {
				testutil.WithPoolCookie(t)
			} else {
				testutil.ResetState(t)
			}
			if _, shown := gateway.AvailableModels()[retiredModelFixture]; shown {
				t.Fatal("retired model appeared in the model list")
			}
			_, _, err := gateway.ResolveModel(retiredModelFixture + "@think=5")
			if err == nil || !strings.Contains(err.Error(), "is retired: use gemini-3.6-flash instead") {
				t.Fatalf("expected explicit retirement reason, got %v", err)
			}
		})
	}
}

func TestRetiredDefaultIsReplacedAtStartup(t *testing.T) {
	installRetiredModel(t)
	for _, source := range []string{"startup", "saved-runtime"} {
		t.Run(source, func(t *testing.T) {
			testutil.ResetState(t)
			oldStartup, oldRuntime := *config.Startup(), config.Runtime()
			t.Cleanup(func() { *config.Startup() = oldStartup; config.ApplyRuntime(oldRuntime) })
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := config.Load(path); err != nil {
				t.Fatal(err)
			}
			if source == "startup" {
				config.Startup().DefaultModel, config.Startup().RetryAttempts = retiredModelFixture, 7
			} else if err := storage.SetValue(config.RuntimeConfigKey, `{"default_model":"gemini-retired-fixture","retry_attempts":7}`); err != nil {
				t.Fatal(err)
			}
			gateway.InitRuntimeConfig()
			got := config.Runtime()
			if got.DefaultModel != config.DefaultModelName || got.RetryAttempts != 7 {
				t.Fatalf("default=%q retry=%d", got.DefaultModel, got.RetryAttempts)
			}
		})
	}
}
