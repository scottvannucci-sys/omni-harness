package main

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omni-harness/internal/obs"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

func stdctxBackground() stdctx.Context { return stdctx.Background() }

func TestValidateConfigRejectsBadValues(t *testing.T) {
	base := loadConfig()
	base.maxSteps = 25
	base.BaseURL = "http://192.168.50.206:8888/v1"
	base.Model = "m"

	cases := map[string]func(c *cfg){
		"zero steps":       func(c *cfg) { c.maxSteps = 0 },
		"empty base url":   func(c *cfg) { c.BaseURL = "" },
		"bad scheme":       func(c *cfg) { c.BaseURL = "ftp://x" },
		"negative mem cap": func(c *cfg) { c.sandboxMemMB = -5 },
		"negative workers": func(c *cfg) { c.maxWorkers = -1 },
	}
	for name, mutate := range cases {
		c := base
		mutate(&c)
		if err := validateConfig(&c); err == nil {
			t.Errorf("%s must fail validation", name)
		}
	}
	// an empty model is VALID in validateConfig: serve resolves it from the
	// endpoint (the user's config relies on that contract; regression guard)
	c := base
	c.Model = ""
	if err := validateConfig(&c); err != nil {
		t.Fatalf("empty model must pass validation (auto-discovery contract): %v", err)
	}
	if err := validateConfig(&base); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestWarnUnknownSections(t *testing.T) {
	// must print a note and not panic (output goes to stderr; visual check)
	warnUnknownSections(map[string]json.RawMessage{
		"provider":      json.RawMessage(`{}`),
		"totally_new":   json.RawMessage(`{}`),
		"another_thing": json.RawMessage(`{}`),
	})
}

func TestConfigCheckCmd(t *testing.T) {
	// unreachable endpoint + empty model → resolveModel must fail with its
	// precise discovery guidance (NOT a generic empty-model complaint)
	orig := configFilePathFn
	path := filepath.Join(t.TempDir(), "config.json")
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = orig })
	os.WriteFile(path, []byte(`{"provider": {"base_url": "http://127.0.0.1:9/v1", "model": ""}}`), 0o644)
	if err := configCmd([]string{"check"}); err == nil || !strings.Contains(err.Error(), "could not list models") {
		t.Fatalf("unresolvable model must surface discovery guidance, got: %v", err)
	}

	// a valid minimal config passes
	os.WriteFile(path, []byte(`{"provider": {"base_url": "http://192.168.50.206:8888/v1", "model": "GLM-5.3-Flash"}}`), 0o644)
	if err := configCmd([]string{"check"}); err != nil {
		t.Fatalf("valid config must pass: %v", err)
	}
	// a broken config file must make check fail
	os.WriteFile(path, []byte(`{"provider": {"base_url": "not a url", "model": "m"}}`), 0o644)
	if err := configCmd([]string{"check"}); err == nil {
		t.Fatal("bad base_url must fail config check")
	}
}

func TestEngineEventLogWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	c := cfg{
		OpenAIConfig: provider.OpenAIConfig{BaseURL: "http://unused", Model: "fake"},
		maxSteps:     5, maxOutput: 16 << 10, sessionsDir: t.TempDir(), subagents: false,
	}
	eng, err := newEngineFor(c, t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	eng.Provider = &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: []byte(`{"path":"a.txt"}`)}}},
		{Deltas: []provider.FakeDelta{{Text: "done"}}},
	}}
	os.WriteFile(filepath.Join(eng.Tools.Env().WorkDir, "a.txt"), []byte("x"), 0o644)
	eng.SetEventLog(obs.New(path, false))

	sess, err := session.Create(c.sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	if err := eng.Run(stdctxBackground(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("event log not written")
	}
	s := string(b)
	for _, want := range []string{`"event":"turn_start"`, `"event":"tool_call"`, `"event":"turn_end"`, `"reason":"done"`} {
		if !strings.Contains(s, want) {
			t.Errorf("event log missing %s in:\n%s", want, s)
		}
	}
}

func TestEngineEventLogNilDisabled(t *testing.T) {
	c := cfg{
		OpenAIConfig: provider.OpenAIConfig{BaseURL: "http://unused", Model: "fake"},
		maxSteps:     5, maxOutput: 16 << 10, sessionsDir: t.TempDir(), subagents: false,
	}
	eng, err := newEngineFor(c, t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	eng.Provider = &provider.Fake{Steps: []provider.FakeStep{{Deltas: []provider.FakeDelta{{Text: "ok"}}}}}
	eng.SetEventLog(nil) // disabled: must not panic anywhere
	sess, err := session.Create(c.sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	if err := eng.Run(stdctxBackground(), sess, "go"); err != nil {
		t.Fatal(err)
	}
}
