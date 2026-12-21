// Package engine implements the agent loop (docs/specs/agent-loop.md).
// The loop is deliberately dumb: intelligence lives in prompts, tool
// descriptions, and the guidance appended to tool results.
package engine

import (
	stdctx "context"
	"errors"
	"fmt"
	"strings"
	"sync"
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
	// ApprovalMode selects the approval posture (safety.approval_mode):
	//   strict  — only the built-in read-only list / user allow-list skip
	//   relaxed — additionally pre-approve curated dev workflows (and safe
	//             chains of trusted commands) plus MCP readOnlyHint tools
	//   auto    — never ask; only the absolute deny-list still refuses
	// The zero value / unrecognized value is strict (fail closed).
	ApprovalMode string
	// MaxTurnTokens aborts a turn once its model output exceeds this many
	// tokens (0 = unlimited). The transcript stays resumable.
	MaxTurnTokens int
}

// Approval modes understood by safety.approval_mode.
const (
	ApprovalModeStrict  = "strict"
	ApprovalModeRelaxed = "relaxed"
	ApprovalModeAuto    = "auto"
)

// NormalizeApprovalMode lower-cases a configured mode and maps anything not
// understood to strict (the safest posture). validateConfig rejects unknown
// values at startup; direct engine callers fail closed here.
func NormalizeApprovalMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ApprovalModeAuto:
		return ApprovalModeAuto
	case ApprovalModeRelaxed:
		return ApprovalModeRelaxed
	default:
		return ApprovalModeStrict
	}
}

// ValidApprovalMode reports whether mode names a supported posture.
func ValidApprovalMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ApprovalModeStrict, ApprovalModeRelaxed, ApprovalModeAuto:
		return true
	}
	return false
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
	// stateMu guards the per-session approval grants and the pre-compaction
	// registry. One Engine serves many concurrent sessions in serve, so
	// mutable state must never be an unguarded map or shared slot.
	stateMu sync.Mutex
	grants  map[string]bool

	// depth (v0.6); see subagent.go
	subagentCfg *SubagentConfig
	skillStore  *tools.SkillStore

	// telemetry (v1.0); see usage.go
	usageMu sync.Mutex
	usage   usageState

	// async pre-compaction (v1.1); see precompact.go
	// Both registries are keyed by the live *session.Session, so concurrent
	// sessions never share a summary cache or a compacted view.
	pc    map[*session.Session]*preCompactState
	views map[*session.Session]*sessionView

	// structured event log (v1.1 production round; nil = disabled)
	events *obs.Logger

	// always-on instructions (omni.md / user instructions.md, v1.1)
	instructions string

	// usageHook reports internal provider usage not attached to a user
	// session (summarizer calls, task children, MCP server-initiated
	// sampling). serve wires it to the workspace's daily spend tracker.
	usageHook func(inputTokens, outputTokens int)

	cfgOnce sync.Once
	calOnce sync.Once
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

// SetUsageHook installs the callback for auxiliary provider usage.
func (e *Engine) SetUsageHook(f func(inputTokens, outputTokens int)) {
	e.stateMu.Lock()
	e.usageHook = f
	e.stateMu.Unlock()
}

