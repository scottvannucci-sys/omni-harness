package context

// Compaction (ROADMAP v0.2): when the estimated prompt no longer fits the
// context window, evict the oldest messages and replace them with a rolling
// summary. Design invariants (docs/specs/context.md):
//
//   - Whole turns are evicted first; if a single turn alone busts the keep
//     budget, eviction degrades to step boundaries — never between an
//     assistant message and its tool results.
//   - The summary is written by the model (dense, factual), with a
//     harness-written naive fallback if the summarizer fails.
//   - The summary is a first-class transcript message (Meta.Summary), so
//     resumes and spot-checks see exactly what the model saw.

import (
	stdctx "context"
	"fmt"
	"strings"
	"time"

	"omni-harness/internal/provider"
)

// Summarizer produces the rolling summary from the evicted span. prev is the
// previous summary text ("" on first compaction).
type Summarizer func(ctx stdctx.Context, prev string, evicted []provider.Message) (string, error)

const (
	SummaryPrefix = "[earlier conversation — auto-summary for continuity]"
	SummarySuffix = "[/earlier conversation]"
)

// CompactWithSummary is Compact with a precomputed summary (from async
// pre-compaction): evicts at the same boundaries and uses `summary`
// verbatim — no summarizer call, no stall. Falls back to the naive summary
// if the boundary math finds nothing evictable (returns msgs unchanged).
func CompactWithSummary(
	ctx stdctx.Context,
	msgs []provider.Message,
	keepRecentTokens int,
	est func(provider.Message) int,
	summary string,
) ([]provider.Message, error) {
	if len(msgs) == 0 || keepRecentTokens <= 0 {
		return msgs, nil
	}
	tok := make([]int, len(msgs))
	total := 0
	for i, m := range msgs {
		tok[i] = est(m)
		total += tok[i]
	}
	if total <= keepRecentTokens {
		return msgs, nil
	}
	suffix := make([]int, len(msgs)+1)
	for i := len(msgs) - 1; i >= 0; i-- {
		suffix[i] = suffix[i+1] + tok[i]
	}
	start := pickBoundary(msgs, suffix, keepRecentTokens, isUserTurn)
	if start <= 0 {
		start = pickBoundary(msgs, suffix, keepRecentTokens, isStepBoundary)
	}
	if start <= 0 {
		return msgs, nil
	}
	text := strings.TrimSpace(summary)
	if text == "" {
		text = naiveSummary(msgs[:start])
	}
	out := make([]provider.Message, 0, len(msgs)-start+1)
	out = append(out, summaryMessage(text))
	out = append(out, msgs[start:]...)
	return out, nil
}

// EvictionStart returns the boundary that Compact would evict to keep the
// newest suffix within keepRecentTokens, or 0 when nothing is safely
// evictable. It is exported so the engine can verify that a cached async
// summary covers exactly the span being evicted.
func EvictionStart(msgs []provider.Message, keepRecentTokens int, est func(provider.Message) int) int {
	if len(msgs) == 0 || keepRecentTokens <= 0 {
		return 0
	}
	tok := make([]int, len(msgs))
	total := 0
	for i, m := range msgs {
		tok[i] = est(m)
		total += tok[i]
	}
	if total <= keepRecentTokens {
		return 0
	}
	suffix := make([]int, len(msgs)+1)
	for i := len(msgs) - 1; i >= 0; i-- {
		suffix[i] = suffix[i+1] + tok[i]
	}
	start := pickBoundary(msgs, suffix, keepRecentTokens, isUserTurn)
	if start <= 0 {
		start = pickBoundary(msgs, suffix, keepRecentTokens, isStepBoundary)
	}
	return start
}

// CompactAtBoundary replaces msgs[:start] with a summary message. start must
// be a boundary already validated by the caller (usually EvictionStart).
func CompactAtBoundary(msgs []provider.Message, start int, summary string) []provider.Message {
	if start <= 0 || start >= len(msgs) {
		return msgs
	}
	text := strings.TrimSpace(summary)
	if text == "" {
		text = naiveSummary(msgs[:start])
	}
	out := make([]provider.Message, 0, len(msgs)-start+1)
	out = append(out, summaryMessage(text))
	out = append(out, msgs[start:]...)
	return out
}

