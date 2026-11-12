# omni-harness — Roadmap

Each milestone has a ship criterion — "done" means a human used it, not that code exists.

## v0.0 — Bootstrap (first week)
- [ ] `go.mod`, `cmd/omni` builds; `make test` green; CI runs it.
- [ ] Provider interface + **vLLM adapter only** (OpenAI dialect, the superset — see
      docs/specs/providers-local.md for why vLLM precedes Ollama).
- [ ] Agent loop per docs/specs/agent-loop.md with 3 tools: `read_file`, `write_file`,
      `run_command` (exec, timeout, output cap; no sandboxing yet).
- [ ] JSONL session store; `omni run "task"` headless.
- **Ship criterion:** a fresh model session reads a file, edits it, verifies with a
  command — end to end, one turn chain, against a local vLLM endpoint.

## v0.1 — Honest CLI
- [x] Streaming REPL (`omni chat`): token deltas live; Ctrl-C = soft interrupt at
      tool boundary (history preserved, session resumable) — interrupt path covered
      by an engine test that cancels mid-tool.
- [x] Tool events in the stream (`▸ run_command …`, `✓ 180ms, 9B`).
- [x] Config file (`~/.omni-harness/config.json`) + env (base URL, model, max steps,
      output caps, sessions dir), merged defaults < file < env.
- [x] Session resume: `omni run -resume <id>` / `omni chat -resume <id>` / `/resume`,
      `omni sessions` list.
- **Ship criterion (met):** multi-tool tasks are comfortable to watch; sessions can be
  interrupted (tested) and resumed (live-verified cross-turn) without losing the
  transcript.

## v0.2 — Context management (the quality milestone)
- [x] Token accounting: heuristic estimator calibrated against provider-reported
      `prompt_tokens` (clamped EMA); system prompt + tool definitions counted as
      fixed overhead (live-measured: they dominate small prompts).
- [x] Tool-output truncation with a "truncated, here's how to see more" suffix
      (shipped in v0.0 `tools.Cap`; unchanged).
- [x] History compaction: whole-turn eviction with step-level fallback, tool
      call/result pairs never split, model-written rolling summary (previous
      summary passed forward; naive deterministic fallback; transcript-recorded
      as first-class `Meta.Summary` messages). Context window auto-discovered
      from `/models` or set via config/env.
- **Ship criterion (met, live-verified):** a session forced through repeated
  compactions (tiny window) still recalled seeded facts (codeword/dates/site)
  that existed only inside evicted messages — the model reproduced them before
  any file read, proving they came from the rolling summary.

## v0.3 — IPC + Rust TUI (the hybrid milestone)
- [x] JSON-RPC server (stdio, Unix socket, loopback TCP) per ARCHITECTURE §3, with
      the `initialize` protocol handshake, idempotency-keyed turn submit, broadcast
      turn streams, and 8 KB wire caps. Reference Go client + `omni ipc-client`
      scriptable debug tool.
- [x] Rust crate `tui/` (windows-gnu toolchain, workspace-local): ratatui/crossterm;
      connects over TCP; session picker (↑/↓, newest first, [new]); streaming
      transcript with tool events and compaction notices; input box; Ctrl-C soft
      interrupt; Esc quit; `--probe` headless mode. RPC layer unit-tested against
      a fake server; app renders pure protocol state.
- [x] Ship criterion (live-verified): `omni serve --tcp` + two clients — client 1
      killed mid-turn (during a 20 s sleep), client 2 reconnected via
      `session.resume` and watched the *same* turn finish (sleep result, file
      append, verification, `turn done`, 31.9 s); a third client interrupted a
      live turn via `turn.interrupt` (clean guidance + `turn interrupted`).

## v0.4 — Safety model
- [x] Permission levels per tool (read-only / workspace-write / approval-required),
      failing closed for undeclared tools.
- [x] Workspace confinement for writes; absolute-path + traversal + symlink-escape
      checks (`Env.Constrain`); refusals are guidance.
- [x] Approval prompts: engine `Approver` (allow-once / allow-for-session /
      deny-with-guidance), session grants cleared per session, headless
      default-deny (`omni run -auto-approve` bypasses asking only).
- [x] `run_command` deny-list gates: built-in catastrophic-shape patterns +
      config/env user patterns; the gate is absolute (runs before grants and
      any approver).
