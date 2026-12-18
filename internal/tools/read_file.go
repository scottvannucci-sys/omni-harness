package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"omni-harness/internal/provider"
)

// ReadFile returns numbered file lines, windowed by offset/limit. Line
// numbers give the model stable coordinates for later edits.
// Reads are not workspace-confined (v0.4): seeing context outside the
// workspace is safe; writes are what confinement protects.
type ReadFile struct{ env *Env }

func NewReadFile(env *Env) ReadFile { return ReadFile{env: env} }

func (ReadFile) PermLevel() Permission { return PermReadOnly }

type readFileArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"` // 1-based first line
	Limit  int    `json:"limit"`  // max lines returned
}

func (ReadFile) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "read_file",
		Description: "Read a text file with line numbers. Use offset/limit to window large files " +
			"(default: first 400 lines). Read a file before writing or editing it.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path":   {"type": "string", "description": "File path; relative paths resolve against the working directory"},
    "offset": {"type": "integer", "description": "1-based first line to read"},
    "limit":  {"type": "integer", "description": "Maximum number of lines to read"}
  },
  "required": ["path"]
}`),
	}
}

func (t ReadFile) Exec(ctx context.Context, raw json.RawMessage) (string, error) {
	var a readFileArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Path == "" {
		return "", fmt.Errorf(`read_file requires "path" — pass the file path to read`)
	}
	path := a.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(t.env.WorkDir, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("read_file: could not resolve %q: %v", a.Path, err)
	}

	data, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("read_file: file not found: %s — check the exact path (spelling, extension); use run_command with dir/ls to list the directory", a.Path)
		}
		return "", fmt.Errorf("read_file: %v", err)
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	first, last := 1, len(lines)
	if a.Offset > 1 {
		first = a.Offset
	}
	if a.Limit > 0 && first-1+a.Limit < last {
		last = first - 1 + a.Limit
	}
	if first > len(lines) {
		return fmt.Sprintf("read_file: %s has %d lines; offset %d is past the end", a.Path, len(lines), first), nil
	}
	// Only a read that covers the entire file unlocks later whole-file edits.
	// A partial window is useful context, not proof the model saw the rest.
	if first == 1 && last >= len(lines) {
		t.env.MarkRead(abs)
	}

	var b strings.Builder
	for i := first; i <= last; i++ {
		fmt.Fprintf(&b, "%6d→%s\n", i, lines[i-1])
	}
	out := strings.TrimRight(b.String(), "\n")
	if last < len(lines) {
		out += fmt.Sprintf("\n[%d more lines — re-run with offset=%d to continue]", len(lines)-last, last+1)
	}
	return out, nil
}
