package tools

// Skills (ROADMAP v0.6): markdown instruction packs loaded on demand. The
// system prompt carries only the catalog (name + description — cheap);
// the full text enters context solely when the model calls load_skill.
// Discovery: workspace `skills/` first, then `~/.omni-harness/skills/`
// (workspace shadows user-level on name conflicts).

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"omni-harness/internal/provider"
)

// SkillStore discovers and loads skill markdown files.
type SkillStore struct {
	Dirs []string // in precedence order
}

// SkillInfo is one catalog entry.
type SkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
}

var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// NewSkillStore keeps only the dirs that exist.
func NewSkillStore(dirs ...string) *SkillStore {
	var kept []string
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			kept = append(kept, d)
		}
	}
	return &SkillStore{Dirs: kept}
}

// List returns the catalog: every *.md skill, workspace shadowing user-level.
func (s *SkillStore) List() []SkillInfo {
	seen := map[string]bool{}
	var out []SkillInfo
	for _, dir := range s.Dirs {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.md"))
		for _, path := range matches {
			name := strings.TrimSuffix(filepath.Base(path), ".md")
			if !skillNameRe.MatchString(name) || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, SkillInfo{Name: name, Description: skillDescription(path, name), Path: path})
		}
	}
	return out
}

// CatalogLines renders the system-prompt catalog: "name — description".
func (s *SkillStore) CatalogLines() []string {
	var out []string
	for _, in := range s.List() {
		out = append(out, in.Name+" — "+in.Description)
	}
	return out
}

// Load returns the full markdown of a skill. Unknown names return guidance
// listing what is available — the model can recover within the turn.
func (s *SkillStore) Load(name string) (string, error) {
	if !skillNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid skill name %q — use lowercase letters, digits and dashes", name)
	}
	for _, dir := range s.Dirs {
		data, err := os.ReadFile(filepath.Join(dir, name+".md"))
		if err == nil {
			return string(data), nil
		}
	}
	var avail []string
	for _, in := range s.List() {
		avail = append(avail, in.Name)
	}
	if len(avail) == 0 {
		return "", fmt.Errorf("no skills are installed — add markdown files to skills/ or ~/.omni-harness/skills/")
	}
	return "", fmt.Errorf("unknown skill %q. Available skills: %v", name, avail)
}

// skillDescription: front-matter `description:` wins; else the first
// content line (heading or prose); else the name.
func skillDescription(path, name string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return name
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if desc := frontMatterDescription(lines); desc != "" {
		return desc
	}
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" || t == "---" {
			continue
		}
		return strings.TrimPrefix(t, "# ")
	}
	return name
}

// frontMatterDescription reads `description:` from a leading `---` block.
func frontMatterDescription(lines []string) string {
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for _, ln := range lines[1:] {
		t := strings.TrimSpace(ln)
		if t == "---" {
			break // front matter closed without a description
		}
		if strings.HasPrefix(strings.ToLower(t), "description:") {
			return strings.TrimSpace(t[len("description:"):])
		}
	}
	return ""
}

// LoadSkill is the read-only tool exposing skills to the model.
type LoadSkill struct{ store *SkillStore }

func NewLoadSkill(store *SkillStore) LoadSkill { return LoadSkill{store: store} }

func (LoadSkill) PermLevel() Permission { return PermReadOnly }

type loadSkillArgs struct {
	Name string `json:"name"`
}

func (LoadSkill) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "load_skill",
		Description: "Load a skill: the full instructions for a named capability listed in your system prompt. " +
			"Load a skill before performing a task it covers, then follow its instructions.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "Skill name from the catalog in your system prompt"}
  },
  "required": ["name"]
}`),
	}
}

func (t LoadSkill) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a loadSkillArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Name == "" {
		return "", fmt.Errorf(`load_skill requires "name" — pick one from the catalog in your system prompt`)
	}
	return t.store.Load(a.Name)
}
