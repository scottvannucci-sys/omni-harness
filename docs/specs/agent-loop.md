# Spec: Agent loop and message model

Target milestone: v0.0. Owner: `internal/engine`.

## 1. Message model (wire shape, storage shape, model shape)

One canonical type internally; adapters map to/from provider formats.

```go
type Role string // "system" | "user" | "assistant" | "tool"

type Message struct {
    Role       Role       `json:"role"`
    Content    string     `json:"content,omitempty"`
    ToolCalls  []ToolCall `json:"toolCalls,omitempty"`  // assistant only
    ToolCallID string     `json:"toolCallId,omitempty"` // tool only
    ToolName   string     `json:"toolName,omitempty"`   // tool only
    Meta       Meta       `json:"meta,omitempty"`       // harness bookkeeping, never sent to model
}

type ToolCall struct {
    ID       string          `json:"id"`
    Name     string          `json:"name"`
    Args     json.RawMessage `json:"args"`
    ParseErr string          `json:"parseErr,omitempty"` // set when args failed schema validation
}

type Meta struct {
    At         time.Time `json:"at"`
    Usage      *Usage    `json:"usage,omitempty"`      // tokens per assistant message
    DurationMS int64     `json:"durationMs,omitempty"` // per tool result
    Truncated  bool      `json:"truncated,omitempty"`
    Interrupted bool     `json:"interrupted,omitempty"`
}
```

Invariants:
- The transcript records **exactly** what was sent to the model, post-truncation.
- `Meta` is sidecar data: adapters strip it before sending; the store keeps it.
- A `tool` message MUST follow the assistant message containing its `ToolCallID` —
  adapters are responsible for any reordering a provider requires.

## 2. The loop

```go
func (e *Engine) Run(ctx context.Context, sess *Session, userText string) error {
    sess.Append(Message{Role: "user", Content: userText})

    for step := 0; step < e.cfg.MaxSteps; step++ {
        msgs := e.ctx.Assemble(sess) // system prompt + compact(history) — spec: context.md (v0.2)

        stream, err := e.provider.Stream(ctx, msgs, e.tools.Definitions())
        if err != nil { return e.fail(sess, err) }

        assistant, err := e.consume(ctx, sess, stream) // forwards deltas to UI; buffers full text
        if err == ErrInterrupted { return e.interrupt(sess, assistant) }

        sess.Append(assistant)
        if len(assistant.ToolCalls) == 0 { return e.complete(sess, assistant) }

        for _, call := range assistant.ToolCalls {
            perm := e.perms.Check(call)                  // auto | ask | deny
            if perm == Ask && !e.awaitApproval(call) { return e.interrupt(sess, assistant) }
            if perm == Deny { sess.Append(denial(call)); continue }

            result := e.tools.Dispatch(ctx, call)        // concurrent across calls
            sess.Append(guidance(call, result))          // capped + phrased, see §4
        }
    }
    return e.fail(sess, ErrMaxSteps) // and tell the model how a continuation can be requested
}
```

## 3. Behavior contracts

- **max_steps** default 25. On exhaustion the final message to the model (next turn)
  explains the limit and how to continue; the session stays resumable.
- **Interrupt** = cancel the provider stream, mark `Meta.Interrupted`, keep partial
  text in history. Effective only at tool boundaries. Never aborts a tool that is
  mid-`write_file` — that tool finishes or fails atomically first.
- **Parallel tool calls**: dispatch concurrently, but **append results in the order
  the model emitted the calls** (some models are sensitive to result ordering).
- **Malformed tool call** (bad JSON / unknown tool / schema violation) is answered as
  a tool result with guidance, not an exception:
  `"Error: unknown tool 'list_files'. Available tools: read_file, write_file, …"` —
  the model gets a correction opportunity within the same turn.
- **Provider stream cut mid-tool-call**: adapter emits `ParseErr`; engine replies with
  guidance ("the response was cut off; re-issue the tool call with complete arguments").
- **Retries**: provider 429/5xx → exponential backoff (3 tries) transparently inside
  the adapter; engine sees only the final outcome.

## 4. Tool-result formatting (the quality lever)

Every tool result crossing back into the conversation passes through `guidance()`:

1. **Cap**: hard byte cap (default 16 KB) with a suffix instructing how to get more
   (`"… truncated at 16KB. Re-run with offset/limit or pipe through 'head'."`).
2. **Phrase errors as recovery**: each builtin tool defines its error strings —
   - `write_file` without prior read → `"read the file first with read_file, then edit"`,
   - command not found → `"command not found: 'rg'. Try 'grep' or install ripgrep."`,
   - exit code N → include stderr excerpt + the exit code + one suggested next step.
3. **Never** emit stack traces, provider SDK errors, or raw JSON dumps into the model
   conversation; adapters translate provider errors into the same guidance register.

## 5. State machine (per turn)

```
Idle → Streaming → (ToolPending approval? → AwaitingApproval) → Executing → Streaming → … → Complete
                       │ any state, user interrupt                 │
                       └────────────────▶ Interrupted ◀────────────┘
```

`state.snapshot` (IPC) is derived from this state + session tail; the engine keeps no
UI-specific state. Every transition is appended to the session store, so a crash at any
point resumes to a consistent state.

## 6. Testing (build with the loop, not after)

- Fake provider (in-process): scripted responses — text-only, single tool, parallel
  tools, malformed call, stream cut. These five cover ~80% of loop bugs.
- Golden transcripts: run a scripted scenario, snapshot the JSONL, diff on refactor.
- The fake provider later becomes the mock in the adapter conformance suite (ROADMAP v0.5).
