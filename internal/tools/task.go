package tools

// Task tool (ROADMAP v0.6): delegate a focused subtask to a fresh sub-agent
// with its own context and session; the result returns here as one tool
// message. Sub-agents cannot recurse (no task tool in their registry) and
// share the parent's approver — approvals still reach a human.

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"strings"

	"omni-harness/internal/provider"
)

// SubagentRunner executes one subtask in a fresh context. The engine
// implements this (engine.RunSubtask); tests implement it with fakes.
// maxSteps bounds the child; the returned string is the child's final
// answer text (guidance-shaped on failure).
type SubagentRunner interface {
	RunSubtask(ctx stdctx.Context, task string, maxSteps int) (string, error)
}

// TaskTool delegates subtasks through a SubagentRunner.
type TaskTool struct {
	Runner   SubagentRunner
	MaxSteps int
}

func NewTaskTool(r SubagentRunner, maxSteps int) TaskTool {
	if maxSteps <= 0 {
		maxSteps = 15
	}
	return TaskTool{Runner: r, MaxSteps: maxSteps}
}

type taskArgs struct {
	Task string `json:"task"`
}

func (TaskTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "task",
		Description: "Delegate a focused subtask to a sub-agent: a fresh agent with its own context that runs the task " +
			"to completion and returns only its final answer. Use it for self-contained chunks of work that would flood " +
			"this conversation with detail — reading many files, a scoped investigation, drafting a section. " +
			"The sub-agent cannot delegate further and cannot see this conversation; include everything it needs in `task`.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "task": {"type": "string", "description": "Complete, self-contained instructions and context for the sub-agent"}
  },
  "required": ["task"]
}`),
	}
}

func (t TaskTool) PermLevel() Permission { return PermReadOnly } // delegation itself mutates nothing; the child's tools are gated separately

func (t TaskTool) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a taskArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Task) == "" {
		return "", fmt.Errorf(`task requires "task" — write complete, self-contained instructions`)
	}
	if t.Runner == nil {
		return "", fmt.Errorf("delegation is not available in this configuration — no sub-agent runner is installed")
	}
	result, err := t.Runner.RunSubtask(ctx, a.Task, t.MaxSteps)
	if err != nil {
		return "", fmt.Errorf("the sub-agent failed: %v — you can retry with a narrower task or do the work here", err)
	}
	return result, nil
}
