# Changelog

All notable changes to omni-harness. Dates are 2026.

## Unreleased (1.1 line)

### Added
- **Relaxed approval mode (new default) — prompt-fatigue round** —
  `safety.approval_mode` / `OMNI_APPROVAL_MODE` now selects `relaxed`
  (default), `strict`, or `auto`. `relaxed` pre-approves a curated set of
  everyday local dev workflows (`go test/build/vet/fmt/list/doc`, `cargo
  test/build/check/clippy/bench/fmt/doc/metadata`, `pytest` / `python -m
  pytest|unittest`, `node --test`, `npm`/`pnpm`/`yarn` `test`/`build`/`lint`/
  `typecheck`/`check`/`format` scripts, `dotnet build/test`, and local
  `git add` / `git commit` without amend/fixup), safe top-level chains and
  pipelines whose every segment is already built-in trusted, platform-matched
  benign output discards (`/dev/null` in POSIX sh, `$null` in PowerShell) and
  `2>&1` fd duplication, and MCP tools whose server
  explicitly declares `annotations.readOnlyHint: true`. Dangerous flags
  (arbitrary `-exec`/`-toolexec`/`--config` runner overrides, output/profile
  escapes), installs, publishing, network git, unknown scripts, ambiguous
  shell syntax and MCP tools without a true hint still prompt (or headless-
  deny). `strict` keeps the previous ask-first posture; `auto` never asks and
  leaves only the absolute deny-list. `omni init`/`omni doctor`/Settings show
  the mode. Also fixed: shell deny/allow lists now apply only to
  `run_command`, never to an MCP or custom tool that happens to have a
  `command` argument.
- **Durable named teammates (multi-agent arc completion)** — spawn agents
  with a **name** (from chat via `spawn_agent`'s `name` parameter, from the
  GUI, or the new `agent.spawnNamed` RPC) and they become **persistent and
  addressable**: message them again any time with the `send_agent` tool or
  the new `agent.send` RPC, and each message starts a new turn on the same
  transcript — they remember every previous exchange. A **Teammates
  sidebar section** lists them with live running dots (click to open their
  session); the roster updates via a `teammates.updated` notification.
  Duplicate names are refused with the known-names list, sends are
  non-blocking and refused while the teammate's turn runs, and all worker
  caps/spend caps apply. Verified live: two turns in one session, follow-up
  honored, file created by the teammate.
- **MCP HTTP transport** — remote MCP servers connect over streamable HTTP
  (`"mcp": { "name": { "url": "https://…/mcp", "headers": {…} } }`): no
  child process, plain-JSON or SSE-framed replies both handled, custom
  headers supported (auth), unreachable endpoints fail at handshake with
  actionable guidance. Tested against in-process HTTP servers (plain JSON
  + SSE framing + header passthrough).
- **Credential-Manager keys (`api_key_ref`)** — API keys can live in the
  Windows Credential Manager instead of plaintext config:
  `"provider": { "api_key_ref": "omni:openai" }` (create with
  `cmdkey /generic:omni:openai /user:anything /pass:sk-…`); model profiles
  support it too. Resolution happens at provider construction with
  actionable guidance when a credential is missing. Non-Windows resolves
  `OMNI_SECRET_<NAME>` environment variables.
- **Delegation feedback: `agent_result` tool + completion announcements** —
  the loop on spawned sub-agents is closed: the main agent can now poll a
  spawned agent's result with `agent_result` (session id from `spawn_agent`;
  returns status, tool-call count, token spend, and the final answer), and
  when a spawned agent finishes, a **completion announcement is appended to
  the parent session's transcript** (system-role, so the next turn sees it
  naturally). `agent_result` only reads sessions *this server spawned* —
  arbitrary session ids are refused. Spawned sessions are tracked in a
  handler registry (agents, model-spawned agents, and board workers).
- **Session pruning** — `omni sessions -prune N` deletes transcripts older
  than N days; **dry run by default** (lists candidates, deletes nothing —
  `-yes` required to actually delete); **board-linked sessions are always
  kept**. Verified live: dry run leaves files untouched, `-yes` deletes.
- **`spawn_agent` tool (model-driven sub-agents)** — the main agent can now
  spawn detached sub-agents itself, from chat: "spawn a sub-agent to
  research X while you do Y" just works. The tool routes through the same
  serve-side path as GUI spawns (slot cap, spend cap, session-routed
  notifications), refuses too-vague tasks, degrades to guidance in modes
  without a spawner (CLI), and the spawned agent's own tool calls remain
  fully gated. Verified live: model spawned a worker that completed its
  task unattended.
