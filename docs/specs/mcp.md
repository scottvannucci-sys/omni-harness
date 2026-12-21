# Spec: MCP client support

Target milestone: v1.1 (round 1 = client + bridge + config; round 2 = live
community-server verification). Owners: `internal/mcp`, `internal/tools/mcp.go`,
`cmd/omni` (config/doctor/wiring).

> Implementation update: MCP also supports **streamable HTTP** servers configured
> directly under top-level `"mcp": {"<name>": {"url": "https://…/mcp", "headers": {…}}}`
> (URL xor `command`), with bounded requests, refused redirects, response-id
> checking and `Mcp-Session-Id` echoing. Sampling remains stdio-only. Config keys
> below live under top-level `mcp`, not `mcp.servers`.

## 1. Scope and stance

omni is an **MCP client**: external MCP servers run as child processes, and
their tools join the model's toolbox alongside the built-ins. omni does not
(expose itself as an MCP server) in this round. The protocol is the official
stdio transport: newline-delimited JSON-RPC 2.0 with the 2024-11-05 spec.

## 2. Client (`internal/mcp/client.go`)

- **Start(name, cfg, stderrLog)**: spawn `cfg.Command cfg.Args` (env merged),
  stderr → `.omni/mcp-<name>.log` (crash debugging without wedging turns),
  then the `initialize` handshake (`protocolVersion 2024-11-05`, client info)
  and the `notifications/initialized` notice.
- **ListTools** → `tools/list`; **CallTool(name, args)** → `tools/call`,
  content blocks joined as text, `isError` surfaced as a normal result.
- **Lifecycle**: reply routing by id; a crash fails all in-flight calls and
  marks the client dead (subsequent calls fail *fast* with "not running" —
  never a wedged turn); `Close` = stdin close → wait → kill after 3s.
- Server→client requests are ignored in v1 (logging TODO for sampling).

## 3. Bridge (`internal/tools/mcp.go`)

- One adapter per server tool, registered as **`<server>.<tool>`**
  (namespaced: no collisions across servers or with builtins).
- `inputSchema` passes through verbatim (the model sees the server's schema).
- Result mapping: text content joined; empty → "(the tool returned no
  output)"; `isError` → guidance error ("adjust the arguments or skip this
  step"); client failure → guidance naming the server ("may have crashed;
  tell the user").
- **Fail closed**: every MCP tool is `approval-required` regardless of what
  it claims — the human decides per tool (allow_once / allow_session) or
  allow-lists shapes they trust. In `safety.approval_mode: "relaxed"`
  (default), a tool whose server publishes `annotations.readOnlyHint: true`
  is pre-approved; a missing, null, malformed or false hint stays gated. The
  hint is advisory metadata from the user-configured server and never changes
  the tool's declared permission level. `strict` mode ignores hints and asks
  for every MCP call; `auto` bypasses approval prompts after the shell
  deny-list. The deny-list still runs first for `run_command` only (an MCP
  argument named `command` is never treated as a shell command).

## 4. Config

```json
{
  "mcp": {
    "filesystem": { "command": "npx", "args": ["-y", "@modelcontextprotocol/server-filesystem", "C:/path"] },
    "fetch":      { "command": "uvx", "args": ["mcp-server-fetch"] }
  }
}
```

Servers that fail to start degrade gracefully: a stderr note names the log
file, the rest of the harness runs without them. `omni doctor` checks each
configured server's executable (PATH lookup) and prints the line.

## 6. Sampling (round 3)

Servers can ask the client for LLM completions (`sampling/createMessage`) —
useful for agentic servers that need a model mid-task. Design:

- **Opt-in per server**: `mcp.servers.<name>.sampling: true`. Default is
  refuse — an external server silently spinning our model would break the
  fail-closed principle.
- The engine installs a sampler closure over the configured provider: server
  messages are mapped to canonical messages, the server's `systemPrompt` is
  honored, `maxTokens` is capped at 4096 (a server cannot demand an unlimited
  generation through us). Provider errors become JSON-RPC errors so
  well-behaved servers degrade gracefully.
- **Write serialization**: all frames to the server (our requests + our
  responses to server requests) go through one write mutex — concurrent
  tool calls plus sampling would otherwise interleave JSON lines (a latent
  race the sampling tests forced into the open).
- Fake-server coverage: round trip (prompt reaches the sampler, sampled text
  returns as the tool result), refusal (clean JSON-RPC error, connection
  stays healthy), and 8 concurrent calls with zero mangled replies.

## 5. Verification

- `internal/mcp` tests run against a **real helper process**
  (`internal/mcp/fakemcp`, built on the fly): handshake, tools/list with
  schemas, echo call, `isError` mapping, and crash → fail-fast guidance.
- Bridge tests: namespaced registration, schema passthrough, exec through
  the adapter, guidance on `isError`.
- **Round 2 (done)**: reconnect-with-backoff tested (crash tool kills the
  server → guidance → next call transparently reconnects, exactly one
  restart, healthy reuse adds none) — and **live verification against the
  official community server** `@modelcontextprotocol/server-everything`:
  doctor handshake OK (13 tools, ~6s incl. npx download), in-session
  `everything.echo` call returned `Echo: in-session-mcp`.
- Environment note (Windows/restricted dirs): npx-based servers may hit npm
  cache EPERM; the supported fix is per-server `env`, e.g.
  `env: { "npm_config_cache": "C:/writable/path" }` (env application was a
  round-2 bugfix).
