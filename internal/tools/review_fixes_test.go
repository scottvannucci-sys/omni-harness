package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewEditFileSupportsCRLFDisplayedAsLF(t *testing.T) {
	dir := t.TempDir()
	env := NewEnv(dir, 4096)
	path := filepath.Join(dir, "win.txt")
	if err := os.WriteFile(path, []byte("alpha\r\nbeta\r\ngamma\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	readArgs := json.RawMessage(`{"path":"win.txt"}`)
	out, err := NewReadFile(env).Exec(context.Background(), readArgs)
	if err != nil || !strings.Contains(out, "alpha\n") || strings.Contains(out, "\r") {
		t.Fatalf("read_file should display normalized LF: %v %q", err, out)
	}
	editArgs, _ := json.Marshal(map[string]any{"path": "win.txt", "old_string": "alpha\nbeta", "new_string": "ALPHA\nBETA"})
	if _, err := NewEditFile(env).Exec(context.Background(), editArgs); err != nil {
		t.Fatalf("edit copied from read_file output failed: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "ALPHA\r\nBETA\r\ngamma\r\n" {
		t.Fatalf("content/newline style not preserved: %q", got)
	}
}

func TestReviewPartialReadDoesNotUnlockWholeFileWrite(t *testing.T) {
	dir := t.TempDir()
	env := NewEnv(dir, 4096)
	path := filepath.Join(dir, "large.txt")
	_ = os.WriteFile(path, []byte("one\ntwo\nthree\nfour\n"), 0o644)
	if _, err := NewReadFile(env).Exec(context.Background(), json.RawMessage(`{"path":"large.txt","limit":1}`)); err != nil {
		t.Fatal(err)
	}
	_, err := NewWriteFile(env).Exec(context.Background(), json.RawMessage(`{"path":"large.txt","content":"replaced"}`))
	if err == nil || !strings.Contains(err.Error(), "read_file") {
		t.Fatalf("partial read must not authorize whole-file overwrite, got %v", err)
	}
	if _, err := NewReadFile(env).Exec(context.Background(), json.RawMessage(`{"path":"large.txt"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewWriteFile(env).Exec(context.Background(), json.RawMessage(`{"path":"large.txt","content":"replaced"}`)); err != nil {
		t.Fatalf("full read should unlock write: %v", err)
	}
}
