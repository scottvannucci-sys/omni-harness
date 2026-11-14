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
	"strings"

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
		"its completion is announced automatically, and you can fetch its result later with the agent_result tool using this session id. "+
		"Tell the user what you delegated and continue.", sid), nil
}

// agentResultTool reads a spawned sub-agent's result (delegation feedback).
type agentResultTool struct{ env *Env }

func (t agentResultTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "agent_result",
		Description: "Retrieve the result of a sub-agent you previously spawned with spawn_agent (pass the session id spawn_agent returned). " +
			"Returns the agent's status, its final answer, and its token spend. Use it when your next step depends on a spawned agent's output.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"sessionId":{"type":"string","description":"the session id spawn_agent returned"}},` +
			`"required":["sessionId"]}`),
	}
}

func (t agentResultTool) PermLevel() Permission { return PermReadOnly }

func (t agentResultTool) Exec(_ stdctx.Context, raw json.RawMessage) (string, error) {
	var a struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.SessionID) == "" {
		return "", fmt.Errorf("sessionId is required — it is the id spawn_agent returned when you spawned the agent")
	}
	out, err := t.env.AgentResult(a.SessionID)
	if err != nil {
		return "", fmt.Errorf("%v — if you no longer have the id, ask the user to check the session list", err)
	}
	return out, nil
}

// RegisterSpawnAgent adds the spawn + result tools (called from
// RegisterBuiltins).
func RegisterSpawnAgent(reg *Registry) {
	_ = reg.Register(spawnAgentTool{env: reg.Env()})
	_ = reg.Register(agentResultTool{env: reg.Env()})
}
