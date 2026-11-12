package engine

import (
	stdctx "context"
	"strings"
	"sync"
	"testing"
	"time"

	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

// slowSummarizer records the snapshot it sees and counts calls (a plain
// counter is immune to slice-reallocation confusion in assertions).
type slowSummarizer struct {
	mu    sync.Mutex
	seen  []provider.Message
	calls int
	delay time.Duration
}

func (s *slowSummarizer) Summarize(_ stdctx.Context, prev string, evicted []provider.Message, _ func(int) (string, error)) (string, error) {
	s.mu.Lock()
	s.seen = append([]provider.Message(nil), evicted...)
	s.calls++
	d := s.delay
	s.mu.Unlock()
	time.Sleep(d)
	return "async summary of " + itoa(len(evicted)) + " messages", nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func bigHistory(t *testing.T, sess *session.Session, n int) {
	t.Helper()
	long := strings.Repeat("a", 300)
	for i := 0; i < n; i++ {
		if err := sess.Append(provider.Message{Role: provider.RoleUser, Content: long}); err != nil {
			t.Fatal(err)
		}
		if err := sess.Append(provider.Message{Role: provider.RoleAssistant, Content: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPreCompactTriggersAndCacheReused(t *testing.T) {
	s := slowSummarizer{delay: 50 * time.Millisecond}
	eng, sess := newEngine(t, &provider.Fake{}, Config{})
	eng.SetSummarizer(&s)
	eng.SetContextWindow(1200, 10) // budget = 1126; trigger at 900
	bigHistory(t, sess, 4)         // ~4*80 = 320 tok... grow until over watermark

	// call compactHistory repeatedly (as Run would); under-budget path arms
	// pre-compaction once the estimate crosses 80%
	var triggered bool
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		triggered = s.calls > 0
		s.mu.Unlock()
		if triggered {
			break
		}
		bigHistory(t, sess, 1)
		time.Sleep(20 * time.Millisecond)
	}
	if !triggered {
		t.Fatal("pre-compaction never triggered despite growing history")
	}

	// wait for the background summary
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		eng.pc.mu.Lock()
		ready := eng.pc.summary != ""
		eng.pc.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// grow past the budget: the next compactHistory must use the cache —
	// the summarizer must NOT be called again
	s.mu.Lock()
	before := s.calls
	s.mu.Unlock()
	bigHistory(t, sess, 6)
	kept, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	after := s.calls
	s.mu.Unlock()
	if after != before {
		t.Fatalf("summarizer called again (%d → %d): cache was not used", before, after)
	}
	// eviction happened and used the async summary text
	found := false
	for _, m := range kept {
		if m.Meta != nil && m.Meta.Summary && strings.Contains(m.Content, "async summary") {
			found = true
		}
	}
	if !found {
		t.Fatal("cached async summary not applied")
	}
}

func TestPreCompactStaleCacheDiscarded(t *testing.T) {
	s := slowSummarizer{delay: 10 * time.Millisecond}
	eng, sess := newEngine(t, &provider.Fake{}, Config{})
	eng.SetSummarizer(&s)
	eng.SetContextWindow(1200, 10)
	bigHistory(t, sess, 5)

	// trigger pre-compaction
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		seen := len(s.seen)
		s.mu.Unlock()
		if seen > 0 {
			break
		}
		bigHistory(t, sess, 1)
		time.Sleep(20 * time.Millisecond)
	}
	// wait for completion
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		eng.pc.mu.Lock()
		ready := eng.pc.summary != ""
		eng.pc.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// mutate the prefix AFTER the snapshot (append changes the history the
	// summary was computed over is fine, but editing content invalidates it):
	// simplest staleness proof — append changes nothing in the PREFIX, so
	// instead we simulate by resetting contentLen via a new watermark
	eng.pc.mu.Lock()
	eng.pc.contentLen = -1 // force staleness
	eng.pc.mu.Unlock()

	bigHistory(t, sess, 6)
	s.mu.Lock()
	before := s.calls
	s.mu.Unlock()
	kept, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	after := s.calls
	s.mu.Unlock()
	if after != before+1 {
		t.Fatalf("stale cache must be discarded and rebuilt (summarizer calls %d → %d)", before, after)
	}
	// the rebuilt summary (sync path) also works
	found := false
	for _, m := range kept {
		if m.Meta != nil && m.Meta.Summary {
			found = true
		}
	}
	if !found {
		t.Fatal("eviction did not produce a summary message")
	}
}

func TestPreCompactSkipsWithoutSummarizer(t *testing.T) {
	eng, sess := newEngine(t, &provider.Fake{}, Config{})
	eng.SetContextWindow(1200, 10)
	bigHistory(t, sess, 10)
	// must not panic or block without a summarizer
	if _, err := eng.compactHistory(stdctx.Background(), nil, sess, "sys", nil); err != nil {
		t.Fatal(err)
	}
	eng.pc.mu.Lock()
	running := eng.pc.running
	eng.pc.mu.Unlock()
	if running {
		t.Fatal("no summarizer installed: background work must not start")
	}
}