// ReportUsage forwards auxiliary token usage to the installed hook.
func (e *Engine) ReportUsage(inputTokens, outputTokens int) {
	if inputTokens <= 0 && outputTokens <= 0 {
		return
	}
	e.stateMu.Lock()
	f := e.usageHook
	e.stateMu.Unlock()
	if f != nil {
		f(inputTokens, outputTokens)
	}
}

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
	e.cfgOnce.Do(func() { e.Cfg.defaults() })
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
	ctx = withSessionID(ctx, sess.ID)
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
		assistant, err := e.consume(ctx, l, stream, msgs, maxTurnTokens)
		if err != nil || ctx.Err() != nil {
			// Preserve any partial output before surfacing the failure.
			if assistant.Content != "" || len(assistant.ToolCalls) > 0 {
				assistant.Meta.Interrupted = ctx.Err() != nil
				normalizeToolCallIDs(&assistant)
				if aerr := sess.Append(assistant); aerr != nil {
					return fmt.Errorf("session write failed: %v", aerr)
				}
				if ctx.Err() != nil {
					// Provider-valid transcript invariant: every assistant
					// tool_call must have a matching tool result, even when
					// cancellation arrived before dispatch.
					if terr := e.appendCancelledToolResults(l, sess, assistant.ToolCalls, 0); terr != nil {
						return terr
					}
				}
			}
			if ctx.Err() != nil {
				return ErrInterrupted
			}
			return err
		}
		normalizeToolCallIDs(&assistant)
		if aerr := sess.Append(assistant); aerr != nil {
			return fmt.Errorf("session write failed: %v", aerr)
		}
		turnOut += assistant.Meta.OutputTokens
		e.observeStep(l, system, toolNames, msgs, assistant.Meta, stepStart)

		// Enforce the effective budget (which may be a per-worker override)
		// before executing tools or declaring the turn complete. Checking
		// only at the top of the next iteration let an oversized final
		// answer return success and let an oversized tool step run anyway.
		if maxTurnTokens > 0 && turnOut >= maxTurnTokens {
			return fmt.Errorf("%w: %d of %d tokens used", ErrTurnBudget, turnOut, maxTurnTokens)
		}
		if len(assistant.ToolCalls) == 0 {
			return nil // final answer
		}

		// v0.0: dispatch sequentially — result order matches call order by
		// construction. Parallel dispatch with ordered appends lands in v0.1.
		for i, call := range assistant.ToolCalls {
			if ctx.Err() != nil {
				if terr := e.appendCancelledToolResults(l, sess, assistant.ToolCalls, i); terr != nil {
					return terr
				}
				return ErrInterrupted
			}
			if err := e.execCall(ctx, l, sess, call); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ErrInterrupted
		}
	}
	return ErrMaxSteps
}

type sessionIDContextKey struct{}

func withSessionID(ctx stdctx.Context, id string) stdctx.Context {
	return stdctx.WithValue(ctx, sessionIDContextKey{}, id)
}

func sessionIDFromContext(ctx stdctx.Context) string {
	id, _ := ctx.Value(sessionIDContextKey{}).(string)
	return id
}

// normalizeToolCallIDs gives provider-compatible ids to calls that arrived
// without one. This must happen before the assistant message is persisted so
// the assistant's tool_calls ids and the following tool results agree.
func normalizeToolCallIDs(msg *provider.Message) {
	for i := range msg.ToolCalls {
		if msg.ToolCalls[i].ID == "" {
			msg.ToolCalls[i].ID = fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), i)
		}
	}
}

const interruptedToolGuidance = "Error: the turn was interrupted before this tool call ran — it was NOT executed. Re-issue it in a later turn if it is still needed."

// appendCancelledToolResults answers tool calls from start onward when a turn
// is interrupted. Without these messages the persisted transcript ends with
// an assistant tool_calls round and the next provider request is rejected.
func (e *Engine) appendCancelledToolResults(l Listener, sess *session.Session, calls []provider.ToolCall, start int) error {
	for _, call := range calls[start:] {
		if l != nil {
			l.ToolResult(call, interruptedToolGuidance, 0)
		}
		if err := sess.Append(provider.Message{
			Role:       provider.RoleTool,
			Content:    interruptedToolGuidance,
			ToolCallID: call.ID,
			ToolName:   call.Name,
			Meta:       &provider.Meta{At: time.Now(), Denied: true},
		}); err != nil {
			return fmt.Errorf("session write failed: %v", err)
		}
	}
	return nil
}

// consume streams one model response into an assistant message. sent is the
// exact message list the request carried, for estimator calibration.
// While streaming, an approximate in-flight guard (chars/4 ≈ tokens) aborts
// a runaway response mid-generation when MaxTurnTokens is set — the loop-
// level exact check alone can't stop a single oversized step.
func (e *Engine) consume(ctx stdctx.Context, l Listener, stream <-chan provider.Event, sent []provider.Message, maxTurnTokens int) (provider.Message, error) {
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
			if maxTurnTokens > 0 && chars/4 >= maxTurnTokens {
				msg.Content = content
				msg.Meta.Reasoning = reasoning
				return msg, fmt.Errorf("%w: response exceeded ~%d tokens while streaming (partial text kept)", ErrTurnBudget, maxTurnTokens)
			}
			if l != nil {
				l.Delta(ev.Text)
			}
		case provider.EventReasoning:
			reasoning += ev.Text
			chars += len(ev.Text)
			if maxTurnTokens > 0 && chars/4 >= maxTurnTokens {
				msg.Content = content
				msg.Meta.Reasoning = reasoning
				return msg, fmt.Errorf("%w: response exceeded ~%d tokens while streaming (partial text kept)", ErrTurnBudget, maxTurnTokens)
			}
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
