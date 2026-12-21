package tools

// Relaxed-mode command pre-approval (safety.approval_mode: "relaxed").
//
// The strict read-only list only matches one plain look-only command. Real
// sessions are full of everyday developer workflows that combine those
// lookups into short pipelines/chains, plus local build, test, lint and
// format commands. Relaxed mode pre-approves a curated set of those, but only
// when every top-level segment is itself on a built-in list. User-supplied
// allow patterns stay single-command (their regexes are not shell parsers);
// the deny-list still runs first and remains absolute.
//
// This is deliberately NOT a general shell parser. Anything ambiguous or
// expansive falls back to the approval prompt: quoting/escapes, unknown
// binaries, unknown flags on mutating dev commands, and all writes except
// the harmless null-device / fd-duplication redirects handled below.

import (
	"runtime"
	"strings"
	"unicode"
)

// MatchRelaxedCommand reports whether relaxed mode may run command without
// asking. A command may be a top-level chain/pipeline of trusted segments;
// each segment must be either a curated dev workflow or (when allowReadonly
// is true) a plain look-only command from the built-in read-only list.
func MatchRelaxedCommand(command string, allowReadonly bool) bool {
	segments, ok := splitShellSegments(command)
	if !ok || len(segments) == 0 {
		return false
	}
	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			return false
		}
		if allowReadonly && MatchBuiltinReadOnly(segment) {
			continue
		}
		if matchBuiltinDevCommand(segment) {
			continue
		}
		return false
	}
	return true
}

// splitShellSegments splits a command at top-level |, ||, && and ; operators.
// It removes benign output redirects (2>/dev/null, >NUL, 2>&1, …) from the
// returned segments. It fails closed on every other metacharacter and on
// unbalanced quotes.
func splitShellSegments(command string) ([]string, bool) {
	rs := []rune(command)
	var segments []string
	buf := make([]rune, 0, len(rs))
	inSingle, inDouble := false, false

	flush := func() bool {
		segment := strings.TrimSpace(string(buf))
		if segment == "" {
			return false
		}
		segments = append(segments, segment)
		buf = buf[:0]
		return true
	}

	for i := 0; i < len(rs); {
		c := rs[i]
		if c == '\n' || c == '\r' || c == 0 {
			return nil, false
		}
		if inSingle {
			// Single quotes are literal in both PowerShell and POSIX sh.
			if c == '\'' {
				inSingle = false
			}
			buf = append(buf, c)
			i++
			continue
		}
		if inDouble {
			// Both shells expand $ and PowerShell treats backticks as its
			// escape character; refuse both rather than guess. A backslash
			// immediately before a double quote is ambiguous between the two
			// shells (literal in PowerShell, an escape in POSIX sh).
			if c == '$' || c == '`' {
				return nil, false
			}
			if c == '\\' && i+1 < len(rs) && rs[i+1] == '"' {
				return nil, false
			}
			if c == '"' {
				inDouble = false
			}
			buf = append(buf, c)
			i++
			continue
		}

		switch c {
		case '\'':
			inSingle = true
			buf = append(buf, c)
			i++
		case '"':
			inDouble = true
			buf = append(buf, c)
			i++
		case '$', '`', '<', '(', ')', '{', '}', '%':
			// Command/expression substitution, process substitution, script
			// blocks, subshells, input redirection and ForEach aliases.
			return nil, false
		case '>':
			next, ok := consumeBenignRedirect(rs, i, &buf)
			if !ok {
				return nil, false
			}
			i = next
		case '&':
			if i+1 < len(rs) && rs[i+1] == '&' {
				if !flush() {
					return nil, false
				}
				i += 2
			} else {
				// Single & is PowerShell's call operator / a background job,
				// never a benign chain separator.
				return nil, false
			}
		case '|', ';':
			if c == '|' && i+1 < len(rs) && rs[i+1] == '|' {
				i += 2
			} else {
				i++
			}
			if !flush() {
				return nil, false
			}
		default:
			buf = append(buf, c)
			i++
		}
	}
	if inSingle || inDouble {
		return nil, false
	}
	if !flush() {
		return nil, false
	}
	const maxSegments = 32
	if len(segments) > maxSegments {
		return nil, false
	}
	return segments, true
}

