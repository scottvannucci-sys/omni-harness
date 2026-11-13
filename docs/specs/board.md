# Spec: Kanban board + multi-agent orchestration

Status: **phases 1+2 implemented** (v1.1, DECISIONS #33); phase 3 (review
loop) remains future work. The design below was written before
implementation and kept as the record of intent; deviations are noted
inline.

## 0. Implementation status (v1.1)

- **Board**: `internal/board`, file at `<workspace>/.omni/board.json`,
  atomic writes, onChange hook → `board.updated` notification. Per-workspace
  by construction (board tools resolve against the engine's workdir).
- **Tools**: `board_list` / `board_add` / `board_move` / `board_note`
  registered for every engine; system prompt carries one line per open card.
- **GUI**: chat|board toggle; five columns; add card, move (select), open
  linked session, ▶ worker; live refresh on `board.updated`/`turn.complete`.
- **Workers**: `agent.start` claims the card (→ in-progress), creates a
  session, runs the engine with worker instructions; `agents.max_workers`
  (default 3) caps concurrency; failed workers release their claim; workers
  cannot spawn workers (the `task` sub-agent remains one-shot, and workers
  are sessions, not a recursion path).
- Deviation from the design: board mutators are **read-permissioned** (no
  approval) because the board file is harness-owned metadata, not user
  files — recorded in DECISIONS #33.

## 1. The two features and their coupling

- **Kanban board**: persistent task cards (backlog / todo / in-progress /
  review / done) visible in the GUI sidebar→board view, manipulable by both
  the user (drag) and agents (tool calls).
- **Multi-agent**: multiple omni agents working cards concurrently —
  the existing `task` sub-agent (one-shot, no recursion) is the seed; a
  board makes their work *visible and coordinated*.

They belong together: a board nobody works is a to-do list; agents without
a board are unaccountable. But they are separable: the board ships first
(single-agent), agents attach to it second.

## 2. Data model (proposed)

```
workspace/.omni/board.json     # per-workspace, git-friendly, human-editable
{
  "cards": [
    {
      "id": "c-001",
      "title": "Add CSV export to report tool",
      "column": "in-progress",          # backlog|todo|in-progress|review|done
      "session": "20261112-…",          # optional linked omni session
      "agent": "worker-1",              # optional claimant
      "created": "…", "updated": "…",
      "notes": ["acceptance: round-trips quoting"]
    }
  ]
}
```

File-backed (like sessions) rather than SQLite: greppable, diffable,
zero-dependency, survives process restarts; concurrency via the existing
write-temp-then-rename pattern plus a handler mutex. Board size for a
single user stays tiny; the format migrates by re-reading.

## 3. Agent phases (proposed)

Phase 1 — **board as tools (single agent)**:
- `board_list` (read-only), `board_move` (card → column; in-progress
  claims record the session), `board_add`, `board_note`.
- The model sees the board in its system prompt summary (one line per
  non-done card) so it can pick up work unprompted.
- GUI: board view (columns as lists; click to open the linked session in
  the chat column; drag = `board_move` via RPC).

Phase 2 — **multi-agent workers**:
- `omni agent start <card-id>` (CLI + GUI button): spawns a **detached
  worker session** bound to the card — full engine, own session store, the
  card's notes as instructions; the worker moves its card to in-progress,
  and to review when its turn ends.
- Concurrency: reuse the multi-session serve handler (N concurrent turns
  already work); workers are just sessions with a board claim. Cap: 3
  concurrent workers (config), queued otherwise.
- Safety: workers inherit every gate (approvals route to the GUI banner
  with the card/session named — already supported by session-tagged
  approvals); a worker never spawns workers (sub-agent recursion stays
  prohibited).

Phase 3 — review loop (only if daily use wants it):
- `review` column cards get a reviewer agent that diffs the linked
  session's transcript against the card's notes and comments.

## 4. Why deferred

The multi-session + workspace + approval-routing infrastructure this arc
just shipped is the hard part, and it exists now — but the *useful shape*
of cards/columns/claims depends on how the user actually runs projects
(one workspace? many? do cards map to sessions or to commits?). Building
the UI before that evidence is how boards become ghost towns. Ship
projects/workspaces, use them, then cut the board to fit.

## 5. Revisit triggers

- The user keeps a manual task list anywhere (file, GUI) while using omni →
  the board's value is proven; build phase 1.
- More than one concurrent session becomes routine → phase 2 claims/
  workers prevent clobbering.
- Requests for "assign this to omni and tell me when it's done" → that is
  exactly phase 2.
