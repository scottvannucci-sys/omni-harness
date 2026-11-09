package context

import (
	stdctx "context"
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

func flatEst(n int) func(provider.Message) int {
	return func(provider.Message) int { return n }
}

func summarizeStub(out string, seenPrev *string) Summarizer {
	return func(_ stdctx.Context, prev string, _ []provider.Message) (string, error) {
		if seenPrev != nil {
			*seenPrev = prev
		}
		return out, nil
	}
}

// --- token estimator ---

func TestTextTokens(t *testing.T) {
	if got := TextTokens(""); got != 0 {
		t.Fatalf("empty = %d, want 0", got)
	}
	if got := TextTokens("hello world!"); got != 3 { // 12 ASCII chars / 4
		t.Fatalf("ascii = %d, want 3", got)
	}
	if got := TextTokens("你好世界美好"); got != 6 { // 6 CJK chars → 6*7/10=4, floored to 6
		t.Fatalf("cjk = %d, want 6", got)
	}
}

func TestMessageTokens(t *testing.T) {
	plain := provider.Message{Role: provider.RoleUser, Content: "hello"} // 4+1
	if got := MessageTokens(plain); got != 5 {
		t.Fatalf("plain = %d, want 5", got)
	}
	withCall := provider.Message{
		Role:      provider.RoleAssistant,
		Content:   "x",
		ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: []byte(`{"path":"a.txt"}`)}},
	}
	if got := MessageTokens(withCall); got < 15 {
		t.Fatalf("tool-call message should carry overhead, got %d", got)
	}
}

// --- compaction ---

func TestCompactNoopWhenFits(t *testing.T) {
	msgs := []provider.Message{
		{Role: provider.RoleUser, Content: "one"},
		{Role: provider.RoleAssistant, Content: "two"},
	}
	kept, err := Compact(stdctx.Background(), msgs, 1000, flatEst(10), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != len(msgs) {
		t.Fatalf("noop compact changed length: %d → %d", len(msgs), len(kept))
	}
}

func TestCompactEvictsWholeTurnsAtUserBoundary(t *testing.T) {
	msgs := []provider.Message{
		{Role: provider.RoleUser, Content: "turn-one-question"},
		{Role: provider.RoleAssistant, Content: "turn-one-answer"},
		{Role: provider.RoleUser, Content: "turn-two-question"},
		{Role: provider.RoleAssistant, Content: "turn-two-answer"},
		{Role: provider.RoleUser, Content: "turn-three-question"},
		{Role: provider.RoleAssistant, Content: "turn-three-answer"},
	}
	// keep=25, flat 10/msg → the newest 2 messages fit at the user boundary.
	kept, err := Compact(stdctx.Background(), msgs, 25, flatEst(10), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 3 {
		t.Fatalf("kept = %d, want 3 (summary + last turn)", len(kept))
	}
	if kept[0].Meta == nil || !kept[0].Meta.Summary || kept[0].Role != provider.RoleUser {
		t.Fatalf("kept[0] must be a summary message, got %+v", kept[0])
	}
	if !strings.Contains(kept[0].Content, SummaryPrefix) {
		t.Fatalf("summary message must be wrapped: %q", kept[0].Content)
	}
	if kept[1].Content != "turn-three-question" || kept[2].Content != "turn-three-answer" {
		t.Fatalf("kept region wrong: %+v", kept[1:])
	}
	// naive fallback must name the evicted turns
	if !strings.Contains(kept[0].Content, "turn-one-question") {
		t.Fatalf("naive summary lost evicted content: %q", kept[0].Content)
	}
}

func TestCompactFallsBackToStepBoundary(t *testing.T) {
	// roles [user, assistant, tool, assistant]: no user boundary fits within
	// keep=120 at flat 60/msg except index 3, which is not a user — so the
	// step-level fallback must pick index 3 (the trailing assistant).
	msgs := []provider.Message{
		{Role: provider.RoleUser, Content: "u1"},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "t", Args: []byte(`{}`)}}, Content: "a1"},
		{Role: provider.RoleTool, ToolCallID: "c1", ToolName: "t", Content: "r1"},
		{Role: provider.RoleAssistant, Content: "a2-final"},
	}
	kept, err := Compact(stdctx.Background(), msgs, 120, flatEst(60), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 {
		t.Fatalf("kept = %d, want 2 (summary + a2)", len(kept))
	}
	if kept[1].Content != "a2-final" || kept[1].Role != provider.RoleAssistant {
		t.Fatalf("kept region wrong: %+v", kept[1:])
	}
	// the tool pair was evicted together, never split
	if strings.Contains(kept[0].Content, "[result of") == false {
		t.Fatalf("naive summary should record the evicted tool result: %q", kept[0].Content)
	}
}