// consumeBenignRedirect recognizes only output discards and fd duplications
// that are harmless in the shell omni actually uses on this platform:
//
//	POSIX sh:  [1|2]>/dev/null   [1|2]>&1   [1|2]>&2   >&1   >&2
//	PowerShell: [1|2]>$null      [1|2]> $null   2>&1
//
// The optional fd prefix is stripped from buf (it is shell syntax, not an
// argument), and the redirect itself is dropped from the returned segment.
// Everything else — writes to real files, append, here-docs, input redirects,
// and redirects that only "work" in the other platform's shell — falls back
// to approval.
func consumeBenignRedirect(rs []rune, i int, buf *[]rune) (int, bool) {
	j := i + 1
	windows := runtime.GOOS == "windows"
	if j < len(rs) && rs[j] == '&' {
		if j+1 >= len(rs) || (rs[j+1] != '1' && rs[j+1] != '2') {
			return i, false
		}
		k := j + 2
		if k < len(rs) && !redirectBoundary(rs[k]) {
			return i, false
		}
		prefix, ok := stripRedirectFD(buf)
		if !ok {
			return i, false
		}
		if windows && (prefix != "2" || rs[j+1] != '1') {
			// Windows PowerShell supports 2>&1; the other fd-duplication
			// forms are POSIX-only (1>&2/>&1/>&2 are parser errors there).
			return i, false
		}
		return k, true
	}

	// The target word may be separated from > by blanks in both shells.
	for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
		j++
	}
	rest := string(rs[j:])
	targetLen := 0
	if windows {
		// $null is PowerShell's constant automatic null variable. It is
		// the only output discard PowerShell actually supports on Windows.
		if len(rest) >= 5 && strings.EqualFold(rest[:5], "$null") {
			targetLen = 5
		}
	} else if strings.HasPrefix(rest, "/dev/null") {
		targetLen = len("/dev/null")
	}
	if targetLen == 0 {
		return i, false
	}
	k := j + targetLen
	if k < len(rs) && !redirectBoundary(rs[k]) {
		return i, false
	}
	if _, ok := stripRedirectFD(buf); !ok {
		return i, false
	}
	return k, true
}

func redirectBoundary(r rune) bool {
	return unicode.IsSpace(r) || r == '&' || r == '|' || r == ';'
}

// stripRedirectFD removes an immediately adjacent 1 or 2 fd prefix from the
// pending segment and reports which prefix was present ("" when the redirect
// was preceded by whitespace or at the start of the command). Any other
// attached token is refused as ambiguous.
func stripRedirectFD(buf *[]rune) (string, bool) {
	b := *buf
	if len(b) == 0 {
		return "", true
	}
	if b[len(b)-1] == ' ' || b[len(b)-1] == '\t' {
		return "", true
	}
	j := len(b) - 1
	for j >= 0 && b[j] != ' ' && b[j] != '\t' {
		j--
	}
	prefix := string(b[j+1:])
	if prefix != "1" && prefix != "2" {
		return "", false
	}
	*buf = b[:j+1]
	return prefix, true
}

// shellFields tokenizes one already-validated segment into arguments, removing
// quote delimiters. It is only used for allow-list decisions; commands are
// still executed by the real shell.
func shellFields(segment string) ([]string, bool) {
	rs := []rune(segment)
	var fields []string
	var b strings.Builder
	started, inSingle, inDouble := false, false, false
	flush := func() {
		if started {
			fields = append(fields, b.String())
			b.Reset()
			started = false
		}
	}
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				b.WriteRune(c)
			}
			continue
		}
		if inDouble {
			if c == '"' {
				inDouble = false
				continue
			}
			if c == '\\' && i+1 < len(rs) && rs[i+1] == '"' {
				return nil, false
			}
			b.WriteRune(c)
			continue
		}
		switch c {
		case '\'':
			inSingle = true
			started = true
		case '"':
			inDouble = true
			started = true
		case ' ', '\t':
			flush()
		default:
			b.WriteRune(c)
			started = true
		}
	}
	if inSingle || inDouble {
		return nil, false
	}
	flush()
	return fields, true
}

// allowedNodeScripts are the package-script names whose execution is
// pre-approved for npm/pnpm/yarn. Install, publish, exec and arbitrary custom
// scripts remain gated.
var allowedNodeScripts = map[string]bool{
	"test":             true,
	"test:unit":        true,
	"test:integration": true,
	"build":            true,
	"lint":             true,
	"typecheck":        true,
	"check":            true,
	"format":           true,
}

func matchBuiltinDevCommand(segment string) bool {
	tokens, ok := shellFields(segment)
	if !ok || len(tokens) == 0 {
		return false
	}
	exe := devExecutable(tokens[0])
	switch exe {
	case "go":
		return matchGoDev(tokens)
	case "cargo":
		return matchCargoDev(tokens)
	case "pytest":
		return true
	case "python":
		return len(tokens) >= 3 && tokens[1] == "-m" &&
			(tokens[2] == "pytest" || tokens[2] == "unittest")
	case "node":
		return len(tokens) >= 2 && strings.EqualFold(tokens[1], "--test")
	case "npm", "pnpm", "yarn":
		return matchNodeDev(exe, tokens)
	case "dotnet":
		return matchDotnetDev(tokens)
	case "git":
		return matchGitDev(tokens)
	}
	return false
}

