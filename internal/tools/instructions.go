package tools

// Instructions (v1.1): always-on workspace guidance — omni.md in the
// workspace root plus ~/.omni-harness/instructions.md user-level. Both are
// prepended into the system prompt on every session (the model never has
// to "load" them, unlike skills). Capped so a huge file can't eat context.

import (
	"os"
	"path/filepath"
	"strings"
)

const instructionsMaxChars = 12 << 10

// InstructionPaths returns the candidate instruction files in precedence
// order (workspace first, then user-level).
func InstructionPaths(workDir string) []string {
	paths := []string{filepath.Join(workDir, "omni.md")}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, ".omni-harness", "instructions.md"))
	}
	return paths
}

// LoadInstructions reads every existing instruction file (both are included;
// they compose rather than shadow), trimmed and capped.
func LoadInstructions(workDir string) (string, bool) {
	var b strings.Builder
	for _, path := range InstructionPaths(workDir) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		text := strings.TrimSpace(string(data))
		if text == "" {
			continue
		}
		if len(text) > instructionsMaxChars {
			text = text[:instructionsMaxChars] + "\n… [truncated — keep instructions under 12k characters]"
		}
		b.WriteString(text)
		b.WriteString("\n\n")
	}
	return strings.TrimSpace(b.String()), b.Len() > 0
}
