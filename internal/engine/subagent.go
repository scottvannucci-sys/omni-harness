package engine

// Sub-agent support (ROADMAP v0.6, docs/specs/depth.md): the task tool
// delegates to a fresh child engine with its own session. The child gets
// the parent's approver (approvals stay human-gated), the parent's safety
// config, but NO task tool — sub-agents cannot recurse.

import (
	stdctx "context"
	"fmt"
	"strings"
	"time"

	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

// SubagentConfig bounds child agents. Engine holds it via SetSubagentConfig.
type SubagentConfig struct {
	MaxDepth       int    // recursion budget (v0.6: 1 — children have no task tool)
	SessionDir     string // where child transcripts are saved ("" = no transcript)
	SkillCatalogue []string
}

// SetSubagentConfig enables the delegation path: without it (or without a
// workdir for child sessions) the task tool reports unavailability.
func (e *Engine) SetSubagentConfig(cfg SubagentConfig) {
	e.subagentCfg = &cfg
}

// RunSubtask implements tools.SubagentRunner: one child turn in a fresh
// session, bounded by maxSteps, returning the child's final text.
func (e *Engine) RunSubtask(ctx stdctx.Context, task string, maxSteps int) (string, error) {
	if e.subagentCfg == nil {
		return "", fmt.Errorf("sub-agents are not configured")
	}
	if e.subagentCfg.MaxDepth <= 0 {
		return "", fmt.Errorf("delegation depth exhausted")
	}

	// child registry: parent's tools MINUS the task tool (no recursion)
	reg := tools.NewRegistry(tools.NewEnv(e.Tools.Env().WorkDir, e.Cfg.MaxToolOutputBytes))
	reg.Env().SetDenyList(e.Tools.Env().DenyList())
	for _, d := range e.Tools.Definitions() {
		// No further delegation from a task child: the synchronous `task`
		// tool and the serve-side detached/teammate tools are all removed.
		// `load_skill` is re-created below against the child's skill store.
		switch d.Name {
		case "task", "spawn_agent", "send_agent", "load_skill":
			continue
		}
		t, ok := e.Tools.Get(d.Name)
		if !ok {
			continue
		}
		if err := reg.Register(t); err != nil {
			return "", fmt.Errorf("child registry: %v", err)
		}
	}
	if e.skillStore != nil {
		if err := reg.Register(tools.NewLoadSkill(e.skillStore)); err != nil {
			return "", fmt.Errorf("child registry: %v", err)
		}
	}

	approver := e.approver
	if approver != nil {
		// The child's transcript has its own ID, but only the parent is
		// registered with serve/UI approvers. Route the human decision under
		// the parent session so approval-required calls remain reachable.
		approver = childApprover{parent: e.approver, parentSessionID: sessionIDFromContext(ctx), childSessionID: "pending"}
	}
	reg.Env().SetAllowList(e.Tools.Env().AllowList())
	sbOn, sbMem := e.Tools.Env().Sandbox()
	reg.Env().SetSandbox(sbOn, sbMem)
	child := &Engine{
		Provider: e.Provider,
		Tools:    reg,
		Cfg: Config{
			MaxSteps:             maxSteps,
			MaxToolOutputBytes:   e.Cfg.MaxToolOutputBytes,
			ReviewEdits:          e.Cfg.ReviewEdits,
			DefaultAllowReadonly: e.Cfg.DefaultAllowReadonly,
			ApprovalMode:         e.Cfg.ApprovalMode,
			MaxTurnTokens:        e.Cfg.MaxTurnTokens,
		},
		// L stays nil: the child runs silently; its transcript tells the story
		windowTokens:  e.windowTokens,
		reserveOutput: e.reserveOutput,
		summarizer:    e.summarizer,
		approver:      approver, // approvals remain human-gated
		skillStore:    e.skillStore,
		instructions:  e.instructions,
		events:        e.events,
		cal:           e.cal, // pointer: calibration shared, not copied
	}

	var sess *session.Session
	if e.subagentCfg.SessionDir != "" {
		s, err := session.Create(e.subagentCfg.SessionDir)
		if err != nil {
			return "", fmt.Errorf("could not create the sub-agent transcript: %v", err)
		}
		sess = s
		defer s.Close()
	} else {
		sess = session.NewMemory()
	}
	if ca, ok := approver.(childApprover); ok {
		ca.childSessionID = sess.ID
		child.approver = ca
	}

	start := time.Now()
	err := child.Run(ctx, sess, task)
	dur := time.Since(start).Round(time.Millisecond)
	// Task children are internal parallel work on behalf of the parent and
	// have no serveSession-level accounting wrapper, so report the child's
	// model usage through the parent engine's auxiliary usage hook.
	childIn, childOut := sess.Totals()
	e.ReportUsage(childIn, childOut)

	// final assistant text = the result; failures return guidance
	var answer string
	msgs := sess.SnapshotMessages()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			answer = msgs[i].Content
			break
		}
	}

	switch {
	case err == nil:
		return fmt.Sprintf("[sub-agent result, %d steps, %s]\n%s",
			len(msgs)-1, dur, strings.TrimSpace(answer)), nil
	case err == ErrMaxSteps:
		if answer != "" {
			return fmt.Sprintf("[sub-agent hit its step budget; partial result below]\n%s", strings.TrimSpace(answer)), nil
		}
		return "", fmt.Errorf("sub-agent hit its step budget with no result — retry with a narrower task")
	default:
		return "", fmt.Errorf("%v", err)
	}
}

// childApprover keeps a task sub-agent's approvals human-gated through the
// parent's approver. If the child was started outside a session (unit tests
// calling RunSubtask directly), it leaves the request unchanged.
type childApprover struct {
	parent          Approver
	parentSessionID string
	childSessionID  string
}

func (a childApprover) RequestApproval(ctx stdctx.Context, req ApprovalRequest) (Decision, error) {
	if a.parent == nil {
		return "", fmt.Errorf("no approver available")
	}
	childID := a.childSessionID
	if childID == "pending" {
		childID = req.SessionID
	}
	if a.parentSessionID != "" {
		req.SessionID = a.parentSessionID
	}
	// Preserve the origin in the human-visible summary without changing the
	// routing contract (serve resolves approvals by SessionID).
	if childID != "" && a.parentSessionID != "" {
		req.Summary = "[sub-agent " + shortSubID(childID) + "] " + req.Summary
	}
	return a.parent.RequestApproval(ctx, req)
}

func shortSubID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
