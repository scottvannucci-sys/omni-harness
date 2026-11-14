// Package engine implements the agent loop (docs/specs/agent-loop.md).
// The loop is deliberately dumb: intelligence lives in prompts, tool
// descriptions, and the guidance appended to tool results.
package engine

import (
	stdctx "context"
	"errors"
	"fmt"
	"time"

	"omni-harness/internal/board"
	hcontext "omni-harness/internal/context"
	"omni-harness/internal/obs"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

var (
	// ErrInterrupted means the user canceled mid-turn; history is preserved.
	ErrInterrupted = errors.New("turn interrupted")
	// ErrMaxSteps means the step budget ran out; the session stays resumable.
	ErrMaxSteps = errors.New("reached the step limit without a final answer")
	// ErrTurnBudget means the turn's output-token budget ran out; the
	// session stays resumable (v1.1).
	ErrTurnBudget = errors.New("reached the turn token budget")
)

// Config bounds one engine instance.
type Config struct {
	MaxSteps           int // default 25
	MaxToolOutputBytes int
	// ReviewEdits routes write_file/edit_file through the approval flow with
	// a diff preview (safety.review_edits, v1.1). Default: preview-only.
	ReviewEdits bool
	// DefaultAllowReadonly pre-approves the curated read-only command list
	// (safety.default_allow_readonly, v1.1). Default: true.
	DefaultAllowReadonly bool
	// MaxTurnTokens aborts a turn once its model output exceeds this many
	// tokens (0 = unlimited). The transcript stays resumable.
	MaxTurnTokens int
}

func (c *Config) defaults() {
	if c.MaxSteps <= 0 {
		c.MaxSteps = 25
	}
	if c.MaxToolOutputBytes <= 0 {
		c.MaxToolOutputBytes = 16 << 10
	}
}

// Listener receives stream events for a surface (CLI, TUI, tests).
type Listener interface {
	Delta(text string)
	Reasoning(text string)
	ToolStart(call provider.ToolCall)
	ToolResult(call provider.ToolCall, result string, durationMS int64)
	// Compacted reports an auto-compaction event: evicted messages were
	// replaced by a rolling summary and kept messages.
	Compacted(evicted, kept int)
	// ApprovalRequested reports that a tool is waiting for a human decision.
	ApprovalRequested(tool, argsSummary string)
	// Usage reports one finished model step's telemetry (tok/s EMA, context
	// estimate vs window).
	Usage(info UsageInfo)
	// Preview shows what a file-modifying tool is about to change (unified
	// diff), before it runs.
	Preview(path, diff string)
	// JobOutput streams new output from a background job.
	JobOutput(jobID, chunk string)
	// PreCompacted reports that a background summary finished and is cached
	// for the next eviction (n = messages it covers).
	PreCompacted(n int)
}

// Engine runs turns against a provider with a tool registry.
type Engine struct {
	Provider provider.Provider
	Tools    *tools.Registry
	Cfg      Config
	L        Listener // nil-safe

	// context management (v0.2); see compact.go
	windowTokens  int // 0 disables auto-compaction
	reserveOutput int
	summarizer    Summarizer
	cal           *calibrator // shared across parent+child engines (atomic inside: never copy)

	// safety (v0.4); see approval.go — nil approver means headless
	// default-deny for approval-required tools
	approver Approver
	grants   map[string]bool

	// depth (v0.6); see subagent.go
	subagentCfg *SubagentConfig
	skillStore  *tools.SkillStore

	// telemetry (v1.0); see usage.go
	usage usageState

	// async pre-compaction (v1.1); see precompact.go
	pc preCompactState

	// structured event log (v1.1 production round; nil = disabled)
	events *obs.Logger

	// always-on instructions (omni.md / user instructions.md, v1.1)
	instructions string
}

// SetInstructions installs always-on system-prompt guidance (loaded by the
// CLI from omni.md / ~/.omni-harness/instructions.md).
func (e *Engine) SetInstructions(s string) { e.instructions = s }

// boardSummary returns the kanban summary for the prompt ("" when empty).
func boardSummary(workDir string) string {
	b, err := board.Load(workDir)
	if err != nil {
		return ""
	}
	return b.Summary()
}

// SetEventLog installs the structured event logger (nil disables).
func (e *Engine) SetEventLog(l *obs.Logger) { e.events = l }

// Events returns the logger for callers outside the engine (nil-safe).
func (e *Engine) Events() *obs.Logger { return e.events }

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// SetSkillStore enables skills: the catalog joins the system prompt and a
// load_skill tool is registered.
func (e *Engine) SetSkillStore(s *tools.SkillStore) { e.skillStore = s }

// SkillStore returns the installed store (nil when skills are disabled).
func (e *Engine) SkillStore() *tools.SkillStore { return e.skillStore }

// Run executes one user turn to completion. Every message the model will
// ever see is appended to the session exactly once, in order.
func (e *Engine) Run(ctx stdctx.Context, sess *session.Session, userText string) error {
	return e.RunWithListener(e.L, ctx, sess, userText)
}

// RunWithListener is Run with an explicit listener — multi-session servers
// run concurrent turns, each with its own listener (engine.L is just the
// default). The listener is turn-local: never mutate e.L mid-run.
func (e *Engine) RunWithListener(l Listener, ctx stdctx.Context, sess *session.Session, userText string) error {
	return e.RunTurn(TurnOpts{}, l, ctx, sess, userText)
}

// TurnOpts overrides per-turn defaults (zero fields = engine defaults):
// workers run with their own provider and budgets without touching the
// workspace engine's shared configuration.
type TurnOpts struct {
	Provider        provider.Provider // nil = engine provider
	MaxSteps        int               // 0 = Cfg.MaxSteps
	MaxTurnTokens   int               // 0 = Cfg.MaxTurnTokens
	ReasoningEffort string            // "" = provider default; low|medium|high|off (thinking dropdown)
}

// RunTurn is the full turn loop with per-turn overrides and event logging.
func (e *Engine) RunTurn(opts TurnOpts, l Listener, ctx stdctx.Context, sess *session.Session, userText string) error {
	p := opts.Provider
	if p == nil {
		p = e.Provider
	}
	maxSteps := opts.MaxSteps
	if maxSteps <= 0 {
		maxSteps = e.Cfg.MaxSteps
	}
	maxTurnTokens := opts.MaxTurnTokens
	if maxTurnTokens <= 0 {
		maxTurnTokens = e.Cfg.MaxTurnTokens
	}
	e.events.TurnStart(sess.ID, userText)
	start := time.Now()
	err := e.runTurn(p, maxSteps, maxTurnTokens, opts.ReasoningEffort, l, ctx, sess, userText)
	reason := "done"
	switch {
	case errors.Is(err, ErrInterrupted):
		reason = "interrupted"
	case errors.Is(err, ErrMaxSteps):
		reason = "max_steps"
	case errors.Is(err, ErrTurnBudget):
		reason = "budget"
	case err != nil:
		reason = "error"
	}
	e.events.TurnEnd(sess.ID, reason, time.Since(start).Milliseconds(), sess.TotalIn, sess.TotalOut)
	return err
}

func (e *Engine) runTurn(p provider.Provider, maxSteps, maxTurnTokens int, effort string, l Listener, ctx stdctx.Context, sess *session.Session, userText string) error {
	e.Cfg.defaults()

	if err := sess.Append(provider.Message{Role: provider.RoleUser, Content: userText}); err != nil {
		return fmt.Errorf("session write failed: %v", err)
	}

	toolNames := e.Tools.Definitions()
	var catalog []string
	if e.skillStore != nil {
		catalog = e.skillStore.CatalogLines()
	}
	system := hcontext.SystemPrompt(e.Tools.Env().WorkDir, names(toolNames), catalog, e.instructions)
	// board summary (v1.1 multi-agent): one line per open card, so the
	// model can pick up work unprompted
	if bs := boardSummary(e.Tools.Env().WorkDir); bs != "" {
		system += "\n\n# Kanban board (open cards)\n\n" + bs + "\n\nWork cards with your board tools (board_list/board_add/board_move/board_note); move a card to review when its work is done."
	}
	turnOut := 0

	for step := 0; step < maxSteps; step++ {
		// per-turn output budget: check BEFORE the next model call (v1.1)
		if maxTurnTokens > 0 && turnOut >= maxTurnTokens {
			return fmt.Errorf("%w: %d of %d tokens used", ErrTurnBudget, turnOut, maxTurnTokens)
		}
		kept, cerr := e.compactHistory(ctx, l, sess, system, toolNames)
		if cerr != nil {
			return cerr
		}
		msgs := hcontext.Assemble(system, kept)

		stepStart := time.Now()
		var stream <-chan provider.Event
		var err error
		if effort != "" {
			if ep, ok := p.(provider.EffortProvider); ok {
				stream, err = ep.StreamWithEffort(ctx, msgs, toolNames, effort)
			} else {
				stream, err = p.Stream(ctx, msgs, toolNames) // adapter can't tune effort: proceed with default
			}
		} else {
			stream, err = p.Stream(ctx, msgs, toolNames)
		}
		if err != nil {
			return err // adapter errors are already in the guidance register
		}
		assistant, err := e.consume(ctx, l, stream, msgs)
		if err != nil || ctx.Err() != nil {
			// Preserve any partial output before surfacing the failure.
			if assistant.Content != "" || len(assistant.ToolCalls) > 0 {
				assistant.Meta.Interrupted = ctx.Err() != nil
				sess.Append(assistant)
			}
			if ctx.Err() != nil {
				return ErrInterrupted
			}
			return err
		}
		if sess.Append(assistant) != nil {
			return fmt.Errorf("session write failed")
		}
		turnOut += assistant.Meta.OutputTokens
		e.observeStep(l, system, toolNames, msgs, assistant.Meta, stepStart)

		if len(assistant.ToolCalls) == 0 {
			return nil // final answer
		}

		// v0.0: dispatch sequentially — result order matches call order by
		// construction. Parallel dispatch with ordered appends lands in v0.1.
		for _, call := range assistant.ToolCalls {
			if err := e.execCall(ctx, l, sess, call); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ErrInterrupted
			}
		}
	}
	return ErrMaxSteps
}

