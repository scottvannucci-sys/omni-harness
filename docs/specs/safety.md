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
| approval-required | `run_command` | deny-list → grants → human approver |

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
  mode — including headless default-deny.
- **Built-in read-only list (v1.1, default on)**: a curated set of look-only
  shapes is pre-approved automatically — `dir`/`ls`/`Get-ChildItem`,
  `type`/`cat`/`Get-Content`, `grep`/`rg`/`Select-String`/`findstr`/`head`/`tail`,
  `git status/diff/log/show/branch/remote/tag`, `where`/`which`/`Get-Command`,
  `whoami`/`hostname`, and `--version` checks. Two hard guards:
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
- The gate order is
  **deny-list → allow-list → built-in read-only → session grants → approver →
  headless default-deny**: deny is absolute and can never be overridden. Allow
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

1. deny-list (absolute),
2. allow-list (v1.1 — pre-approved command shapes skip the prompt),
3. session grants (`allow_session` keyed by tool name; cleared on
   `ClearGrants()` — chat sets fresh grants per invocation),
4. headless default-deny when no approver is installed — guidance names the
   three ways to get decisions (`chat`, `serve`, `run -auto-approve`),
5. the approver. Turn suspension honors `ctx` cancellation: interrupting
   while waiting records `…the action was NOT executed` and returns
   `ErrInterrupted`.

**Review-edits mode (v1.1)**: with `safety.review_edits: true`, `write_file`
and `edit_file` additionally pass through this flow — the `ApprovalRequest`
carries the target path and a capped unified diff, so the human reviews what
will change. Headless + review_edits refuses with guidance; default (off) is
preview-only: every surface still shows the diff via `tool.event
{phase:"preview"}` before the tool runs, without asking.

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
- **run (headless)** — default-deny; `-auto-approve` bypasses *asking only*.

## 7. Config

```json
{ "safety": { "command_deny_patterns": ["nuke-the-server"] } }
```

Env: `OMNI_COMMAND_DENY_PATTERNS` (comma-separated regex fragments).

## 8. Known limits (v0.4)

- Reads are unconfined by design; a future `allowed_roots` read policy can
  tighten this without breaking the model.
- Approval identity is "whoever is attached" — fine for single-user local
  use; multi-user needs auth (noted in DECISIONS #11).
- The deny-list is pattern-based, not an execution sandbox: it stops known
  catastrophic shapes, not arbitrary cleverness. Real isolation (JOB objects,
  seatbelt/landlock) remains future work (ROADMAP non-goal for v1.0).
