package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testRegistry(t *testing.T) (*Env, *Registry) {
	t.Helper()
	env := NewEnv(t.TempDir(), 4096)
	reg := NewRegistry(env)
	if err := reg.RegisterBuiltins(); err != nil {
		t.Fatal(err)
	}
	return env, reg
}

func mustTool(t *testing.T, reg *Registry, name string) Tool {
	t.Helper()
	tool, ok := reg.Get(name)
	if !ok {
		t.Fatalf("tool %q not registered", name)
	}
	return tool
}

func TestReadFileNumberedWindowed(t *testing.T) {
	_, reg := testRegistry(t)
	path := filepath.Join(reg.Env().WorkDir, "notes.txt")
	os.WriteFile(path, []byte("alpha\nbeta\ngamma\n"), 0o644)

	out, err := mustTool(t, reg, "read_file").Exec(context.Background(), json.RawMessage(`{"path":"notes.txt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1→alpha") || !strings.Contains(out, "3→gamma") {
		t.Fatalf("missing numbered lines in %q", out)
	}

	out, err = mustTool(t, reg, "read_file").Exec(context.Background(), json.RawMessage(`{"path":"notes.txt","offset":2,"limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "2→beta") || strings.Contains(out, "1→alpha") {
		t.Fatalf("window wrong in %q", out)
	}
	if !strings.Contains(out, "offset=3") {
		t.Fatalf("continuation hint missing in %q", out)
	}
}

func TestReadFileMissingGuidance(t *testing.T) {
	_, reg := testRegistry(t)
	_, err := mustTool(t, reg, "read_file").Exec(context.Background(), json.RawMessage(`{"path":"nope.txt"}`))
	if err == nil || !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "run_command") {
		t.Fatalf("error should be actionable guidance, got: %v", err)
	}
}

func TestWriteFileReadGate(t *testing.T) {
	_, reg := testRegistry(t)
	path := filepath.Join(reg.Env().WorkDir, "existing.txt")
	os.WriteFile(path, []byte("old"), 0o644)

	_, err := mustTool(t, reg, "write_file").Exec(context.Background(), json.RawMessage(`{"path":"existing.txt","content":"new"}`))
	if err == nil || !strings.Contains(err.Error(), "read_file") {
		t.Fatalf("overwrite without read must be refused, got: %v", err)
	}

	if _, err := mustTool(t, reg, "read_file").Exec(context.Background(), json.RawMessage(`{"path":"existing.txt"}`)); err != nil {
		t.Fatal(err)
	}
	out, err := mustTool(t, reg, "write_file").Exec(context.Background(), json.RawMessage(`{"path":"existing.txt","content":"new"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "wrote") {
		t.Fatalf("unexpected success output %q", out)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "new" {
		t.Fatalf("content = %q", data)
	}
}

func TestWriteFileCreatesParents(t *testing.T) {
	_, reg := testRegistry(t)
	// forward slashes: backslashes would be invalid JSON escapes when embedded in args
	rel := "sub/dir/new.txt"
	if _, err := mustTool(t, reg, "write_file").Exec(context.Background(), json.RawMessage(`{"path":"`+rel+`","content":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(reg.Env().WorkDir, "sub", "dir", "new.txt")); err != nil {
		t.Fatalf("file not created: %v", err)
	}
}

func TestCapTruncation(t *testing.T) {
	out, truncated := Cap("short", 100)
	if truncated || out != "short" {
		t.Fatalf("short string must pass through unchanged")
	}
	out, truncated = Cap(strings.Repeat("x", 100), 10)
	if !truncated || !strings.Contains(out, "truncated at 10 bytes") {
		t.Fatalf("cap must explain truncation, got %q", out)
	}
}

func TestRunCommandEcho(t *testing.T) {
	_, reg := testRegistry(t)
	out, err := mustTool(t, reg, "run_command").Exec(context.Background(), json.RawMessage(`{"command":"echo omni-probe"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "omni-probe") {
		t.Fatalf("output missing echo result: %q", out)
	}
}

func TestRunCommandExitCodeGuidance(t *testing.T) {
	_, reg := testRegistry(t)
	// "exit 3" is valid in both PowerShell (-Command) and sh -c.
	out, err := mustTool(t, reg, "run_command").Exec(context.Background(), json.RawMessage(`{"command":"exit 3"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[exit code: 3") {
		t.Fatalf("exit code must surface as guidance (got %q) on %s", out, runtime.GOOS)
	}
}

func TestInvalidArgsAreGuidance(t *testing.T) {
	_, reg := testRegistry(t)
	_, err := mustTool(t, reg, "read_file").Exec(context.Background(), json.RawMessage(`{"path": 123}`))
	if err == nil || !strings.Contains(err.Error(), "valid JSON") {
		t.Fatalf("schema violations must return guidance, got: %v", err)
	}
}

func TestConstrainRefusesOutsideWorkspace(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	outside := filepath.Join(t.TempDir(), "elsewhere.txt")
	_, err := env.Constrain(outside)
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("outside path must be refused, got: %v", err)
	}
	// relative traversal out is also refused
	_, err = env.Constrain("../escape.txt")
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("traversal escape must be refused, got: %v", err)
	}
	// inside paths resolve cleanly
	abs, err := env.Constrain("ok.txt")
	if err != nil {
		t.Fatalf("inside path refused: %v", err)
	}
	if !filepath.IsAbs(abs) {
		t.Fatalf("Constrain must return an absolute path, got %q", abs)
	}
}

func TestConstrainSymlinkEscape(t *testing.T) {
	work := t.TempDir()
	outsideDir := t.TempDir()
	env := NewEnv(work, 4096)

	link := filepath.Join(work, "sneaky")
	if err := os.Symlink(outsideDir, link); err != nil {
		t.Skipf("symlink creation not permitted here: %v", err)
	}
	_, err := env.Constrain(filepath.Join("sneaky", "file.txt"))
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("symlink escape must be refused, got: %v", err)
	}
}

func TestWriteFileConfined(t *testing.T) {
	_, reg := testRegistry(t)
	outside := filepath.Join(t.TempDir(), "elsewhere.txt")
	_, err := mustTool(t, reg, "write_file").Exec(context.Background(),
		json.RawMessage(`{"path":"`+filepath.ToSlash(outside)+`","content":"no"}`))
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("write outside workspace must be refused with guidance, got: %v", err)
	}
}

func TestDenyListMatching(t *testing.T) {
	dl, err := NewDenyList([]string{`definitely-bad\.exe`})
	if err != nil {
		t.Fatal(err)
	}
	if _, hit := dl.Match("rm -rf /"); !hit {
		t.Fatal("bare rm -rf / must match defaults")
	}
	if _, hit := dl.Match("echo hello"); hit {
		t.Fatal("harmless command must not match")
	}
	if _, hit := dl.Match("run Definitely-Bad.EXE --now"); !hit {
		t.Fatal("user pattern must match case-insensitively")
	}
	if _, err := NewDenyList([]string{"([bad"}); err == nil {
		t.Fatal("invalid pattern must error at construction")
	}
}
