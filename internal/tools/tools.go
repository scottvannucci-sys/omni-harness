// Package tools holds the tool registry and builtin tools. Tool descriptions
// are prompt material: they teach the model when and how to use the tool.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"omni-harness/internal/provider"
)

// Env is shared tool state for one engine instance.
type Env struct {
	WorkDir        string // relative tool paths resolve against this
	MaxOutputBytes int    // hard cap applied by the engine; tools also self-cap

	deny  *DenyList  // command deny-list (set via SetDenyList)
	allow *AllowList // command allow-list (set via SetAllowList; v1.1)
	Jobs  *Jobs      // background job registry (v0.7)

	// OS process sandbox (v1.1 arc 4; Job Objects on Windows)
	sandboxOn    bool
	sandboxMemMB int

	// board onChange hook (v1.1 multi-agent): fires when board tools mutate
	// the kanban board (serve wires it to a GUI refresh notification)
	boardOnChange func()

	// agentSpawner (v1.1): lets the MODEL spawn a detached sub-agent
	// (serve wires it to the handler's spawn path — slot/spend caps apply
	// there). Returns the new session id.
	agentSpawner func(task string) (string, error)

	// named-teammate seams (v1.1 multi-agent arc): the model can create
	// persistent named agents and message them again
	teammateSpawner func(name, task string) (string, error)
	teammateSender  func(name, message string) (bool, error)

	// agentResulter (v1.1 delegation feedback): reads a spawned agent's
	// result by session id (serve wires it to the transcript reader; the
	// handler refuses sessions it didn't spawn).
	agentResulter func(sessionID string) (string, error)

	mu        sync.Mutex
	readFiles map[string]struct{} // absolute paths read this session (write_file gate)
}

func NewEnv(workDir string, maxOutputBytes int) *Env {
	return &Env{WorkDir: workDir, MaxOutputBytes: maxOutputBytes, Jobs: NewJobs(workDir), readFiles: map[string]struct{}{}}
}

// SetDenyList installs the command deny-list (nil = deny nothing at this gate).
func (e *Env) SetDenyList(d *DenyList) { e.deny = d }

// DenyList returns the installed deny-list (nil-safe).
func (e *Env) DenyList() *DenyList { return e.deny }

// SetAllowList installs the pre-approved command list (v1.1).
func (e *Env) SetAllowList(a *AllowList) { e.allow = a }

// AllowList returns the installed allow-list (nil-safe).
func (e *Env) AllowList() *AllowList { return e.allow }

// SetJobNotifier enables streaming background-job output to a surface
// (v1.1). The engine wires this to its Listener so every UI sees job
// progress live.
func (e *Env) SetJobNotifier(n JobNotifier) { e.Jobs.SetNotifier(n) }

// SetSandbox enables the OS process sandbox (Job Objects on Windows:
// kill-on-close + memory cap) for run_command and background jobs.
func (e *Env) SetSandbox(enabled bool, maxMemMB int) {
	e.sandboxOn = enabled
	e.sandboxMemMB = maxMemMB
	e.Jobs.SetSandbox(enabled, maxMemMB)
}

func (e *Env) Sandbox() (bool, int) { return e.sandboxOn, e.sandboxMemMB }

// SetBoardOnChange installs the kanban-board mutation hook.
func (e *Env) SetBoardOnChange(f func()) { e.boardOnChange = f }

// SetAgentSpawner installs the detached sub-agent spawn hook (serve-side;
// nil = the spawn_agent tool refuses with guidance).
func (e *Env) SetAgentSpawner(f func(task string) (string, error)) { e.agentSpawner = f }

// SpawnAgent runs the hook, if installed.
func (e *Env) SpawnAgent(task string) (string, error) {
	if e.agentSpawner == nil {
		return "", fmt.Errorf("no agent spawner is installed in this mode — spawn agents from the GUI, or use the task tool for synchronous subtasks")
	}
	return e.agentSpawner(task)
}

// SetAgentResulter installs the spawned-agent result hook (serve-side).
func (e *Env) SetAgentResulter(f func(sessionID string) (string, error)) { e.agentResulter = f }

