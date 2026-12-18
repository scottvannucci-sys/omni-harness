package tools

// EditFile (v1.1): literal search/replace editing — the token-cheap
// alternative to rewriting whole files. Semantics mirror the harnesses this
// idea is named after: old_string must match exactly and (by default)
// exactly once; the file must have been read this session; the path must
// stay inside the workspace. Every refusal is guidance.

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"omni-harness/internal/provider"
)

// EditFile replaces literal text in an existing file.
type EditFile struct{ env *Env }

func NewEditFile(env *Env) EditFile { return EditFile{env: env} }

func (EditFile) PermLevel() Permission { return PermWorkspaceWrite }

type editFileArgs struct {
	Path       string `json:"path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}

func (EditFile) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "edit_file",
		Description: "Edit an existing file by literal text replacement — much cheaper than rewriting the whole file. " +
			"old_string must match the file content exactly (copy it from read_file output, including whitespace) " +
			"and, unless replace_all is true, must appear exactly once — include surrounding lines to make it unique. " +
			"Read the file first; editing an unread file is refused.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "path":       {"type": "string", "description": "File path; relative paths resolve against the working directory"},
    "old_string": {"type": "string", "description": "Exact text to replace (must match byte-for-byte)"},
    "new_string": {"type": "string", "description": "Replacement text ('' deletes the match)"},
    "replace_all": {"type": "boolean", "description": "Replace every occurrence instead of requiring exactly one (default false)"}
  },
  "required": ["path", "old_string", "new_string"]
}`),
	}
}

func (t EditFile) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a editFileArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Path == "" {
		return "", fmt.Errorf(`edit_file requires "path"`)
	}
	if a.OldString == "" {
		return "", fmt.Errorf(`edit_file requires "old_string" (the exact text to replace) — copy it from read_file output`)
	}
	abs, err := t.env.Constrain(a.Path)
	if err != nil {
		return "", fmt.Errorf("edit_file: %v", err)
	}
	if !t.env.WasRead(abs) {
		return "", fmt.Errorf("edit_file: %s has not been read this session — call read_file on it first, then edit (this protects content you have not seen)", a.Path)
	}

	data, err := os.ReadFile(abs)
	if err != nil {
		return "", fmt.Errorf("edit_file: %v", err)
	}
	content := string(data)
	// read_file displays LF-normalized lines even for Windows CRLF files, so
	// the model copies LF snippets. Match in the same normalized space and
	// restore the file's original CRLF style on write.
	crlf := strings.Contains(content, "\r\n")
	normalized := content
	if crlf {
		normalized = strings.ReplaceAll(content, "\r\n", "\n")
	}
	oldString := strings.ReplaceAll(a.OldString, "\r\n", "\n")
	newString := strings.ReplaceAll(a.NewString, "\r\n", "\n")
	count := strings.Count(normalized, oldString)
	switch {
	case count == 0:
		return "", fmt.Errorf("edit_file: old_string not found in %s — re-read the file; the content may have changed or the match must be byte-for-byte (check whitespace and line endings)", a.Path)
	case count > 1 && !a.ReplaceAll:
		return "", fmt.Errorf("edit_file: old_string appears %d times in %s — include more surrounding lines to make it unique, or pass replace_all:true to change all %d occurrences", count, a.Path, count)
	}

	newContent := strings.ReplaceAll(normalized, oldString, newString)
	if crlf {
		newContent = strings.ReplaceAll(newContent, "\n", "\r\n")
	}
	if err := os.WriteFile(abs, []byte(newContent), 0o644); err != nil {
		return "", fmt.Errorf("edit_file: %v", err)
	}
	n := count
	if a.ReplaceAll {
		n = count
	} else {
		n = 1
	}
	return fmt.Sprintf("edited %s: %d replacement(s), file now %d bytes", a.Path, n, len(newContent)), nil
}
