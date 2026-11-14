# omni-harness v1.1 release notes

**Upgrade from v1.0: no breaking changes.** Your config, sessions, and
skills carry over untouched; new capabilities are opt-in or additive.

## Highlights

- **GUI app shell** — sidebar (projects, sessions, recent, tools with
  permission badges, MCP servers), centered chat, markdown rendering,
  context meter, model quick-switcher, ⚙ settings menu
  (model picker with live endpoint discovery, project add/remove, MCP
  sampling toggles).
- **MCP client** — community servers join the toolbox as `<server>.<tool>`
  (verified against `@modelcontextprotocol/server-everything` and
  `-filesystem`); fail-closed approvals; reconnect-with-backoff; optional
  server-initiated **sampling** (opt-in per server); per-server env for
  npx-in-restricted-dirs.
- **Multi-session + workspaces** — concurrent sessions in one serve,
  session-tagged notifications, GUI session tabs, and named **projects**,
  each with its own engine, session store, and `omni.md`.
- **Kanban board + worker agents** — per-workspace board
  (`.omni/board.json`), board tools for the model, a GUI board pane, and
  detached **worker agents** that claim cards and park them in review —
  manually (▶ worker) or automatically (`agents.auto_pickup`, default off).
  Per-card model directives (`model:<profile>` note) and worker budgets
  (`agents.worker_max_turn_tokens`, `worker_max_steps`).
- **Model profiles** — multiple saved endpoint+model presets with one-click
  live switching (endpoint probed before engines are touched).
- **Safety & resilience** — OS process sandbox (Job Objects: command trees
  die with their command, per-process memory cap), HTTP token auth,
  graceful shutdown (`--pidfile` for service managers), structured event
  log (`.omni/events.jsonl`, `OMNI_EVENTS=0` disables), config validation
  (`omni config check`), per-turn token budget with mid-stream guard,
  async pre-compaction.

## Config additions (all optional)

`projects`, `models`, `mcp`, `agents.max_workers`, `agents.auto_pickup`,
`agents.worker_max_turn_tokens`, `agents.worker_max_steps`,
`safety.sandbox`, `safety.max_process_memory_mb`,
`engine.max_turn_tokens`. Unknown top-level sections are warned about, not
dropped.

## New commands

`omni config check` · `omni sessions -view <id> [-tail N]` ·
`omni serve --pidfile <path>`

## Known limitations (documented, not bugs)

- MCP sampling is capped at 4096 tokens per request.
- Unknown *nested* config fields under known sections are re-marshalled
  away when the GUI writes settings.
- The shell sandbox bounds lifetime/resources, not file/network access.
- Board mutators never prompt (harness-owned metadata file).
