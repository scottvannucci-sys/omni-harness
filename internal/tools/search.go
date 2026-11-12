package tools

// Grep and Glob (v1.1): read-only search tools so the model can find things
// without burning an approved command. Both cap output with guidance and
// skip generated directories.

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"omni-harness/internal/provider"
)

// junkDirs are skipped by both search tools: VCS, harness state, toolchains,
// build output, dependencies.
var junkDirs = map[string]bool{
	".git": true, ".omni": true, ".toolchain": true, "target": true,
	"node_modules": true, "dist": true, "bin": true,
}

func isJunkDir(name string) bool { return junkDirs[name] || strings.HasPrefix(name, ".") }

// ---- grep ----

type Grep struct{ env *Env }

func NewGrep(env *Env) Grep { return Grep{env: env} }

func (Grep) PermLevel() Permission { return PermReadOnly }

type grepArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
	Include string `json:"include"` // glob filter, e.g. "*.go"
}

func (Grep) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "grep",
		Description: "Search file contents with a regular expression and get file:line matches with the matching line. " +
			"Use include (a glob like *.go) to filter which files are searched. Case-sensitive.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {"type": "string", "description": "Regular expression to search for"},
    "path":    {"type": "string", "description": "File or directory to search (default: the whole workspace)"},
    "include": {"type": "string", "description": "Only search files matching this glob, e.g. *.go or *.{js,ts}"}
  },
  "required": ["pattern"]
}`),
	}
}

const grepMaxMatches = 200

func (t Grep) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a grepArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Pattern == "" {
		return "", fmt.Errorf(`grep requires "pattern" — a regular expression`)
	}
	re, err := regexp.Compile(a.Pattern)
	if err != nil {
		return "", fmt.Errorf("grep: invalid pattern %q: %v — simplify the regular expression", a.Pattern, err)
	}

	root := t.env.WorkDir
	if a.Path != "" {
		abs, cerr := t.env.Constrain(a.Path)
		if cerr != nil {
			return "", fmt.Errorf("grep: %v", cerr)
		}
		root = abs
	}
	var includeRe *regexp.Regexp
	if a.Include != "" {
		if includeRe, err = globToRegexp(a.Include); err != nil {
			return "", fmt.Errorf("grep: invalid include %q: %v", a.Include, err)
		}
	}

	var b strings.Builder
	matches := 0
	serr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped, not fatal
		}
		if d.IsDir() {
			if path != root && isJunkDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if includeRe != nil && !includeRe.MatchString(d.Name()) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			return nil
		}
		if isBinary(data) {
			return nil
		}
		rel := relToWorkspace(t.env.WorkDir, path)
		for i, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			if re.MatchString(line) {
				matches++
				fmt.Fprintf(&b, "%s:%d:%s\n", rel, i+1, strings.TrimSpace(line))
				if matches >= grepMaxMatches {
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	if serr != nil {
		return "", fmt.Errorf("grep: %v", serr)
	}
	if matches == 0 {
		return "", fmt.Errorf("grep: no matches for %q — check spelling, try a broader pattern, or drop the include filter", a.Pattern)
	}
	out := strings.TrimRight(b.String(), "\n")
	if matches >= grepMaxMatches {
		out += fmt.Sprintf("\n[%d matches shown — refine the pattern or add an include filter]", grepMaxMatches)
	}
	return out, nil
}

func relToWorkspace(workDir, path string) string {
	if rel, err := filepath.Rel(workDir, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}

func isBinary(data []byte) bool {
	n := len(data)
	if n > 512 {
		n = 512
	}
	for _, c := range data[:n] {
		if c == 0 {
			return true
		}
	}
	return false
}

// ---- glob ----

type Glob struct{ env *Env }

func NewGlob(env *Env) Glob { return Glob{env: env} }

func (Glob) PermLevel() Permission { return PermReadOnly }

type globArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
}

func (Glob) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "glob",
		Description: "Find files by path pattern. Use ** for any depth (e.g. **/*.go) and * within one segment. " +
			"Results are sorted by modification time, newest first. Prefer this over run_command dir listings.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {"type": "string", "description": "Path pattern, e.g. **/*.go, docs/*.md, cmd/**/*.go"},
    "path":    {"type": "string", "description": "Base directory (default: the workspace root)"}
  },
  "required": ["pattern"]
}`),
	}
}

const globMaxResults = 200

// globToRegexp translates a glob with ** support into a regexp on
// slash-separated relative paths.
func globToRegexp(glob string) (*regexp.Regexp, error) {
	glob = filepath.ToSlash(glob)
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case c == '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				b.WriteString(".*")
				i++
				if i+1 < len(glob) && glob[i+1] == '/' {
					i++ // "**/" also matches zero directories
				}
			} else {
				b.WriteString("[^/]*")
			}
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func (t Glob) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a globArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Pattern == "" {
		return "", fmt.Errorf(`glob requires "pattern" — e.g. **/*.go`)
	}
	re, err := globToRegexp(a.Pattern)
	if err != nil {
		return "", fmt.Errorf("glob: %v", err)
	}
	root := t.env.WorkDir
	if a.Path != "" {
		abs, cerr := t.env.Constrain(a.Path)
		if cerr != nil {
			return "", fmt.Errorf("glob: %v", cerr)
		}
		root = abs
	}

	type hit struct {
		rel string
		mod int64
	}
	var hits []hit
	serr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && isJunkDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !re.MatchString(rel) {
			return nil
		}
		mod := int64(0)
		if info, err := d.Info(); err == nil {
			mod = info.ModTime().UnixNano()
		}
		hits = append(hits, hit{rel, mod})
		return nil
	})
	if serr != nil {
		return "", fmt.Errorf("glob: %v", serr)
	}
	if len(hits) == 0 {
		return "", fmt.Errorf("glob: no files match %q — try a broader pattern (e.g. **/<name>.*)", a.Pattern)
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].mod > hits[j].mod }) // newest first

	capped := len(hits) > globMaxResults
	var b strings.Builder
	for i, h := range hits {
		if i >= globMaxResults {
			break
		}
		fmt.Fprintf(&b, "%s\n", h.rel)
	}
	out := strings.TrimRight(b.String(), "\n")
	if capped {
		out += fmt.Sprintf("\n[%d of %d files shown — narrow the pattern]", globMaxResults, len(hits))
	}
	return out, nil
}
