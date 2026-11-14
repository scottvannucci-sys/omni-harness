package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneRemovesOldKeepsRecentAndLinked(t *testing.T) {
	dir := t.TempDir()
	mk := func(id string, age time.Duration) {
		p := filepath.Join(dir, id+".jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"msg"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-age)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	mk("old-a", 40*24*time.Hour)
	mk("old-linked", 40*24*time.Hour) // board-linked: kept
	mk("recent", 2*24*time.Hour)

	sum, err := Prune(dir, 30*24*time.Hour, map[string]bool{"old-linked": true}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Removed) != 1 || sum.Removed[0] != "old-a" {
		t.Fatalf("removed = %v, want [old-a]", sum.Removed)
	}
	if sum.Bytes <= 0 {
		t.Fatal("bytes freed not reported")
	}
	if _, err := os.Stat(filepath.Join(dir, "old-linked.jsonl")); err != nil {
		t.Fatal("board-linked session was deleted")
	}
	if _, err := os.Stat(filepath.Join(dir, "recent.jsonl")); err != nil {
		t.Fatal("recent session was deleted")
	}
}

func TestPruneDryRunDeletesNothing(t *testing.T) {
	// regression: the CLI dry run used to DELETE (found by inspection before
	// user data was lost) — delete=false must leave every file in place
	dir := t.TempDir()
	mk := func(id string) {
		p := filepath.Join(dir, id+".jsonl")
		os.WriteFile(p, []byte(`{}`), 0o644)
		old := time.Now().Add(-72 * time.Hour)
		os.Chtimes(p, old, old)
	}
	mk("old-1")
	mk("old-2")
	sum, err := Prune(dir, 24*time.Hour, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Removed) != 2 {
		t.Fatalf("dry run must report candidates: %v", sum.Removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "old-1.jsonl")); err != nil {
		t.Fatal("DRY RUN DELETED A FILE — the -yes gate is broken")
	}
	if _, err := os.Stat(filepath.Join(dir, "old-2.jsonl")); err != nil {
		t.Fatal("DRY RUN DELETED A FILE — the -yes gate is broken")
	}
}

func TestPruneEmptyDirAndNonJSONL(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644)
	os.Mkdir(filepath.Join(dir, "subdir"), 0o755)
	sum, err := Prune(dir, 24*time.Hour, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Removed) != 0 {
		t.Fatalf("non-transcripts must be untouched: %v", sum.Removed)
	}
	// missing dir is not an error
	if _, err := Prune(filepath.Join(dir, "nope"), 24*time.Hour, nil, true); err != nil {
		t.Fatalf("missing dir must be a no-op: %v", err)
	}
}
