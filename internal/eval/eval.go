// Package eval runs scenario-based evaluations (ROADMAP v0.7): a task, a
// deterministic setup, and scripted checks — runnable against any provider
// (fake for mechanics tests, real endpoints for model evals). The same
// scenario JSON is the "replay" unit: run it under a new adapter or model
// and compare results.
package eval

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"omni-harness/internal/engine"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

// FileSpec seeds a file in the eval workspace before the run.
type FileSpec struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Check asserts one postcondition. Types:
//
//	file_exists      — Path exists in the workspace
//	file_contains    — Path contains Value
//	session_contains — the transcript contains Value (what the model saw/said)
//	tool_used        — the model called Tool at least once
//	steps_within     — assistant messages ≤ MaxSteps (efficiency bound)
type Check struct {
	Type     string `json:"type"`
	Path     string `json:"path,omitempty"`
	Value    string `json:"value,omitempty"`
	Tool     string `json:"tool,omitempty"`
	MaxSteps int    `json:"maxSteps,omitempty"`
}

// Scenario is one eval case (JSON on disk).
type Scenario struct {
	Name         string     `json:"name"`
	Description  string     `json:"description,omitempty"`
	Task         string     `json:"task"`
	Setup        []FileSpec `json:"setup,omitempty"`
	DenyPatterns []string   `json:"denyPatterns,omitempty"`
	MaxSteps     int        `json:"maxSteps,omitempty"`
	Checks       []Check    `json:"checks"`
}

// Opts configures a run: the provider under test and safety policy.
type Opts struct {
	Provider provider.Provider
	MaxSteps int
	// WorkRoot is the directory under which scenario workspaces are created
	// ("" = os.TempDir). Restricted environments can point it at a writable
	// location.
	WorkRoot string
	// KeepWorkDir leaves the workspace on disk for debugging and reports
	// its path in the Result (default: removed after the run).
	KeepWorkDir bool
}

