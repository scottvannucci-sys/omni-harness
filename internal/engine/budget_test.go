package engine

import (
	stdctx "context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

func TestTurnTokenBudgetAborts(t *testing.T) {
	// step 1 (tool call, 30 out) passes the 20-token check; before step 2
	// turnOut=30 ≥ 20 → abort, transcript resumable
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: []byte(`{"path":"a.txt"}`)}},
			Usage: &provider.Usage{InputTokens: 10, OutputTokens: 30}},
		{Deltas: []provider.FakeDelta{{Text: "never reached"}},
			Usage: &provider.Usage{InputTokens: 10, OutputTokens: 50}},
	}}
	eng, sess := newEngine(t, f, Config{MaxTurnTokens: 20})
	osWriteA(t, eng)

	err := eng.Run(stdctx.Background(), sess, "go")
	if !errors.Is(err, ErrTurnBudget) {
		t.Fatalf("want ErrTurnBudget, got %v", err)
	}
	if !strings.Contains(err.Error(), "30 of 20") {
		t.Fatalf("error should report usage vs budget: %v", err)
	}
	// transcript resumable: the first step is fully recorded
	var assistantCount int
	for _, m := range sess.Messages {
		if m.Role == provider.RoleAssistant {
			assistantCount++
		}
	}
	if assistantCount != 1 {
		t.Fatalf("assistant messages = %d, want 1 (second step never ran)", assistantCount)
	}
}

func TestTurnTokenBudgetUnlimitedByDefault(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: []byte(`{"path":"a.txt"}`)}},
			Usage: &provider.Usage{OutputTokens: 5000}},
		textStep("done"),
	}}
	eng, sess := newEngine(t, f, Config{}) // MaxTurnTokens = 0
	osWriteA(t, eng)
	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatalf("unlimited budget must not abort: %v", err)
	}
}

func TestTurnTokenBudgetAbortsMidStream(t *testing.T) {
	// a single-step runaway response: the in-stream guard (chars/4) must
	// abort mid-generation — the loop-level check alone can't catch this
	f := &provider.Fake{Steps: []provider.FakeStep{
		{Deltas: []provider.FakeDelta{
			{Text: strings.Repeat("word ", 40)}, // 200 chars ≈ 50 tokens, streamed
		}},
	}}
	eng, sess := newEngine(t, f, Config{MaxTurnTokens: 10})

	err := eng.Run(stdctx.Background(), sess, "go")
	if !errors.Is(err, ErrTurnBudget) {
		t.Fatalf("want ErrTurnBudget mid-stream, got %v", err)
	}
	// partial text preserved in the transcript
	var content string
	for _, m := range sess.Messages {
		if m.Role == provider.RoleAssistant {
			content = m.Content
		}
	}
	if !strings.Contains(content, "word") {
		t.Fatalf("partial output not kept: %q", content)
	}
}

func osWriteA(t *testing.T, eng *Engine) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(eng.Tools.Env().WorkDir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}