// AgentResult reads a spawned agent's result, if the hook is installed.
func (e *Env) AgentResult(sessionID string) (string, error) {
	if e.agentResulter == nil {
		return "", fmt.Errorf("no agent result reader is installed in this mode — use `omni sessions -view <id>` instead")
	}
	return e.agentResulter(sessionID)
}

// SetTeammateSpawner installs the named-teammate spawn hook (serve-side).
func (e *Env) SetTeammateSpawner(f func(name, task string) (string, error)) { e.teammateSpawner = f }

// SpawnTeammate creates a named persistent agent via the hook.
func (e *Env) SpawnTeammate(name, task string) (sessionID string, err error) {
	if e.teammateSpawner == nil {
		return "", fmt.Errorf("no teammate spawner is installed in this mode — spawn teammates from the GUI")
	}
	return e.teammateSpawner(name, task)
}

// SetTeammateSender installs the named-teammate message hook (serve-side).
func (e *Env) SetTeammateSender(f func(name, message string) (bool, error)) { e.teammateSender = f }

// SendTeammate delivers a message to a named persistent agent via the hook.
func (e *Env) SendTeammate(name, message string) (bool, error) {
	if e.teammateSender == nil {
		return false, fmt.Errorf("no teammate sender is installed in this mode — message teammates from the GUI")
	}
	return e.teammateSender(name, message)
}

func (e *Env) MarkRead(absPath string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.readFiles[absPath] = struct{}{}
}

func (e *Env) WasRead(absPath string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.readFiles[absPath]
	return ok
}

// Tool is one capability the model can call.
type Tool interface {
	Def() provider.ToolDef
	Exec(ctx context.Context, args json.RawMessage) (string, error)
}

// Registry maps tool names to implementations, preserving definition order.
type Registry struct {
	env   *Env
	tools map[string]Tool
	order []string
}

func NewRegistry(env *Env) *Registry {
	return &Registry{env: env, tools: map[string]Tool{}}
}

func (r *Registry) Env() *Env { return r.env }

// RegisterBuiltins adds the builtin toolset (v1.1 includes search + edit).
func (r *Registry) RegisterBuiltins() error {
	for _, t := range []Tool{
		NewReadFile(r.env), NewWriteFile(r.env), NewEditFile(r.env),
		NewGrep(r.env), NewGlob(r.env), NewWebFetch(),
		NewRunCommand(r.env), NewJobOutput(r.env.Jobs), NewJobKill(r.env.Jobs),
	} {
		if err := r.Register(t); err != nil {
			return err
		}
	}
	RegisterBoardTools(r)
	RegisterSpawnAgent(r)
	return nil
}

// Register adds a tool; duplicate names are a programming error.
func (r *Registry) Register(t Tool) error {
	name := t.Def().Name
	if _, dup := r.tools[name]; dup {
		return fmt.Errorf("tool %q registered twice", name)
	}
	r.tools[name] = t
	r.order = append(r.order, name)
	return nil
}

// Definitions returns tool defs in registration order (stable prompts).
func (r *Registry) Definitions() []provider.ToolDef {
	defs := make([]provider.ToolDef, 0, len(r.order))
	for _, name := range r.order {
		defs = append(defs, r.tools[name].Def())
	}
	return defs
}

func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// unmarshalArgs decodes tool arguments; invalid JSON becomes guidance for
// the model, not a crash (agent-loop spec §3).
func unmarshalArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil // no args; tools validate required fields themselves
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("tool arguments were not valid JSON for the schema: %v — re-issue the call with complete, valid JSON arguments", err)
	}
	return nil
}

// Cap truncates oversized results with a suffix that tells the model how to
// get the rest — truncation is guidance, never a silent cliff.
func Cap(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	cut := s[:maxBytes]
	return cut + fmt.Sprintf("\n\n[output truncated at %d bytes — re-run with a narrower query (offset/limit, head/tail, or a more specific path) to see the rest]", maxBytes), true
}