// devExecutable normalizes a bare executable name. Explicit paths (.\go.exe,
// /tmp/cargo, C:\tools\pytest.exe) and any name not on the hard-coded list
// are refused: a workspace-local lookalike must never be auto-approved just
// because its basename matches a trusted tool.
func devExecutable(raw string) string {
	if raw == "" || strings.ContainsAny(raw, `/\:`) {
		return ""
	}
	name := strings.ToLower(raw)
	if runtime.GOOS == "windows" {
		// PowerShell/cmd resolve go.exe/npm.cmd; POSIX treats those literal
		// names as distinct executables and must not inherit the trust.
		for _, suffix := range []string{".exe", ".cmd", ".bat"} {
			name = strings.TrimSuffix(name, suffix)
		}
	}
	switch name {
	case "python", "python3", "py":
		return "python"
	case "go", "cargo", "pytest", "node", "npm", "pnpm", "yarn", "dotnet", "git":
		return name
	}
	if strings.HasPrefix(name, "python") {
		version := strings.TrimPrefix(name, "python")
		if version != "" && strings.Trim(version, "0123456789.") == "" {
			return "python"
		}
	}
	return ""
}

// flagName returns the lower-cased name of a -flag / --flag / -flag=value
// token. Bare "-" and the "--" option terminator are not flags.
func flagName(token string) (string, bool) {
	if len(token) < 2 || token[0] != '-' {
		return "", false
	}
	name := strings.TrimLeft(token, "-")
	if name == "" {
		return "", false
	}
	if i := strings.IndexByte(name, '='); i >= 0 {
		name = name[:i]
	}
	return strings.ToLower(name), true
}

func hasAnyFlagName(tokens []string, names ...string) bool {
	danger := make(map[string]bool, len(names))
	for _, n := range names {
		danger[n] = true
	}
	for _, token := range tokens {
		if name, ok := flagName(token); ok && danger[name] {
			return true
		}
	}
	return false
}

func matchGoDev(tokens []string) bool {
	if len(tokens) < 2 {
		return false
	}
	sub := strings.ToLower(tokens[1])
	switch sub {
	case "test", "build", "vet", "fmt", "list", "doc":
	default:
		return false
	}
	// -C changes directory before running (could leave the workspace).
	// Output/profile flags turn a local check into an arbitrary file write,
	// and -exec/-toolexec/-vettool run an arbitrary program.
	for _, token := range tokens[2:] {
		if token == "--" {
			break
		}
		if token == "-C" || strings.HasPrefix(token, "-C=") || strings.HasPrefix(token, "--C") {
			return false
		}
	}
	return !hasAnyFlagName(tokens[2:],
		"o", "exec", "toolexec", "vettool",
		"coverprofile", "cpuprofile", "memprofile", "blockprofile", "mutexprofile",
		"trace", "outputdir",
	)
}

// cargo subcommands that only build/check/format/test the current workspace.
// The list intentionally excludes run/install/publish/get/add/remove/update
// and anything that can execute an arbitrary project binary or fetch code.
var allowedCargoSubcommands = map[string]bool{
	"test": true, "build": true, "check": true, "clippy": true,
	"bench": true, "fmt": true, "doc": true, "metadata": true,
}

func matchCargoDev(tokens []string) bool {
	if len(tokens) < 2 || !allowedCargoSubcommands[strings.ToLower(tokens[1])] {
		return false
	}
	for _, token := range tokens[2:] {
		if token == "--" {
			continue
		}
		lower := strings.ToLower(token)
		// -Z unstable codegen/runner flags, --config runner/rustc-wrapper
		// overrides and output/manifest redirection are outside the curated
		// workspace-local workflow.
		if strings.HasPrefix(lower, "-z") ||
			strings.HasPrefix(lower, "--config") ||
			strings.HasPrefix(lower, "--target-dir") ||
			strings.HasPrefix(lower, "--out-dir") ||
			strings.HasPrefix(lower, "--artifact-dir") ||
			strings.HasPrefix(lower, "--manifest-path") ||
			strings.HasPrefix(lower, "--lockfile-path") ||
			strings.HasPrefix(lower, "--build-plan") {
			return false
		}
	}
	return true
}

func matchNodeDev(exe string, tokens []string) bool {
	if len(tokens) < 2 {
		return false
	}
	cmd := strings.ToLower(tokens[1])
	switch cmd {
	case "test":
		return exe == "npm" || exe == "pnpm" || exe == "yarn"
	case "run", "run-script":
		if len(tokens) < 3 {
			return false
		}
		return allowedNodeScripts[strings.ToLower(tokens[2])]
	}
	// pnpm/yarn accept script names directly (pnpm build, yarn test).
	if exe == "pnpm" || exe == "yarn" {
		return allowedNodeScripts[cmd]
	}
	return false // npm requires "test" or "run <script>"
}

func matchDotnetDev(tokens []string) bool {
	if len(tokens) < 2 {
		return false
	}
	switch strings.ToLower(tokens[1]) {
	case "build", "test":
	default:
		return false
	}
	return !hasAnyFlagName(tokens[2:], "o", "output", "results-directory", "logger")
}

// matchGitDev permits only the two local staging/commit steps. Networked
// (push/fetch/pull) and history/working-tree-rewriting commands stay gated.
func matchGitDev(tokens []string) bool {
	if len(tokens) < 2 {
		return false
	}
	switch strings.ToLower(tokens[1]) {
	case "add":
		return true
	case "commit":
		return !hasAnyFlagName(tokens[2:], "amend", "fixup", "squash")
	}
	return false
}
