package session

import (
	"os"
	"path/filepath"
	"testing"

	"omni-harness/internal/provider"
)

func TestReviewTornTailRepairedBeforeAppends(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(provider.Message{Role: provider.RoleUser, Content: "first"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, s.ID+".jsonl")
	_ = s.Close()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"msg","message":{"role":"assistant","cont`)
	_ = f.Close()

	resumed, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.Append(provider.Message{Role: provider.RoleUser, Content: "recovered user"}); err != nil {
		t.Fatal(err)
	}
	if err := resumed.Append(provider.Message{Role: provider.RoleAssistant, Content: "recovered answer"}); err != nil {
		t.Fatal(err)
	}
	_ = resumed.Close()

	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	msgs := again.SnapshotMessages()
	if len(msgs) != 3 || msgs[1].Content != "recovered user" || msgs[2].Content != "recovered answer" {
		t.Fatalf("recovered writes not readable after reload: %d messages, %+v", len(msgs), msgs)
	}
}

func TestReviewClosedSessionRejectsAppend(t *testing.T) {
	s, err := Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if err := s.Append(provider.Message{Role: provider.RoleUser, Content: "late"}); err == nil {
		t.Fatal("Append on a closed session must fail, not silently succeed in memory")
	}
}