// CheckResult is one check's outcome.
type CheckResult struct {
	Check  Check  `json:"check"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// Result summarizes one scenario run.
type Result struct {
	Name       string        `json:"name"`
	Pass       bool          `json:"pass"`
	DurationMS int64         `json:"durationMs"`
	Steps      int           `json:"steps"`
	TokensIn   int           `json:"tokensIn"`
	TokensOut  int           `json:"tokensOut"`
	WorkDir    string        `json:"workDir,omitempty"`
	Checks     []CheckResult `json:"checks"`
	Error      string        `json:"error,omitempty"`
}

// Load reads every *.json scenario in dir.
func Load(dir string) ([]Scenario, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no scenarios (*.json) found in %s", dir)
	}
	var out []Scenario
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var sc Scenario
		if err := json.Unmarshal(data, &sc); err != nil {
			return nil, fmt.Errorf("%s: %v", filepath.Base(path), err)
		}
		if sc.Name == "" || sc.Task == "" || len(sc.Checks) == 0 {
			return nil, fmt.Errorf("%s: name, task and checks are required", filepath.Base(path))
		}
		out = append(out, sc)
	}
	return out, nil
}

// Run executes one scenario end to end and scores its checks.
func Run(ctx stdctx.Context, sc Scenario, opts Opts) Result {
	res := Result{Name: sc.Name}
	start := time.Now()

	workDir, err := mkWorkspace(opts.WorkRoot)
	if err != nil {
		res.Error = fmt.Sprintf("workspace: %v", err)
		return res
	}
	defer func() {
		if !opts.KeepWorkDir {
			os.RemoveAll(workDir)
		}
	}()
	res.WorkDir = workDir

	for _, f := range sc.Setup {
		abs := filepath.Join(workDir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			res.Error = fmt.Sprintf("setup: %v", err)
			return res
		}
		if err := os.WriteFile(abs, []byte(f.Content), 0o644); err != nil {
			res.Error = fmt.Sprintf("setup: %v", err)
			return res
		}
	}

	dl, err := tools.NewDenyList(sc.DenyPatterns)
	if err != nil {
		res.Error = fmt.Sprintf("deny patterns: %v", err)
		return res
	}
	reg := tools.NewRegistry(tools.NewEnv(workDir, 16<<10))
	reg.Env().SetDenyList(dl)
	if err := reg.RegisterBuiltins(); err != nil {
		res.Error = err.Error()
		return res
	}
	// evals that exercise skills seed them via Setup (workspace skills/)
	eng := &engine.Engine{
		Provider: opts.Provider,
		Tools:    reg,
		Cfg:      engine.Config{MaxSteps: orDefault(sc.MaxSteps, orDefault(opts.MaxSteps, 25)), MaxToolOutputBytes: 16 << 10},
	}
	eng.SetAutoApprove() // evals run headless; deny-list still gates
	if skillStore := tools.NewSkillStore(filepath.Join(workDir, "skills")); len(skillStore.List()) > 0 {
		eng.SetSkillStore(skillStore)
		if err := reg.Register(tools.NewLoadSkill(skillStore)); err != nil {
			res.Error = err.Error()
			return res
		}
	}

	sess := session.NewMemory()
	runErr := eng.Run(ctx, sess, sc.Task)
	res.DurationMS = time.Since(start).Milliseconds()
	res.Steps = countRole(sess, "assistant")
	for _, m := range sess.Messages {
		if m.Meta != nil {
			res.TokensIn += m.Meta.InputTokens
			res.TokensOut += m.Meta.OutputTokens
		}
	}
	if runErr != nil && runErr != engine.ErrMaxSteps {
		res.Error = runErr.Error() // hard failures fail every check
	}

	for _, c := range sc.Checks {
		res.Checks = append(res.Checks, runCheck(c, workDir, sess, res.Error != ""))
	}
	res.Pass = res.Error == "" && allPassed(res.Checks)
	return res
}

func runCheck(c Check, workDir string, sess *session.Session, hardFail bool) CheckResult {
	cr := CheckResult{Check: c}
	describe := func(ok bool, detail string) CheckResult {
		cr.Pass = ok
		cr.Detail = detail
		return cr
	}
	switch c.Type {
	case "file_exists":
		_, err := os.Stat(filepath.Join(workDir, filepath.FromSlash(c.Path)))
		return describe(err == nil, map[bool]string{true: "exists", false: "missing: " + c.Path}[err == nil])
	case "file_contains":
		data, err := os.ReadFile(filepath.Join(workDir, filepath.FromSlash(c.Path)))
		if err != nil {
			return describe(false, "unreadable: "+err.Error())
		}
		return describe(strings.Contains(string(data), c.Value), fmt.Sprintf("contains %q: %v", c.Value, strings.Contains(string(data), c.Value)))
	case "session_contains":
		for _, m := range sess.Messages {
			if strings.Contains(m.Content, c.Value) {
				return describe(true, "found in transcript")
			}
		}
		return describe(false, fmt.Sprintf("%q not in transcript", c.Value))
	case "tool_used":
		for _, m := range sess.Messages {
			if m.Role == "tool" && m.ToolName == c.Tool {
				return describe(true, c.Tool+" was called")
			}
		}
		return describe(false, c.Tool+" was never called")
	case "steps_within":
		steps := countRole(sess, "assistant")
		return describe(steps <= c.MaxSteps, fmt.Sprintf("%d steps (limit %d)", steps, c.MaxSteps))
	default:
		return describe(false, "unknown check type: "+c.Type)
	}
}

func countRole(sess *session.Session, role string) int {
	n := 0
	for _, m := range sess.Messages {
		if string(m.Role) == role {
			n++
		}
	}
	return n
}

func allPassed(checks []CheckResult) bool {
	for _, c := range checks {
		if !c.Pass {
			return false
		}
	}
	return len(checks) > 0
}

func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// mkWorkspace creates the scenario workspace, falling back from the
// configured/temp root to ./.omni/tmp when the system temp is not writable
// (restricted sandboxes).
func mkWorkspace(root string) (string, error) {
	if root != "" {
		return os.MkdirTemp(root, "omni-eval-*")
	}
	dir, err := os.MkdirTemp("", "omni-eval-*")
	if err == nil {
		return dir, nil
	}
	return os.MkdirTemp(filepath.Join(".omni", "tmp"), "omni-eval-*")
}
