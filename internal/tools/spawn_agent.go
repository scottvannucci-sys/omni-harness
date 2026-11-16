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
			"Give it a NAME to create a persistent TEAMMATE: a named agent you can message again later with send_agent (multi-turn, remembers its own transcript). " +
			"Without a name the agent is a one-shot: it starts immediately, runs to completion, and its finish is announced to the user. " +
			"After spawning, tell the user what you delegated and continue your own work. Do not wait for it, and do not spawn an agent for work that depends on your in-progress changes.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"task":{"type":"string","description":"complete, self-contained instructions for the agent — it starts with no context from this conversation"},` +
			`"name":{"type":"string","description":"optional: a short name makes the agent a PERSISTENT TEAMMATE you can message again with send_agent"}},` +
			`"required":["task"]}`),
	}
}

func (t spawnAgentTool) PermLevel() Permission { return PermReadOnly }

func (t spawnAgentTool) Exec(_ stdctx.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Task string `json:"task"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	if len([]rune(a.Task)) < 8 {
		return "", fmt.Errorf("the task is too short to be self-contained — write complete instructions (goal, files/areas, what 'done' looks like)")
	}
	// named teammate path (v1.1 multi-agent arc): persistent, addressable
	if strings.TrimSpace(a.Name) != "" {
		sid, err := t.env.SpawnTeammate(strings.TrimSpace(a.Name), a.Task)
		if err != nil {
			return "", fmt.Errorf("%v — tell the user, and continue without the teammate", err)
		}
		return fmt.Sprintf("persistent teammate %q spawned as session %s. It runs its first task now; "+
			"message it again any time with send_agent (it keeps its own transcript and remembers your exchanges). "+
			"Tell the user what you delegated and continue.", a.Name, sid), nil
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

// sendAgentTool messages a named persistent teammate (multi-turn).
type sendAgentTool struct{ env *Env }

func (t sendAgentTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "send_agent",
		Description: "Send a follow-up message to a persistent teammate you spawned with a name. The message is appended to its transcript and it runs a new turn — it remembers your previous exchanges. " +
			"Use it to check progress, add context, or change direction. Do not use it on one-shot (unnamed) spawns.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"name":{"type":"string","description":"the teammate's name"},` +
			`"message":{"type":"string","description":"what you want to tell or ask the teammate"}},` +
			`"required":["name","message"]}`),
	}
}

func (t sendAgentTool) PermLevel() Permission { return PermReadOnly }

func (t sendAgentTool) Exec(_ stdctx.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	ok, err := t.env.SendTeammate(strings.TrimSpace(a.Name), a.Message)
	if err != nil {
		return "", fmt.Errorf("%v — tell the user", err)
	}
	if !ok {
		return "", fmt.Errorf("the message was not delivered — tell the user")
	}
	return fmt.Sprintf("message delivered to teammate %q — it will process it and its response will be announced. Continue your own work.", a.Name), nil
}

// SpawnTeammateFn is the GUI/model seam for named teammate spawns.
type SpawnTeammateFn func(name, task string) (sessionID string, err error)

// SendTeammateFn is the seam for messaging a named teammate.
type SendTeammateFn func(name, message string) (bool, error)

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

// RegisterSpawnAgent adds the spawn + result + send tools (called from
// RegisterBuiltins).
func RegisterSpawnAgent(reg *Registry) {
	_ = reg.Register(spawnAgentTool{env: reg.Env()})
	_ = reg.Register(agentResultTool{env: reg.Env()})
	_ = reg.Register(sendAgentTool{env: reg.Env()})
}