- **Fixed**: the composer model dropdown hid itself when no model *profiles*
  were saved, making an auto-discovered model look unconfigured — it is now
  always visible showing the current model (profiles appear as switch
  options beneath it).
- **Composer toolbar (inspired by your video): model dropdown, thinking
  dropdown, spawn agent** — the model quick-switcher moved from the topbar
  into the composer row (like modern chat UIs); a **thinking dropdown**
  (default / low / medium / high) applies reasoning effort **per turn** —
  openai-dialect endpoints get `reasoning_effort`, Ollama maps it onto
  `think` (off actually disables thinking there), adapters without support
  proceed with the default; and a **🤖 spawn agent** button runs the
  composer text in a detached sub-agent session (same slot cap, spend cap,
  and session-routed notifications as board workers). Thinking choice
  persists per browser.

### Changed
- **GUI chat readability 2 (field feedback)** — tool plumbing no longer
  renders as chat rows: each burst of tool calls collapses into **one
  collapsible activity line** ("⚙ 3 tool calls · 2m19s · 31.1k/1.8k tok")
  whose details (calls, durations, previews) expand on click; a **running
  indicator** (pulsing chip in the topbar + animated activity line) shows
  the turn is alive; the "turn done" bookkeeping line and the new-session
  id row are gone (failures/interrupts still announce themselves); fixed
  the tool-done event omitting the tool name (rendered as "✓ undefined").

### Changed
- **GUI polish 2 (production look)** — the sidebar now carries only
  navigation (projects, sessions, recent); the read-only tools list moved
  into a searchable **Tools** tab in settings (full descriptions, permission
  badges) alongside the MCP tab; **chat is bubble-styled** (your messages
  accent-right, omni bordered-left) with code blocks that show their
  language and a working copy button; the composer is a **multiline
  textarea** (Enter sends, Shift+Enter newline, auto-grow, ↑ history when
  empty); Escape closes the modal / leaves the board; refined dark theme
  (scrollbars, focus rings, board cards with column accent stripes, spend
  chip in the topbar). `omni serve` no longer refuses to start when the
  auth token cannot be persisted — it falls back to an ephemeral token
  (printed at startup) instead.

### Added
- **Tier-A production guardrails** — a **daily token cap**
  (`agents.daily_token_cap`; per-workspace counter at `.omni/spend.json`,
  resets at local midnight) pauses new turns and worker dispatch when
  today's aggregate is spent, with clear guidance; optional **cost
  display** via `price_per_mtok` (per model profile or a default) shown in
  settings; a **stale-claim reaper** (`agents.claim_timeout_minutes`,
  default 30) auto-releases board claims whose worker is gone back to todo
  with an explanatory note (actively running workers are never reaped;
  reaper runs on every dispatch tick and the 1-minute ticker, independent
  of auto-pickup); **GUI notifications** — a desktop toast (Notification
  API, graceful when denied) when a card reaches review or a background
  worker errors, and a review-count badge on the active project.
- **Production-readiness round** — `omni serve` shuts down **gracefully**
  (first Ctrl-C drains running turns up to 10s, second forces; sessions
  closed; `--pidfile` for service managers); a **structured event log** at
  `<workspace>/.omni/events.jsonl` (turns, tool calls, workers, dispatch;
  rotates at 5 MB; `OMNI_EVENTS=0` disables); **config validation** with
  precise errors at startup and via `omni config check` (unknown top-level
  sections warn, not dropped); **worker quality**: per-card model
  directives (`model:<profile>` note → worker runs on that saved profile,
  graceful fallback with a warning if unconfigured) and worker budgets
  (`agents.worker_max_turn_tokens` default 20000, `worker_max_steps`
  default 20); **release engineering**: `scripts/release.ps1` builds
  stamped binaries + SHA256SUMS, RELEASE-NOTES-v1.1.md.
