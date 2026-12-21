package tools

// Permission model (ROADMAP v0.4, docs/specs/safety.md):
//   ReadOnly        — always allowed (read_file)
//   WorkspaceWrite  — allowed inside the workspace, hard-denied outside
//                     (write_file; confinement enforced by Constrain)
//   ApprovalRequired — needs a human decision before execution (run_command),
//                     after the deny-list gate (dangerous commands are denied
//                     outright, without asking).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Permission classifies how a tool may run.
type Permission int

const (
	PermReadOnly Permission = iota
	PermWorkspaceWrite
	PermApprovalRequired
)

func (p Permission) String() string {
	switch p {
	case PermReadOnly:
		return "read-only"
	case PermWorkspaceWrite:
		return "workspace-write"
	default:
		return "approval-required"
	}
}

// Permissioned is implemented by tools that declare a level; tools without
// it default to ApprovalRequired (fail-closed).
type Permissioned interface{ PermLevel() Permission }

// PermissionFor returns the declared level, failing closed.
func PermissionFor(t Tool) Permission {
	if p, ok := t.(Permissioned); ok {
		return p.PermLevel()
	}
	return PermApprovalRequired
}

// ReadOnlyHinted is implemented by tools whose backing service declares that
// the operation only reads. MCP servers expose this as annotations.readOnlyHint.
// Relaxed approval mode trusts an explicit true; a missing/false hint stays
// approval-required. This is advisory metadata, not a local permission level.
type ReadOnlyHinted interface {
	ReadOnlyHinted() bool
}

// DeclaresReadOnly reports whether a tool explicitly implements
// ReadOnlyHinted and returns true. Checked only in relaxed mode after the
// deny-list/allow-list gates; strict mode keeps every MCP tool gated.
func DeclaresReadOnly(t Tool) bool {
	if h, ok := t.(ReadOnlyHinted); ok {
		return h.ReadOnlyHinted()
	}
	return false
}

// ---- workspace confinement ----

// resolveExisting resolves symlinks along the deepest existing prefix of
// path. A dangling symlink (or any other resolution failure) is an error:
// failing open here would let a lexical "inside" path create a target
// outside the workspace when os.WriteFile follows the link.
func resolveExisting(path string) (string, error) {
	p := path
	for {
		_, lerr := os.Lstat(p)
		if lerr == nil {
			break
		}
		if !os.IsNotExist(lerr) {
			return "", fmt.Errorf("could not inspect %q: %v", p, lerr)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", fmt.Errorf("no existing ancestor could be resolved for %q", path)
		}
		p = parent
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("could not resolve %q (it may be a dangling symlink or inaccessible): %v", p, err)
	}
	rel, err := filepath.Rel(p, path)
	if err != nil {
		return "", fmt.Errorf("could not resolve %q relative to %q: %v", path, p, err)
	}
	return filepath.Join(real, rel), nil
}

func sameDir(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Constrain resolves p against the workspace and refuses any escape —
// including via symlinks that point outside. Returned errors are guidance.
func (e *Env) Constrain(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("path is required")
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(e.WorkDir, abs)
	}
	abs = filepath.Clean(abs)

	workReal, err := resolveExisting(e.WorkDir)
	if err != nil {
		return "", fmt.Errorf("could not resolve the workspace root: %v", err)
	}
	target, err := resolveExisting(abs)
	if err != nil {
		return "", fmt.Errorf("%q cannot be safely resolved inside the workspace: %v — if this is a symlink, point it at an existing file inside the workspace", p, err)
	}

	rel, err := filepath.Rel(workReal, target)
	if err != nil {
		return "", fmt.Errorf("could not evaluate %q against the workspace: %v — use a path inside the workspace", p, err)
	}
	inside := rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
	// equal paths whose only difference is case/symlink spelling are still inside
	if !inside && !sameDir(workReal, target) {
		return "", fmt.Errorf("%s is outside the workspace (%s) — writes are confined to the workspace; ask the user to move the target or work inside it", p, e.WorkDir)
	}
	return abs, nil
}

// ---- command deny-list ----

