package engine

import (
	stdctx "context"
	"strings"
	"testing"

	hcontext "omni-harness/internal/context"
	"omni-harness/internal/provider"
)

type compactListener struct {
	nilListener
	evicted, kept int
}

func (l *compactListener) Compacted(evicted, kept int) { l.evicted, l.kept = evicted, kept }

func TestForcedCompactionEngine(t *testing.T) {
	sess := newSession(t)
	long := strings.Repeat("a", 300) // ~79 tokens by the heuristic estimator
	preload := []provider.Message{
		{Role: provider.RoleUser, Content: long},
		{Role: provider.RoleAssistant, Content: "Noted."},
		{Role: provider.RoleUser, Content: long},
		{Role: provider.RoleAssistant, Content: "Also noted."},
	}
	for _, m := range preload {
		if err := sess.Append(m); err != nil {
			t.Fatal(err)
		}
	}

	f := &provider.Fake{Steps: []provider.FakeStep{textStep("ok")}}
	cap := &captureProvider{inner: f}
	eng, _ := newEngine(t, cap, Config{})
	ln := &compactListener{}
	eng.L = ln
	eng.SetContextWindow(200, 10) // budget = 200-10-64 = 126 tokens
	// no SetSummarizer: the naive fallback must be used (offline test)

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}

	if ln.evicted == 0 || ln.kept == 0 {
		t.Fatalf("compaction event missing: evicted=%d kept=%d", ln.evicted, ln.kept)
	}
	// transcript records the summary as a first-class message
	foundSummary := false
	for _, m := range sess.Messages {
		if m.Meta != nil && m.Meta.Summary {
			foundSummary = true
			if !strings.Contains(m.Content, hcontext.SummaryPrefix) {
				t.Fatalf("summary message not wrapped: %q", m.Content)
			}
			if !strings.Contains(m.Content, "Noted.") {
				t.Fatalf("naive summary lost evicted content: %q", m.Content)
			}
		}
	}
	if !foundSummary {
		t.Fatal("no summary message recorded in the transcript")
	}
	// the model context carried the summary instead of the evicted messages
	msgs := cap.lastMsgs
	if len(msgs) == 0 || msgs[0].Role != provider.RoleSystem {
		t.Fatalf("model context must start with system, got %+v", msgs)
	}
	if len(msgs) < 2 || !strings.Contains(msgs[1].Content, hcontext.SummaryPrefix) {
		t.Fatalf("model context must carry the summary at position 1: %+v", msgs)
	}
}
