package tools

import (
	"runtime"
	"testing"
)

func TestRelaxedModePreApprovesCuratedDevWorkflows(t *testing.T) {
	allowed := []string{
		// Go build/test/lint/format workflows and common flag shapes.
		"go test ./...",
		"go test -race -count=1 ./internal/...",
		"go test -run '^TestApproval' ./internal/engine",
		"go test -run 'Test(Foo|Bar)' ./...",
		`go test -run "Test(Foo|Bar)" ./...`,
		"go build ./...",
		"go vet ./...",
		"go fmt ./...",
		"go list ./...",
		"go doc ./internal/engine",
		// Cargo equivalents.
		"cargo test --all-features",
		"cargo build --release",
		"cargo check",
		"cargo clippy --all-targets -- -D warnings",
		"cargo fmt --check",
		"cargo metadata --no-deps",
		// Python test runners.
		"pytest",
		"pytest -q tests/test_x.py",
		"python -m pytest -q",
		"python3 -m pytest",
		"python3.12 -m unittest discover",
		"py -m pytest",
		// Node test/build/lint scripts (not arbitrary scripts or installs).
		"node --test",
		"npm test",
		"npm run build -- --mode production",
		"pnpm test",
		"pnpm run lint",
		"yarn build",
		"yarn run typecheck",
		// .NET and local git staging/commit.
		"dotnet build ./App.csproj",
		"dotnet test --no-build",
		"git add .",
		"git add -A",
		`git commit -m "fix: keep approvals useful"`,
		"git commit -am 'fix: quoted message'",
		// Safe top-level chains and pipelines of trusted segments.
		"git status --short && git diff --stat",
		"ls -a && git status --short | head -20",
		"git log --since=\"2026-11-14\" --oneline | wc -l",
		"go build ./... && go test ./...",
		"go test ./...; git status --short",
		"go test ./... || go vet ./...",
		"Get-ChildItem . | Select-Object -First 5",
		"Get-PSDrive C | Select-Object Used,Free",
		// Benign output discards / fd duplication are stripped before matching.
		"go test ./... 2>&1 | Select-Object -Last 20",
		// Shell operators inside quotes are literal arguments, not chains.
		`git commit -m "fix: a && b"`,
	}
	if runtime.GOOS == "windows" {
		// Windows PowerShell: $null is the real output discard; 2>&1 is its
		// only supported fd-duplication form.
		allowed = append(allowed,
			"go test ./... 2>$null",
			"go test ./... 2> $null",
			"go test ./... > $null 2>&1",
			"git status --short 2>$null | Select-Object -First 5",
			"go.exe test ./...",
			"npm.cmd run build",
		)
	} else {
		// POSIX sh: /dev/null discard and [fd]>&[fd] duplications.
		allowed = append(allowed,
			"git status --short 2>/dev/null | head -20",
			"go test ./... >/dev/null 2>&1",
			"pytest -q > /dev/null 2>&1",
			"go test ./... 2>&2",
			"go test ./... >&1",
		)
	}
	for _, command := range allowed {
		if !MatchRelaxedCommand(command, true) {
			t.Errorf("relaxed mode should pre-approve: %q", command)
		}
	}
}

