# omni-harness — Architecture

Status: architecture overview; sections 3–5 describe the v0.x planning baseline, while the shipped v1.1 transport also includes authenticated HTTP POST `/rpc` + SSE `/events`, multi-session turns/workspaces, skills, MCP, board workers, and durable teammates. Changes go through docs/DECISIONS.md.

## 1. Layer model

```
┌──────────────────────────────────────────────────────────────────────┐
│ L5  Surfaces      TUI (Rust) · GUI client (later) · headless CLI     │
├──────────────────────────────────────────────────────────────────────┤
│ L4  IPC           one JSON-RPC 2.0 protocol; stdio · UDS · TCP       │
├──────────────────────────────────────────────────────────────────────┤
│ L3  Agent engine  loop · turn/state machine · interrupt · goals      │
├──────────────────────────────────────────────────────────────────────┤
│ L2  Context       system-prompt assembly · truncation · compaction   │
├──────────────────────────────────────────────────────────────────────┤
│ L1  Tools         registry · dispatcher · permissions · sandboxing   │
├──────────────────────────────────────────────────────────────────────┤
│ L0  Providers     Ollama · vLLM (OpenAI-dialect) · (cloud, later)    │
└──────────────────────────────────────────────────────────────────────┘
        Session store (SQLite/JSONL) and config live under L3, shared.
```

Rule: each layer may only call the layer below it. Surfaces never talk to providers;
tools never open SSE streams. This is what keeps the hybrid language split clean.

## 2. Process model

Exactly **one core process**, N surface processes.

- `omni serve` — the core. Owns: agent loop, tools, context, sessions, provider clients.
  Long-lived; survives UI disconnects (a TUI crash must never kill a running agent).
- `omni tui` (and later `omni gui`) — pure clients. Render state, send commands.
- `omni run "task"` — headless one-shot: boots the core in-process, prints, exits.
  Uses the *same* code path as serve; only the transport differs.

Why single-core-process: tools share state (working directory, approvals, sessions);
two processes would need distributed coordination for no benefit. The split that pays
is core/UI, because UI churn (re-layouts, experiments) must not risk agent state.

## 3. IPC protocol (the contract that enables the language split)

JSON-RPC 2.0, newline-delimited frames over stream transports, versioned by an
`initialize` handshake. Transports (all serving the same Handler):

- **stdio** — spawned clients (`omni ipc-client` default);
- **Unix domain socket** (`--socket`) — POSIX;
- **loopback TCP** (`--tcp`, default port 8421) — Windows-viable, stdlib-only
  on both sides (DECISIONS #11);
- **HTTP + SSE** (`--http`) — `POST /rpc` (request→response; submit-rejections
  broadcast to subscribers) + `GET /events` (one attached emitter per
  connection) + `GET /` (embedded vanilla-JS GUI, no build step). This is the
  web GUI's transport and the third way to speak the protocol (DECISIONS #15).

Methods (C→S): `initialize{protocol,client}` · `session.list` · `session.new` ·
`session.resume{sessionId}` (reconnects a live turn's stream to the caller) ·
`turn.submit{sessionId,text,idempotencyKey}` (accepted → completion via
`turn.complete`; rejections surface as `turn.complete{reason:"error"}`) ·
`turn.interrupt` · `state.snapshot{sessionId}`.

Notifications (S→C, broadcast to every attached connection):
`stream.delta{text}` · `stream.reasoning{text}` · `tool.event{phase:start|done,
name,argsPreview|resultPreview,durationMs,truncated}` · `compacted{evicted,kept}` ·
`turn.complete{reason:done|interrupted|max_steps|error,error?,tokensIn,tokensOut,
durationMs}`.

Wire caps: any single text crossing IPC is capped at 8 KB (`CapPreview`) with a
visible marker; full content lives in the session store (fetch via snapshot).

Reconnect model: the server owns all live state; connections are replaceable
emitters. A turn submitted by client A keeps streaming to client B after A dies —
B reconnects with `session.resume` of the same session and simply starts receiving
the broadcast. Verified live (v0.3 ship criterion).

## 4. Data flow of one turn

```
user text ─▶ turn.submit ─▶ [context: system + trimmed history + tools]
                                   │
                                   ▼
                        provider stream (SSE) ──deltas──▶ UI
                                   │
                     ┌─ text only ─┘
                     ▼
             turn.complete (done)
                     │
             tool_calls present
                     ▼
        permission check (auto / ask / deny)  ──ask──▶ approval.request ⇄ respond
                     ▼
        dispatch tools concurrently ──results capped & formatted as guidance──┐
                     ▼                                                        │
        append assistant msg + tool msgs to history ◀─────────────────────────┘
                     ▼
              loop (bounded by max_steps)
```

Interrupt contract: `turn.interrupt` takes effect at the next tool boundary (never
mid-write); partial assistant text stays in history with an interrupt marker; the
session remains resumable.

## 5. Session store

- Append-only JSONL per session under `~/.omni-harness/sessions/` (one file per session:
  header line, then one message per line, then footer). Crash-safe by construction;
  SQLite is a v0.6+ upgrade if query needs appear (search, cost analytics).
- Store **exactly what the model saw** (post-truncation), plus out-of-band metadata
  (tool exit codes, timings, token counts) as sidecar fields. "Replay" must reproduce
  the conversation bit-for-bit — this is the harness's black-box recorder and the basis
  of any future eval suite.

## 6. Directory layout (Go core + Rust TUI)

```
omni-harness/
├── cmd/omni/            main entry: serve | tui | run (Go)
├── internal/
│   ├── engine/          agent loop, turn state machine        (L3)
│   ├── context/         prompt assembly, compaction           (L2)
│   ├── tools/           registry, builtin tools, permissions  (L1)
│   ├── provider/        provider interfaces + ollama, vllm    (L0)
│   ├── ipc/             JSON-RPC server + method registry     (L4)
│   └── session/         JSONL store, resume                   (L3)
├── tui/                 Rust crate (ratatui client)           (L5)
├── docs/                this documentation
└── go.mod
```

The `internal/` boundary is not cosmetic: `tools` importing `provider` should fail
review. Layers talk downward through small interfaces defined at the *consumer*
(`engine` defines what it needs from `provider`; `provider` implements it).

## 7. Cross-cutting principles

- **The loop is dumb.** Intelligence lives in prompts, tool descriptions, and the
  guidance appended to tool results. No `if model says X` heuristics.
- **Errors are guidance.** Every user-visible/tool-visible error is phrased to teach
  the model the recovery path. Raw stack traces never enter the conversation.
- **Everything streams.** Tokens, tool events, state — nothing waits for a turn to
  finish before the UI can show it.
- **Local-first, cloud-compatible.** vLLM's OpenAI dialect is the superset adapter;
  Ollama's native API is the convenience path. Neither may require an account.
- **The protocol is the product boundary.** Any new language/runtime joins as a new
  client of L4, never as a new module inside the core.
- **Safety gates are ordered and absolute.** Deny-list → session grants → human
  approver (docs/specs/safety.md); no flag or grant bypasses the deny-list, and
  refusals are recorded as guidance the model can act on.
