package tools

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSkillCatalogAndLoad(t *testing.T) {
	ws := t.TempDir()
	user := t.TempDir()
	writeSkill(t, ws, "release-check", "---\ndescription: Steps before releasing a build\n---\n# Release checklist\n1. run tests\n2. tag the commit")
	writeSkill(t, user, "deploy-docs", "# Deploy docs\nCopy the built site to the server.")

	store := NewSkillStore(ws, user)
	catalog := store.CatalogLines()
	if len(catalog) != 2 {
		t.Fatalf("catalog = %v, want 2 entries", catalog)
	}
	if !strings.Contains(catalog[0], "release-check — Steps before releasing a build") {
		t.Fatalf("front-matter description lost: %v", catalog)
	}
	if !strings.Contains(catalog[1], "Deploy docs") {
		t.Fatalf("heading description lost: %v", catalog)
	}

	got, err := store.Load("release-check")
	if err != nil || !strings.Contains(got, "tag the commit") {
		t.Fatalf("load failed: %v %q", err, got)
	}

	// workspace shadows user-level on name conflicts
	writeSkill(t, ws, "shared", "# workspace wins")
	writeSkill(t, user, "shared", "# user level")
	got, _ = store.Load("shared")
	if !strings.Contains(got, "workspace wins") {
		t.Fatalf("workspace skill must shadow user-level: %q", got)
	}
}

func TestLoadSkillUnknownIsGuidance(t *testing.T) {
	ws := t.TempDir()
	writeSkill(t, ws, "greet", "# Greeting\nSay hi.")
	store := NewSkillStore(ws)
	_, err := store.Load("nope")
	if err == nil || !strings.Contains(err.Error(), "Available skills") || !strings.Contains(err.Error(), "greet") {
		t.Fatalf("unknown skill should list what exists, got: %v", err)
	}
	empty := NewSkillStore(t.TempDir()) // dir exists but holds no skills
	if _, err := empty.Load("nope"); err == nil || !strings.Contains(err.Error(), "no skills are installed") {
		t.Fatalf("empty store should explain installation, got: %v", err)
	}
}

func TestLoadSkillToolExec(t *testing.T) {
	ws := t.TempDir()
	writeSkill(t, ws, "greet", "# Greeting\nSay hi warmly.")
	reg := NewRegistry(NewEnv(ws, 4096))
	if err := reg.Register(NewLoadSkill(NewSkillStore(ws))); err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get("load_skill")
	out, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"name":"greet"}`))
	if err != nil || !strings.Contains(out, "Say hi warmly") {
		t.Fatalf("load_skill exec failed: %v %q", err, out)
	}
	if _, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"name":123}`)); err == nil {
		t.Fatal("invalid args must return guidance")
	}
}

// ---- task tool ----

type fakeRunner struct {
	got   string
	steps int
}

func (f *fakeRunner) RunSubtask(_ stdctx.Context, task string, maxSteps int) (string, error) {
	f.got = task
	f.steps = maxSteps
	return "sub-agent final answer", nil
}

func TestTaskToolExec(t *testing.T) {
	fr := &fakeRunner{}
	tool := NewTaskTool(fr, 9)
	out, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"task":"count the files"}`))
	if err != nil || !strings.Contains(out, "sub-agent final answer") {
		t.Fatalf("task exec failed: %v %q", err, out)
	}
	if fr.got != "count the files" || fr.steps != 9 {
		t.Fatalf("runner got task=%q steps=%d", fr.got, fr.steps)
	}
	if _, err := tool.Exec(stdctx.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("empty task must return guidance")
	}
	noRunner := NewTaskTool(nil, 9)
	if _, err := noRunner.Exec(stdctx.Background(), json.RawMessage(`{"task":"x"}`)); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("nil runner must explain unavailability, got: %v", err)
	}
}
