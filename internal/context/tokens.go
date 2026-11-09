package context

// Token estimation without a tokenizer: heuristics for pre-send budgeting,
// calibrated against provider-reported prompt_tokens by the engine (see
// calibrate in internal/engine). The estimator must be conservative —
// overestimating leads to early compaction, underestimating to overflow.

import (
	"strings"
	"unicode"

	"omni-harness/internal/provider"
)

// TextTokens estimates the token count of one string. ASCII text runs ~4
// characters per token for modern BPE tokenizers; non-ASCII scripts (CJK in
// particular) run ~1.4 characters per token, so each non-ASCII rune counts
// 0.7 tokens. Rough is fine: calibration corrects systematic drift.
func TextTokens(s string) int {
	if s == "" {
		return 0
	}
	ascii, other := 0, 0
	for _, r := range s {
		if r < unicode.MaxASCII {
			ascii++
		} else {
			other++
		}
	}
	tokens := ascii/4 + other*7/10
	if other > 0 && tokens < other {
		tokens = other // never estimate below one token per CJK rune
	}
	if tokens == 0 {
		tokens = 1
	}
	return tokens
}

// MessageTokens estimates one canonical message including wire overhead:
// role framing, tool-call JSON, and id/name fields the model sees.
func MessageTokens(m provider.Message) int {
	t := 4 + TextTokens(m.Content)
	for _, tc := range m.ToolCalls {
		t += 8 + TextTokens(tc.Name) + TextTokens(string(tc.Args))
	}
	if m.ToolCallID != "" {
		t += 3 + TextTokens(m.ToolName)
	}
	if m.Meta != nil {
		// Meta never reaches the wire (adapters strip it) — not counted.
		_ = m.Meta
	}
	return t
}

// MessagesTokens sums a message list.
func MessagesTokens(msgs []provider.Message) int {
	t := 0
	for _, m := range msgs {
		t += MessageTokens(m)
	}
	return t
}

// TruncateForSummary caps a string for inclusion in summarizer input.
func TruncateForSummary(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxChars {
		return s
	}
	return s[:maxChars] + " …"
}