// defaultDenyPatterns are the permanently off-limits command shapes: bare
// roots and system-critical destroys. They are always active; config adds
// more (DECISIONS #12). Workspace-local destructive commands are NOT listed
// here — those go through the approval flow, where a human can judge them.
var defaultDenyPatterns = []string{
	`(?i)\brm\s+(-[a-z]*[rf][a-z]*\s+)+/(\s|$)`,            // rm -rf / and variants
	`(?i)\brm\s+-[a-z]*r[a-z]*f?[a-z]*\s+/(?:[a-z]+\s*)*$`, // rm -fr /etc etc. (bare root FS)
	`(?i)remove-item\s+.*-recurse.*(-force).*\bc:\\`,       // PowerShell recurse-force on C:\
	`(?i)remove-item\s+.*\bc:\\(\s|$)`,                     // Remove-Item C:\ root
	`(?i)\bdel\s+/[fsq]*\s*/[fsq]*\s+c:\\`,                 // del /f /s /q C:\
	`(?i)\brd\s+/s\s+/q\s+c:\\`,                            // rd /s /q C:\
	`(?i)\bformat\s+[a-z]:`,                                // format C:
	`(?i)\bmkfs(\.\w+)?\b`,                                 // mkfs.*
	`(?i)\b(shutdown|reboot|poweroff)\b`,                   // host power control
	`(?i)\b:(){ :\|:& };:\b`,                               // fork bomb
	`(?i)\bmount\s+-o\s+remount,rw\s+/\s`,                  // remount root
	`(?i)\bdd\s+.*\bof=/dev/(sd|nvme|hd)`,                  // raw disk writes
	`(?i)\bchmod\s+-r\s+000\s+/`,                           // root lockout
	`(?i)\bmachine\s+/?\bshutdown\b`,                       // stray remote shutdown
}

// DenyList matches commands against configured + default patterns.
type DenyList struct {
	patterns []*regexp.Regexp
}

// NewDenyList compiles the defaults plus any user patterns. User patterns
// are matched case-insensitively (wrapped with (?i)); invalid ones are
// reported as errors so config typos surface at startup, not mid-turn.
func NewDenyList(userPatterns []string) (*DenyList, error) {
	d := &DenyList{}
	for _, p := range defaultDenyPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("invalid built-in deny pattern %q: %v", p, err)
		}
		d.patterns = append(d.patterns, re)
	}
	for _, p := range userPatterns {
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			return nil, fmt.Errorf("invalid command_deny_patterns entry %q: %v", p, err)
		}
		d.patterns = append(d.patterns, re)
	}
	return d, nil
}

// Match returns the first matching pattern, if any.
func (d *DenyList) Match(command string) (string, bool) {
	for _, re := range d.patterns {
		if re.MatchString(command) {
			return re.String(), true
		}
	}
	return "", false
}

// ---- command allow-list (v1.1) ----

// AllowList pre-approves command shapes so daily-use commands (tests, builds,
// listings) run without the approval prompt. It NEVER overrides the
// deny-list — deny is absolute (docs/specs/safety.md). Patterns are compiled
// case-insensitively like the deny-list's user patterns.
type AllowList struct {
	patterns []*regexp.Regexp
}

// NewAllowList compiles user patterns; empty list = approve nothing.
func NewAllowList(userPatterns []string) (*AllowList, error) {
	a := &AllowList{}
	for _, p := range userPatterns {
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			return nil, fmt.Errorf("invalid command_allow_patterns entry %q: %v", p, err)
		}
		a.patterns = append(a.patterns, re)
	}
	return a, nil
}

// Match reports whether the command is pre-approved. User-supplied patterns
// never auto-approve shell chaining/expansion syntax: allowing `go test; …`
// because `go test` matched would silently turn every narrow pattern into
// arbitrary execution.
func (a *AllowList) Match(command string) bool {
	if hasUnsafeShellSyntax(command) {
		return false
	}
	for _, re := range a.patterns {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

// builtinReadOnlyPatterns are the curated shapes the harness pre-approves
// when safety.default_allow_readonly is on (the default): things that only
// LOOK. Network commands (curl/Invoke-WebRequest) are deliberately absent —
// a GET is covered by the read-only web_fetch tool, and POST-able commands
// are not "read-only" in any enforceable sense.
var builtinReadOnlyPatterns = []string{
	`^(dir|ls|gci|get-childitem)\b`,
	`^(type|cat|get-content)\b`,
	`^(select-string|findstr|grep|rg)\b`,
	`^(head|tail|wc)\b`,
	`^(where|which|get-command|get-item|get-location|pwd|test-path|resolve-path|get-filehash)\b`,
	`^(whoami|hostname|get-psdrive|uname|stat|du|df|file)\b`,
	// Read-only PowerShell filters often end pipelines whose earlier stages
	// are already pre-approved. Script-block variants still contain braces
	// and are refused by the chain guard.
	`^(sort-object|measure-object|select-object|format-table|format-list|out-string|get-unique|group-object)\b`,
	`^(go|python|node|cargo|rustc) (version|--version)\b`,
}

// hasUnsafeShellSyntax rejects everything that can turn a pre-approved
// prefix into another command or a write: pipelines/redirects/chains plus
// PowerShell subexpressions `$()`/parentheses, script blocks `{}` and the
// `%` ForEach alias, and POSIX `<(...)` process substitution. Normal quoted
// file names and search arguments are unaffected.
func hasUnsafeShellSyntax(command string) bool {
	return strings.ContainsAny(command, "|&;`$(){}<%>\n\r")
}

// BuiltinReadOnlyAllowList compiles the curated list; Match also refuses
// chained/redirected commands so a read-only prefix can't smuggle a write.
func BuiltinReadOnlyAllowList() *AllowList {
	return builtinReadOnlyOnce
}

var builtinReadOnlyOnce = buildBuiltinReadOnly()

func buildBuiltinReadOnly() *AllowList {
	a := &AllowList{}
	for _, p := range builtinReadOnlyPatterns {
		if re, err := regexp.Compile("(?i)" + p); err == nil {
			a.patterns = append(a.patterns, re)
		}
	}
	return a
}

// MatchBuiltinReadOnly is the guarded match used for the built-in list.
func MatchBuiltinReadOnly(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" || hasUnsafeShellSyntax(command) {
		return false
	}
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(fields[0], "\\", "/")))
	switch {
	case base == "rg" || base == "rg.exe":
		// ripgrep --pre/--pre-glob execute an arbitrary preprocessor command.
		for _, f := range fields[1:] {
			lf := strings.ToLower(f)
			if strings.HasPrefix(lf, "--pre") {
				return false
			}
		}
	case base == "git" || base == "git.exe":
		return safeGitReadCommand(fields[1:])
	}
	return BuiltinReadOnlyAllowList().Match(command)
}

