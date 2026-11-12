// Package context assembles what the model sees each step: the system prompt
// plus the (v0.0: unmodified) history. Compaction lands here in v0.2.
package context

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"omni-harness/internal/provider"
)

// SystemPrompt returns the system prompt. It is prompt material: every
// line teaches behavior, not policy bureaucracy. skillCatalog carries the
// skill names+descriptions (cheap); full skill text loads only on demand.
// instructions is the always-on workspace/user guidance (omni.md etc.).
func SystemPrompt(workDir string, toolNames []string, skillCatalog []string, instructions string) string {
	var b strings.Builder
	b.WriteString("You are omni, a focused coding agent working directly on the user's machine.\n")
	fmt.Fprintf(&b, "Working directory: %s\n", workDir)
	fmt.Fprintf(&b, "Platform: %s. Current time: %s.\n", runtime.GOOS, time.Now().Format(time.RFC1123))
	if instructions != "" {
		b.WriteString("\n# Instructions from the user (always apply)\n\n")
		b.WriteString(instructions)
		b.WriteString("\n")
	}
	b.WriteString(`
Rules of engagement:
- You act through tools. Prefer the fewest tool calls that get the job done well.
- Read before you write: never replace file content you have not seen this session.
- After changing anything, verify the change (read it back or run a check command).
- When a command fails, read the error and adjust; do not repeat the same call.
- Keep answers tight: state what you did, what you found, what is next.
- Relative paths resolve against the working directory above.`)
	if len(toolNames) > 0 {
		fmt.Fprintf(&b, "\nAvailable tools: %s.", strings.Join(toolNames, ", "))
	}
	if len(skillCatalog) > 0 {
		b.WriteString("\n\nSkills (load with load_skill before doing a task it covers):")
		for _, line := range skillCatalog {
			fmt.Fprintf(&b, "\n- %s", line)
		}
	}
	return b.String()
}

// Assemble builds the message list for one model call. v0.0 sends the full
// history unchanged; v0.2 adds token budgeting and middle-eviction here.
func Assemble(system string, history []provider.Message) []provider.Message {
	msgs := make([]provider.Message, 0, len(history)+1)
	msgs = append(msgs, provider.Message{Role: provider.RoleSystem, Content: system})
	return append(msgs, history...)
}
