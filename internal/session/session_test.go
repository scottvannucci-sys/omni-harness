package session

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"omni-harness/internal/provider"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC) // no monotonic clock: JSON-round-trippable
	m1 := provider.Message{Role: provider.RoleUser, Content: "hello"}
	m2 := provider.Message{
		Role: provider.RoleAssistant, Content: "hi there",
		Meta: &provider.Meta{At: fixed, InputTokens: 11, OutputTokens: 7, Reasoning: "thinking"},
	}
	if err := s.Append(m1); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(m2); err != nil {
		t.Fatal(err)
	}
	id := s.ID
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	loaded, err := Load(filepath.Join(dir, id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()

	if len(loaded.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(loaded.Messages))
	}
	want := []provider.Message{m1, m2}
	if !reflect.DeepEqual(loaded.Messages, want) {
		t.Fatalf("round-trip mismatch:\n got %#v\nwant %#v", loaded.Messages, want)
	}
	if loaded.TotalIn != 11 || loaded.TotalOut != 7 {
		t.Fatalf("token totals = %d/%d, want 11/7", loaded.TotalIn, loaded.TotalOut)
	}
}

func TestAppendSurvivesCrashSimulation(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(provider.Message{Role: provider.RoleUser, Content: "before crash"}); err != nil {
		t.Fatal(err)
	}
	id := s.ID
	s.file.Close() // simulate a crash: no graceful Close, file already synced per line

	loaded, err := Load(filepath.Join(dir, id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	if len(loaded.Messages) != 1 || loaded.Messages[0].Content != "before crash" {
		t.Fatalf("crash recovery failed: %#v", loaded.Messages)
	}
}