- **Kanban board + worker agents (multi-agent)** — every workspace has a
  file-backed board (`<workspace>/.omni/board.json`; backlog → todo →
  in-progress → review → done). The model reads and updates it with
  `board_list`/`board_add`/`board_move`/`board_note` (board mutations are
  prompt-visible in the system prompt and broadcast `board.updated` to the
  GUI); the GUI has a **board pane** (chat|board toggle: columns, add card,
  move, open the linked session). **▶ worker** on a card spawns a detached
  worker agent: it claims the card (→ in-progress), runs in its own session
  with the card as instructions, and moves it to review when done — bounded
  by `agents.max_workers` (default 3), approvals still session-routed, no
  worker spawning workers. Verified live: a worker created the requested
  file and parked the card in review with a verification note.
- **Saved model profiles + quick switcher** — define multiple endpoint+model
  presets in the GUI (`"models"` in config: name → backend/base_url/model/
  optional api key), switch between them from a **dropdown in the topbar**
  or the Model tab (Use/Remove, active badge, keys stored but never echoed
  back). Switching is **probed first** (unreachable endpoints are rejected
  before engines are touched), applied **live to every workspace engine**,
  and persisted; the active preset is detected by matching the provider
  fields, so existing configs without `models` keep working unchanged.
- **GUI settings menu** — a gear button in the sidebar opens a tabbed modal:
  **Model** (picker populated by live model discovery from the endpoint's
  `/models`, base-URL field, live apply across all workspace engines),
  **Projects** (add with validation — name uniqueness, absolute existing
  path; remove; default is reserved), **MCP** (per-server sampling toggles,
  command + tool counts), **Safety** (read-only view of the sandbox /
  read-only-allowlist / review-edits state — those stay in the reviewed
  config file by design). Backed by `settings.*` capability RPCs; changes
  persist to `~/.omni-harness/config.json` (unknown top-level keys
  survive; a persist failure keeps the in-session change and says so).
- **Projects/workspaces** — configure named workspaces
  (`"projects": { "alpha": "C:/path/to/alpha" }`) and switch between them
  from the GUI sidebar (**projects** section) or the new
  `workspace.list`/`workspace.switch` RPCs. Each workspace gets its own
  engine (built lazily on first switch), its own session store
  (`<path>/.omni/sessions`), its own `omni.md` instructions, and its own
  tool root — session ids route to their owning workspace regardless of
  which is active. Verified live: per-store isolation and per-workspace
  instructions. Costs documented: MCP servers are re-registered per
  workspace engine.
- **GUI overhaul: modern app shell** — the web GUI is now a full application
  layout like contemporary harness UIs: a **left sidebar** (brand + model
  chip, open **sessions**, **recent** sessions, **tools** with permission
  badges, **MCP servers** with tool counts and sampling state, endpoint
  footer), a centered chat column with a slim **topbar** (session chip,
  tok/s, context-usage meter) and a rounded composer. Still one embedded
  page: zero dependencies, no build step, no assets on disk; the sidebar
  catalog is injected at serve time (`window.__OMNI_TOOLS__`), no new RPC.
- **OS process sandbox** — every `run_command` process (foreground and
  background jobs) runs inside a Windows Job Object: **kill-on-close reaps
  the whole spawned tree** when the command completes, is interrupted, or is
  `job_kill`ed, plus a per-process memory cap (default 2048 MB, config
  `safety.max_process_memory_mb`). Suspended-creation closes the
  spawn-escape race; degraded assignment runs unsandboxed with a note (the
  policy gate is unaffected); `OMNI_SANDBOX=0` disables. Threat model and
  honest non-goals in `docs/specs/sandbox.md`. Verified live: `job_kill`
  after a detached `Start-Process` left **zero** stray processes.
- **Multi-session serve + HTTP auth** — `omni serve` now keeps any number of
  sessions open at once (per-session turn state and approvals; turns on
  different sessions run concurrently, engine listeners are per-turn, every
  notification is session-tagged `sessionId`); the web GUI gets **session
  tabs** (+ opens another session, per-tab history and input recall);
  `omni serve --http` now **requires a token** (printed at startup,
  persisted under `.omni/http-token`; first open with `?token=…` sets a
  cookie, CLI clients use the `X-Omni-Token` header; wrong/missing → 401
  with guidance).
- **Async pre-compaction** — when the context estimate crosses ~80% of the
  keep budget, a background summarization of the evictable prefix starts
  (never blocking the turn); the next real eviction uses the cached summary
  instantly — no 10-20s mid-turn summarizer stall. Snapshot semantics with a
  staleness guard (changed history discards the cache and rebuilds);
  `Listener.PreCompacted` / CLI dim line report readiness.
