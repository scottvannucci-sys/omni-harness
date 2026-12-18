package engine

import (
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

func TestReviewPerTurnBudgetUsesOverrideAndStopsBeforeTools(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{{
		Deltas: []provider.FakeDelta{{Text: strings.Repeat("word ", 40)}},
		Usage:  &provider.Usage{OutputTokens: 50},
	}}}
	eng, sess := newEngine(t, f, Config{}) // engine default unlimited
	err := eng.RunTurn(TurnOpts{MaxTurnTokens: 10}, nilListener{}, stdctx.Background(), sess, "go")
	if !errors.Is(err, ErrTurnBudget) {
		t.Fatalf("per-turn budget 10 with a 50-token answer: got %v, want ErrTurnBudget", err)
	}
	if sess.MessageCount() != 2 { // user + partial assistant, not a successful final answer
		t.Fatalf("messages after budget abort = %d, want 2", sess.MessageCount())
	}
}

type reviewSummarizer struct {
	mu    sync.Mutex
	calls int
	sync  bool
}

func (s *reviewSummarizer) Summarize(_ stdctx.Context, _ string, evicted []provider.Message, _ func(int) (string, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	hasGo := false
	for _, m := range evicted {
		if m.Content == "go" {
			hasGo = true
		}
	}
	if hasGo {
		return "SYNC-SUMMARY-INCLUDES-GO", nil
	}
	return "CACHED-OLD-TURNS-ONLY", nil
}

func (s *reviewSummarizer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestReviewCompactionConvergesAndPersistsOneSummary(t *testing.T) {
	sum := &reviewSummarizer{}
	eng, sess := newEngine(t, &provider.Fake{}, Config{})
	eng.SetSummarizer(sum)
	eng.SetContextWindow(300, 10) // budget 226
	for i := 0; i < 6; i++ {
		_ = sess.Append(provider.Message{Role: provider.RoleUser, Content: strings.Repeat("a", 300)})
		_ = sess.Append(provider.Message{Role: provider.RoleAssistant, Content: "ok"})
	}
	for step := 0; step < 3; step++ {
		if _, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := sum.count(); got != 1 {
		t.Fatalf("summarizer called %d times across three model steps, want 1 (compacted view did not converge)", got)
	}
	if got := sess.MessageCount(); got != 13 {
		t.Fatalf("transcript length = %d, want 13 (12 original + exactly one persisted summary)", got)
	}
}

func TestReviewCachedSummaryNeverDropsCurrentRequest(t *testing.T) {
	sum := &reviewSummarizer{}
	eng, sess := newEngine(t, &provider.Fake{}, Config{})
	eng.SetSummarizer(sum)
	eng.SetContextWindow(260, 10) // budget 186
	for _, m := range []provider.Message{
		{Role: provider.RoleUser, Content: strings.Repeat("a", 300)},
		{Role: provider.RoleAssistant, Content: "ok"},
		{Role: provider.RoleUser, Content: strings.Repeat("b", 300)},
		{Role: provider.RoleAssistant, Content: "fine"},
		{Role: provider.RoleUser, Content: "go"},
	} {
		_ = sess.Append(m)
	}
	if _, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil); err != nil {
		t.Fatal(err)
	}
	// Wait for the async summary of the completed turns to become ready.
	st := eng.preCompactFor(sess)
	deadline := time.Now().Add(2 * time.Second)
	for {
		st.mu.Lock()
		ready := st.summary != ""
		st.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pre-compaction never became ready")
		}
		time.Sleep(time.Millisecond)
	}
	_ = sess.Append(provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: json.RawMessage(`{"path":"a.txt"}`)}}})
	_ = sess.Append(provider.Message{Role: provider.RoleTool, ToolCallID: "c1", ToolName: "read_file", Content: strings.Repeat("r", 624)})
	kept, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) == 0 || kept[0].Meta == nil || !kept[0].Meta.Summary {
		t.Fatalf("over-budget turn did not compact: %+v", kept)
	}
	if !strings.Contains(kept[0].Content, "SYNC-SUMMARY-INCLUDES-GO") {
		t.Fatalf("current request vanished from compacted view: summary=%q kept=%d", kept[0].Content, len(kept))
	}
}

func TestReviewSessionGrantDoesNotLeakToAnotherSession(t *testing.T) {
	eng, sessA := newEngine(t, &provider.Fake{}, Config{})
	sessB := session.NewMemory()
	eng.addGrant(sessA.ID, "run_command")
	if !eng.hasGrant(sessA.ID, "run_command") {
		t.Fatal("grant not recorded for asking session")
	}
	if eng.hasGrant(sessB.ID, "run_command") {
		t.Fatal("allow_session leaked to a different session sharing the engine")
	}
	eng.ClearGrants()
	if eng.hasGrant(sessA.ID, "run_command") {
		t.Fatal("ClearGrants did not clear")
	}
}

func TestReviewInterruptAnswersEveryToolCall(t *testing.T) {
	steps := []provider.FakeStep{{
		ToolCalls: []provider.ToolCall{
			call("c1", "run_command", `{"command":"echo one"}`),
			call("c2", "run_command", `{"command":"echo two"}`),
		},
	}}
	ap := &approverStub{wait: make(chan struct{})}
	eng, sess := engineWithSafety(t, steps, ap, nil)
	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx, sess, "go") }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		apSeen := len(ap.seen)
		if apSeen > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("approval request never reached approver")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrInterrupted) {
			t.Fatalf("want ErrInterrupted, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("interrupted turn did not finish")
	}
	var ids []string
	for _, m := range sess.SnapshotMessages() {
		if m.Role == provider.RoleTool {
			ids = append(ids, m.ToolCallID)
			if m.ToolCallID == "c2" && !strings.Contains(m.Content, "NOT executed") {
				t.Fatalf("unstarted tool result lacks cancellation guidance: %q", m.Content)
			}
		}
	}
	if fmt.Sprint(ids) != "[c1 c2]" {
		t.Fatalf("tool results = %v, want exactly one answer for each assistant call in order", ids)
	}
}

func TestReviewChildApprovalRoutesUnderParentSession(t *testing.T) {
	ap := &approverStub{answers: []Decision{AllowOnce}}
	wrapped := childApprover{parent: ap, parentSessionID: "parent-session", childSessionID: "child-session"}
	dec, err := wrapped.RequestApproval(stdctx.Background(), ApprovalRequest{Tool: "run_command", Summary: "echo hi", SessionID: "child-session"})
	if err != nil || dec != AllowOnce {
		t.Fatalf("wrapped approval failed: %v %v", dec, err)
	}
	if len(ap.seen) != 1 || ap.seen[0].SessionID != "parent-session" || !strings.Contains(ap.seen[0].Summary, "sub-agent child-se") {
		t.Fatalf("approval not routed/attributed to parent: %+v", ap.seen)
	}
}
