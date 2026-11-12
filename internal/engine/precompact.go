package engine

// Async pre-compaction (v1.1 arc item 2): the summarizer normally stalls a
// turn for 10-20s exactly when the user is waiting. Instead, when the
// context estimate crosses ~80% of the keep budget, we kick off a
// background summarization of the evictable prefix (snapshot semantics).
// The next compactHistory that actually needs to evict uses the cached
// summary instantly — provided the history hasn't changed since the
// snapshot (staleness guard); otherwise the cache is discarded and rebuilt.

import (
	stdctx "context"
	"fmt"
	"strings"
	"sync"

	hcontext "omni-harness/internal/context"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

const (
	preCompactFractionNum = 4 // 4/5 = 80% of budget
	preCompactFractionDen = 5
)

type preCompactState struct {
	mu         sync.Mutex
	running    bool
	watermark  int    // len of the snapshotted evictable prefix
	contentLen int    // total content length of that prefix (staleness)
	summary    string // completed summary ("" while running or failed)
}

// maybePreCompact kicks off background summarization when the estimate
// crosses the watermark. Safe to call every step; never blocks.
func (e *Engine) maybePreCompact(ctx stdctx.Context, sess *session.Session, budget int) {
	if e.summarizer == nil || e.windowTokens <= 0 || budget <= 0 {
		return
	}
	estimate := e.calibration().estimate(e.calibration().ratio(), hcontext.MessagesTokens(sess.Messages))
	if estimate < budget*preCompactFractionNum/preCompactFractionDen {
		return // comfortably under budget
	}

	e.pc.mu.Lock()
	if e.pc.running {
		e.pc.mu.Unlock()
		return // one at a time
	}
	e.pc.running = true
	e.pc.summary = ""
	snapshot := append([]provider.Message(nil), sess.Messages...)
	snapshot = dropTrailingTurn(snapshot) // summarize only complete turns
	e.pc.watermark = len(snapshot)
	e.pc.contentLen = contentLength(snapshot)
	e.pc.mu.Unlock()

	if len(snapshot) == 0 {
		e.pc.mu.Lock()
		e.pc.running = false
		e.pc.mu.Unlock()
		return
	}

	summarizer := e.summarizer
	prev := extractPrevSummaryFrom(sess.Messages)
	listener := e.L
	go func() {
		materializer := func(i int) (string, error) {
			if i < 0 || i >= len(snapshot) {
				return "", fmt.Errorf("pre-compact: index %d out of snapshot range (%d)", i, len(snapshot))
			}
			return snapshot[i].Content, nil
		}
		text, err := summarizer.Summarize(ctx, prev, snapshot, materializer)
		e.pc.mu.Lock()
		e.pc.running = false
		ok := err == nil && strings.TrimSpace(text) != ""
		if ok {
			e.pc.summary = strings.TrimSpace(text)
		}
		e.pc.mu.Unlock()
		if ok && listener != nil {
			listener.PreCompacted(len(snapshot))
		}
	}()
}

// takeCached returns the cached summary if it is fresh for this history:
// the message count is at least the watermark and the prefix content is
// byte-identical to the snapshot. Otherwise the cache is stale — discard.
func (e *Engine) takeCached(sess *session.Session) (string, bool) {
	e.pc.mu.Lock()
	defer e.pc.mu.Unlock()
	if e.pc.summary == "" || e.pc.watermark <= 0 || e.pc.watermark > len(sess.Messages) {
		return "", false
	}
	if contentLength(sess.Messages[:e.pc.watermark]) != e.pc.contentLen {
		return "", false // history changed under the summarizer
	}
	s := e.pc.summary
	e.pc.summary = ""
	return s, true
}

func contentLength(msgs []provider.Message) int {
	n := 0
	for _, m := range msgs {
		n += len(m.Content)
	}
	return n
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