func TestRelaxedModeStillGatesUnknownOrRiskyCommands(t *testing.T) {
	denied := []string{
		// Unknown / destructive / network commands.
		"echo hi",
		"rm -rf build",
		"del a.txt",
		"curl http://example.com",
		"Invoke-WebRequest http://example.com",
		"git push origin main",
		"git reset --hard",
		"git clean -fd",
		"git checkout main",
		"git commit --amend -m x",
		"git commit --fixup HEAD",
		// Go: execution/install/generate and write/exec-capable flags.
		"go run ./cmd/omni",
		"go generate ./...",
		"go get example.com/pkg",
		"go install ./...",
		"go test -exec ./evil ./...",
		"go test -toolexec ./evil ./...",
		"go vet -vettool ./evil ./...",
		"go test -o evil.test",
		"go build -o ../outside.exe ./cmd/omni",
		"go test -coverprofile cover.out ./...",
		"go test -outputdir ../out ./...",
		"go test -C /tmp ./...",
		// Cargo: run/install/publish and config/runner escapes.
		"cargo run",
		"cargo install ripgrep",
		"cargo publish",
		"cargo test --config target.runner=evil",
		"cargo test -Z unstable-options",
		"cargo build --target-dir /tmp/out",
		"cargo build --manifest-path ../other/Cargo.toml",
		// Python/Node/.NET arbitrary execution and package mutation.
		"python script.py",
		"python -c import_os",
		"pytest && rm -rf .",
		"node evil.js",
		"node -e code",
		"npx evil-package",
		"npm install",
		"npm run deploy",
		"pnpm add left-pad",
		"yarn install",
		"dotnet run",
		"dotnet publish",
		"dotnet build -o /tmp/out",
		// Explicit paths and env-assignment prefixes must not borrow trust.
		`.\\go.exe test ./...`,
		`C:\\tools\\go.exe test ./...`,
		"/usr/bin/go test ./...",
		"FOO=bar go test ./...",
		// Chained/piped untrusted or destructive stages.
		"go test ./...; del a.txt",
		"go test ./... | Set-Content out.txt",
		"dir | Out-File out.txt",
		"go test ./... 2>&1 | rm -rf .",
		"cat a.txt | Set-Content b.txt",
		"type a.txt; del a.txt",
		"git add . && git push",
		"go test ./... || del x",
		"go test ./... & calc",
		"go test ./...\nrm -rf /",
		// Expansion / substitution / script blocks / input redirects.
		"go test $(Remove-Item x)",
		"go test `Remove-Item x`",
		`go test "Test$HOME"`,
		"go test (Remove-Item x)",
		"go test ./... % { Remove-Item x }",
		"go test < input.txt",
		// Output redirects to real files (or ambiguous prefixes) stay gated.
		"go test ./... > out.txt",
		"go test ./... >> log.txt",
		"go test ./... 2> err.txt",
		"go test ./... 2>NULx",
		"go test ./... 2>/dev/nullx",
		"go test ./... 2>/dev/null/extra",
		"go test ./... 3>/dev/null",
		"go test ./... >&3",
		"go test ./... >&1extra",
		// Ambiguous/invalid quoting.
		`go test -run "TestA\"B"`,
		"go test -run 'unterminated",
		`go test -run "unterminated`,
	}
	if runtime.GOOS == "windows" {
		// POSIX redirects are not harmless on Windows PowerShell: /dev/null
		// is a failed C:\dev\null write, NUL is not a valid PowerShell file
		// target, and 1>&2/>&1/>&2 are parser errors. They must prompt.
		denied = append(denied,
			"go test ./... >/dev/null 2>&1",
			"go test ./... >NUL 2>NUL",
			"go test ./... 1>&2",
			"go test ./... >&1",
			"go test ./... 2>&2",
			"go test ./... 2>$nullx",
			"go test ./... *> $null",
		)
	} else {
		// NUL and $null are ordinary words in POSIX sh, not null devices.
		denied = append(denied,
			"go test ./... >NUL 2>NUL",
			"go test ./... 2>$null",
			"go test ./... > $null",
			// Windows executable suffixes name unrelated POSIX programs.
			"go.exe test ./...",
			"npm.cmd run build",
		)
	}
	for _, command := range denied {
		if MatchRelaxedCommand(command, true) {
			t.Errorf("relaxed mode must NOT pre-approve: %q", command)
		}
	}
}

func TestRelaxedModeHonorsReadonlyKnob(t *testing.T) {
	// Dev workflows stay pre-approved even when the look-only list is off.
	if !MatchRelaxedCommand("go test ./...", false) {
		t.Fatal("dev workflow should not depend on default_allow_readonly")
	}
	// Pure look-only commands and mixed chains respect the knob.
	for _, command := range []string{"git status", "ls -a && go test ./...", "go test ./... | Select-Object -Last 5"} {
		if MatchRelaxedCommand(command, false) {
			t.Errorf("allowReadonly=false must gate read-only stages: %q", command)
		}
		if !MatchRelaxedCommand(command, true) {
			t.Errorf("allowReadonly=true should pre-approve: %q", command)
		}
	}
}

func TestBuiltinReadOnlySingleCommandStaysConservative(t *testing.T) {
	// The existing public read-only matcher remains single-command and
	// chain-guarded; relaxed mode's chain handling is a separate decision.
	for _, command := range []string{"git status && git diff", "git status | head -5", "git status 2>&1"} {
		if MatchBuiltinReadOnly(command) {
			t.Errorf("MatchBuiltinReadOnly must stay conservative: %q", command)
		}
	}
	for _, command := range []string{"Get-PSDrive C", "Select-Object -First 5", "Get-Item .", "Test-Path README.md"} {
		if !MatchBuiltinReadOnly(command) {
			t.Errorf("look-only command should be pre-approved: %q", command)
		}
	}
}