// safeGitReadCommand allows only git invocations that cannot mutate the
// repository or launch an external diff/pager helper. The previous broad
// `^git (status|diff|…)` prefix also pre-approved `git branch -D`,
// `git remote remove`, `git tag <name>` and `git diff --output=<file>`.
func safeGitReadCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	sub := strings.ToLower(args[0])
	rest := args[1:]
	lower := make([]string, len(rest))
	for i, a := range rest {
		lower[i] = strings.ToLower(a)
	}
	switch sub {
	case "status":
		// status is read-only; reject options that run an external helper or
		// write files. Flag combinations without these remain pre-approved.
		for _, a := range lower {
			if strings.HasPrefix(a, "--output") || strings.HasPrefix(a, "--ext-diff") || strings.HasPrefix(a, "--no-index") || strings.HasPrefix(a, "--exec") {
				return false
			}
		}
		return true
	case "diff", "log", "show":
		for _, a := range lower {
			if strings.HasPrefix(a, "--output") || strings.HasPrefix(a, "--ext-diff") ||
				strings.HasPrefix(a, "--no-index") || strings.HasPrefix(a, "--exec") ||
				strings.HasPrefix(a, "--textconv") || a == "--filters" || a == "--open-files-in-pager" {
				return false
			}
		}
		return true
	case "branch":
		if len(rest) == 0 {
			return true
		}
		// Listing modes only. `git branch --list <pattern>` is read-only;
		// creation/deletion/renaming all have a non-flag argument or a
		// mutating flag and are rejected here.
		listing := false
		for i, a := range lower {
			switch {
			case a == "--list" || a == "-l":
				listing = true
			case a == "--show-current" || a == "-a" || a == "--all" || a == "-r" || a == "--remotes" || a == "-v" || a == "-vv" || a == "--verbose":
			case strings.HasPrefix(a, "--contains") || strings.HasPrefix(a, "--no-contains") || strings.HasPrefix(a, "--merged") || strings.HasPrefix(a, "--no-merged") || strings.HasPrefix(a, "--points-at") || strings.HasPrefix(a, "--sort=") || strings.HasPrefix(a, "--format="):
				listing = true
			case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
				// Short combined listing flags such as -av are fine only if
				// every character is a known read-only branch flag.
				for _, ch := range a[1:] {
					if !strings.ContainsRune("alrvg", ch) {
						return false
					}
				}
			case !strings.HasPrefix(a, "-") && listing:
				_ = i // pattern consumed by --list
			default:
				return false
			}
		}
		return true
	case "remote":
		if len(rest) == 0 {
			return true
		}
		switch lower[0] {
		case "-v", "--verbose", "show", "get-url":
			return true
		}
		return false
	case "tag":
		if len(rest) == 0 {
			return true
		}
		switch lower[0] {
		case "-l", "--list", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--sort=", "--format=", "-n", "--verify":
			return true
		}
		if strings.HasPrefix(lower[0], "--sort=") || strings.HasPrefix(lower[0], "--format=") || strings.HasPrefix(lower[0], "--contains=") || strings.HasPrefix(lower[0], "--merged=") || strings.HasPrefix(lower[0], "--points-at=") {
			return true
		}
		return false
	}
	return false
}

// DenialGuidance is the guidance text for a deny-list stop — the model
// should understand what happened and adapt, not retry the same call.
func DenialGuidance(command, pattern string) string {
	return fmt.Sprintf(
		"Error: refused — the command %q matches the safety deny-list (%q). Destructive system-level commands are not permitted. If the task can be done with a narrower, workspace-local action (for example removing a specific build directory), propose that instead.",
		command, pattern)
}
