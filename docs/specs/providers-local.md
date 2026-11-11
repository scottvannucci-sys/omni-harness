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

## 4. Ollama adapter (v0.5, `internal/provider/ollama.go`)

- Endpoint: `POST {base_url}/api/chat` with `"stream": true` (NDJSON, one object per
  line — not SSE) and `"tools": [...]` in OpenAI-style schema.
- Streaming shape: `message.content` accumulates text chunks; `message.thinking`
  maps to reasoning events; tool calls arrive as complete objects in
  `message.tool_calls` (arguments are server-parsed JSON — invalid-JSON arguments
  cannot occur, so scenario S4 is unreachable on real Ollama; the adapter's
  ParseErr path stays for robustness). Usage arrives in the final line
  (`prompt_eval_count`, `eval_count`) → `Usage{InputTokens, OutputTokens}`.
- No auth header; `keep_alive` passes through from config.
- Model resolution via `/api/tags` (prefers tool-capable families: qwen, llama3,
  mistral, hermes); context window via `/api/show` `model_info.*.context_length`.
- Selection: `provider.backend: "ollama"` in config or `OMNI_BACKEND=ollama`;
  base URL defaults to `http://localhost:11434` when set.

## 5. Config (single shape for all providers)

```yaml
# ~/.omni-harness/config.json (JSON in v0.x — DECISIONS #9)
{
  "provider": {
    "backend": "openai",              // "openai" (OpenAI dialect) | "ollama" (native)
    "base_url": "http://localhost:8000",
    "api_key": "",
    "model": "Qwen/Qwen3-32B"
  },
  "engine": { "max_steps": 25, "max_tool_output_bytes": 16384, "context_window": 32768 },
  "safety": { "command_deny_patterns": [] }
}
```

Env equivalents: `OMNI_BACKEND`, `OMNI_BASE_URL`, `OMNI_API_KEY`, `OMNI_MODEL`,
`OMNI_CONTEXT_WINDOW`, `OMNI_RESERVE_OUTPUT`, `OMNI_MAX_STEPS`, `OMNI_MAX_OUTPUT`,
`OMNI_SESSIONS`, `OMNI_COMMAND_DENY_PATTERNS`.

## 6. Conformance suite (v0.5, `internal/provider/conformance/`)

Every adapter must pass, on every `go test` (TestProviderConformance):

1. **S1 text-only** — streamed text arrives completely; no tool calls;
2. **S2 single tool call** — arrives intact with valid JSON args (fragmented
   arguments for the OpenAI dialect: assembly is the adapter's job);
3. **S3 parallel tools** — ≥2 calls in adapter order;
4. **S4 malformed arguments** — invalid JSON → `ParseErr` set, `RawArgs` kept
   (OpenAI-dialect only; unreachable on Ollama by construction);
5. **S5 cut stream** — truncation → terminal error wrapping `ErrCutStream`;
6. **S6 retry-then-success** — 503 then success → transparent retry
   (synthetic drivers only; live endpoints cannot be forced to fail).

Drivers: `fake` (reference contract), `openai-synthetic` (httptest SSE), and
`ollama-synthetic` (httptest NDJSON). Live smoke (`TestLiveOpenAISmoke`) runs only
with `OMNI_LIVE_BASE_URL` + `OMNI_LIVE_MODEL` set — proving a real endpoint still
streams end-to-end through the adapter (text scope; forcing parallel tool calls
live belongs to the v0.7 eval harness).

Adding provider #3 (a cloud API) = implement the interface + add a synthetic
driver + pass the suite, with zero engine diffs.