// Compact returns the compacted history. est reports per-message tokens
// (calibrated by the engine). When nothing needs eviction, msgs returns
// unchanged. The returned error is non-nil only on context cancellation —
// callers proceed un-compacted in that case, never half-compacted.
func Compact(
	ctx stdctx.Context,
	msgs []provider.Message,
	keepRecentTokens int,
	est func(provider.Message) int,
	summarize Summarizer,
) ([]provider.Message, error) {
	if len(msgs) == 0 || keepRecentTokens <= 0 {
		return msgs, nil
	}

	tok := make([]int, len(msgs))
	total := 0
	for i, m := range msgs {
		tok[i] = est(m)
		total += tok[i]
	}
	if total <= keepRecentTokens {
		return msgs, nil // everything fits; nothing to do
	}

	// suffix[i] = tokens of msgs[i:]
	suffix := make([]int, len(msgs)+1)
	for i := len(msgs) - 1; i >= 0; i-- {
		suffix[i] = suffix[i+1] + tok[i]
	}

	start := pickBoundary(msgs, suffix, keepRecentTokens, isUserTurn)
	if start <= 0 {
		start = pickBoundary(msgs, suffix, keepRecentTokens, isStepBoundary)
	}
	if start <= 0 {
		return msgs, nil // nothing safely evictable
	}

	evicted := msgs[:start]
	prev := extractPrevSummary(evicted)

	var summary string
	if summarize != nil {
		if s, err := summarize(ctx, prev, evicted); err == nil {
			summary = strings.TrimSpace(s)
		}
	}
	if summary == "" {
		summary = naiveSummary(evicted)
	}

	out := make([]provider.Message, 0, len(msgs)-start+1)
	out = append(out, summaryMessage(summary))
	out = append(out, msgs[start:]...)
	return out, nil
}

// pickBoundary returns the smallest boundary index b>0 with suffix[b] ≤ keep
// — keeping the most history that fits — or 0 when none qualifies.
// ok classifies boundary candidates; suffix is non-increasing in i, so the
// qualifying set is a suffix range and the first hit is the minimal one.
func pickBoundary(msgs []provider.Message, suffix []int, keep int, ok func(provider.Message) bool) int {
	for i := 1; i < len(msgs); i++ { // exclude 0: evicting everything is never valid
		if suffix[i] > keep {
			continue
		}
		if ok(msgs[i]) {
			return i
		}
	}
	return 0
}

func isUserTurn(m provider.Message) bool { return m.Role == provider.RoleUser }

// isStepBoundary: any position where starting the kept region is safe —
// i.e. not a tool result (which must stay attached to its assistant call).
func isStepBoundary(m provider.Message) bool { return m.Role != provider.RoleTool }

func summaryMessage(text string) provider.Message {
	return provider.Message{
		Role:    provider.RoleUser,
		Content: SummaryPrefix + "\n" + text + "\n" + SummarySuffix,
		Meta:    &provider.Meta{At: time.Now(), Summary: true},
	}
}

// extractPrevSummary finds the newest summary in an evicted span so the next
// summary rolls forward instead of restarting from scratch.
func extractPrevSummary(msgs []provider.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Meta != nil && m.Meta.Summary && m.Role == provider.RoleUser {
			s := m.Content
			s = strings.TrimPrefix(s, SummaryPrefix+"\n")
			s = strings.TrimSuffix(s, "\n"+SummarySuffix)
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// naiveSummary is the harness-written fallback: role-labeled, capped lines.
// It preserves names and outcomes without interpretation.
func naiveSummary(msgs []provider.Message) string {
	var b strings.Builder
	b.WriteString("(automatic fallback summary — summarizer unavailable)\n")
	for _, m := range msgs {
		switch m.Role {
		case provider.RoleUser:
			fmt.Fprintf(&b, "[user] %s\n", TruncateForSummary(m.Content, 200))
		case provider.RoleAssistant:
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "[assistant called %s(%s)]\n", tc.Name, TruncateForSummary(string(tc.Args), 150))
			}
			if m.Content != "" {
				fmt.Fprintf(&b, "[assistant] %s\n", TruncateForSummary(m.Content, 200))
			}
		case provider.RoleTool:
			fmt.Fprintf(&b, "[result of %s] %s\n", m.ToolName, TruncateForSummary(firstLine(m.Content), 150))
		}
	}
	return strings.TrimSpace(b.String())
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
