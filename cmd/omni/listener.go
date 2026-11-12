package main

// Stream rendering for a terminal: content as-is, reasoning dimmed (opt-in),
// tools as compact event lines with duration and output size.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"omni-harness/internal/engine"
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
	lastUsage     engine.UsageInfo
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

// Preview prints what a file-modifying tool is about to change (dim block).
func (l *cliListener) Preview(path, diff string) {
	fmt.Fprintf(l.w, "\n%s▸ diff %s\n", ansiDim, path)
	for _, ln := range strings.Split(diff, "\n") {
		fmt.Fprint(l.w, ansiDim+"  "+ln+ansiReset+"\n")
	}
	fmt.Fprint(l.w, ansiReset)
}

// JobOutput streams background-job output as it lands.
func (l *cliListener) JobOutput(jobID, chunk string) {
	for _, ln := range strings.Split(strings.TrimRight(chunk, "\n"), "\n") {
		fmt.Fprintf(l.w, "%s[%s] %s%s\n", ansiDim, jobID, ln, ansiReset)
	}
}

// PreCompacted notes that a background summary is ready for the next eviction.
func (l *cliListener) PreCompacted(n int) {
	fmt.Fprintf(l.w, "%s▸ pre-compaction ready: %d messages summarized in the background%s\n", ansiDim, n, ansiReset)
}

// Usage prints a dim telemetry line per step in verbose mode; the final
// summaries read eng.LastUsage() regardless.
func (l *cliListener) Usage(info engine.UsageInfo) {
	l.lastUsage = info
	if l.verbose && info.OutTokens > 0 {
		fmt.Fprintf(l.w, "\n%s▸ %s tok/s · ctx %s%s · %s out%s\n",
			ansiDim,
			formatRate(info.TokPerSec),
			formatTokens(info.ContextTokens),
			windowSuffix(info.WindowTokens),
			formatTokens(info.OutTokens),
			ansiReset)
	}
}

// LastUsage exposes the most recent step's telemetry to the commands.
func (l *cliListener) LastUsage() engine.UsageInfo { return l.lastUsage }

func formatRate(tps float64) string {
	if tps <= 0 {
		return "?"
	}
	return fmt.Sprintf("%.1f", tps)
}

func formatTokens(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func windowSuffix(window int) string {
	if window <= 0 {
		return ""
	}
	return "/" + formatTokens(window)
}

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