// consume streams one model response into an assistant message. sent is the
// exact message list the request carried, for estimator calibration.
// While streaming, an approximate in-flight guard (chars/4 ≈ tokens) aborts
// a runaway response mid-generation when MaxTurnTokens is set — the loop-
// level exact check alone can't stop a single oversized step.
func (e *Engine) consume(ctx stdctx.Context, l Listener, stream <-chan provider.Event, sent []provider.Message) (provider.Message, error) {
	var (
		content   string
		reasoning string
		msg       provider.Message
		chars     int
	)
	msg.Role = provider.RoleAssistant
	msg.Meta = &provider.Meta{At: time.Now()}

	for ev := range stream {
		switch ev.Kind {
		case provider.EventDelta:
			content += ev.Text
			chars += len(ev.Text)
			if e.Cfg.MaxTurnTokens > 0 && chars/4 >= e.Cfg.MaxTurnTokens {
				msg.Content = content
				return msg, fmt.Errorf("%w: response exceeded ~%d tokens while streaming (partial text kept)", ErrTurnBudget, e.Cfg.MaxTurnTokens)
			}
			if l != nil {
				l.Delta(ev.Text)
			}
		case provider.EventReasoning:
			reasoning += ev.Text
			if l != nil {
				l.Reasoning(ev.Text)
			}
		case provider.EventDone:
			msg.Content = content
			msg.ToolCalls = ev.ToolCalls
			if ev.Usage != nil {
				msg.Meta.InputTokens = ev.Usage.InputTokens
				msg.Meta.OutputTokens = ev.Usage.OutputTokens
				e.calibration().report(ev.Usage.InputTokens, hcontext.MessagesTokens(sent))
			}
			msg.Meta.Reasoning = reasoning
			return msg, nil
		case provider.EventError:
			msg.Content = content
			msg.Meta.Reasoning = reasoning
			if errors.Is(ev.Err, provider.ErrCutStream) {
				// Partial text stands; the model re-issues next turn with guidance.
				return msg, fmt.Errorf("%w: the model response was cut off mid-stream — re-send your request; partial output was kept in the transcript", ErrCutStream)
			}
			return msg, ev.Err
		}
	}
	// Channel closed without a terminal event: treat as cut stream.
	msg.Content = content
	msg.Meta.Reasoning = reasoning
	return msg, fmt.Errorf("%w: provider stream ended unexpectedly", ErrCutStream)
}