- [x] Approvals over IPC (`approval.request` broadcast / `approval.respond`),
      chat stdin prompts ([y]a/n), TUI approval banner (y/a/n keys).
- **Ship criterion (met, live-verified):** a deny-listed command (forced via a
  user pattern so the model could not self-refuse first) was stopped by default,
  recorded as a denied tool result, and the model adapted by proposing a
  different approach instead of retrying; allow-once and deny decisions were
  exercised across two IPC clients (approve in client B, turn continues in
  client A), and chat approvals answered at the terminal.

## v0.5 — Ollama adapter + adapter conformance suite
- [x] Ollama native adapter (`/api/chat` NDJSON, thinking + tool mapping, usage
      mapping, keepalive, `/api/tags` model resolution, `/api/show` context
      window) behind the existing Provider interface — zero engine changes.
- [x] Provider conformance suite (6 scripted scenarios) wired into `go test`:
      fake reference driver, OpenAI-dialect synthetic (S1–S6 incl. retry),
      Ollama synthetic (S1–S5; S4 unreachable — server parses arguments).
      Guarded live smoke (`OMNI_LIVE_BASE_URL`/`OMNI_LIVE_MODEL`), passed
      against GLM-5.3-Flash.
- **Ship criterion (met):** adding an adapter = implementing the interface +
  passing the suite, zero engine changes — demonstrated by Ollama landing
  engine-untouched and the suite running on every test pass. Live-verification
  against a real Ollama instance is pending (none reachable; fixture-verified —
  run `OMNI_BACKEND=ollama OMNI_BASE_URL=http://<host>:11434 omni run ...` when
  one is available).

## v0.6 — Depth
- [x] Sub-agents (`task` tool): fresh context + own saved transcript, result as one
      message; no recursion (child registry excludes `task`); child approvals ride
      the parent's approver; calibrator shared by pointer (vet-caught copy bug fixed).
- [x] Skills: markdown packs (workspace `skills/` shadowing `~/.omni-harness/skills`),
      catalog in the system prompt, `load_skill` on demand — catalog+tool registered
      together (live lesson: catalog-without-tool caused a 56-step hunting spiral).
- [x] Session search (`omni sessions -grep`, AND/case-insensitive over JSONL) and
      fork-from-message (`omni run -resume <id> -fork-at <n>`, live-verified with a
      negative proof).
- [ ] Optional SQLite store behind the same interface — explicitly deferred; JSONL
      search at current scale is instant.
- **Ship criterion (met, live-verified):** the model delegated a self-contained
  subtask to a sub-agent that created and verified a file (5 steps, result reported
  by the parent); loaded a skill that changed its behavior (3 steps once wiring was
  fixed); and fork semantics were proven with unguessable secrets (fork cut before
  a turn cannot recall that turn's token; the source session still can).

## v0.7 — GUI client + maturity
- [x] Web GUI as a third client of the same protocol: `omni serve --http` —
      POST /rpc + SSE /events + an embedded single-file vanilla-JS client
      (streaming transcript, tool events, approval banner, zero dependencies,
      no build step). Live-verified: initialize → session.new → submit →
      SSE approval.request → approval.respond → command executed →
      turn.complete, all over HTTP.
- [x] Background jobs: `run_command(background:true)` starts detached
      (workspace `.omni/jobs/<id>.log`), `job_output` polls, `job_kill`
      stops; jobs survive turn interrupts. Live-verified via eval.
- [x] Eval harness: scenario JSON (task + setup + scripted checks:
      file_exists/file_contains/session_contains/tool_used/steps_within),
      `omni eval` runner with per-check output; four example scenarios all
      passing live against GLM-5.3-Flash. Replay under any adapter/model.
- [ ] Eval-grid orchestration / parallel scoring — future.
- **v1.0 ship criterion (for the human):** someone who is not the author
  completes a real task on their machine using only the README. The harness
  side is ready; this check belongs to you, Scott.

## Explicit non-goals (v1.0)
- Multi-agent teams with shared task boards (design for it, don't build it).
- Plugin marketplace / third-party UI plugins.
- Fine-tuning, eval-grid orchestration, anything model-training adjacent.
- Windows-native sandboxing beyond workspace checks (defer; macOS/Linux seatbelt/
  landlock primitives when they block a real need).
