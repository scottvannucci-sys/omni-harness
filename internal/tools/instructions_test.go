package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadInstructionsWorkspaceAndUser(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("HOME", home)

	os.WriteFile(filepath.Join(ws, "omni.md"), []byte("workspace rule: use tabs"), 0o644)
	os.MkdirAll(filepath.Join(home, ".omni-harness"), 0o755)
	os.WriteFile(filepath.Join(home, ".omni-harness", "instructions.md"), []byte("user rule: be terse"), 0o644)

	got, found := LoadInstructions(ws)
	if !found {
		t.Fatal("instructions not found")
	}
	if !strings.Contains(got, "workspace rule: use tabs") || !strings.Contains(got, "user rule: be terse") {
		t.Fatalf("both files must be included: %q", got)
	}
	// workspace first (prepended)
	if strings.Index(got, "workspace rule") > strings.Index(got, "user rule") {
		t.Fatalf("workspace instructions must come first: %q", got)
	}
}

func TestLoadInstructionsEmpty(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if _, found := LoadInstructions(t.TempDir()); found {
		t.Fatal("no files → not found")
	}
}

func TestLoadInstructionsCapped(t *testing.T) {
	ws := t.TempDir()
	big := strings.Repeat("x", instructionsMaxChars+5000)
	os.WriteFile(filepath.Join(ws, "omni.md"), []byte(big), 0o644)
	got, found := LoadInstructions(ws)
	if !found || !strings.Contains(got, "[truncated") {
		t.Fatalf("oversized instructions must be capped, found=%v len=%d", found, len(got))
	}
}

func TestInstructionPaths(t *testing.T) {
	ws := t.TempDir()
	paths := InstructionPaths(ws)
	if len(paths) != 2 {
		t.Fatalf("paths = %d, want 2 (workspace + user)", len(paths))
	}
	if filepath.Base(paths[0]) != "omni.md" {
		t.Fatalf("first path should be workspace omni.md: %q", paths[0])
	}
}
