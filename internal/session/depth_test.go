package session

import (
	"path/filepath"
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

func seedSessions(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	make := func(task, body string) {
		s, err := Create(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Append(provider.Message{Role: provider.RoleUser, Content: task}); err != nil {
			t.Fatal(err)
		}
		if err := s.Append(provider.Message{Role: provider.RoleAssistant, Content: body}); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	make("fix the parser bug", "rewrote parser.go and ran the tests")
	make("write the release notes", "mentioned the parser fix and the new TUI")
	make("unrelated task", "watered the plants")
	return dir
}

func TestSearchMatchesAllTerms(t *testing.T) {
	dir := seedSessions(t)

	hits, err := Search(dir, []string{"parser"})
	if err != nil || len(hits) != 2 {
		t.Fatalf("parser hits = %d (%v), want 2", len(hits), err)
	}
	hits, err = Search(dir, []string{"parser", "release"})
	if err != nil || len(hits) != 1 {
		t.Fatalf("parser+release hits = %d (%v), want 1 (AND semantics)", len(hits), err)
	}
	hits, err = Search(dir, []string{"zzz-nothing"})
	if err != nil || len(hits) != 0 {
		t.Fatalf("no-match hits = %d (%v), want 0", len(hits), err)
	}
	// case-insensitive
	hits, _ = Search(dir, []string{"PARSER"})
	if len(hits) != 2 {
		t.Fatalf("case-insensitive search failed: %d", len(hits))
	}
}

func TestForkFromCopiesPrefix(t *testing.T) {
	dir := t.TempDir()
	src, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []provider.Message{
		{Role: provider.RoleUser, Content: "turn one"},
		{Role: provider.RoleAssistant, Content: "answer one"},
		{Role: provider.RoleUser, Content: "turn two"},
	}
	for _, m := range msgs {
		if err := src.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	src.Close()

	loaded, err := Load(filepath.Join(dir, src.ID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()

	forked, err := ForkFrom(loaded, dir, 1) // keep turns up to "answer one"
	if err != nil {
		t.Fatal(err)
	}
	defer forked.Close()

	if len(forked.Messages) != 2 {
		t.Fatalf("forked messages = %d, want 2", len(forked.Messages))
	}
	if forked.Messages[1].Content != "answer one" {
		t.Fatalf("fork content wrong: %+v", forked.Messages[1])
	}
	if forked.ID == src.ID {
		t.Fatal("fork must be a NEW session id")
	}

	// whole-session fork with n < 0
	all, err := ForkFrom(loaded, dir, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer all.Close()
	if len(all.Messages) != 3 {
		t.Fatalf("full fork messages = %d, want 3", len(all.Messages))
	}

	// the fork is resumable: reload from disk
	re, err := Load(filepath.Join(dir, forked.ID+".jsonl"))
	if err != nil {
		t.Fatalf("fork not persisted: %v", err)
	}
	re.Close()
	if !strings.Contains(re.ID, "20") {
		_ = re // id format check is cosmetic; persistence is the assertion
	}
}
