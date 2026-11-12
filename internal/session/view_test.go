package session

import (
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

func viewSession(t *testing.T) *Session {
	t.Helper()
	s := NewMemory()
	s.Append(provider.Message{Role: provider.RoleUser, Content: "fix the bug"})
	s.Append(provider.Message{
		Role: provider.RoleAssistant,
		ToolCalls: []provider.ToolCall{
			{ID: "c1", Name: "edit_file", Args: []byte(`{"path":"x.go","old_string":"a","new_string":"b"}`)},
		},
		Meta: &provider.Meta{},
	})
	s.Append(provider.Message{
		Role: provider.RoleTool, ToolCallID: "c1", ToolName: "edit_file",
		Content: "edited x.go: 1 replacement(s)",
		Meta:    &provider.Meta{DurationMS: 42},
	})
	s.Append(provider.Message{
		Role: provider.RoleAssistant, Content: "Fixed it.",
		Meta: &provider.Meta{InputTokens: 100, OutputTokens: 20},
	})
	s.Messages[0].Meta = &provider.Meta{}
	s.TotalIn, s.TotalOut = 100, 20
	return s
}

func TestViewRendersRolesAndTools(t *testing.T) {
	out := View(viewSession(t), ViewOptions{})
	for _, want := range []string{
		"┌─ you", "fix the bug", "⚙ edit_file", "✓ edit_file", "42ms",
		"│ omni", "Fixed it.", "in/out 100/20",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("view missing %q in:\n%s", want, out)
		}
	}
}

func TestViewTailAndDenied(t *testing.T) {
	s := viewSession(t)
	out := View(s, ViewOptions{Tail: 1})
	if strings.Contains(out, "fix the bug") {
		t.Fatalf("tail=1 should show only the last message:\n%s", out)
	}
	if !strings.Contains(out, "Fixed it.") {
		t.Fatalf("tail=1 should show the final answer:\n%s", out)
	}

	// denied tool results render with the ⛔ marker
	s2 := NewMemory()
	s2.Append(provider.Message{Role: provider.RoleUser, Content: "go"})
	s2.Append(provider.Message{Role: provider.RoleTool, ToolCallID: "c1", ToolName: "run_command",
		Content: "Error: refused — deny-list", Meta: &provider.Meta{Denied: true}})
	out2 := View(s2, ViewOptions{})
	if !strings.Contains(out2, "⛔ run_command") {
		t.Fatalf("denied tool marker missing:\n%s", out2)
	}
}

func TestListReportsTotals(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Append(provider.Message{Role: provider.RoleUser, Content: "task one"})
	s.Append(provider.Message{Role: provider.RoleAssistant, Content: "done",
		Meta: &provider.Meta{InputTokens: 33, OutputTokens: 7}})
	s.Close()

	infos, err := List(dir)
	if err != nil || len(infos) != 1 {
		t.Fatalf("list: %v %d", err, len(infos))
	}
	if infos[0].TotalIn != 33 || infos[0].TotalOut != 7 || infos[0].Messages != 2 {
		t.Fatalf("totals wrong: %+v", infos[0])
	}
}
