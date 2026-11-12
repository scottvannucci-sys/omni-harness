package engine

import (
	stdctx "context"
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

type reviewListener struct {
	nilListener
	previews []string // "path|diff"
}

func (l *reviewListener) Preview(path, diff string) { l.previews = append(l.previews, path+"|"+diff) }

func TestPreviewEmittedBeforeWrite(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "write_file", `{"path":"p.txt","content":"line-one\nline-two"}`)}},
		textStep("ok"),
	}}
	eng, sess := newEngine(t, f, Config{})
	ul := &reviewListener{}
	eng.L = ul

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	if len(ul.previews) != 1 {
		t.Fatalf("previews = %d, want 1", len(ul.previews))
	}
	parts := strings.SplitN(ul.previews[0], "|", 2)
	if parts[0] != "p.txt" || !strings.Contains(parts[1], "+ line-one") || !strings.Contains(parts[1], "+ line-two") {
		t.Fatalf("preview content wrong: %q", ul.previews[0])
	}
}

func TestReviewEditsGatesWithDiff(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "write_file", `{"path":"r.txt","content":"reviewed content"}`)}},
		textStep("ok"),
	}
	ap := &approverStub{answers: []Decision{AllowOnce}}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{ReviewEdits: true})
	eng.SetApprover(ap)

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	if len(ap.seen) != 1 {
		t.Fatalf("approvals = %d, want 1 (review_edits gates the write)", len(ap.seen))
	}
	if ap.seen[0].Tool != "write_file" {
		t.Fatalf("gated tool = %q", ap.seen[0].Tool)
	}
	if !strings.Contains(ap.seen[0].Diff, "+ reviewed content") {
		t.Fatalf("approval must carry the diff, got %q", ap.seen[0].Diff)
	}
	// allowed → executed
	var executed bool
	for _, m := range sess.Messages {
		if m.Role == provider.RoleTool && strings.Contains(m.Content, "wrote") {
			executed = true
		}
	}
	if !executed {
		t.Fatal("allowed edit must execute")
	}
}

func TestReviewEditsHeadlessDenied(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "write_file", `{"path":"r.txt","content":"x"}`)}},
		textStep("ok"),
	}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{ReviewEdits: true}) // no approver

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	content, denied := firstToolContent(t, sess)
	if !denied || !strings.Contains(content, "review_edits") {
		t.Fatalf("headless review_edits must refuse with guidance, got %q (denied=%v)", content, denied)
	}
}
