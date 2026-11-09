# Spec: Local providers (vLLM first, Ollama second)

Target milestone: v0.0 (vLLM) and v0.5 (Ollama). Owner: `internal/provider`.

## 1. Interface

```go
type Provider interface {
    Stream(ctx context.Context, msgs []Message, tools []ToolDef) (<-chan Event, error)
    CountTokens(ctx context.Context, msgs []Message) (int, error) // heuristic fallback OK
    Name() string
}

type Event struct {
    Kind      EventKind // Delta | ToolCallDelta | Done | Error
    Text      string    // Delta: content chunk
    ToolCall  *ToolCall // Done: fully assembled calls (adapter buffers fragments)
    Usage     *Usage
    Err       error
}

type ToolDef struct {
    Name        string         `json:"name"`
    Description string         `json:"description"`
    Parameters  json.RawMessage `json:"parameters"` // JSON Schema
}
```

Adapter duties: map `Message`/`ToolDef` ↔ provider wire format; buffer streamed tool-call
argument fragments into complete `ToolCall`s; retry 429/5xx (3×, exp backoff); translate
provider errors into guidance-register errors (agent-loop spec §4).

## 2. Why vLLM (OpenAI dialect) is adapter #1

The OpenAI chat-completions dialect is the *de facto superset* spoken by: vLLM, LM
Studio, llama.cpp server, and (later) OpenAI itself. One adapter, many endpoints —
point `base_url` at any of them. Ollama's native `/api/chat` has its own shape, so it
is a second, smaller adapter rather than the foundation. Decision #2 in DECISIONS.md.

## 3. vLLM adapter (OpenAI dialect)

- Endpoint: `POST {base_url}/v1/chat/completions`, `stream: true`, `stream_options:
  {"include_usage": true}`.
- Tool-calling flags matter on vLLM: serve with
  `--enable-auto-tool-choice --tool-call-parser hermes` (parser per model family —
  hermes/Qwen default; verify per served model). The adapter must surface "server
  responded 400: tool parser not enabled" as setup guidance, not a raw error.
- Tool call streaming: arguments arrive as incremental `delta.tool_calls[i].function.arguments`
  fragments, keyed by `index`; assemble by index, finalize on finish_reason `tool_calls`.
- Requires an API key header even when unused → send `Authorization: Bearer <OMNI_API_KEY>`
  with a dummy value when empty (matches vLLM/LM Studio behavior).
- Terminate SSE on `data: [DONE]`; treat connection drop mid-stream as a cut-stream
  event (engine spec §3), not a fatal error.

## 4. Ollama adapter (v0.5)

- Endpoint: `POST {base_url}/api/chat` with `"stream": true` (NDJSON, one object per
  line — not SSE) and `"tools": [...]` in OpenAI-style schema.
- Streaming shape: `message.content` accumulates text chunks; tool calls may arrive as
  complete objects in `message.tool_calls` (no argument fragmentation on most versions —
  still write the fragment-assembler shared with adapter #1; harmless when absent).
- Usage arrives in the final line (`prompt_eval_count`, `eval_count`) → map to
  `Usage{InputTokens, OutputTokens}`.
- Keepalive/model-lifecycle notes go in adapter docs, not engine code.

## 5. Config (single shape for all providers)

```yaml
# ~/.omni-harness/config.yaml
provider:
  base_url: http://localhost:8000   # vLLM; ollama default http://localhost:11434
  api_key: ""                        # dummy ok; env OMNI_API_KEY overrides
  model: Qwen/Qwen3-32B
  context_window: 32768              # drives compaction budget (v0.2)
engine:
  max_steps: 25
  max_tool_output_bytes: 16384
  request_timeout_seconds: 300
```

## 6. Conformance suite (v0.5, but the harness exists from v0.0)

Every adapter must pass, against both a real endpoint and a recorded-fixture fake:

1. plain text reply, streamed;
2. single tool call, streamed, arguments fragmented across ≥3 chunks;
3. parallel tool calls (≥2 in one turn);
4. malformed arguments (invalid JSON) → surfaces as `ParseErr`;
5. stream cut mid-tool-call → surfaces as `ParseErr` with cut-stream guidance;
6. 429 then success → retried transparently, exactly 1 retry visible in logs.

Adding provider #3 (a cloud API) = implement interface + pass suite + zero engine diffs.
