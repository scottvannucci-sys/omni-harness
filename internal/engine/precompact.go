package engine

// Async pre-compaction: when the active model-facing view approaches the
// budget, start one background summary of its completed turns. The cache is
// per session and is usable only when its snapshot covers exactly the prefix
// the next compaction evicts.

import (
	stdctx "context"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"sync"

	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

const (
	preCompactFractionNum = 4 // 4/5 = 80% of budget
	preCompactFractionDen = 5
)

type preCompactState struct {
	mu          sync.Mutex
	running     bool
	watermark   int    // active-view prefix length represented by the snapshot
	fingerprint uint64 // digest of the summarized prefix (roles, content, tool calls)
	summary     string // completed summary ("" while running or failed)
}

func (e *Engine) preCompactFor(sess *session.Session) *preCompactState {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if e.pc == nil {
		e.pc = map[*session.Session]*preCompactState{}
	}
	st := e.pc[sess]
	if st == nil {
		st = &preCompactState{}
		e.pc[sess] = st
	}
	return st
}

// maybePreCompact kicks off background summarization when the estimated
// prompt is at least 80% of the budget. Safe to call every step; never blocks.
func (e *Engine) maybePreCompact(ctx stdctx.Context, l Listener, sess *session.Session, active []provider.Message, estimate, budget int) {
	if e.summarizer == nil || e.windowTokens <= 0 || budget <= 0 {
		return
	}
	if estimate < budget*preCompactFractionNum/preCompactFractionDen {
		return // comfortably under budget
	}

	st := e.preCompactFor(sess)
	st.mu.Lock()
	if st.running || st.summary != "" {
		st.mu.Unlock()
		return // one at a time; reuse a ready summary until consumed/discarded
	}
	// Summarize complete turns only: the trailing in-progress turn stays in
	// the live view. `snapshot` is a private copy.
	snapshot := append([]provider.Message(nil), active...)
	snapshot = dropTrailingTurn(snapshot)
	if len(snapshot) == 0 {
		st.mu.Unlock()
		return
	}
	st.running = true
	st.summary = ""
	st.watermark = len(snapshot)
	st.fingerprint = prefixFingerprint(snapshot)
	st.mu.Unlock()

	prev := extractPrevSummaryFrom(active)
	summarizer := e.summarizer
	go func() {
		materializer := func(i int) (string, error) {
			if i < 0 || i >= len(snapshot) {
				return "", fmt.Errorf("pre-compact: index %d out of snapshot range (%d)", i, len(snapshot))
			}
			return snapshot[i].Content, nil
		}
		text, err := summarizer.Summarize(ctx, prev, snapshot, materializer)
		st.mu.Lock()
		st.running = false
		if err == nil && strings.TrimSpace(text) != "" {
			st.summary = strings.TrimSpace(text)
		} else {
			st.watermark = 0
			st.fingerprint = 0
		}
		st.mu.Unlock()
		if err == nil && strings.TrimSpace(text) != "" && l != nil {
			l.PreCompacted(len(snapshot))
		}
	}()
}

// takeCached returns the cached summary only when this session's active view
// still has an identical prefix at the snapshot watermark. The caller also
// verifies that the eviction boundary equals that watermark.
func (e *Engine) takeCached(sess *session.Session, active []provider.Message) (string, int, bool) {
	st := e.preCompactFor(sess)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.summary == "" || st.running || st.watermark <= 0 || st.watermark > len(active) {
		return "", 0, false
	}
	if prefixFingerprint(active[:st.watermark]) != st.fingerprint {
		// The summarized prefix was edited/replaced; never apply stale facts.
		st.summary, st.watermark, st.fingerprint = "", 0, 0
		return "", 0, false
	}
	summary, watermark := st.summary, st.watermark
	st.summary, st.watermark, st.fingerprint = "", 0, 0
	return summary, watermark, true
}

// discardCached drops a ready summary that cannot be applied at the current
// eviction boundary.
func (e *Engine) discardCached(sess *session.Session) {
	st := e.preCompactFor(sess)
	st.mu.Lock()
	if !st.running {
		st.summary, st.watermark, st.fingerprint = "", 0, 0
	}
	st.mu.Unlock()
}

// prefixFingerprint hashes every field that affects what was summarized:
// roles, content, and complete tool-call data (IDs, names, arguments).
func prefixFingerprint(msgs []provider.Message) uint64 {
	h := fnv.New64a()
	write := func(s string) {
		_, _ = h.Write([]byte(strconv.Itoa(len(s))))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	for _, m := range msgs {
		write(string(m.Role))
		write(m.Content)
		write(m.ToolCallID)
		write(m.ToolName)
		for _, tc := range m.ToolCalls {
			write(tc.ID)
			write(tc.Name)
			write(string(tc.Args))
			write(tc.ParseErr)
			write(tc.RawArgs)
		}
		write("|")
	}
	return h.Sum64()
}

// dropTrailingTurn removes trailing messages so the summary covers only
// complete turns (never the turn in progress).
func dropTrailingTurn(msgs []provider.Message) []provider.Message {
	i := len(msgs)
	for i > 0 && msgs[i-1].Role != provider.RoleUser {
		i--
	}
	if i > 0 {
		i-- // also drop the triggering user message
	}
	out := make([]provider.Message, i)
	copy(out, msgs[:i])
	return out
}

// extractPrevSummaryFrom mirrors the rolling-summary extraction for the
// pre-compaction path.
func extractPrevSummaryFrom(msgs []provider.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := msgs[i]; m.Meta != nil && m.Meta.Summary {
			return m.Content
		}
	}
	return ""
}