func TestCompactNeverSplitsToolPairs(t *testing.T) {
	// invariant scan across several budgets: any kept region must never
	// start on a tool result, and every tool result in kept must directly
	// follow an assistant message carrying its call.
	msgs := []provider.Message{
		{Role: provider.RoleUser, Content: "u1"},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "t", Args: []byte(`{}`)}}, Content: "a1"},
		{Role: provider.RoleTool, ToolCallID: "c1", ToolName: "t", Content: "r1"},
		{Role: provider.RoleUser, Content: "u2"},
		{Role: provider.RoleAssistant, Content: "a2"},
		{Role: provider.RoleUser, Content: "u3"},
	}
	for _, keep := range []int{30, 90, 150, 210, 300} {
		kept, err := Compact(stdctx.Background(), msgs, keep, flatEst(30), nil)
		if err != nil {
			t.Fatalf("keep=%d: %v", keep, err)
		}
		for i, m := range kept {
			if m.Role != provider.RoleTool {
				continue
			}
			if i == 0 {
				t.Fatalf("keep=%d: kept region starts on a tool result", keep)
			}
			prev := kept[i-1]
			callsPrev := false
			for _, tc := range prev.ToolCalls {
				if tc.ID == m.ToolCallID {
					callsPrev = true
				}
			}
			if prev.Role != provider.RoleAssistant || !callsPrev {
				t.Fatalf("keep=%d: tool result split from its call (prev %+v)", keep, prev)
			}
		}
	}
}

func TestSummaryAccumulates(t *testing.T) {
	msgs := make([]provider.Message, 0, 6)
	for i := 0; i < 3; i++ {
		msgs = append(msgs,
			provider.Message{Role: provider.RoleUser, Content: "q" + string(rune('1'+i))},
			provider.Message{Role: provider.RoleAssistant, Content: "a" + string(rune('1'+i))})
	}
	var seenPrev string
	kept, err := Compact(stdctx.Background(), msgs, 15, flatEst(10), summarizeStub("S1", &seenPrev))
	if err != nil {
		t.Fatal(err)
	}
	if seenPrev != "" {
		t.Fatalf("first compaction must see empty prev, got %q", seenPrev)
	}

	// grow history again and compact once more: the previous summary must roll in
	grown := append(append([]provider.Message{}, kept...),
		provider.Message{Role: provider.RoleUser, Content: "q4"},
		provider.Message{Role: provider.RoleAssistant, Content: "a4"})
	kept2, err := Compact(stdctx.Background(), grown, 15, flatEst(10), summarizeStub("S2", &seenPrev))
	if err != nil {
		t.Fatal(err)
	}
	if seenPrev != "S1" {
		t.Fatalf("second compaction must receive S1 as prev, got %q", seenPrev)
	}
	if len(kept2) == 0 || kept2[0].Meta == nil || !kept2[0].Meta.Summary {
		t.Fatalf("kept2[0] must be a summary, got %+v", kept2)
	}
}

func TestSummarizerErrorFallsBackToNaive(t *testing.T) {
	msgs := []provider.Message{
		{Role: provider.RoleUser, Content: "important question"},
		{Role: provider.RoleAssistant, Content: "important answer"},
		{Role: provider.RoleUser, Content: "latest question"},
	}
	failing := func(_ stdctx.Context, _ string, _ []provider.Message) (string, error) {
		return "", stdctx.DeadlineExceeded
	}
	kept, err := Compact(stdctx.Background(), msgs, 15, flatEst(10), failing)
	if err != nil {
		t.Fatalf("summarizer failure must not fail compaction: %v", err)
	}
	if !strings.Contains(kept[0].Content, "fallback") || !strings.Contains(kept[0].Content, "important question") {
		t.Fatalf("naive fallback missing: %q", kept[0].Content)
	}
}
