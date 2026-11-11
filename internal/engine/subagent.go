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
		if d.Name == "task" {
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

	child := &Engine{
		Provider: e.Provider,
		Tools:    reg,
		Cfg:      Config{MaxSteps: maxSteps, MaxToolOutputBytes: e.Cfg.MaxToolOutputBytes},
		// L stays nil: the child runs silently; its transcript tells the story
		windowTokens:  e.windowTokens,
		reserveOutput: e.reserveOutput,
		summarizer:    e.summarizer,
		approver:      e.approver, // approvals remain human-gated
		cal:           e.cal,      // pointer: calibration shared, not copied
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

	start := time.Now()
	err := child.Run(ctx, sess, task)
	dur := time.Since(start).Round(time.Millisecond)

	// final assistant text = the result; failures return guidance
	var answer string
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if sess.Messages[i].Role == "assistant" {
			answer = sess.Messages[i].Content
			break
		}
	}

	switch {
	case err == nil:
		return fmt.Sprintf("[sub-agent result, %d steps, %s]\n%s",
			len(sess.Messages)-1, dur, strings.TrimSpace(answer)), nil
	case err == ErrMaxSteps:
		if answer != "" {
			return fmt.Sprintf("[sub-agent hit its step budget; partial result below]\n%s", strings.TrimSpace(answer)), nil
		}
		return "", fmt.Errorf("sub-agent hit its step budget with no result — retry with a narrower task")
	default:
		return "", fmt.Errorf("%v", err)
	}
}