// execCall runs one tool call and appends its tool-result message. The
// safety gate may replace execution with a guidance denial (deny-list,
// declined approval, headless default-deny); the transcript always records
// the outcome the model sees.
func (e *Engine) execCall(ctx stdctx.Context, l Listener, sess *session.Session, call provider.ToolCall) error {
	if call.ID == "" {
		call.ID = fmt.Sprintf("call_%d", time.Now().UnixNano())
	}

	if guidance, blocked := e.policyGate(ctx, l, sess, call); blocked {
		if l != nil {
			l.ToolResult(call, guidance, 0)
		}
		return sess.Append(provider.Message{
			Role:       provider.RoleTool,
			Content:    guidance,
			ToolCallID: call.ID,
			ToolName:   call.Name,
			Meta:       &provider.Meta{At: time.Now(), Denied: true},
		})
	}

	if l != nil {
		l.ToolStart(call)
	}
	// file-modifying tools show what will change, before it happens (v1.1)
	if editReviewTools[call.Name] {
		if path, diff, ok := tools.PreviewFor(call.Name, call.Args, e.Tools.Env()); ok && l != nil {
			l.Preview(path, diff)
		}
	}
	start := time.Now()

	result, err := e.dispatch(ctx, call)
	dur := time.Since(start).Milliseconds()
	out, truncated := tools.Cap(result, e.Cfg.MaxToolOutputBytes)

	if err != nil {
		out = "Error: " + err.Error() // guidance register, per spec §4
	}
	if l != nil {
		l.ToolResult(call, out, dur)
	}
	e.events.ToolCall(sess.ID, call.Name, dur, errString(err))

	meta := &provider.Meta{At: time.Now(), DurationMS: dur, Truncated: truncated}
	return sess.Append(provider.Message{
		Role:       provider.RoleTool,
		Content:    out,
		ToolCallID: call.ID,
		ToolName:   call.Name,
		Meta:       meta,
	})
}

// dispatch resolves and executes a tool call, translating every failure
// mode into guidance the model can act on within the same turn.
func (e *Engine) dispatch(ctx stdctx.Context, call provider.ToolCall) (string, error) {
	if call.ParseErr != "" {
		return "", fmt.Errorf("%s (the raw text was: %q) — re-issue the tool call with complete, valid JSON arguments", call.ParseErr, call.RawArgs)
	}
	tool, ok := e.Tools.Get(call.Name)
	if !ok {
		avail := make([]string, 0, 4)
		for _, d := range e.Tools.Definitions() {
			avail = append(avail, d.Name)
		}
		return "", fmt.Errorf("unknown tool %q. Available tools: %v — use one of those", call.Name, avail)
	}
	return tool.Exec(ctx, call.Args)
}

// ErrCutStream mirrors provider.ErrCutStream for engine consumers.
var ErrCutStream = provider.ErrCutStream

func names(defs []provider.ToolDef) []string {
	out := make([]string, len(defs))
	for i, d := range defs {
		out[i] = d.Name
	}
	return out
}
