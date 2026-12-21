# Spec: Safety model (permissions, confinement, approvals)

Target milestone: v0.4. Owners: `internal/tools` (classification, confinement,
deny-list), `internal/engine` (approval flow), surfaces (human decision UIs).

## 1. Permission levels

Every tool declares one level via `tools.Permissioned`; unregistered levels
fail closed to approval-required.

| Level | Tool | Policy |
|---|---|---|
| read-only | `read_file` | always allowed (reads are not confined in v0.4 — seeing is safe) |
| workspace-write | `write_file` | hard-confined to the workspace, no approval path |
| approval-required | `run_command` | deny-list → approval-mode gates → grants → human approver |

MCP tools stay in the `approval-required` class (fail closed); their
server-supplied `annotations.readOnlyHint` is consulted only in `relaxed`
approval mode and never changes the declared permission level.

## 2. Workspace confinement (`Env.Constrain`)

- Relative paths resolve against the workspace; absolute paths must land inside.
- Traversal (`..`) is handled by path algebra; **symlink escapes** are caught by
  resolving the deepest *existing* prefix of the target (`EvalSymlinks` fails on
  non-existent tails, which is exactly where an escape would hide) and comparing
  against the resolved workspace.
- Violations return guidance: `… is outside the workspace (…) — writes are
  confined…; ask the user to move the target or work inside it`.

## 3. The command deny-list (absolute gate) and allow-list (pre-approval)

