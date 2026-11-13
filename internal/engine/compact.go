package engine

// Context management glue (ROADMAP v0.2): a calibrated token estimator, an
// optional context window, and model-written rolling summaries. See
// docs/specs/context.md.

import (
	stdctx "context"
	"fmt"
	"math"
	"strings"
	"sync/atomic"

	hcontext "omni-harness/internal/context"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

// calibrator refines the heuristic estimator with provider-reported
// prompt_tokens: ratio = reported/estimated, clamped to [0.25, 4] and
// exponentially averaged so one outlier cannot whip the budget around.
// sync/atomic has no float atom, so the EMA lives in a uint64 as float bits;
// 0 bits is a safe "unset" sentinel because the ratio is always ≥ 0.25.
type calibrator struct {
	bits atomic.Uint64
}

func (c *calibrator) report(reported, estimated int) {
	if reported <= 0 || estimated <= 0 {
		return
	}
	r := float64(reported) / float64(estimated)
	if r < 0.25 {
		r = 0.25
	}
	if r > 4 {
		r = 4
	}
	for {
		oldBits := c.bits.Load()
		blend := r
		if oldBits != 0 {
			blend = math.Float64frombits(oldBits)*0.7 + r*0.3
		}
		if c.bits.CompareAndSwap(oldBits, math.Float64bits(blend)) {
			return
		}
	}
}

func (c *calibrator) ratio() float64 {
	if b := c.bits.Load(); b != 0 {
		return math.Float64frombits(b)
	}
	return 0
}

func (c *calibrator) estimate(ratio float64, tokens int) int {
	if ratio <= 0 {
		return tokens
	}
	return int(float64(tokens) * ratio)
}

// Summarizer produces rolling summaries on the same provider (raw,
// non-streaming, tool-less, token-capped). content(i) returns the content of
// evicted message i without duplicating it into the summarizer input twice.
type Summarizer interface {
	Summarize(ctx stdctx.Context, prev string, evicted []provider.Message, content func(int) (string, error)) (string, error)
}

// rawSummarizer calls the endpoint once per compaction. Reasoning models may
// burn their token budget thinking; an empty answer is an error, and the
// harness falls back to the naive summary (never blocks the turn).
type rawSummarizer struct{ client *provider.OpenAI }

func NewRawSummarizer(cfg provider.OpenAIConfig) *rawSummarizer {
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 1200 // headroom for reasoning models before the answer
	}
	return &rawSummarizer{client: provider.NewOpenAI(cfg)}
}

const summarizeSystemPrompt = `You maintain continuity for a coding agent. You receive the previous rolling summary (may be empty) and the next span of the conversation, oldest message first. Rewrite ONE dense summary of at most 250 words that carries forward: the user's goals and constraints, decisions made, files created or changed (with paths), important command results, and anything explicitly pending. Facts only — no narration, no markdown headers, no commentary. Output the summary text only.`

func (r *rawSummarizer) Summarize(ctx stdctx.Context, prev string, evicted []provider.Message, content func(int) (string, error)) (string, error) {
	var b strings.Builder
	if prev != "" {
		b.WriteString("PREVIOUS SUMMARY:\n" + prev + "\n\n")
	}
	b.WriteString("CONVERSATION SPAN (oldest first):\n")
	for i, m := range evicted {
		text, err := content(i)
		if err != nil {
			return "", err
		}
		text = hcontext.TruncateForSummary(text, 700)
		switch m.Role {
		case provider.RoleUser:
			if m.Meta != nil && m.Meta.Summary {
				fmt.Fprintf(&b, "[auto-summary] %s\n", text)
			} else {
				fmt.Fprintf(&b, "[user] %s\n", text)
			}
		case provider.RoleAssistant:
			if text != "" {
				fmt.Fprintf(&b, "[assistant] %s\n", text)
			}
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "[assistant called %s with %s]\n", tc.Name, hcontext.TruncateForSummary(string(tc.Args), 200))
			}
		case provider.RoleTool:
			fmt.Fprintf(&b, "[result of %s] %s\n", m.ToolName, text)
		}
	}
	return r.client.CompleteRaw(ctx, summarizeSystemPrompt, b.String())
}

// SetContextWindow enables auto-compaction for the given model window
// (tokens). reserveOutput is kept for the model's reply.
// ContextWindow reports the configured window (0 = auto-discovered value
// stored in windowTokens after Run; see discoverContextWindow callers).
func (e *Engine) ContextWindow() int { return e.windowTokens }

