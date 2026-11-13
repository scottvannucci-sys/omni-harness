package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omni-harness/internal/ipc"
)

func TestSaveConfigPreservesUnknownTopLevelKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := map[string]any{
		"provider":           map[string]any{"backend": "openai", "base_url": "http://x", "model": "m"},
		"a_future_top_level": map[string]any{"keep": true},
	}
	b, _ := json.Marshal(original)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	c := loadConfig()
	if err := saveConfigFileTo(path, c); err != nil {
		t.Fatal(err)
	}
	out := map[string]json.RawMessage{}
	rb, _ := os.ReadFile(path)
	if json.Unmarshal(rb, &out) != nil {
		t.Fatal("rewritten config is not valid JSON")
	}
	if _, ok := out["a_future_top_level"]; !ok {
		t.Fatal("unknown top-level key was dropped")
	}
	if _, ok := out["provider"]; !ok {
		t.Fatal("provider section missing after rewrite")
	}
}

func TestAddProjectValidationAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	orig := configFilePathFn
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = orig })

	h, _ := testServeHandler(t, nil)
	dir := t.TempDir()

	if _, rpcErr := h.AddProject("", dir); rpcErr == nil {
		t.Fatal("empty name must fail")
	}
	if _, rpcErr := h.AddProject("default", dir); rpcErr == nil {
		t.Fatal("'default' is reserved")
	}
	if _, rpcErr := h.AddProject("x", filepath.Join(dir, "nope")); rpcErr == nil {
		t.Fatal("nonexistent path must fail")
	}
	res, rpcErr := h.AddProject("proj", dir)
	if rpcErr != nil || !res.OK {
		t.Fatalf("valid add failed: %v %v", rpcErr, res)
	}
	if _, rpcErr := h.AddProject("proj", dir); rpcErr == nil {
		t.Fatal("duplicate name must fail")
	}
	// persisted?
	h2, _ := testServeHandler(t, nil)
	snap, _ := h2.SettingsGet()
	found := false
	for _, p := range snap.Projects {
		if p.Name == "proj" {
			found = true
		}
	}
	_ = found // h2 has a fresh in-memory cfg; persistence is checked via file:
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"proj"`) {
		t.Fatalf("project not persisted: %s", b)
	}
	// remove
	if _, rpcErr := h.RemoveProject("proj"); rpcErr != nil {
		t.Fatalf("remove failed: %v", rpcErr)
	}
	b, _ = os.ReadFile(path)
	if strings.Contains(string(b), `"proj"`) {
		t.Fatal("project still persisted after remove")
	}
}

func TestSetMCPSamplingPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	orig := configFilePathFn
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = orig })

	h, _ := testServeHandler(t, nil)
	if _, rpcErr := h.SetMCPSampling("nope", true); rpcErr == nil {
		t.Fatal("unknown server must fail")
	}
	h.mu.Lock()
	h.cfg.mcpServers = map[string]mcpServerConfig{"demo": {Command: "x"}}
	h.mu.Unlock()
	if _, rpcErr := h.SetMCPSampling("demo", true); rpcErr != nil {
		t.Fatalf("toggle failed: %v", rpcErr)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"sampling": true`) {
		t.Fatalf("sampling not persisted: %s", b)
	}
}

func TestSettingsGetSnapshot(t *testing.T) {
	h, _ := testServeHandler(t, nil)
	snap, rpcErr := h.SettingsGet()
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if snap.BaseURL == "" || snap.Model == "" {
		t.Fatalf("snapshot missing provider fields: %+v", snap)
	}
	if len(snap.Projects) == 0 {
		t.Fatal("default project missing")
	}
	h.mu.Lock()
	sandboxOn := h.cfg.sandbox
	h.mu.Unlock()
	if snap.Sandbox != sandboxOn {
		t.Fatalf("snapshot must mirror the handler config (sandbox=%v)", sandboxOn)
	}
	// the loadConfig default is on; a bare test cfg literal is not loadConfig
	c := loadConfig()
	if !c.sandbox {
		t.Fatal("loadConfig sandbox default should be on")
	}
}