- Built-in deny patterns: filesystem-root destroys (`rm -rf /`, `Remove-Item C:\`,
  `del /f /s c:\`, `rd /s /q c:\`), `format`, `mkfs`, host power control, fork
  bombs, raw disk writes (`dd of=/dev/…`), root lockout (`chmod -R 000 /`).
- User deny patterns via config `safety.command_deny_patterns` / env
  `OMNI_COMMAND_DENY_PATTERNS` (comma-separated), matched case-insensitively;
  invalid patterns fail at startup.
- **Allow-list (v1.1)**: `safety.command_allow_patterns` /
  `OMNI_COMMAND_ALLOW_PATTERNS` pre-approve command shapes (e.g. `go test.*`,
  `git (status|diff|log)`). Allowed commands skip the approval prompt in every
  mode — including headless default-deny. User regex patterns remain strictly
  single-command: shell chaining, pipelines and expansion syntax never match
  them.
- **Built-in read-only list (v1.1, default on)**: a curated set of look-only
  shapes is pre-approved automatically — `dir`/`ls`/`Get-ChildItem`,
  `type`/`cat`/`Get-Content`, `grep`/`rg`/`Select-String`/`findstr`/`head`/`tail`,
  `git status/diff/log/show/branch/remote/tag`, `where`/`which`/`Get-Command`,
  `whoami`/`hostname`, `--version` checks, and read-only probes such as
  `Get-Item`, `Test-Path`, `Get-FileHash`, `Get-PSDrive`, `stat`, `du`, `df`.
  Read-only PowerShell filters (`Sort-Object`, `Measure-Object`,
  `Select-Object`, `Format-Table`, `Format-List`, `Out-String`, `Get-Unique`,
  `Group-Object`) are on the list so pipelines can end in a harmless display
  or count. Two hard guards:
  1. commands containing pipes, redirects, or chain operators (`|`, `>`, `&`,
     `;`, backtick, newlines) NEVER match — `dir > file` starts with "dir"
     but writes;
  2. network commands (`curl`, `Invoke-WebRequest`) are deliberately absent —
     web *reads* belong to the read-only `web_fetch` tool, and network
     commands that can POST are not read-only in any enforceable sense.
  Disable with `safety.default_allow_readonly: false` (env
  `OMNI_DEFAULT_ALLOW_READONLY=0`).
- **Hardening (v1.1.x)**: auto-approval rejects shell expansion/control syntax
  (`$()`, parentheses, `{}`, `%`, `$(...)`/`<(...)`, redirects/chains) for both
  the built-in and user allow-lists. Git is parsed per subcommand: listing
  forms of `branch`/`remote`/`tag` are read-only; mutating flags and
  `--output`/`--ext-diff` are never pre-approved. `rg --pre` is rejected.
  Dangling symlinks fail closed during workspace confinement.
- **Approval modes (v1.1.x prompt-fatigue round)**: `safety.approval_mode`
  (env `OMNI_APPROVAL_MODE`) is `strict`, `relaxed` (**default**), or `auto`;
  an unknown value fails config validation and normalizes to `strict` in
  direct engine use.
  - `strict` is the previous ask-first posture: only the single-command
    read-only list (when `default_allow_readonly` is on) and explicit user
    allow patterns skip the prompt. Every MCP call asks.
  - `relaxed` adds three pre-approval sources without changing declared
    permissions:
    1. **Curated local dev workflows** (single commands): Go `test`, `build`,
       `vet`, `fmt`, `list`, `doc`; Cargo `test`, `build`, `check`, `clippy`,
       `bench`, `fmt`, `doc`, `metadata`; `pytest`, `python`/`python3`/`py -m
       pytest|unittest`; `node --test`; `npm test`, `npm run`/`run-script`,
       and direct/`run` scripts for `pnpm`/`yarn` limited to `test`,
       `test:unit`, `test:integration`, `build`, `lint`, `typecheck`, `check`,
       `format`; `dotnet build`/`test`; local `git add` and `git commit`
       (without `--amend`, `--fixup`, `--squash`). Go `run`/`generate`/`get`/
       `install`, Cargo `run`/`install`/`publish`, Python script/`-c`/`-m`
       arbitrary modules, `npm install`/arbitrary scripts, `dotnet run`/
       `publish`, and `git push`/reset/clean/checkout/pull/fetch are excluded.
       Curated commands that can execute or redirect through flags refuse
       those flags and fall back to approval: Go `-o`, `-exec`, `-toolexec`,
       `-vettool`, profile/coverage/trace/output-dir flags and `-C`; Cargo
       `-Z`, `--config`, `--target-dir`, `--out-dir`, `--artifact-dir`,
       `--manifest-path`, `--lockfile-path`, `--build-plan`; dotnet output/
       results/logger flags. Explicit executable paths and env-assignment
       prefixes are never treated as trusted executables.
    2. **Per-segment chain/pipeline trust**: a top-level `&&`, `||`, `|`, or
       `;` command is pre-approved only when **every** segment is itself on a
       built-in list (dev workflow, plus read-only when
       `default_allow_readonly` is on). Example: `go test ./... 2>&1 |
       Select-Object -Last 20`. Platform-matched output discards and fd
       duplications are stripped before segment matching: on POSIX sh,
       `[1|2]>/dev/null` (optional blanks after `>`) and `[1|2]>&1`,
       `[1|2]>&2`, `>&1`, `>&2`; on Windows PowerShell, `[1|2]>$null`
       (optional blanks after `>`) and `2>&1` only. Redirects that are not
       harmless in the shell omni actually runs (`/dev/null` or `NUL` under
       PowerShell, `NUL` or `$null` under POSIX sh, `1>&2`/`>&1` under
       PowerShell) prompt. Any other output redirect, input redirect, write to
       a real file, subshell/expression/substitution, script block, single
       `&`, newline or ambiguous/backslash-escaped quoting fails closed to the
       approval prompt. Single-quoted text is literal; inside double quotes
       `$` and backtick expansions are refused. User-supplied regex allow
       patterns do not gain chain matching.
    3. **MCP read-only hints**: an MCP tool whose server publishes
       `annotations.readOnlyHint: true` skips the prompt. Missing, null,
       malformed or false hints stay approval-required. `strict` ignores hints
       entirely.
  - `auto` never asks in any surface/mode: after the absolute deny-list it
    allows all approval-required calls (including review-edits gates and MCP
    tools). It is the config-wide equivalent of `-auto-approve`.
  - `default_allow_readonly: false` still turns off look-only built-ins
    (including read-only stages in relaxed chains) but does not remove the
    curated dev-workflow list or MCP hint handling; use `strict` to ask for
    those again.
- The gate order is
  **deny-list → auto shortcut → user allow-list → built-in read-only →
  (relaxed) curated dev/chains → (relaxed) MCP readOnlyHint → session grants →
  approver → headless default-deny**: deny is absolute and can never be
  overridden. Allow
  patterns are case-insensitive regex fragments; prefer specific shapes
  (`go test`, `git status`) over broad roots (`go` would allow `go run …`).
- The deny-list runs **before** grants, allows and any approver —
  `--auto-approve` cannot bypass it. Denials are guidance tool results
  (`Meta.Denied`), phrased so the model proposes a narrower action instead of
  retrying. Live-verified: the model explicitly refused to route around the
  gate.

Note: workspace-*local* destructive commands (e.g. deleting a build directory)
are deliberately NOT deny-listed — those are exactly what approvals are for.

## 4. The approval flow (engine)

`engine.Approver` interface: `RequestApproval(ctx, {Tool, Summary, Path, Diff})
(Decision, error)` with `allow_once | allow_session | deny`. Order in `policyGate`:

1. deny-list (absolute; `run_command` only),
2. `auto` shortcut — never ask past this point,
3. user allow-list, built-in read-only list, and in `relaxed` the curated dev /
   safe-chain / explicit MCP `readOnlyHint` gates,
4. session grants (`allow_session` keyed by tool name; cleared on
   `ClearGrants()` — chat sets fresh grants per invocation),
5. headless default-deny when no approver is installed — guidance names the
   three ways to get decisions (`chat`, `serve`, `run -auto-approve`),
6. the approver. Turn suspension honors `ctx` cancellation: interrupting
   while waiting records `…the action was NOT executed` and returns
   `ErrInterrupted`.

The shell deny/allow lists and allow patterns are consulted only for
`run_command`: another tool whose arguments happen to contain a `command`
field cannot borrow shell pre-approval or be blocked by the shell deny-list.
Unannotated tools default to approval-required.

**Review-edits mode (v1.1)**: with `safety.review_edits: true`, `write_file`
and `edit_file` additionally pass through this flow — the `ApprovalRequest`
carries the target path and a capped unified diff, so the human reviews what
will change. Headless + review_edits refuses with guidance; default (off) is
preview-only: every surface still shows the diff via `tool.event
{phase:"preview"}` before the tool runs, without asking.
`approval_mode: auto` bypasses the review prompt too (previews still stream).

Denied/refused outcomes are always recorded as tool messages (the transcript
stays provider-valid: an assistant tool_call must be answered), with
`Meta.Denied: true` for programmatic audit.

## 5. Approvals over IPC

- S→C notification `approval.request {tool, summary}` broadcast to all
  connections; reconnecting clients get `{status:"pending"}` on resume.
- C→S `approval.respond {decision}`; at most one pending request; answering
  returns `{delivered: true|false}`.
- `turn.interrupt` closes a pending request (the waiting approver sees an
  error → "NOT executed" guidance) — an approval can never wedge a dead turn.
- `omni ipc-client -script "approve=allow_once"` drives it from any second
  client. Live-verified both directions.

## 5b. Auto-approved web fetch (SSRF boundary)

`web_fetch` is the one auto-approved network surface, so it is restricted to
public internet destinations. Its hardened HTTP client:

- resolves the hostname before connecting and refuses the request if any
  resolved address is loopback, RFC1918/ULA private, CGNAT, link-local
  (including `169.254.169.254` metadata), multicast, unspecified,
  documentation/reserved, 6to4/Teredo, or NAT64;
- dials only the already-validated literal public IP (no second DNS lookup,
  defeating DNS rebinding) and ignores environment HTTP proxies;
- applies the same dial-time check to every redirect hop, refuses redirects to
  non-http(s) schemes or HTTPS→HTTP downgrades, and caps redirects at 10;
- remains GET-only, text/JSON/XML/HTML-only and capped at 512 KiB.

Internal/local resources are intentionally not reachable through `web_fetch`;
use a dedicated local tool or an explicitly approved `run_command` instead.

## 6. Surfaces

- **chat** — `stdinApprover`: `[y] once / [a] session / [n] decline` at the
  terminal; Ctrl-C during the prompt interrupts the turn.
- **serve + TUI** — the TUI renders a red `⚠ APPROVAL …` banner in the input
  title; `y`/`a`/`n` answer, other keys are suppressed while pending.
- **run (headless)** — no approver: pre-approved calls run, everything else is
  default-denied with guidance; `-auto-approve` bypasses *asking only*.
- **any surface in `auto`** — no approval prompts; the deny-list and workspace
  confinement still apply.

## 7. Config

```json
{
  "safety": {
    "command_deny_patterns": ["nuke-the-server"],
    "approval_mode": "relaxed"
  }
}
```

Env: `OMNI_COMMAND_DENY_PATTERNS` (comma-separated regex fragments),
`OMNI_APPROVAL_MODE` (`strict|relaxed|auto`). An invalid mode fails validation
at startup with guidance.

## 8. Known limits (v0.4)

- Reads are unconfined by design; a future `allowed_roots` read policy can
  tighten this without breaking the model.
- Approval identity is "whoever is attached" — fine for single-user local
  use; multi-user needs auth (noted in DECISIONS #11).
- The deny-list is pattern-based, not an execution sandbox: it stops known
  catastrophic shapes, not arbitrary cleverness. Real isolation (JOB objects,
  seatbelt/landlock) remains future work (ROADMAP non-goal for v1.0).
- Relaxed dev workflows execute workspace-controlled code (tests, build
  scripts, Cargo build.rs, git hooks), so `relaxed` trusts the project code
  you point it at; it is not isolation from a hostile repository. MCP
  `readOnlyHint` is an advisory self-report from a user-configured server;
  missing/false hints fail closed. `auto` leaves only the deny-list and is not
  a sandbox. Prefer `strict` for untrusted code or a locked-down posture.
