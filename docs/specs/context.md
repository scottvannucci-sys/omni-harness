# Spec: Context management (compaction)

Target milestone: v0.2. Owners: `internal/context` (pure logic), `internal/engine`
(wiring), `cmd/omni` (config/discovery).

## 1. Token estimation

No tokenizer dependency. Heuristic estimator in `internal/context/tokens.go`:

- ASCII ≈ 4 chars/token; non-ASCII runes (CJK-dominant) count 0.7 token each,
  never below 1 token per rune.
- Per-message overhead: 4 tokens role framing; 8 + name + args per tool call;
  3 + name for tool results. `Meta` is never counted (adapters strip it).
- Fixed wire overhead counted in the budget: system prompt + all tool
  definitions (name + description + JSON schema). Live measurement on the
  tensorfold endpoint showed ~700 reported prompt tokens for a near-empty
  history — almost all of it system + tools. Ignoring this makes the budget
  silently optimistic; v0.2 counts it.

**Calibration**: the engine compares provider-reported `prompt_tokens` against
the estimate for each request; ratio is clamped to [0.25, 4] and exponentially
averaged (0.7 old + 0.3 new) inside `engine.calibrator` (an atomic
`math.Float64bits` slot — `sync/atomic` has no float atom). Estimates scale by
the calibrated ratio. Live result: GLM-5.3-Flash reports ~3–4× the naive
estimate on fact-heavy text, so calibration matters immediately.

## 2. When compaction runs

Before **every model call** in the turn loop. Budget:

```
keepBudget = contextWindow − reserveOutput − 64
```

`contextWindow` comes from config (`engine.context_window`) or auto-discovery
from `/models` `context_length` (the first served model). `reserveOutput`
defaults to 4096. If `keepBudget` ≤ 0 it falls back to window/2.

## 3. What may be evicted (safety invariants)

- Evict **whole turns** at user-message boundaries; the smallest qualifying
  boundary is chosen, so the most history that fits is kept.
- If no user boundary fits, degrade to **step boundaries** — any non-tool
  message. An assistant message and its tool results are never separated:
  a kept region that starts on (or splits) a tool result is invalid, and the
  boundary scan makes that unrepresentable.
- Evicting the entire history is never valid; if nothing can be safely
  evicted, the request proceeds un-compacted.

## 4. The rolling summary

- Written by the **model** via a raw, non-streaming, tool-less call
  (`OpenAI.CompleteRaw`) with `max_tokens` (default 1200 — headroom so
  reasoning models can finish thinking and still answer) and a strict system
  prompt: goals, decisions, files touched with paths, key results, pending
  work; ≤ 250 words; facts only. Evicted tool calls appear as
  `[assistant called X with args]`; contents are capped at ~700 chars each.
- The previous summary is passed in (`PREVIOUS SUMMARY:`), so summaries
  **accumulate** instead of restarting.
- **Naive fallback** (harness-written, deterministic) when the summarizer
  errors or returns empty — reasoning models that burn their whole token
  budget on thinking produce empty content; that is an error, not a summary.
  The fallback lists roles, tool calls, and capped first lines. Compaction
  never blocks or fails a turn because the summarizer failed.
- Context cancellation during summarization → proceed un-compacted, never
  half-compacted.

## 4b. Async pre-compaction (v1.1)

The synchronous summarizer costs one model round-trip exactly when the user
is waiting. Pre-compaction moves that cost off the critical path:

- **Trigger**: after any under-budget check, if the calibrated estimate is
  ≥ 80% of the keep budget, a background summarization starts over a
  *snapshot* of the history minus its trailing incomplete turn.
- **Apply**: the next `compactHistory` that actually needs to evict consumes
  the cached summary through `CompactWithSummary` — same boundary rules as
  the synchronous path, no summarizer call, no stall.
- **Staleness guard**: the cache carries the snapshotted message count and
  total content length; if either no longer matches the live prefix, the
  cache is discarded and the synchronous path runs (correctness over speed).
- One background summarization at a time; a failed one is silent (the sync
  path covers it); `Listener.PreCompacted(n)` reports readiness.

Known bounds: the staleness check is content-length based (byte-cheap;
a same-length edit would slip through, which is not a realistic flow); the
trigger fraction (80%) is a constant, not config — tune on evidence.

## 5. Transcript representation

The summary is appended to the session JSONL as a first-class message:
role `user`, wrapped in `[earlier conversation — auto-summary for continuity]`
… `[/earlier conversation]`, `Meta.Summary = true`. Consequences:

- Resumes replay the summary exactly as the model saw it.
- The summarizer's next round receives prior summaries via the same records.
- Spot-checking "what did the model actually see" stays a `grep` away.

## 6. Config

```json
{ "engine": { "context_window": 32768, "reserve_output": 4096 } }
```

Env: `OMNI_CONTEXT_WINDOW`, `OMNI_RESERVE_OUTPUT`. Window `0` (default) means
auto-discover; discovery failure disables compaction with a note on stderr.

## 7. Known costs

- Summarizer calls add one model round-trip per compaction (observed: ~10–20s
  each with reasoning enabled on GLM-5.3-Flash). v0.2 accepts this; a cheap
  local summary or async pre-compaction is a future optimization.
- Repeated compaction of an active session folds summaries into summaries;
  the accumulating design keeps facts but loses verbatim detail — inherent to
  the approach, visible in the transcript.
