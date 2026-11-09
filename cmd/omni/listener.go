package main

// Stream rendering for a terminal: content as-is, reasoning dimmed (opt-in),
// tools as compact event lines with duration and output size.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"omni-harness/internal/provider"
)

const (
	ansiDim   = "\x1b[2m"
	ansiReset = "\x1b[0m"
)

type cliListener struct {
	w       *os.File
	verbose bool
	// per-turn state: show one dim thinking marker when reasoning is hidden
	thinkingShown bool
}

func (l *cliListener) Delta(text string) { fmt.Fprint(l.w, text) }

func (l *cliListener) Reasoning(text string) {
	if l.verbose {
		fmt.Fprint(l.w, ansiDim+text+ansiReset)
		return
	}
	if !l.thinkingShown {
		l.thinkingShown = true
		fmt.Fprint(l.w, ansiDim+"…thinking"+ansiReset)
	}
}

func (l *cliListener) ToolStart(call provider.ToolCall) {
	fmt.Fprintf(l.w, "\n▸ %s %s\n", call.Name, previewArgs(call.Args))
}

func (l *cliListener) ToolResult(_ provider.ToolCall, result string, durMS int64) {
	fmt.Fprintf(l.w, "  ✓ %s, %s\n", formatDuration(durMS), formatBytes(len(result)))
	if l.verbose {
		preview := strings.ReplaceAll(result, "\n", "\n    ")
		if len(preview) > 600 {
			preview = preview[:600] + " …"
		}
		fmt.Fprintf(l.w, "    %s\n", preview)
	}
}

func (l *cliListener) Compacted(evicted, kept int) {
	fmt.Fprintf(l.w, "\n▸ context compacted: %d messages folded into a rolling summary, %d kept\n", evicted, kept)
}

// ApprovalRequested is a no-op in the CLI: the approver renders the
// decision prompt itself.
func (l *cliListener) ApprovalRequested(tool, args string) {}

func previewArgs(raw json.RawMessage) string {
	s := strings.Join(strings.Fields(string(raw)), " ")
	if len(s) > 140 {
		s = s[:140] + "…"
	}
	return s
}

func formatDuration(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}

func formatBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 10<<10:
		return fmt.Sprintf("%.0fKB", float64(n)/(1<<10))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}
