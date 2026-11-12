package session

// TranscriptView (v1.1 Tier-2): human-readable rendering of a saved
// session — roles, tool calls with timing, summaries marked, token totals.
// The JSONL stays the storage format; this is the reading glasses.

import (
	"fmt"
	"strings"
)

// ViewOptions tune one transcript rendering.
type ViewOptions struct {
	Tail int // last N messages (0 = all)
}

// View renders a loaded session for the terminal.
func View(s *Session, opts ViewOptions) string {
	msgs := s.Messages
	if opts.Tail > 0 && len(msgs) > opts.Tail {
		msgs = msgs[len(msgs)-opts.Tail:]
	}
	var b strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case "user":
			if m.Meta != nil && m.Meta.Summary {
				fmt.Fprintf(&b, "┌─ summary (auto-compaction)\n%s\n└─\n", indent(m.Content))
			} else {
				fmt.Fprintf(&b, "┌─ you\n%s\n└─\n", indent(m.Content))
			}
		case "assistant":
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "│ ⚙ %s %s\n", tc.Name, oneLine(string(tc.Args)))
			}
			if strings.TrimSpace(m.Content) != "" {
				fmt.Fprintf(&b, "│ omni\n%s\n", indent(m.Content))
			}
			if m.Meta != nil && m.Meta.Interrupted {
				fmt.Fprintf(&b, "│ ⏹ interrupted\n")
			}
			fmt.Fprint(&b, "│\n")
		case "tool":
			dur := ""
			if m.Meta != nil && m.Meta.DurationMS > 0 {
				dur = fmt.Sprintf(" · %dms", m.Meta.DurationMS)
			}
			mark := "✓"
			if m.Meta != nil && m.Meta.Denied {
				mark = "⛔"
			}
			fmt.Fprintf(&b, "│ %s %s%s\n%s\n", mark, m.ToolName, dur, indent(capForView(m.Content, 800)))
		}
	}
	fmt.Fprintf(&b, "── %d messages · tokens in/out %d/%d\n", len(s.Messages), s.TotalIn, s.TotalOut)
	return b.String()
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "│ " + l
	}
	return strings.Join(lines, "\n")
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

func capForView(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + " …[truncated for view — full text is in the JSONL]"
}