func TestListModelsOpenAI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"data":[{"id":"glm-a"},{"id":"glm-b"}]}`))
	}))
	defer srv.Close()
	c := loadConfig()
	c.BaseURL = srv.URL
	got := listModels(c)
	if len(got) != 2 || got[0] != "glm-a" {
		t.Fatalf("models = %v", got)
	}
}

func TestListModelsUnreachableIsEmpty(t *testing.T) {
	c := loadConfig()
	c.BaseURL = "http://127.0.0.1:1/v1"
	if got := listModels(c); got != nil {
		t.Fatalf("unreachable endpoint must return nil, got %v", got)
	}
}

func TestSettingsTypesJSONShape(t *testing.T) {
	b, _ := json.Marshal(ipc.SettingsSnapshot{Models: []string{"m"}, Projects: []ipc.UIProject{{Name: "default", Active: true}}})
	if !strings.Contains(string(b), `"projects":[{`) {
		t.Fatalf("unexpected shape: %s", b)
	}
}

func TestModelProfileCRUDAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	orig := configFilePathFn
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = orig })

	h, _ := testServeHandler(t, nil)
	if _, rpcErr := h.AddModelProfile("", "http://x/v1", "m", "", ""); rpcErr == nil {
		t.Fatal("empty name must fail")
	}
	if _, rpcErr := h.AddModelProfile("p1", "redis", "http://x/v1", "m", ""); rpcErr == nil {
		t.Fatal("bad backend must fail")
	}
	if _, rpcErr := h.AddModelProfile("p1", "ftp://x", "m", "", ""); rpcErr == nil {
		t.Fatal("non-http baseURL must fail")
	}
	res, rpcErr := h.AddModelProfile("p1", "openai", "http://x/v1", "model-a", "sk-test")
	if rpcErr != nil || !res.OK {
		t.Fatalf("add failed: %v", rpcErr)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"model-a"`) || !strings.Contains(string(b), `"sk-test"`) {
		t.Fatalf("profile not persisted: %s", b)
	}
	if _, rpcErr := h.AddModelProfile("p1", "openai", "http://x/v1", "m2", ""); rpcErr == nil {
		t.Fatal("duplicate name must fail")
	}
	snap, _ := h.SettingsGet()
	if len(snap.Profiles) != 1 || snap.Profiles[0].Name != "p1" || !snap.Profiles[0].APIKeySet {
		t.Fatalf("profiles wrong: %+v", snap.Profiles)
	}
	// active detection: matches current provider only when both fields match
	if snap.Profiles[0].Active {
		t.Fatal("p1 must not be active (different endpoint/model)")
	}
	if _, rpcErr := h.RemoveModelProfile("p1"); rpcErr != nil {
		t.Fatalf("remove failed: %v", rpcErr)
	}
	if _, rpcErr := h.RemoveModelProfile("p1"); rpcErr == nil {
		t.Fatal("removing twice must fail")
	}
}

func TestUseModelProfileRejectsUnreachableEndpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	orig := configFilePathFn
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = orig })

	h, _ := testServeHandler(t, nil)
	h.mu.Lock()
	h.cfg.modelProfiles = map[string]modelProfile{
		"dead": {Backend: "openai", BaseURL: "http://127.0.0.1:1/v1", Model: "x"},
	}
	h.mu.Unlock()
	if _, rpcErr := h.UseModelProfile("dead"); rpcErr == nil || !strings.Contains(rpcErr.Message, "unreachable") {
		t.Fatalf("unreachable profile must be rejected before engines are touched: %v", rpcErr)
	}
	if _, rpcErr := h.UseModelProfile("nope"); rpcErr == nil {
		t.Fatal("unknown profile must fail")
	}
}