- **Tier-2 QoL round** — `omni sessions -view <id>` (pretty transcripts: roles,
  tool calls with timing, denial markers, auto-compaction summaries, token
  totals; `-tail N` for the last N messages) and an in/out token column in
  `omni sessions`; **per-turn token budget** (`engine.max_turn_tokens` / env
  `OMNI_MAX_TURN_TOKENS`) that aborts runaway turns mid-generation with
  partial output kept (protocol `turn.complete{reason:"budget"}`); a
  **hand-rolled markdown renderer** in the web GUI (fenced code, code spans,
  bold/italic, headings, lists — HTML-escaped, no dependencies, no build step).
- **MCP round 2: reconnect-with-backoff + live community-server verification** —
  a crashed server reconnects transparently on the next tool use (capped 3
  attempts, exponential backoff; exactly-one-restart covered by test);
  `omni doctor` now runs a **live handshake probe** per configured server
  (start → initialize → tools/list → shutdown, with duration and tool count);
  verified live against the official `@modelcontextprotocol/server-everything`
  (13 tools): handshake + in-session `everything.echo` call returned
  `Echo: in-session-mcp`.
- **MCP sampling** — servers may request LLM sampling (`sampling/createMessage`)
  when opted in per server (`mcp.servers.<name>.sampling: true`; default
  **refused**, fail closed). Answered via the configured provider (server's
  `systemPrompt` honored, `maxTokens` capped at 4096), with a serialized write
  path fixing a latent concurrent-write race, and clean JSON-RPC errors so
  servers degrade when sampling is off.

### Fixed
- **MCP sampling config flag was never wired** — `mcp.servers.<name>.sampling`
  existed in the schema but did nothing; it now installs a provider-backed
  sampler (server `systemPrompt` honored, `maxTokens` capped at 4096) and
  `omni doctor` shows "sampling ON". Verified end-to-end: a server's
  `sampling/createMessage` was answered by the live model.
- **MCP server `env` config was ignored** — `Start()` accepted `Env` but never
  applied it to the child process; npx-based servers in restricted
  environments (npm cache EPERM) now work via
  `env: { "npm_config_cache": "…writable path…" }`.
- **`session.resume` deadlock** (the GUI session-picker hang): a second
  `h.mu.Lock()` inside the resume critical section self-deadlocked every
  protocol-level resume since v0.4 — nothing had driven that exact path until
  the picker. Lock sections are now explicit, the pending-approval notice
  broadcasts outside the lock, and `session.Load` **skips torn trailing lines**
  (kill-mid-write crash recovery) instead of refusing the transcript.
- **GUI null-session window on reload**: boot now auto-resumes the most recent
  session (reload-and-continue is the default; New creates one), the header
  always shows the current session id, and submit can never send a null
  session.

### Added
- **MCP client support (round 1)** — configure `mcp.servers` in the config and
  their tools join the toolbox as `<server>.<tool>` (JSON-schema passthrough,
  text results, `isError` → guidance, fail-closed approval-required, crash →
  fail-fast guidance, stderr per-server logs, doctor checks). Verified live
  against an in-repo fake MCP server; community-server verification next.
- **Workspace instructions (`omni.md`)** — an `omni.md` in the workspace root plus
  `~/.omni-harness/instructions.md` are automatically prepended to the system
  prompt on every session (capped at 12k chars). Always-on guidance; no loading step.
