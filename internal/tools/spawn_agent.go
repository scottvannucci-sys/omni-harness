package tools

// spawn_agent (v1.1): the MODEL spawns a detached sub-agent — fire-and-
// forget parallelism from chat. The spawned session runs with the same
// policy gates as everything else; slot/spend caps are enforced by the
// serve-side hook. Read-permissioned: spawning work is not itself a
// mutation (the spawned agent's own tool calls are gated normally), and
// the GUI's spawn button behaves the same way (DECISIONS #39).

import (
	stdctx "context"
	"encoding/json"
	"fmt"

	"omni-harness/internal/provider"
)

type spawnAgentTool struct{ env *Env }

func (t spawnAgentTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "spawn_agent",
		Description: "Spawn a DETACHED sub-agent that carries out a task in parallel with you, in its own session. " +
			"Use it when a subtask is self-contained and independent of your current work — e.g. 'research X while I refactor Y'. " +
			"The agent starts immediately and runs to completion; you will NOT see its output directly, and its finish is announced to the user. " +
			"After spawning, tell the user what you delegated and continue your own work. Do not wait for it, and do not spawn an agent for work that depends on your in-progress changes.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"task":{"type":"string","description":"complete, self-contained instructions for the agent — it starts with no context from this conversation"}},` +
			`"required":["task"]}`),
	}
}

func (t spawnAgentTool) PermLevel() Permission { return PermReadOnly }

func (t spawnAgentTool) Exec(_ stdctx.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Task string `json:"task"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	if len([]rune(a.Task)) < 8 {
		return "", fmt.Errorf("the task is too short to be self-contained — write complete instructions (goal, files/areas, what 'done' looks like)")
	}
	sid, err := t.env.SpawnAgent(a.Task)
	if err != nil {
		// caps and mode restrictions surface as guidance
		return "", fmt.Errorf("%v — tell the user, and continue without the sub-agent", err)
	}
	return fmt.Sprintf("sub-agent spawned as session %s. It runs detached with its own context; "+
		"its completion is announced when it finishes. Do not wait for it — tell the user what you delegated and continue.", sid), nil
}

// RegisterSpawnAgent adds the tool (called from RegisterBuiltins).
func RegisterSpawnAgent(reg *Registry) {
	_ = reg.Register(spawnAgentTool{env: reg.Env()})
}
