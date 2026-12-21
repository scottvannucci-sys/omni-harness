package main

import (
	"os"
	"path/filepath"
	"testing"
)

// overrideConfigFile points configFilePath at a temp file for the test.
func overrideConfigFile(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig := configFilePathFn
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = orig })
}

func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for _, k := range []string{"OMNI_BASE_URL", "OMNI_API_KEY", "OMNI_MODEL", "OMNI_MAX_STEPS", "OMNI_MAX_OUTPUT", "OMNI_SESSIONS", "OMNI_SHOW_REASONING", "OMNI_APPROVAL_MODE"} {
		t.Setenv(k, "") // clear ambient env so tests are hermetic
		os.Unsetenv(k)
	}
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func TestConfigDefaultsWhenNothingSet(t *testing.T) {
	overrideConfigFile(t, "") // no file
	setEnv(t, nil)
	c := loadConfig()
	if c.BaseURL != defaultBaseURL() || c.maxSteps != 25 || c.maxOutput != 16<<10 || c.sessionsDir != ".omni/sessions" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestConfigFileOverridesDefaults(t *testing.T) {
	overrideConfigFile(t, `{
	  "provider": {"base_url": "http://from-file:1/v1", "model": "file-model"},
	  "engine": {"max_steps": 7, "max_tool_output_bytes": 2048},
	  "ui": {"show_reasoning": true},
	  "sessions_dir": "from-file-sessions"
	}`)
	setEnv(t, nil)
	c := loadConfig()
	if c.BaseURL != "http://from-file:1/v1" || c.Model != "file-model" {
		t.Fatalf("file provider values lost: %+v", c.OpenAIConfig)
	}
	if c.maxSteps != 7 || c.maxOutput != 2048 {
		t.Fatalf("file engine values lost: %+v", c)
	}
	if !c.showReasoning || c.sessionsDir != "from-file-sessions" {
		t.Fatalf("file ui/sessions values lost: %+v", c)
	}
}

func TestConfigEnvOverridesFile(t *testing.T) {
	overrideConfigFile(t, `{"provider": {"base_url": "http://from-file:1/v1", "model": "file-model"}, "engine": {"max_steps": 7}}`)
	setEnv(t, map[string]string{
		"OMNI_BASE_URL":  "http://from-env:2/v1",
		"OMNI_MODEL":     "env-model",
		"OMNI_MAX_STEPS": "3",
	})
	c := loadConfig()
	if c.BaseURL != "http://from-env:2/v1" || c.Model != "env-model" || c.maxSteps != 3 {
		t.Fatalf("env must win: %+v", c)
	}
	if c.maxOutput != 16<<10 {
		t.Fatalf("unset values must keep file/default: %+v", c)
	}
}

func TestConfigMalformedFileIsWarningNotError(t *testing.T) {
	overrideConfigFile(t, `{not json`)
	setEnv(t, nil)
	c := loadConfig() // must not panic/return error; defaults apply
	if c.BaseURL != defaultBaseURL() {
		t.Fatalf("defaults expected after malformed file: %+v", c)
	}
}
