package tools

// Diff previews (v1.1): when the model is about to modify a file, surfaces
// show WHAT will change — a compact unified diff computed in memory before
// the tool runs. With safety.review_edits enabled, the same diff rides in
// the approval request so the human reviews changes, not arg summaries.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

const diffMaxLines = 40

// UnifiedDiff renders a compact unified-style diff (trimmed common
// prefix/suffix, then -old/+new blocks with a little context). Long diffs
// are capped with a marker; the result is guidance-grade, not patch-grade.
func UnifiedDiff(oldContent, newContent string) string {
	if oldContent == newContent {
		return "(no changes)"
	}
	oldLines := splitLines(oldContent)
	newLines := splitLines(newContent)

	// trim common prefix
	p := 0
	for p < len(oldLines) && p < len(newLines) && oldLines[p] == newLines[p] {
		p++
	}
	// trim common suffix
	s := 0
	for s < len(oldLines)-p && s < len(newLines)-p &&
		oldLines[len(oldLines)-1-s] == newLines[len(newLines)-1-s] {
		s++
	}
	removed := oldLines[p : len(oldLines)-s]
	added := newLines[p : len(newLines)-s]

	var b strings.Builder
	ctx := 3
	if p < ctx {
		ctx = p
	}
	for _, l := range oldLines[p-ctx : p] {
		fmt.Fprintf(&b, "  %s\n", l)
	}
	for _, l := range removed {
		fmt.Fprintf(&b, "- %s\n", l)
	}
	for _, l := range added {
		fmt.Fprintf(&b, "+ %s\n", l)
	}
	for _, l := range newLines[len(newLines)-s : len(newLines)-s+min(s, ctx)] {
		fmt.Fprintf(&b, "  %s\n", l)
	}

	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if len(lines) > diffMaxLines {
		lines = append(lines[:diffMaxLines], fmt.Sprintf("… [%d more diff lines — read the file for the full picture]", len(lines)-diffMaxLines))
	}
	return strings.Join(lines, "\n")
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" {
		return []string{}
	}
	lines := strings.Split(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1] // trailing newline is not an extra line
	}
	return lines
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// PreviewFor computes (path, diff) for a file-modifying tool call without
// executing it. ok=false for tools it does not understand.
func PreviewFor(name string, args json.RawMessage, env *Env) (path, diff string, ok bool) {
	switch name {
	case "write_file":
		var a struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if json.Unmarshal(args, &a) != nil || a.Path == "" {
			return "", "", false
		}
		abs, err := env.Constrain(a.Path)
		if err != nil {
			return a.Path, "(outside the workspace — will be refused)", true
		}
		old := readIfExists(abs)
		return a.Path, UnifiedDiff(old, a.Content), true
	case "edit_file":
		var a struct {
			Path      string `json:"path"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if json.Unmarshal(args, &a) != nil || a.Path == "" || a.OldString == "" {
			return "", "", false
		}
		abs, err := env.Constrain(a.Path)
		if err != nil {
			return a.Path, "(outside the workspace — will be refused)", true
		}
		old := readIfExists(abs)
		newContent := strings.ReplaceAll(old, a.OldString, a.NewString)
		return a.Path, UnifiedDiff(old, newContent), true
	default:
		return "", "", false
	}
}

func readIfExists(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "" // new file: diff vs empty
	}
	return string(data)
}