- **Multi-line chat input** — a trailing `\` continues the prompt on the next line.
- **Input history** — chat: `/history` + `/h<N>` recall (tasks only; slash commands
  are never recorded); TUI: ↑/↓ recall; GUI: ↑/↓ recall.
- **GUI session picker** — a session dropdown (+ New button) in the GUI header;
  switching replays the resumed session's snapshot into the transcript.
- **`web_fetch` tool** (read-only, no approval) — HTTP GET of text/JSON pages,
  size-capped; the model no longer needs curl (and an approval) for web lookups.
- **Built-in read-only command allow-list** (default on) — `dir`/`ls`,
  `type`/`cat`/`Get-Content`, `grep`/`rg`/`Select-String`/`findstr`, `git
  status/diff/log/show/branch/remote/tag`, `whoami`/`hostname`, `--version`
  checks run headless without prompting. Guarded: commands containing pipes,
  redirects, or chains (`dir > x`, `cat a | Set-Content b`, `a; del b`) never
  match. Disable with `safety.default_allow_readonly: false` (env
  `OMNI_DEFAULT_ALLOW_READONLY=0`).
- **Diff previews for file changes** — before `write_file`/`edit_file` runs, every
  surface shows a unified diff of what will change (CLI dim block, TUI `◇ diff`,
  GUI `◇ diff` block). With `safety.review_edits: true` (env
  `OMNI_REVIEW_EDITS`), file edits additionally route through the approval flow
  with the diff embedded — chat prints it above the prompt, GUI/TUI show it with
  the banner. Headless + review_edits = refused with guidance.
- **Streaming background-job output** — job logs tail into the notification
  stream (`job.output`), rendered live in the CLI (`[job-001] line`), TUI, and
  GUI while the job runs.
- **`edit_file` tool** — literal search/replace editing (token-cheap vs whole-file
  rewrites): exact-match semantics, `replace_all`, workspace-confined, read-gate,
  guidance errors for not-found/ambiguous matches.
- **Command allow-list** — `safety.command_allow_patterns` (+`OMNI_COMMAND_ALLOW_PATTERNS`):
  pre-approved command shapes run without the approval prompt in every mode.
  Gate order is deny-list → allow-list → session grants → approver; deny stays absolute.
- **`grep` / `glob` tools** (read-only) — regex content search with `include` filters
  and numbered `file:line` matches; path search with `**` support, newest-first,
  capped output. Both skip VCS/build/dependency directories.

### Changed
- Builtin toolset is now read/write/edit/grep/glob/web_fetch/run_command/job_output/job_kill;
  the system prompt and every surface pick up the new tools automatically.
- `Listener` gained `Preview` and `JobOutput` (protocol additions are additive:
  `tool.event{phase:"preview"}`, `job.output`).

## 1.0.0-rc1 — 2026-11-11

First release candidate: the full v0.0→v0.7 roadmap implemented, live-verified,
and packaged for hand-off.

### Added
- **Telemetry** — per-step tok/s (EMA) and context-estimate-vs-window on every
  surface: CLI run/chat summaries, TUI status bar, GUI header (`usage`
  notification, additive to protocol v1).
- **First-run UX** — `omni init` (config template), `omni doctor` (endpoint,
  model, context window, streaming round-trip, deny patterns, sessions dir,
  skills), `omni version`.
- **Web GUI** — `omni serve --http`: embedded single-file vanilla-JS client
  over `POST /rpc` + `GET /events` (SSE); streaming transcript, tool events,
  approval banner; zero dependencies, no build step.
- **Background jobs** — `run_command(background:true)` + `job_output`/`job_kill`;
  detached processes with file-backed logs; survive turn interrupts.
- **Eval harness** — `omni eval` runs scenario JSON (task + setup + scripted
  checks) against any provider; four example scenarios; replayable across
  adapters/models.
- **Depth (v0.6)** — `task` sub-agents (fresh context, no recursion, shared
  approvals), skills (catalog + `load_skill`), `omni sessions -grep`,
  `-fork-at` branching.
- **Safety (v0.4)** — permission levels, workspace confinement with
  symlink-escape checks, absolute command deny-list, human approval flow over
  IPC/chat/TUI, headless default-deny.
- **Context management (v0.2)** — calibrated token estimation, auto context
  window, whole-turn compaction with model-written rolling summaries.
- **Providers (v0.5)** — OpenAI-dialect adapter (vLLM/LM Studio/tensorfold) +
  Ollama native adapter behind a 6-scenario conformance suite.
- **Split architecture (v0.3)** — Go engine + JSON-RPC protocol (stdio/UDS/TCP)
  + Rust/ratatui TUI as a pure protocol client.

### Verified
- Live end-to-end against GLM-5.3-Flash: file work, compaction recall,
  reconnect mid-turn, approval flows, sub-agents, skills, fork semantics,
  evals (4/4), HTTP+SSE with approvals.
- Gates: `go test ./...` (conformance included), `go vet`, `gofmt`, Rust tests.

## 0.x line

v0.0 bootstrap → v0.1 CLI → v0.2 context → v0.3 IPC+TUI → v0.4 safety →
v0.5 providers → v0.6 depth → v0.7 GUI/jobs/evals. Details in docs/ROADMAP.md
and docs/DECISIONS.md.
