# Spec: Depth — sub-agents, skills, session search & fork

Target milestone: v0.6. Owners: `internal/tools` (task, skills), `internal/engine`
(RunSubtask), `internal/session` (Search, ForkFrom), `cmd/omni` (CLI).

## 1. Sub-agents (the `task` tool)

- The model delegates via `task {task}`: a **fresh child engine** runs the
  subtask to completion and the child's final text returns as one tool result.
  The child has its own context and its own session transcript (`.omni/sessions/`,
  prefixed normally — grep finds them like any session).
- **No recursion**: the child registry is the parent's minus `task`. `MaxDepth`
  exists in `SubagentConfig` for a future multi-level design; v0.6 is depth 1.
- **Shared safety**: the child inherits the parent's approver (approvals stay
  human-gated; verified live: a child's `run_command` reached the parent's
  approver) and the parent's deny-list.
- **Shared calibration**: the token calibrator is a pointer shared parent+child
  (`go vet` flagged the struct copy — atomics must not be copied; this was a
  real bug the gate caught).
- **Shared provider**: parent and child consume the same provider (and its
  script in tests) — call order interleaves; the engine makes no copy.
- No child listener: children run silently; their transcript is the record.
- Failure semantics: `ErrMaxSteps` with partial text → returned as a partial
  result with a header; other errors → guidance inviting a narrower retry.
- Headless note: a child's command still needs an approver — `omni run`
  default-deny flows into the child too. Config: `engine.subagents: false`
  (or `OMNI_SUBAGENTS=0`) removes the task tool entirely.

## 2. Skills

- Markdown packs, discovered in workspace `skills/` first, then
  `~/.omni-harness/skills/` (workspace shadows user-level on name conflict).
  Name = file stem, `^[a-z0-9][a-z0-9-]{0,63}$`.
- **Context economy**: the system prompt carries only the catalog
  (`name — description`); the full text enters context only when the model
  calls `load_skill {name}`. Description source: front-matter
  `description:` → first content line → name.
- **Wiring invariant (learned live)**: the catalog and the `load_skill` tool
  are registered together. A catalog without its tool sent the model on a
  56-step, 138K-token filesystem hunt to "find" the skill by reading files —
  the fix (register both) turned the same task into 3 steps / 4K tokens.
- `load_skill` is read-only; unknown names return guidance listing the catalog.

## 3. Session search & fork

- `omni sessions -grep "term1 term2"`: AND, case-insensitive, over raw JSONL
  (exhaustive scan; SQLite stays deferred — JSONL scale is fine).
- `omni run -resume <id> -fork-at <n>`: copies messages 0..n (inclusive) into a
  NEW session, then continues there. The source session is untouched — forks
  are branches for "what if" paths, and live-verified with a negative proof:
  a fork cut before turn 2 did not know turn 2's secret (unguessable tokens —
  the first attempt used `FORK-ALPHA`/`FORK-BETA` and the model *guessed* the
  second from the pattern; test-token choice matters).
- `session.ForkFrom` is also the seam for future UI "resume from here" features.

## 4. Testing map

- tools: skill catalog/load/shadowing/guidance; task tool exec + nil-runner.
- engine: delegation end-to-end (fake provider — note parent+child share the
  script), child-registry-has-no-task, unconfigured-task guidance, child
  approval → parent approver (with cancellation).
- session: search AND/case semantics; fork prefix/full/persistence.
- Live (network endpoint): skill load → file artifact; task → child created
  artifact + parent report; fork negative/positive proof.
