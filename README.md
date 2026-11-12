omni-harness
============

A speed-first, local-first AI agent harness — your own "DeepSeek Harness" / "Hermes" style stack, built around local models served by Ollama or vLLM.

**Status: v0.7 — the full roadmap (v0.0→v0.7) is implemented.** Web GUI
(`omni serve --http`, embedded vanilla-JS client over POST /rpc + SSE /events),
background jobs (`run_command` with `background:true` + `job_output`/`job_kill`),
and an eval harness (`omni eval`, scenarios in `evals/*.json`). Below it: depth
(v0.6: sub-agents, skills, search, fork), provider abstraction with a conformance
suite (v0.5), the safety model (v0.4), the Go engine + JSON-RPC protocol + Rust
TUI split (v0.3), context management (v0.2), and the streaming CLI (v0.1).

## Using the web GUI (v0.7)

```powershell
go run ./cmd/omni serve --http 127.0.0.1:8460
# open http://127.0.0.1:8460/ — type a task; approvals appear as a red banner

# regression gate for harness changes (four example scenarios)
go run ./cmd/omni eval
```

Headless runs are default-deny: `omni run "task"` refuses commands with guidance;
`-auto-approve` bypasses *asking* (never the deny-list). Deny patterns are
configurable (`safety.command_deny_patterns` / `OMNI_COMMAND_DENY_PATTERNS`).

## Using the split (v0.3)

```powershell
# terminal 1 — the engine
go run ./cmd/omni serve --tcp 127.0.0.1:8421

# terminal 2 — the TUI client (Rust; see tui/README for building)
tui\target\debug\omni-tui.exe 127.0.0.1:8421

# wire-level debugging / scripting without the TUI
go run ./cmd/omni ipc-client -tcp 127.0.0.1:8421 -script "init; new; submit=say hi"
```

## What it is

A harness is everything between a raw model API and the user: the agent loop, tools,
context management, safety, streaming UI, and extension points. omni-harness implements
those layers with two priorities:

- **Speed** — compiled core, streaming-first I/O, no runtime startup tax in the hot path.
- **Local-first** — the primary (day-one) target is a local Ollama/vLLM endpoint; cloud
  APIs are a later adapter, not a dependency.

## The hybrid stack (the one-sentence answer)

Yes, a polyglot harness is normal — the trick is to split by **process boundary** at the
UI/IPC edge, not by module inside the agent loop. omni-harness is planned as:

```
┌─────────────────────────────────────────────────────────────────┐
│  UI layer (TUI + GUI client)          → Rust + ratatui (TUI)    │
│                                        + a web GUI client later  │
│                     ▲ IPC: one JSON-RPC protocol, three transports │
│  CORE (single process)               → Go: loop, tools, context, │
│    provider client, permissions, session store, plugin host       │
└─────────────────────────────────────────────────────────────────┘
```

- **Go core** — the agent loop, tool execution, context compaction, HTTP/SSE provider
  clients, session persistence. Goroutines fit the "stream tokens + run tools concurrently"
  shape natively; the whole ecosystem is one `go get` away; deployment is one binary.
- **Rust TUI** — ratatui gives the fastest terminal rendering available and the TUI is a
  pure *client* of the core over IPC, so Rust stays out of the agent loop entirely.
- **Optional future pieces** — a web GUI (client of the same IPC), and tiny Python
  sidecar scripts only for evals/tokenizer work. Nothing in the hot path depends on an
  interpreted runtime.

Adding a language later is additive if — and only if — the IPC protocol is defined in v0.1.
That is why the plan below sequences the protocol before either UI.

## Documentation map

| Doc | What it covers |
|---|---|
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Layers, process model, IPC protocol, data flow, directory layout |
| [docs/ROADMAP.md](docs/ROADMAP.md) | Milestones v0.0 → v1.0 with acceptance criteria |
| [docs/DECISIONS.md](docs/DECISIONS.md) | The decision log (language split, chat format, safety, …) |
| [docs/specs/agent-loop.md](docs/specs/agent-loop.md) | The core loop, message model, error-as-guidance rules |
| [docs/specs/providers-local.md](docs/specs/providers-local.md) | Ollama/vLLM adapter design, tool-call parsing, streaming |
| [docs/specs/context.md](docs/specs/context.md) | Token estimation, calibration, and compaction design |

## Status

**v0.0 implemented and verified** (see docs/ROADMAP.md): OpenAI-dialect provider adapter
(streaming + tool calls + reasoning passthrough), scripted fake provider, agent engine,
builtin tools (`read_file`, `write_file`, `run_command`), JSONL session store, headless
CLI, and unit tests. `go test ./...`, `go vet`, and `gofmt` are all clean, and the first
live end-to-end task (write → read → verify against GLM-5.3-Flash at an OpenAI-dialect
endpoint) completed in 8.8s with a saved transcript.

## Quickstart

```powershell
# one-time: install Go 1.22 or newer
winget install GoLang.Go        # or download from https://go.dev/dl/

# verify the toolchain and the suite
go test ./...

# point at your endpoint (defaults to http://192.168.50.206:8888/v1)
go run ./cmd/omni models

# first end-to-end agent task
go run ./cmd/omni run "Create hello.txt containing 'hi from omni', then read it back to verify."

# interactive: streaming multi-turn chat (Ctrl-C soft-interrupts a turn)
go run ./cmd/omni chat

# continue where a previous session left off (history fully restored)
go run ./cmd/omni sessions
go run ./cmd/omni run -resume <session-id> "continue the task"

# build the real binary
go build -o bin/omni.exe ./cmd/omni
```

Configuration: environment variables beat `~/.omni-harness/config.json`, which beats
defaults. Env: `OMNI_BASE_URL`, `OMNI_API_KEY`, `OMNI_MODEL`, `OMNI_MAX_STEPS`,
`OMNI_MAX_OUTPUT`, `OMNI_SESSIONS`, `OMNI_SHOW_REASONING`. Transcripts land in
`.omni/sessions/*.jsonl` — they record exactly what the model saw.
