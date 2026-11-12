package tools

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seedEditFile(t *testing.T) (*Registry, string) {
	t.Helper()
	_, reg := testRegistry(t)
	path := filepath.Join(reg.Env().WorkDir, "code.go")
	content := "package main\n\nfunc main() {\n\tprintln(\"old\")\n\tprintln(\"old\")\n}\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// read-gate: the file must be read this session first
	if _, err := mustTool(t, reg, "read_file").Exec(stdctx.Background(), json.RawMessage(`{"path":"code.go"}`)); err != nil {
		t.Fatal(err)
	}
	return reg, path
}

func TestEditFileReplacesOnce(t *testing.T) {
	reg, path := seedEditFile(t)
	out, err := mustTool(t, reg, "edit_file").Exec(stdctx.Background(), json.RawMessage(
		`{"path":"code.go","old_string":"println(\"old\")\n\tprintln(\"old\")","new_string":"println(\"new\")"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1 replacement") {
		t.Fatalf("unexpected result: %q", out)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `println("new")`) || strings.Contains(string(data), `println("old")`) {
		t.Fatalf("edit not applied: %q", data)
	}
}

func TestEditFileRefusalsAreGuidance(t *testing.T) {
	reg, _ := seedEditFile(t)
	tool := mustTool(t, reg, "edit_file")

	// multiple matches without replace_all
	_, err := tool.Exec(stdctx.Background(), json.RawMessage(
		`{"path":"code.go","old_string":"println(\"old\")","new_string":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "appears 2 times") {
		t.Fatalf("multi-match must teach uniqueness or replace_all, got: %v", err)
	}

	// no match
	_, err = tool.Exec(stdctx.Background(), json.RawMessage(
		`{"path":"code.go","old_string":"NOT PRESENT ANYWHERE","new_string":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("no-match must point at re-reading, got: %v", err)
	}

	// unread file
	unread := filepath.Join(reg.Env().WorkDir, "unread.txt")
	os.WriteFile(unread, []byte("hi"), 0o644)
	_, err = tool.Exec(stdctx.Background(), json.RawMessage(
		`{"path":"unread.txt","old_string":"hi","new_string":"bye"}`))
	if err == nil || !strings.Contains(err.Error(), "has not been read") {
		t.Fatalf("read-gate must hold for edit_file, got: %v", err)
	}
}

func TestEditFileReplaceAll(t *testing.T) {
	reg, path := seedEditFile(t)
	out, err := mustTool(t, reg, "edit_file").Exec(stdctx.Background(), json.RawMessage(
		`{"path":"code.go","old_string":"println(\"old\")","new_string":"println(\"new\")","replace_all":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "2 replacement") {
		t.Fatalf("replace_all count wrong: %q", out)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), `"old"`) {
		t.Fatalf("replace_all left occurrences: %q", data)
	}
}

func TestEditFileConstrained(t *testing.T) {
	_, reg := testRegistry(t)
	outside := filepath.Join(t.TempDir(), "elsewhere.txt")
	os.WriteFile(outside, []byte("a = 1"), 0o644)
	_, err := mustTool(t, reg, "edit_file").Exec(stdctx.Background(), json.RawMessage(
		`{"path":"`+filepath.ToSlash(outside)+`","old_string":"a = 1","new_string":"a = 2"}`))
	if err == nil || !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatalf("edit outside workspace must be refused, got: %v", err)
	}
}

// ---- grep ----

func seedSearch(t *testing.T) *Registry {
	t.Helper()
	_, reg := testRegistry(t)
	w := reg.Env().WorkDir
	os.MkdirAll(filepath.Join(w, "pkg"), 0o755)
	os.MkdirAll(filepath.Join(w, ".omni", "jobs"), 0o755)
	os.WriteFile(filepath.Join(w, "a.go"), []byte("package a\n\nfunc Alpha() {}\n"), 0o644)
	os.WriteFile(filepath.Join(w, "pkg", "b.go"), []byte("package pkg\n\nfunc BetaAlpha() {}\n"), 0o644)
	os.WriteFile(filepath.Join(w, "notes.txt"), []byte("Alpha mentioned here\n"), 0o644)
	os.WriteFile(filepath.Join(w, ".omni", "jobs", "x.log"), []byte("Alpha in junk dir\n"), 0o644)
	return reg
}

func TestGrepMatchesWithNumbers(t *testing.T) {
	reg := seedSearch(t)
	out, err := mustTool(t, reg, "grep").Exec(stdctx.Background(), json.RawMessage(
		`{"pattern":"Alpha","include":"*.go"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "a.go:3:") || !strings.Contains(out, "pkg/b.go:3:") {
		t.Fatalf("numbered matches missing: %q", out)
	}
	if strings.Contains(out, "notes.txt") {
		t.Fatalf("include filter ignored: %q", out)
	}
}

func TestGrepSkipsJunkAndGuidesOnNoMatch(t *testing.T) {
	reg := seedSearch(t)
	out, err := mustTool(t, reg, "grep").Exec(stdctx.Background(), json.RawMessage(
		`{"pattern":"Alpha in junk"}`))
	if err == nil || !strings.Contains(err.Error(), "no matches") {
		t.Fatalf("junk dir must be skipped (no match guidance), got: %q, %v", out, err)
	}
	_, err = mustTool(t, reg, "grep").Exec(stdctx.Background(), json.RawMessage(
		`{"pattern":"([bad"}`))
	if err == nil || !strings.Contains(err.Error(), "invalid pattern") {
		t.Fatalf("bad regex must be guidance, got: %v", err)
	}
}

func TestGlobFindsAndSorts(t *testing.T) {
	reg := seedSearch(t)
	out, err := mustTool(t, reg, "glob").Exec(stdctx.Background(), json.RawMessage(
		`{"pattern":"**/*.go"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "a.go") || !strings.Contains(out, "pkg/b.go") {
		t.Fatalf("** pattern failed: %q", out)
	}
	// zero-directory match: **/ may match nothing between segments
	out, err = mustTool(t, reg, "glob").Exec(stdctx.Background(), json.RawMessage(
		`{"pattern":"*.txt"}`))
	if err != nil || !strings.Contains(out, "notes.txt") {
		t.Fatalf("single-segment pattern failed: %q, %v", out, err)
	}
	_, err = mustTool(t, reg, "glob").Exec(stdctx.Background(), json.RawMessage(
		`{"pattern":"**/*.xyz"}`))
	if err == nil || !strings.Contains(err.Error(), "no files match") {
		t.Fatalf("no-match must be guidance, got: %v", err)
	}
}