func (e *Engine) SetContextWindow(windowTokens, reserveOutput int) {
	if windowTokens <= 0 {
		return
	}
	if reserveOutput <= 0 {
		reserveOutput = 4096
	}
	e.windowTokens = windowTokens
	e.reserveOutput = reserveOutput
}

// SetSummarizer installs the model-driven summarizer; nil keeps the naive
// fallback only.
func (e *Engine) SetSummarizer(s Summarizer) { e.summarizer = s }

// calibration returns the shared calibrator, lazily initializing it so
// entry points other than Run (tests, pre-compaction) are nil-safe.
func (e *Engine) calibration() *calibrator {
	if e.cal == nil {
		e.cal = &calibrator{}
	}
	return e.cal
}

// compactHistory returns the message list for the next model call, compacting
// when the calibrated estimate exceeds the window budget. New summary
// messages are appended to the session transcript as first-class records.
// The budget accounts for fixed wire overhead — system prompt and tool
// definitions — which otherwise makes the estimate silently optimistic.
func (e *Engine) compactHistory(ctx stdctx.Context, l Listener, sess *session.Session, system string, toolDefs []provider.ToolDef) ([]provider.Message, error) {
	if e.windowTokens <= 0 {
		return sess.Messages, nil
	}
	budget := e.windowTokens - e.reserveOutput - 64
	if budget <= 0 {
		budget = e.windowTokens / 2
	}
	ratio := e.calibration().ratio()
	fixed := hcontext.MessageTokens(provider.Message{Role: provider.RoleSystem, Content: system})
	for _, d := range toolDefs {
		fixed += hcontext.MessageTokens(provider.Message{Role: provider.RoleUser, Content: d.Name + " " + d.Description + " " + string(d.Parameters)})
	}
	total := e.calibration().estimate(ratio, hcontext.MessagesTokens(sess.Messages)+fixed)
	if total <= budget {
		// under budget: still arm pre-compaction if we're approaching it
		e.maybePreCompact(ctx, l, sess, budget)
		return sess.Messages, nil
	}

	// over budget: use the pre-computed summary if one is fresh (v1.1 arc 2)
	if cached, ok := e.takeCached(sess); ok {
		kept, cerr := hcontext.CompactWithSummary(ctx, sess.Messages, budget, e.messageEstimator, cached)
		if cerr == nil && len(kept) < len(sess.Messages) {
			evicted := len(sess.Messages) - len(kept)
			if l != nil {
				l.Compacted(evicted, len(kept))
			}
			return kept, nil
		}
	}

	materializer := func(i int) (string, error) {
		if i < 0 || i >= len(sess.Messages) {
			return "", fmt.Errorf("message index %d out of range (%d messages)", i, len(sess.Messages))
		}
		return sess.Messages[i].Content, nil
	}
	var summarize hcontext.Summarizer
	if e.summarizer != nil {
		summarize = func(sctx stdctx.Context, prev string, evicted []provider.Message) (string, error) {
			return e.summarizer.Summarize(sctx, prev, evicted, materializer)
		}
	}

	kept, err := hcontext.Compact(ctx, sess.Messages, budget, e.messageEstimator, summarize)
	if err != nil {
		return sess.Messages, nil // canceled: proceed un-compacted, never half-compacted
	}
	if len(kept) == len(sess.Messages) {
		return sess.Messages, nil // nothing safely evictable
	}

	// record the summary in the transcript exactly once, when newly created
	evictedCount := len(sess.Messages) - len(kept)
	newSummary := evictedCount > 0 && len(kept) > 0 &&
		kept[0].Meta != nil && kept[0].Meta.Summary &&
		!carriedOverSummary(sess.Messages[0], kept[0])
	if newSummary {
		if err := sess.Append(kept[0]); err != nil {
			return nil, fmt.Errorf("session write failed: %v", err)
		}
	}
	if l != nil {
		l.Compacted(evictedCount, len(kept))
	}
	return kept, nil
}

func carriedOverSummary(old, new provider.Message) bool {
	return old.Meta != nil && new.Meta != nil &&
		old.Meta.Summary && new.Meta.Summary && old.Meta.At.Equal(new.Meta.At)
}

func (e *Engine) messageEstimator(m provider.Message) int {
	return e.calibration().estimate(e.calibration().ratio(), hcontext.MessageTokens(m))
}
