# omni-harness

A speed-first, local-first AI agent harness — your own "DeepSeek Harness" / "Hermes" style stack, built around local models served by Ollama or vLLM.

**Status: 1.1.0.** The full roadmap is implemented and live-verified: Go engine (agent loop, tools, context management, safety), one JSON-RPC protocol served over stdio/TCP/HTTP, and three clients — a streaming CLI, a Rust TUI, and a web GUI. See [CHANGELOG.md](CHANGELOG.md) for the release history and [docs/ROADMAP.md](docs/ROADMAP.md) for the milestone-by-milestone story. The v1.1 hardening pass adds session-scoped grants/state, convergent compaction, transactional board updates, credential-ref round-tripping, URL-only HTTP MCP config, and regression coverage for the new paths.

## Install

You need [Go 1.22+](https://go.dev/dl/) and (for the TUI) [Rust](https://rustup.rs).

**Windows (PowerShell):**
```powershell
git clone <your-fork> omni-harness; cd omni-harness
go build -o bin/omni.exe ./cmd/omni          # the engine + CLI (one binary)
cargo build --release --manifest-path tui/Cargo.toml   # tui/target/release/omni-tui.exe
```

**Linux / macOS:**
```bash
git clone <your-fork> omni-harness && cd omni-harness
mkdir -p bin
go build -o bin/omni ./cmd/omni              # the engine + CLI (one binary)
cargo build --release --manifest-path tui/Cargo.toml   # tui/target/release/omni-tui
export PATH="$PWD/bin:$PATH"                 # or invoke ./bin/omni explicitly
```

## Configure (2 minutes)

```powershell
omni init      # writes ~/.omni-harness/config.json (never overwrites)
omni doctor    # checks endpoint, model, context window, streaming, safety, dirs
```

Point `provider.base_url` at any **OpenAI-dialect** endpoint (vLLM, LM Studio,
llama.cpp server, tensorfold) — or set `provider.backend: "ollama"` for Ollama's
native API. Leave `model` empty to auto-detect. `omni doctor` must end with
"all checks passed" before your first task.

```json
{
  "provider": { "backend": "openai", "base_url": "http://localhost:8000/v1", "model": "" },
  "engine":   { "max_steps": 25, "subagents": true },
  "safety":   { "command_deny_patterns": [], "approval_mode": "relaxed" }
}
```

Environment overrides everything: `OMNI_BASE_URL`, `OMNI_MODEL`, `OMNI_API_KEY`,
`OMNI_MAX_STEPS`, `OMNI_MAX_OUTPUT`, `OMNI_SESSIONS`, `OMNI_CONTEXT_WINDOW`,
`OMNI_COMMAND_DENY_PATTERNS`, `OMNI_APPROVAL_MODE`, `OMNI_SHOW_REASONING`,
`OMNI_SUBAGENTS`.

## First task

```powershell
omni run "Create hello.txt containing 'hi from omni', then read it back to verify."
omni chat                                  # interactive multi-turn REPL
omni serve --http 127.0.0.1:8460           # then open http://127.0.0.1:8460/ (web GUI)
omni serve --tcp 127.0.0.1:8421            # then: omni-tui.exe 127.0.0.1:8421 (Windows) / omni-tui 127.0.0.1:8421 (Linux/macOS)
```

Every surface streams tokens, tool events (`▸ run_command …` / `✓ 180ms, 9B`),
thinking (dimmed, or live with `-v`), and telemetry (`25.2 tok/s · ctx 10.6k/1.0M`).

## The safety model (read this once)

- Tools have permission levels: `read_file` read-only; `write_file` confined to
  the workspace (symlink escapes included); `run_command` **approval-required**.
- **Approval mode** (`safety.approval_mode`, env `OMNI_APPROVAL_MODE`):
  - `relaxed` (**default**) pre-approves a curated set of everyday local dev
    workflows — `go test/build/vet/fmt/list/doc`, `cargo
    test/build/check/clippy/bench/fmt/doc/metadata`, `pytest` / `python -m
    pytest|unittest`, `node --test`, the `test`/`build`/`lint`/`typecheck`/
    `check`/`format` scripts of `npm`/`pnpm`/`yarn`, `dotnet build/test`, and
    local `git add` / `git commit` without amend/fixup — plus safe top-level
    chains/pipelines whose every segment is already pre-approved (including
    PowerShell `2>$null` / `2>&1` and POSIX `/dev/null` / fd duplication, when
    harmless in the active shell). MCP tools skip the prompt only when their
    server explicitly advertises `annotations.readOnlyHint: true`.
    Unknown/risky commands, installs, publish/network actions, MCP tools
    without the hint and ambiguous shell syntax still ask.
  - `strict` restores the old ask-first posture: only the built-in read-only
    list and your `safety.command_allow_patterns` skip prompts; every MCP call
    asks.
  - `auto` never asks; the absolute deny-list and workspace confinement still
    apply. It is not a sandbox. `omni run -auto-approve` is the per-run
    equivalent.
- An **absolute deny-list** stops catastrophic commands (`rm -rf /`, `format`,
  raw disk writes, …) before anyone is even asked. Add your own via
  `safety.command_deny_patterns`.
- In `strict`/`relaxed`, anything not pre-approved pauses for a human:
  `omni chat` asks at the prompt (`[y] once / [a] session / [n] decline`), the
  TUI shows a red banner, GUI clients and `omni ipc-client -script
  "approve=allow_once"` answer over the protocol.
- Headless `omni run` has no approver: calls pre-approved by the active mode or
  lists run; the rest are refused with guidance unless you pass
  `-auto-approve` (which still cannot bypass the deny-list). With
  `approval_mode: auto`, non-denied commands never prompt in any surface.
- **Transport auth:** the 192-bit token lives in `~/.omni-harness/http-token`
  (rotate by deleting it while `serve` is stopped). `--http` is loopback-only
  unless `--tls-cert`/`--tls-key` are supplied; the first `/?token=` open sets
  an HttpOnly/SameSite=Strict (Secure under TLS) cookie and redirects to `/`.
  Cookie-authenticated writes also require `X-Omni-CSRF: 1` and a same-origin
  `Origin`; CLI clients should send `X-Omni-Token`. Raw `--tcp` is
  loopback-only and requires the same token in `initialize` (the TUI and
  `omni ipc-client -tcp` read it automatically, or use `OMNI_TOKEN`).

## Everyday features

| What | How |
|---|---|
| Sessions & resume | `omni sessions` (list with token totals, `-grep "terms"` to search transcripts, `-view <id>` to pretty-print one, `-tail N`); `omni run -resume <id> "continue"` |
| Runaway protection | `engine.max_turn_tokens` aborts a turn that generates too much (partial output kept, transcript resumable); `max_steps` bounds tool loops |
| Branch an experiment | `omni run -resume <id> -fork-at <n> "what if…"` — copies messages 0..n into a new session, source untouched |
| Skills | drop `skills/*.md` files (front-matter `description:` optional); the model sees the catalog and loads full text via `load_skill` |
| Sub-agents | the model delegates self-contained subtasks via its `task` tool; children cannot recurse and share the same approvals |
| MCP servers | add `"mcp": { "filesystem": { "command": "npx", "args": ["-y", "@modelcontextprotocol/server-filesystem", "C:/data"] } }` — their tools appear as `filesystem.*`; every tool is gated (fail closed), and relaxed mode skips the prompt only for tools the server explicitly marks `readOnlyHint: true` |
| Long-running commands | `run_command(background:true)` → job id → `job_output` poll / `job_kill`; jobs survive Ctrl-C |
| Context management | automatic: calibrated token estimates, auto-discovered context window, whole-turn compaction with model-written rolling summaries (recorded in the transcript) |
| Telemetry | per-step tok/s and context-used vs window in every surface |
| Workspace instructions | drop an `omni.md` in the workspace root (+ optional `~/.omni-harness/instructions.md`) — always loaded into the system prompt, no loading step |
| Editing & search | the model edits with literal `edit_file` (cheap, exact-match) and finds things with read-only `grep`/`glob` — no approval needed to look; every file change shows a **diff preview** before it lands |
| Fewer approval prompts | `approval_mode: "relaxed"` (default) pre-approves curated daily dev workflows (`go test`, `cargo check`, `pytest`, `npm run build`, `dotnet test`, `git add`/`commit`, …) and safe chains/pipelines of trusted commands; read-only lookups (`dir`, `cat`, `git status`, `--version`, …) stay pre-approved behind a chain guard (`dir > x` still asks); add your own single-command shapes via `safety.command_allow_patterns`; the deny-list still wins over everything. `"strict"` restores ask-first for all of it; `default_allow_readonly: false` disables only the look-only list |
| Process sandbox | every command runs in a Job Object — spawned trees die with their command (kill-on-close), per-process memory cap; `safety.sandbox: false` to disable |
| Web lookups | the model fetches **public** pages with the read-only `web_fetch` tool — no approval, no curl; text/JSON only; loopback/private/LAN/link-local/metadata/reserved destinations and HTTPS→HTTP redirect downgrades are refused at dial time (also across redirects; DNS is pinned to the validated public IP) |
| Review mode | `safety.review_edits: true` routes file edits through approval with the diff shown in the prompt/banner |
| Projects/workspaces | `"projects": { "alpha": "C:/path/to/alpha" }` — add/switch directly in the GUI sidebar (or manage in Settings → Projects; config remains supported); each workspace has its own sessions, `omni.md`, and tool root; the active project's badge shows cards waiting in Review and clicking it opens the board |
| Kanban board + workers | every workspace has a board (`.omni/board.json`); the model tracks work with board tools, and **▶ worker** on a GUI card spawns a detached agent that claims the card, does the work in its own session, and parks it in review (cap: `agents.max_workers`; auto-pickup: `agents.auto_pickup`; daily spend cap: `agents.daily_token_cap`; stale claims auto-release after `agents.claim_timeout_minutes`) |
| Durable teammates | the model can spawn **named** agents (`spawn_agent` with a `name`) and message them again later (`send_agent`) — multi-turn persistent agents that remember their own transcripts; listed live in the sidebar's Teammates section |
| MCP servers | stdio servers (`command`+`args`, e.g. filesystem, fetch, git, memory) **or remote HTTP servers** (`"url"`, optional `"headers"`); tools appear as `name.*` with fail-closed approvals (`strict` asks for every MCP call; `relaxed` auto-approves only server-declared `readOnlyHint: true` tools); `api_key_ref` reads the Windows Credential Manager, or on Linux/macOS the environment variable `OMNI_SECRET_<UPPERCASED_REF>` (for example `omni:openai` → `OMNI_SECRET_OMNI_OPENAI`) instead of plaintext config |
| Web GUI | `omni serve --http 127.0.0.1:8460` — app shell with projects/teammates/sessions sidebar (responsive drawer on narrow screens), task-titled sessions, guided empty state, centered live-Markdown chat, Send/Stop with per-session running state, approval queue with clear full-detail actions, searchable tools/MCP settings with accessible dialog focus handling, and a kanban board showing worker notes, inline status/errors and retry for stalled cards; token auth on first open |
| Background jobs, live | started with `background:true`, output streams into every surface (`[job-001] …`) while the job runs; `job_output`/`job_kill` from the model |
| Input comfort | chat: trailing `\` for multi-line prompts, `/history` + `/h<N>` recall; TUI/GUI: ↑/↓ recall; GUI: session dropdown + New |

## Platform notes (Linux / macOS)

- The Go core cross-compiles and the full Go test binaries compile for Linux.
  Run the native suite on Linux before relying on it:
  ```bash
  gofmt -l cmd internal          # should print nothing
  go vet ./...
  go test ./... -timeout 600s
  cargo test --manifest-path tui/Cargo.toml
  cargo build --release --manifest-path tui/Cargo.toml
  ```
- `scripts/check.ps1` and `scripts/release.ps1` are Windows/PowerShell-specific;
  the GitHub workflow currently runs on `windows-latest`. On Linux run the
  commands above manually. `scripts/release.ps1` does not produce Linux
  artifacts.
- **Process sandbox:** the Job Object sandbox is Windows-only. On Linux/macOS
  `safety.sandbox` is currently a no-op: `safety.max_process_memory_mb` is
  ignored, and timeout/kill terminates the direct `sh` process, so detached
  grandchildren of an approved command may survive. The approval, deny-list,
  allow-list and workspace-confinement gates still apply. `omni doctor`
  reports the sandbox as unavailable on these platforms.
- `api_key_ref` resolves on Linux/macOS through environment variables such as
  `OMNI_SECRET_OMNI_OPENAI`; export them in the service/user environment before
  starting `omni serve`.
- `omni-tui` and `omni ipc-client -tcp` read `~/.omni-harness/http-token`
  automatically (or `OMNI_TOKEN` if set). Raw `--tcp` is loopback-only and
  token-authenticated; Unix sockets rely on local filesystem permissions.
- Cross-process locks for board/spend state use atomically created `.lock`
  directories and work on Linux; lock recovery assumes operations finish
  within about 30 seconds.

## Evals (the regression gate)

```powershell
omni eval                     # runs evals/*.json against your endpoint
powershell -File scripts/check.ps1   # the full pre-release gate (fmt/vet/tests/conformance/TUI/evals)
```

Scenarios are JSON: a task, optional file setup, and scripted checks
(`file_exists`, `file_contains`, `session_contains`, `tool_used`, `steps_within`).
The same scenarios replay under any adapter or model.

## Troubleshooting

| Symptom | Fix |
|---|---|
| `could not reach the model server` | endpoint down or wrong `base_url` — run `omni doctor`; for Ollama, `ollama serve` must be running |
| `model server rejected the request … tool calling` | serve vLLM with `--enable-auto-tool-choice --tool-call-parser hermes`; for Ollama, pick a tool-capable model family (qwen, llama3, mistral) |
| `run_command … requires user approval, but no approver is available` | headless has no approver and the command is not on the active mode's pre-approved list — use `omni chat`/`omni serve`, add a narrow `safety.command_allow_patterns` entry, or run with `-auto-approve` |
| `outside the workspace` | writes are confined; move the target into the workspace or work inside it |
| compaction disabled ("no context_length") | set `engine.context_window` in the config |
| Go commands fail with temp-dir access denied | `go` needs a writable `TMP`/`TEMP`; or use `scripts/check.ps1`, which sets one |

## Architecture in one paragraph

One Go core process owns everything stateful — the agent loop, tools, context,
sessions, providers — and speaks a versioned JSON-RPC protocol (newline frames
over stdio/Unix-socket/TCP; the same Handler over HTTP `POST /rpc` + SSE
`/events` for the GUI). Every UI is a replaceable pure client: kill it
mid-turn, reconnect, and the same live session keeps streaming. Transcripts are
append-only JSONL recording exactly what the model saw. Details:
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), with design specs under
[docs/specs/](docs/specs/) and every irreversible choice logged in
[docs/DECISIONS.md](docs/DECISIONS.md).

## Documentation map

| Doc | What it covers |
|---|---|
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Layers, process model, protocol, transports, data flow |
| [docs/ROADMAP.md](docs/ROADMAP.md) | Milestones v0.0 → v1.0 with acceptance criteria |
| [docs/DECISIONS.md](docs/DECISIONS.md) | The decision log (language split, safety, transports, …) |
| [docs/specs/agent-loop.md](docs/specs/agent-loop.md) | The core loop, message model, error-as-guidance rules |
| [docs/specs/providers-local.md](docs/specs/providers-local.md) | Adapter design + the conformance suite |
| [docs/specs/context.md](docs/specs/context.md) | Token estimation, calibration, compaction |
| [docs/specs/safety.md](docs/specs/safety.md) | Permissions, confinement, deny-list, approvals |
| [docs/specs/depth.md](docs/specs/depth.md) | Sub-agents, skills, session search & fork |
| [CHANGELOG.md](CHANGELOG.md) | Release history |
