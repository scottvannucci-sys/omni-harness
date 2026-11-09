package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"omni-harness/internal/provider"
)

// WriteFile creates or replaces a file. Replacing a file that was not read
// this session is refused with guidance, and the target path must stay
// inside the workspace (symlink escapes included) — both refusals are
// guidance, never crashes (ROADMAP v0.4).
type WriteFile struct{ env *Env }

func NewWriteFile(env *Env) WriteFile { return WriteFile{env: env} }

func (WriteFile) PermLevel() Permission { return PermWorkspaceWrite }

type writeFileArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (WriteFile) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "write_file",
		Description: "Create or completely replace a text file. If the file already exists you must " +
			"read_file it first this session, otherwise the write is refused. " +
			"Parent directories are created automatically.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path":    {"type": "string", "description": "File path; relative paths resolve against the working directory"},
    "content": {"type": "string", "description": "Complete new file content (whole file, not a diff)"}
  },
  "required": ["path", "content"]
}`),
	}
}

func (t WriteFile) Exec(ctx context.Context, raw json.RawMessage) (string, error) {
	var a writeFileArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Path == "" {
		return "", fmt.Errorf(`write_file requires "path"`)
	}
	abs, err := t.env.Constrain(a.Path)
	if err != nil {
		return "", fmt.Errorf("write_file: %v", err)
	}

	if _, err := os.Stat(abs); err == nil && !t.env.WasRead(abs) {
		return "", fmt.Errorf("write_file: %s exists and has not been read this session — call read_file on it first, then write_file to replace it (this protects existing content from blind overwrites)", a.Path)
	}

	if dir := filepath.Dir(abs); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("write_file: could not create parent directories: %v", err)
		}
	}
	if err := os.WriteFile(abs, []byte(a.Content), 0o644); err != nil {
		return "", fmt.Errorf("write_file: %v", err)
	}
	return fmt.Sprintf("wrote %s (%d bytes)", a.Path, len(a.Content)), nil
}
