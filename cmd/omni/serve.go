package main

// omni serve — exposes the engine over the omni JSON-RPC protocol (stdio or
// a Unix-domain socket). The handler owns the live state: one current
// session, one active turn, and the set of attached client emitters. This
// state outlives any single client: killing the TUI never kills a turn, and
// a reconnecting client re-attaches to the running stream.

import (
	stdctx "context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"omni-harness/internal/board"
	"omni-harness/internal/engine"
	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
	"omni-harness/internal/spend"
	"omni-harness/internal/tools"
)

// serveHandler implements ipc.Handler over live engines. Multi-session
// (v1.1): any number of sessions can be open at once, each with its own
// turn state and approval channel; turns on different sessions run
// concurrently (the engine's listener is per-turn). Multi-workspace
// (v1.1): named projects each get their own engine (lazily built on first
// switch), session store, and omni.md; the default workspace keeps the
// process-cwd sessions dir for backward compatibility. One handler mutex
// guards the maps and per-session fields — explicit critical sections
// only, never nested (DECISIONS #21).
type serveHandler struct {
	mu          sync.Mutex
	info        ipc.InitializeResult
	cfg         cfg
	ws          map[string]*wsState // by workspace name
	active      string              // active workspace name
	sid2ws      map[string]string   // session id → workspace name (routing)
	workers     int                 // running board workers (capped)
	dispatching bool                // auto-pickup dispatch in progress
	listeners   []net.Listener      // open listeners (closed on shutdown)
	activeSess  string              // session the user is interacting with (completion announcements)

	// spawned-session registry (v1.1 delegation feedback): sessions this
	// server spawned (agents + workers) — agent_result can only read these
	spawned map[string]*spawnedInfo

	// durable teammates (v1.1 multi-agent arc): named persistent agents
	teammates map[string]*teammate

	emitters []ipc.Emitter // every attached connection sees every stream
}

// wsState is one workspace: its engine and open sessions.
type wsState struct {
	name        string
	path        string // absolute workspace path (tool root, omni.md root)
	sessionsDir string
	engine      *engine.Engine
	open        map[string]*serveSession
	spend       *spend.Tracker // daily token total for this workspace
}

// serveSession is the live state of one open session.
type serveSession struct {
	sess          *session.Session
	activeKey     string
	activeCancel  stdctx.CancelFunc
	activeRunning bool
	turnStart     time.Time

	// approval flow (v0.4): at most one pending request per session;
	// responses race with turn cancellation
	approvalPending bool
	approvalChan    chan engine.Decision
	approvalReq     engine.ApprovalRequest // full details for reconnect rebroadcast
}

func newServeHandler(c cfg) (*serveHandler, error) {
	workDir, err := os.Getwd()
	if err != nil {
		workDir = "."
	}
	eng, err := newEngineFor(c, workDir, c.maxSteps)
	if err != nil {
		return nil, err
	}
	def := &wsState{name: "default", path: workDir, sessionsDir: c.sessionsDir, engine: eng, open: map[string]*serveSession{}, spend: spend.New(spend.Path(workDir))}
	// Summaries, task children, and MCP-sampling calls all charge the same
	// workspace daily tracker as interactive turns.
	def.engine.SetUsageHook(func(in, out int) { def.spend.Add(in + out) })
	h := &serveHandler{
		cfg:    c,
		ws:     map[string]*wsState{"default": def},
		active: "default",
		sid2ws: map[string]string{},
	}
	h.info = ipc.InitializeResult{
		Protocol:      ipc.ProtocolVersion,
		Server:        "omni",
		Version:       omniVersion,
		Model:         c.Model,
		BaseURL:       c.BaseURL,
		ContextWindow: c.contextWindow,
	}
	return h, nil
}

// wsFor returns the workspace owning a session id (falls back to the
// active workspace for ids that are not open yet).
func (h *serveHandler) wsFor(sessionID string) *wsState {
	h.mu.Lock()
	defer h.mu.Unlock()
	if name, ok := h.sid2ws[sessionID]; ok {
		return h.ws[name]
	}
	return h.ws[h.active]
}

// activeWS returns the active workspace.
func (h *serveHandler) activeWS() *wsState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ws[h.active]
}

// ensureWorkspace returns the named workspace, building its engine on
// first use (lazy: switching is cheap until a workspace is touched). MCP
// servers are re-registered per workspace engine — a documented cost of
// workspace isolation (each server process is workspace-scoped).
func (h *serveHandler) ensureWorkspace(name string) (*wsState, error) {
	h.mu.Lock()
	if ws := h.ws[name]; ws != nil {
		h.mu.Unlock()
		return ws, nil
	}
	path, ok := h.cfg.projects[name]
	h.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown workspace %q — configured projects: %v", name, h.configuredProjects())
	}
	eng, err := newEngineFor(h.cfg, path, h.cfg.maxSteps)
	if err != nil {
		return nil, fmt.Errorf("workspace %q: %v", name, err)
	}
	eng.SetApprover(h) // approvals ride the protocol (routed by session id)
	// background-job output streams to every client (jobs are
	// workspace-scoped but session-less)
	eng.Tools.Env().SetJobNotifier(func(jobID, chunk string) {
		h.emitTurn("", ipc.NotifyJobOutput, map[string]any{"jobId": jobID, "chunk": chunk, "workspace": name})
	})
	// board tool mutations refresh GUIs and feed auto-pickup in every
	// workspace; the model's spawn_agent tool routes through the handler
	eng.Tools.Env().SetBoardOnChange(func() {
		h.notifyBoardChanged()
		h.maybeDispatch()
	})
	eng.Tools.Env().SetAgentSpawner(func(task string) (string, error) {
		sid, rpcErr := h.spawnDetached(task, "model-spawned", "", "")
		if rpcErr != nil {
			return "", fmt.Errorf("%s", rpcErr.Message)
		}
		return sid, nil
	})
	eng.Tools.Env().SetTeammateSpawner(func(name, task string) (string, error) {
		res, rpcErr := h.SpawnTeammate(name, task)
		if rpcErr != nil {
			return "", fmt.Errorf("%s", rpcErr.Message)
		}
		return res.SessionID, nil
	})
	eng.Tools.Env().SetTeammateSender(func(name, message string) (bool, error) {
		return h.SendTeammate(name, message)
	})
	eng.Tools.Env().SetAgentResulter(func(sessionID string) (string, error) {
		res, err := h.agentResult(sessionID)
		if err != nil {
			return "", err
		}
		out := "status: " + res.Status + " · tool calls: " + fmt.Sprint(res.ToolCalls) +
			" · tokens: " + fmt.Sprint(res.TokensIn) + "/" + fmt.Sprint(res.TokensOut)
		if res.ErrHint != "" {
			out += " · " + res.ErrHint
		}
		if res.Status == "running" {
			return out + "\n(the agent is still running — poll again later)", nil
		}
		return out + "\nfinal answer:\n" + res.FinalText, nil
	})
	ws := &wsState{
		name:        name,
		path:        path,
		sessionsDir: filepath.Join(path, ".omni", "sessions"),
		engine:      eng,
		open:        map[string]*serveSession{},
		spend:       spend.New(spend.Path(path)),
	}
	eng.SetUsageHook(func(in, out int) { ws.spend.Add(in + out) })
	h.mu.Lock()
	if existing := h.ws[name]; existing != nil { // raced with a parallel switch
		h.mu.Unlock()
		return existing, nil // the losing engine idles until process exit (rare)
	}
	h.ws[name] = ws
	h.mu.Unlock()
	return ws, nil
}

func (h *serveHandler) configuredProjects() []string {
	names := make([]string, 0, len(h.cfg.projects)+1)
	names = append(names, "default")
	for n := range h.cfg.projects {
		names = append(names, n)
	}
	return names
}

// WorkspaceList reports the configured workspaces (optional capability).
func (h *serveHandler) WorkspaceList() ipc.WorkspaceListResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []ipc.WorkspaceInfo{{Name: "default", Path: h.ws["default"].path}}
	for name, path := range h.cfg.projects {
		out = append(out, ipc.WorkspaceInfo{Name: name, Path: path})
	}
	return ipc.WorkspaceListResult{Workspaces: out, Active: h.active}
}

// WorkspaceSwitch makes the named workspace active: new sessions land
// there, session.list shows its store. Already-running turns elsewhere
// keep running (per-workspace engines).
func (h *serveHandler) WorkspaceSwitch(name string) (ipc.WorkspaceSwitchResult, *ipc.RPCError) {
	ws, err := h.ensureWorkspace(name)
	if err != nil {
		return ipc.WorkspaceSwitchResult{}, rpcInternal(err)
	}
	h.mu.Lock()
	h.active = ws.name
	h.mu.Unlock()
	return ipc.WorkspaceSwitchResult{Name: ws.name, Path: ws.path}, nil
}

// sessionState returns the live state for id across workspaces, or nil.
func (h *serveHandler) sessionState(id string) *serveSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	if name, ok := h.sid2ws[id]; ok {
		return h.ws[name].open[id]
	}
	return nil
}

// serveApprover marks serveHandler as an engine.Approver over the protocol.
// RequestApproval broadcasts approval.request (with sessionId) and waits for
// approval.respond (or turn interrupt/cancel).
func (h *serveHandler) RequestApproval(ctx stdctx.Context, req engine.ApprovalRequest) (engine.Decision, error) {
	h.mu.Lock()
	wsName, ok := h.sid2ws[req.SessionID]
	if !ok {
		h.mu.Unlock()
		return engine.Deny, fmt.Errorf("approval for unknown session %q", req.SessionID)
	}
	st := h.ws[wsName].open[req.SessionID]
	if st == nil {
		h.mu.Unlock()
		return engine.Deny, fmt.Errorf("approval for unknown session %q", req.SessionID)
	}
	if st.approvalPending {
		h.mu.Unlock()
		return engine.Deny, fmt.Errorf("another approval is pending in this session")
	}
	ch := make(chan engine.Decision, 1)
	st.approvalChan = ch
	st.approvalPending = true
	st.approvalReq = req
	es := append([]ipc.Emitter(nil), h.emitters...)
	h.mu.Unlock()

	params := approvalParams(req)
	for _, e := range es {
		e.Emit(ipc.NotifyApprovalRequest, params)
	}

	select {
	case dec, ok := <-ch:
		if !ok { // closed by Interrupt
			return engine.Deny, fmt.Errorf("turn interrupted while awaiting approval")
		}
		return dec, nil
	case <-ctx.Done():
		h.mu.Lock()
		if wsName, ok := h.sid2ws[req.SessionID]; ok {
			if st := h.ws[wsName].open[req.SessionID]; st != nil {
				st.approvalChan = nil
				st.approvalPending = false
				st.approvalReq = engine.ApprovalRequest{}
			}
		}
		h.mu.Unlock()
		return "", ctx.Err()
	}
}

// approvalParams is the wire form of a pending approval request. Reconnect
// re-emits these full details (tool/summary/path/diff), not just a status.
func approvalParams(req engine.ApprovalRequest) map[string]any {
	p := map[string]any{"tool": req.Tool, "summary": req.Summary, "sessionId": req.SessionID}
	if req.Diff != "" {
		p["path"] = req.Path
		p["diff"] = req.Diff
	}
	return p
}

// serveListener is a turn-local listener tagged with its session id, so
// every notification can be routed by multi-session clients.
type serveListener struct {
	h   *serveHandler
	sid string
}

func (l serveListener) emit(method string, params any) {
	l.h.emitTurn(l.sid, method, params)
}

func (l serveListener) Delta(text string) {
	l.emit(ipc.NotifyStreamDelta, map[string]string{"text": text})
}
func (l serveListener) Reasoning(text string) {
	l.emit(ipc.NotifyStreamReasoning, map[string]string{"text": text})
}
func (l serveListener) ToolStart(call provider.ToolCall) {
	l.emit(ipc.NotifyToolEvent, map[string]any{"phase": "start", "name": call.Name, "argsPreview": oneLine(string(call.Args))})
}
func (l serveListener) ToolResult(call provider.ToolCall, result string, durMS int64) {
	prev, capped := ipc.CapPreview(result)
	// name rides the done event too — the GUI's activity summary needs it
	// (its absence rendered as "✓ undefined"; found in the field)
	l.emit(ipc.NotifyToolEvent, map[string]any{"phase": "done", "name": call.Name, "resultPreview": prev, "durationMs": durMS, "truncated": capped})
}
func (l serveListener) Compacted(evicted, kept int) {
	l.emit(ipc.NotifyCompacted, map[string]any{"evicted": evicted, "kept": kept})
}

// Usage forwards step telemetry to all attached clients (TUI/GUI status).
func (l serveListener) Usage(info engine.UsageInfo) {
	l.emit(ipc.NotifyUsage, map[string]any{
		"contextTokens": info.ContextTokens,
		"windowTokens":  info.WindowTokens,
		"outTokens":     info.OutTokens,
		"durationMs":    info.DurationMS,
		"tokPerSec":     info.TokPerSec,
	})
}

// Preview broadcasts what a file-modifying tool is about to change.
func (l serveListener) Preview(path, diff string) {
	d, capped := ipc.CapPreview(diff)
	l.emit(ipc.NotifyToolEvent, map[string]any{"phase": "preview", "name": "diff", "path": path, "diff": d, "truncated": capped})
}

// JobOutput streams background-job output to every attached client.
func (l serveListener) JobOutput(jobID, chunk string) {
	c, capped := ipc.CapPreview(chunk)
	l.emit(ipc.NotifyJobOutput, map[string]any{"jobId": jobID, "chunk": c, "truncated": capped})
}

// PreCompacted broadcasts that a background summary is cached for the next
// eviction (GUI/TUI can show "compaction ready").
func (l serveListener) PreCompacted(n int) {
	l.emit(ipc.NotifyCompacted, map[string]any{"evicted": n, "kept": -1, "precompacted": true})
}

// ApprovalRequested is a no-op here: the notification is emitted by the
// serveHandler approver with full request details.
func (l serveListener) ApprovalRequested(tool, args string) {}

// ---- ipc.Handler ----

func (h *serveHandler) Initialize(p ipc.InitializeParams) (ipc.InitializeResult, *ipc.RPCError) {
	if p.Protocol != ipc.ProtocolVersion {
		return ipc.InitializeResult{}, &ipc.RPCError{
			Code:    ipc.CodeServerError,
			Message: fmt.Sprintf("protocol mismatch: client speaks %d, server speaks %d — update one side", p.Protocol, ipc.ProtocolVersion),
		}
	}
	return h.info, nil
}

func (h *serveHandler) SessionList() (ipc.SessionListResult, *ipc.RPCError) {
	ws := h.activeWS()
	infos, err := session.List(ws.sessionsDir)
	if err != nil {
		return ipc.SessionListResult{}, rpcInternal(err)
	}
	out := make([]ipc.SessionInfo, 0, len(infos))
	for _, in := range infos {
		out = append(out, ipc.SessionInfo{ID: in.ID, FirstTask: in.FirstTask, Modified: in.Modified.Format(time.RFC3339), SizeBytes: in.SizeBytes})
	}
	return ipc.SessionListResult{Sessions: out}, nil
}

func (h *serveHandler) SessionNew() (ipc.SessionNewResult, *ipc.RPCError) {
	ws := h.activeWS()
	s, err := session.Create(ws.sessionsDir)
	if err != nil {
		return ipc.SessionNewResult{}, rpcInternal(err)
	}
	h.mu.Lock()
	ws.open[s.ID] = &serveSession{sess: s}
	h.sid2ws[s.ID] = ws.name
	h.activeSess = s.ID // completion announcements land in the newest session
	h.mu.Unlock()
	return ipc.SessionNewResult{SessionID: s.ID}, nil
}

func (h *serveHandler) SessionResume(id string, caller ipc.Emitter) (ipc.SessionResumeResult, *ipc.RPCError) {
	// route to the workspace that owns this session (a resumed session may
	// belong to a non-active workspace); unknown ids try the active one
	h.mu.Lock()
	wsName, known := h.sid2ws[id]
	if !known {
		wsName = h.active
	}
	ws := h.ws[wsName]
	h.mu.Unlock()

	path, err := sessionIDArg(ws.sessionsDir, id)
	if err != nil {
		return ipc.SessionResumeResult{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: err.Error()}
	}
	// Reconnecting to an already-open session must KEEP the live object.
	// Loading a fresh copy from disk and assigning it over st.sess left the
	// running turn appending to the old object while later turns resumed
	// from a stale snapshot.
	h.mu.Lock()
	if st := ws.open[id]; st != nil {
		h.activeSess = id
		snap := h.snapshotLocked(st.sess)
		snap.Running = st.activeRunning
		pending := st.approvalPending
		pendingReq := st.approvalReq
		h.mu.Unlock()
		if pending {
			if pendingReq.Tool != "" {
				h.emitTurn(id, ipc.NotifyApprovalRequest, approvalParams(pendingReq))
			} else {
				h.emitTurn(id, ipc.NotifyApprovalRequest, map[string]string{"status": "pending"})
			}
		}
		return ipc.SessionResumeResult{SessionID: id, Snapshot: snap}, nil
	}
	h.mu.Unlock()

	s, err := session.Load(path)
	if err != nil {
		return ipc.SessionResumeResult{}, rpcInternal(err)
	}

	h.mu.Lock()
	existing, ok := ws.open[id]
	if ok {
		// Raced with another resume while we were reading the file: discard
		// our duplicate handle and keep the first live one.
		h.activeSess = id
		snap := h.snapshotLocked(existing.sess)
		snap.Running = existing.activeRunning
		h.mu.Unlock()
		_ = s.Close()
		return ipc.SessionResumeResult{SessionID: id, Snapshot: snap}, nil
	}
	ws.open[id] = &serveSession{sess: s}
	h.sid2ws[id] = ws.name
	h.activeSess = id // actual tab activity for parent-routed completion announcements
	snap := h.snapshotLocked(s)
	snap.Running = h.ws[wsName].open[id].activeRunning
	h.mu.Unlock()
	return ipc.SessionResumeResult{SessionID: s.ID, Snapshot: snap}, nil
}

func (h *serveHandler) SubmitTurn(p ipc.TurnSubmitParams) *ipc.RPCError {
	ws := h.wsFor(p.SessionID)
	// daily token cap: refuse new work when today's aggregate is spent
	// (running turns finish; the cap re-opens at local midnight)
	if ws.spend.OverCap(h.cfg.dailyTokenCap) {
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf(
			"daily token cap reached (%d of %d tokens today in this workspace) — dispatch is paused until midnight; raise agents.daily_token_cap if this is expected",
			ws.spend.Today(), h.cfg.dailyTokenCap)}
	}
	h.mu.Lock()
	st := ws.open[p.SessionID]
	if st == nil {
		open := make([]string, 0, len(ws.open))
		for id := range ws.open {
			open = append(open, id)
		}
		h.mu.Unlock()
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf("session %q is not open (open in %s: %v) — call session.new or session.resume first", p.SessionID, ws.name, open)}
	}
	if st.activeRunning {
		h.mu.Unlock()
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: "a turn is already running in this session — interrupt it first"}
	}
	if st.activeKey == p.IdempotencyKey && p.IdempotencyKey != "" {
		h.mu.Unlock()
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: "duplicate idempotency key"}
	}

	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	st.activeCancel = cancel
	st.activeKey = p.IdempotencyKey
	st.activeRunning = true
	st.turnStart = time.Now()
	// Parent-routed agent completion announcements must follow the session
	// that actually submits work, not whichever tab was last resumed.
	h.activeSess = p.SessionID
	sess, text := st.sess, p.Text
	h.mu.Unlock()

	// turns on different sessions run concurrently; each carries its own
	// listener tagged with the session id; the thinking dropdown applies
	// per turn via the provider's EffortProvider when supported
	beforeIn, beforeOut := sess.Totals()
	opts := engine.TurnOpts{ReasoningEffort: p.Reasoning}
	runErr := ws.engine.RunTurn(opts, serveListener{h: h, sid: p.SessionID}, ctx, sess, text)
	afterIn, afterOut := sess.Totals()
	ws.spend.Add((afterIn - beforeIn) + (afterOut - beforeOut))

	h.mu.Lock()
	st.activeRunning = false
	st.activeCancel = nil
	dur := time.Since(st.turnStart).Milliseconds()
	in, out := sess.Totals()
	h.mu.Unlock()

	outcome := ipc.TurnOutcome{DurationMS: dur, TokensIn: in, TokensOut: out, SessionID: p.SessionID}
	switch {
	case runErr == nil:
		outcome.Reason = "done"
	case errors.Is(runErr, engine.ErrInterrupted):
		outcome.Reason = "interrupted"
	case errors.Is(runErr, engine.ErrMaxSteps):
		outcome.Reason = "max_steps"
	case errors.Is(runErr, engine.ErrTurnBudget):
		outcome.Reason = "budget"
	default:
		outcome.Reason = "error"
		outcome.Error = runErr.Error()
	}
	h.emitTurn(p.SessionID, ipc.NotifyTurnComplete, outcome)
	return nil
}

func (h *serveHandler) Interrupt() (bool, *ipc.RPCError) {
	// no session id given (TUI/stdio convention): cancel every running turn
	// across all workspaces
	h.mu.Lock()
	var cancels []stdctx.CancelFunc
	var chans []chan engine.Decision
	for _, ws := range h.ws {
		for _, st := range ws.open {
			if st.activeRunning && st.activeCancel != nil {
				cancels = append(cancels, st.activeCancel)
			}
			if st.approvalPending && st.approvalChan != nil {
				chans = append(chans, st.approvalChan)
			}
			if st.approvalPending {
				st.approvalPending = false
				st.approvalChan = nil
				st.approvalReq = engine.ApprovalRequest{}
			}
		}
	}
	h.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	// an approval that can no longer be answered must not wedge the turn
	for _, ch := range chans {
		close(ch)
	}
	return len(cancels) > 0, nil
}

// InterruptSession cancels one session's turn (multi-session GUIs send the
// tab's session id). Available as an optional capability.
func (h *serveHandler) InterruptSession(id string) (bool, *ipc.RPCError) {
	ws := h.wsFor(id)
	h.mu.Lock()
	st := ws.open[id]
	if st == nil {
		h.mu.Unlock()
		return false, nil
	}
	cancel := st.activeCancel
	running := st.activeRunning
	var ch chan engine.Decision
	if st.approvalPending {
		ch = st.approvalChan
		st.approvalPending = false
		st.approvalChan = nil
		st.approvalReq = engine.ApprovalRequest{}
	}
	h.mu.Unlock()
	if !running && ch == nil {
		return false, nil
	}
	if cancel != nil {
		cancel()
	}
	if ch != nil {
		close(ch)
	}
	return running, nil
}

// ApprovalRespond answers the oldest pending approval across sessions
// (FIFO). Multi-session clients that route by session id can use
// ApprovalRespondSession.
func (h *serveHandler) ApprovalRespond(decision string) (bool, *ipc.RPCError) {
	h.mu.Lock()
	var ch chan engine.Decision
	for _, ws := range h.ws {
		for _, st := range ws.open {
			if st.approvalPending && st.approvalChan != nil {
				ch = st.approvalChan
				st.approvalPending = false
				st.approvalChan = nil
				st.approvalReq = engine.ApprovalRequest{}
				break
			}
		}
		if ch != nil {
			break
		}
	}
	h.mu.Unlock()
	if ch == nil {
		return false, nil
	}
	return deliverDecision(ch, decision), nil
}

// ApprovalRespondSession answers the pending approval of one session.
func (h *serveHandler) ApprovalRespondSession(id, decision string) (bool, *ipc.RPCError) {
	ws := h.wsFor(id)
	h.mu.Lock()
	st := ws.open[id]
	if st == nil || !st.approvalPending || st.approvalChan == nil {
		h.mu.Unlock()
		return false, nil
	}
	ch := st.approvalChan
	st.approvalPending = false
	st.approvalChan = nil
	st.approvalReq = engine.ApprovalRequest{}
	h.mu.Unlock()
	return deliverDecision(ch, decision), nil
}

func deliverDecision(ch chan engine.Decision, decision string) bool {
	switch decision {
	case "allow_once":
		ch <- engine.AllowOnce
	case "allow_session":
		ch <- engine.AllowSession
	case "deny":
		ch <- engine.Deny
	default:
		return false
	}
	return true
}

// UIToolsInfo feeds the GUI sidebar (optional capability used by the HTTP
// index): builtin tools with permission badges, MCP servers with counts,
// and the configured projects/workspaces.
func (h *serveHandler) UIToolsInfo() ipc.UIToolsPayload {
	payload := ipc.UIToolsPayload{Tools: []ipc.UITool{}, MCP: []ipc.UIMCPServer{}, Projects: []ipc.UIProject{}}
	h.mu.Lock()
	activeName := h.active
	active := h.ws[activeName]
	defaultPath := h.ws["default"].path
	projects := make(map[string]string, len(h.cfg.projects))
	for k, v := range h.cfg.projects {
		projects[k] = v
	}
	mcpServers := make(map[string]mcpServerConfig, len(h.cfg.mcpServers))
	for k, v := range h.cfg.mcpServers {
		mcpServers[k] = v
	}
	h.mu.Unlock()
	if active == nil {
		return payload
	}
	for _, def := range active.engine.Tools.Definitions() {
		perm := "approval-required"
		tool, ok := active.engine.Tools.Get(def.Name)
		if ok && tools.PermissionFor(tool) == tools.PermReadOnly {
			perm = "readonly"
		}
		entry := ipc.UITool{Name: def.Name, Description: def.Description, Perm: perm}
		if mcpTool, ok := tool.(tools.MCPTool); ok {
			entry.Server = mcpTool.Server
			entry.Perm = "mcp"
		}
		payload.Tools = append(payload.Tools, entry)
	}
	for name, sc := range mcpServers {
		count := 0
		for _, t := range payload.Tools {
			if t.Server == name {
				count++
			}
		}
		payload.MCP = append(payload.MCP, ipc.UIMCPServer{Name: name, Tools: count, Sampling: sc.Sampling})
	}
	payload.Projects = append(payload.Projects, ipc.UIProject{Name: "default", Path: defaultPath, Active: activeName == "default"})
	for name, path := range projects {
		payload.Projects = append(payload.Projects, ipc.UIProject{Name: name, Path: path, Active: activeName == name})
	}
	return payload
}

// Drain waits up to max for running turns to finish (interrupting whatever
// remains), then closes every open session. Used by graceful shutdown.
func (h *serveHandler) Drain(max time.Duration) {
	deadline := time.Now().Add(max)
	for {
		h.mu.Lock()
		running := 0
		for _, ws := range h.ws {
			for _, st := range ws.open {
				if st.activeRunning {
					running++
				}
			}
		}
		h.mu.Unlock()
		if running == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	// interrupt whatever is still running, then close all sessions
	h.Interrupt()
	// Cancellation is observed at the next stream/tool boundary. Give those
	// goroutines a bounded moment to append their interrupted results before
	// the session files are closed underneath them.
	settle := time.Now().Add(2 * time.Second)
	for time.Now().Before(settle) {
		h.mu.Lock()
		busy := false
		for _, ws := range h.ws {
			for _, st := range ws.open {
				if st.activeRunning {
					busy = true
				}
			}
		}
		h.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ws := range h.ws {
		for _, st := range ws.open {
			if st.sess != nil {
				st.sess.Close()
			}
		}
		ws.open = map[string]*serveSession{}
	}
	h.sid2ws = map[string]string{}
}

// trackListener records a listener for shutdown (and untracks on close).
func (h *serveHandler) trackListener(ln net.Listener) net.Listener {
	h.mu.Lock()
	h.listeners = append(h.listeners, ln)
	h.mu.Unlock()
	return &trackedListener{Listener: ln, h: h}
}

type trackedListener struct {
	net.Listener
	h *serveHandler
}

func (t *trackedListener) Close() error {
	err := t.Listener.Close()
	t.h.mu.Lock()
	for i, x := range t.h.listeners {
		if x == t {
			t.h.listeners = append(t.h.listeners[:i], t.h.listeners[i+1:]...)
			break
		}
	}
	t.h.mu.Unlock()
	return err
}

// ---- kanban board + workers (v1.1 multi-agent, docs/specs/board.md) ----

// activeBoard loads the active workspace's board.
func (h *serveHandler) activeBoard() (*board.Board, error) {
	return board.Load(h.activeWS().path)
}

// boardSnapshot renders a board for the wire.
func boardSnapshot(b *board.Board) ipc.BoardSnapshot {
	snap := ipc.BoardSnapshot{Cards: []ipc.UICard{}}
	for _, c := range b.Cards() {
		snap.Cards = append(snap.Cards, ipc.UICard{
			ID: c.ID, Title: c.Title, Column: c.Column, Session: c.Session, Agent: c.Agent, Notes: c.Notes,
		})
	}
	return snap
}

// notifyBoardChanged broadcasts the refresh signal (board tool mutations
// hook here via the engine env; handler mutations call it directly).
func (h *serveHandler) notifyBoardChanged() {
	h.emitTurn("", ipc.NotifyBoardUpdate, map[string]any{"workspace": h.active})
}

func (h *serveHandler) BoardGet() (ipc.BoardSnapshot, *ipc.RPCError) {
	b, err := h.activeBoard()
	if err != nil {
		return ipc.BoardSnapshot{}, rpcInternal(err)
	}
	return boardSnapshot(b), nil
}

func (h *serveHandler) BoardAdd(title, column string) (ipc.BoardSnapshot, *ipc.RPCError) {
	b, err := h.activeBoard()
	if err != nil {
		return ipc.BoardSnapshot{}, rpcInternal(err)
	}
	if _, err := b.Add(title, column); err != nil {
		return ipc.BoardSnapshot{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: err.Error()}
	}
	h.notifyBoardChanged()
	h.maybeDispatch() // auto-pickup: a new todo card may start a worker
	return boardSnapshot(b), nil
}

func (h *serveHandler) BoardMove(id, column string) (ipc.BoardSnapshot, *ipc.RPCError) {
	b, err := h.activeBoard()
	if err != nil {
		return ipc.BoardSnapshot{}, rpcInternal(err)
	}
	if err := b.Move(id, column); err != nil {
		return ipc.BoardSnapshot{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: err.Error()}
	}
	h.notifyBoardChanged()
	h.maybeDispatch() // auto-pickup: a card moved to todo may start a worker
	return boardSnapshot(b), nil
}

// AgentStart spawns a detached worker session bound to a board card: the
// card is claimed (column → in-progress), a session is created, and a turn
// runs with worker instructions. Bounded by agents.max_workers.
func (h *serveHandler) AgentStart(cardID string) (ipc.AgentStartResult, *ipc.RPCError) {
	return h.startWorker(cardID)
}

// startWorker is the spawn path shared by the GUI/IPC and the auto-pickup
// dispatcher. The worker slot is reserved atomically up front (then
// released on every failure path) so concurrent dispatchers cannot
// over-spawn past the cap.
func (h *serveHandler) startWorker(cardID string) (ipc.AgentStartResult, *ipc.RPCError) {
	ws := h.activeWS()
	b, err := board.Load(ws.path)
	if err != nil {
		return ipc.AgentStartResult{}, rpcInternal(err)
	}
	if ws.spend.OverCap(h.cfg.dailyTokenCap) {
		return ipc.AgentStartResult{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf(
			"daily token cap reached (%d of %d today) — worker dispatch paused until midnight",
			ws.spend.Today(), h.cfg.dailyTokenCap)}
	}
	h.mu.Lock()
	if h.workers >= h.cfg.maxWorkers {
		h.mu.Unlock()
		return ipc.AgentStartResult{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf("worker cap reached (%d) — wait for a worker to finish or raise agents.max_workers", h.cfg.maxWorkers)}
	}
	h.workers++ // reserve; released on every path below
	h.mu.Unlock()
	releaseSlot := func() {
		h.mu.Lock()
		h.workers--
		h.mu.Unlock()
	}

	// claim BEFORE creating the session so double-spawns race on the board,
	// not on sessions
	workerName := fmt.Sprintf("worker-%d", time.Now().UnixNano()%10000)
	if err := b.Claim(cardID, workerName, ""); err != nil {
		releaseSlot()
		return ipc.AgentStartResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: err.Error()}
	}
	// resolve the claimed card for instructions
	var card board.Card
	for _, c := range b.Cards() {
		if c.ID == cardID {
			card = c
		}
	}

	// per-card model directive: a note "model:<profile>" runs the worker on
	// that saved model profile (fallback: the workspace default, with a
	// warning in the worker prompt). Profile data never leaves the config.
	workerModel := ""
	modelWarning := ""
	h.mu.Lock()
	nc := h.cfg // local copy: a card directive must never rewrite server defaults
	for _, n := range card.Notes {
		if strings.HasPrefix(strings.TrimSpace(n), "model:") {
			name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n), "model:"))
			if m, ok := h.cfg.modelProfiles[name]; ok {
				workerModel = name
				nc.Backend, nc.BaseURL, nc.Model, nc.APIKey = m.Backend, m.BaseURL, m.Model, m.APIKey
				nc.APIKeyRef = m.APIKeyRef
			} else {
				modelWarning = name
			}
		}
	}
	workerSteps := h.cfg.workerMaxSteps
	workerTokens := h.cfg.workerMaxTurnTokens
	h.mu.Unlock()
	opts := engine.TurnOpts{MaxSteps: workerSteps, MaxTurnTokens: workerTokens}
	if workerModel != "" {
		opts.Provider = newProvider(nc)
	}
	if modelWarning != "" {
		modelWarning = "\n\nWARNING: this card requested model profile " + modelWarning +
			", which is not configured — running on the workspace default model instead."
	}

	s, err := session.Create(ws.sessionsDir)
	if err != nil {
		_ = b.Release(cardID)
		releaseSlot()
		return ipc.AgentStartResult{}, rpcInternal(err)
	}
	if err := b.Claim(cardID, workerName, s.ID); err != nil { // bind the session id
		_ = s.Close()
		releaseSlot()
		return ipc.AgentStartResult{}, rpcInternal(err)
	}

	notes := ""
	if len(card.Notes) > 0 {
		notes = "\nCard notes:\n  - " + strings.Join(card.Notes, "\n  - ")
	}
	prompt := fmt.Sprintf(
		"You are worker %s on the kanban board. Your card:\n\n%s [%s] %s%s%s\n\n"+
			"Do the work in this workspace with your normal tools. When the work is done, "+
			"move the card with board_move {\"id\":%q,\"column\":\"review\"} and add a board_note "+
			"summarizing what you did (files changed, how to verify). If you cannot finish, "+
			"say why in a board_note and move the card back to todo instead.",
		workerName, card.ID, card.Column, card.Title, notes, modelWarning, card.ID)

	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	h.mu.Lock()
	ws.open[s.ID] = &serveSession{sess: s, activeCancel: cancel, activeRunning: true, turnStart: time.Now()}
	h.sid2ws[s.ID] = ws.name
	parentSessionID := h.activeSess
	h.mu.Unlock()
	h.trackSpawnedFrom(s.ID, workerName, cardID, parentSessionID)

	// worker turn: detached (returns immediately); notifications stream via
	// the session-tagged broadcast, the board refreshes on card changes
	ws.engine.Events().Worker(cardID, s.ID, workerName, "spawned")
	beforeIn, beforeOut := s.Totals()
	go func() {
		runErr := ws.engine.RunTurn(opts, serveListener{h: h, sid: s.ID}, ctx, s, prompt)
		afterIn, afterOut := s.Totals()
		ws.spend.Add((afterIn - beforeIn) + (afterOut - beforeOut))
		h.mu.Lock()
		if st := ws.open[s.ID]; st != nil {
			st.activeRunning = false
			st.activeCancel = nil
		}
		h.workers--
		h.mu.Unlock()
		outcome := ipc.TurnOutcome{SessionID: s.ID}
		switch {
		case runErr == nil:
			outcome.Reason = "done"
			// Do not leave finished work looking like a live claim until the
			// reaper requeues it. If the model forgot board_move, park its
			// still-owned card in review for the human.
			for _, c := range b.Cards() {
				if c.ID == cardID && c.Agent == workerName && c.Column == "in-progress" {
					_ = b.Move(cardID, "review")
					_ = b.Note(cardID, fmt.Sprintf("%s finished its turn; auto-parked in review by the harness", workerName))
				}
			}
		case errors.Is(runErr, engine.ErrInterrupted):
			outcome.Reason = "interrupted"
		case errors.Is(runErr, engine.ErrMaxSteps):
			outcome.Reason = "max_steps"
		case errors.Is(runErr, engine.ErrTurnBudget):
			outcome.Reason = "budget"
		default:
			outcome.Reason = "error"
			outcome.Error = runErr.Error()
			// failed workers release their claim; the card STAYS in
			// in-progress unclaimed — the dispatcher only picks todo cards,
			// so a repeatedly failing card never auto-retry-loops
			_ = b.Release(cardID)
		}
		ws.engine.Events().Worker(cardID, s.ID, workerName, "ended:"+outcome.Reason)
		h.emitTurn(s.ID, ipc.NotifyTurnComplete, outcome)
		h.notifyBoardChanged()
		h.maybeDispatch() // a freed slot may let the next card start
	}()
	return ipc.AgentStartResult{SessionID: s.ID, CardID: cardID}, nil
}

// reapStaleClaims releases board claims whose worker is gone: a claim on
// an in-progress card is stale when its linked session is not actively
// running (or has none) and the claim is older than the timeout. Released
// cards return to todo with an explanatory note so auto-pickup can retry
// on a fresh worker. Timeout 0 = reaper off.
func (h *serveHandler) reapStaleClaims() {
	timeout := time.Duration(h.cfg.claimTimeoutMinutes) * time.Minute
	if timeout <= 0 {
		return
	}
	ws := h.activeWS()
	b, err := board.Load(ws.path)
	if err != nil {
		return
	}
	h.mu.Lock()
	reaped := 0
	for _, c := range b.Cards() {
		if c.Agent == "" || c.Column != "in-progress" {
			continue
		}
		if time.Since(c.Updated) < timeout {
			continue
		}
		// actively running workers are never stale
		if st := ws.open[c.Session]; st != nil && st.activeRunning {
			continue
		}
		if err := b.Release(c.ID); err == nil {
			_ = b.Move(c.ID, "todo")
			_ = b.Note(c.ID, fmt.Sprintf("auto-released: claim was stale (no active worker for over %s)", timeout))
			ws.engine.Events().Worker(c.ID, c.Session, c.Agent, "reaped")
			reaped++
		}
	}
	h.mu.Unlock()
	if reaped > 0 {
		h.notifyBoardChanged() // OUTSIDE the lock (DECISIONS #21 — a locked
		// emitTurn self-deadlocks; caught by the reaper tests)
	}
}

// maybeDispatch reaps stale claims (always — the reaper is independent of
// auto-pickup) and then auto-starts workers on unclaimed todo cards while
// capacity remains (agents.auto_pickup). Serialized so concurrent triggers
// cannot over-spawn; claim races degrade to a skipped card.
func (h *serveHandler) maybeDispatch() {
	h.mu.Lock()
	auto, ws := h.cfg.autoPickup, h.ws[h.active]
	dispatching := h.dispatching
	h.dispatching = true
	h.mu.Unlock()
	if dispatching || ws == nil {
		return
	}
	defer func() {
		h.mu.Lock()
		h.dispatching = false
		h.mu.Unlock()
	}()
	h.reapStaleClaims() // free stale claims before (maybe) claiming new work
	if !auto {
		return
	}
	b, err := board.Load(ws.path)
	if err != nil {
		return
	}
	for _, c := range b.Cards() { // oldest first
		h.mu.Lock()
		room := h.workers < h.cfg.maxWorkers
		h.mu.Unlock()
		if !room {
			return
		}
		if c.Column != "todo" || c.Agent != "" {
			continue // backlog waits for a human; claimed cards are busy
		}
		if _, rpcErr := h.startWorker(c.ID); rpcErr != nil {
			ws.engine.Events().Dispatch(c.ID, false, "spawn failed: "+rpcErr.Message)
			return // cap hit or claim race: this round is done
		}
		ws.engine.Events().Dispatch(c.ID, true, "auto-pickup")
	}
}

// AgentSpawn spins up a sub-agent from the GUI: a detached session running
// the given task, no board card involved. Same slot cap, spend cap, and
// session-routed notifications as board workers (v1.1).
func (h *serveHandler) AgentSpawn(text, preset, reasoning string) (ipc.AgentStartResult, *ipc.RPCError) {
	text = strings.TrimSpace(text)
	if text == "" {
		return ipc.AgentStartResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "task text is required — type what the agent should do, then press spawn"}
	}
	sid, rpcErr := h.spawnDetached(text, "agent", preset, reasoning)
	if rpcErr != nil {
		return ipc.AgentStartResult{}, rpcErr
	}
	return ipc.AgentStartResult{SessionID: sid}, nil
}

// ---- durable teammates (v1.1 multi-agent arc completion) ----

// teammate is a NAMED, addressable, persistent agent: one session bound to
// a name, re-invocable across turns (send a message → a new turn runs on
// the same transcript). The registry lives on the handler; names are
// unique per server.
type teammate struct {
	SessionID string
	Workspace string
	Created   time.Time
	LastSend  time.Time
	Spawner   string // "gui" | "model" | workerName
}

// registerTeammate binds a name to a session (caller checked duplicates).
func (h *serveHandler) registerTeammate(name, sid, spawner string) {
	h.mu.Lock()
	if h.teammates == nil {
		h.teammates = map[string]*teammate{}
	}
	h.teammates[name] = &teammate{SessionID: sid, Workspace: h.active, Created: time.Now(), LastSend: time.Now(), Spawner: spawner}
	h.mu.Unlock()
}

// SpawnTeammate creates a named persistent agent (capability RPC).
func (h *serveHandler) SpawnTeammate(name, task string) (ipc.AgentStartResult, *ipc.RPCError) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 40 {
		return ipc.AgentStartResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "a teammate name is required (max 40 chars)"}
	}
	task = strings.TrimSpace(task)
	if task == "" {
		return ipc.AgentStartResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "task text is required — describe the teammate's ongoing role"}
	}
	h.mu.Lock()
	if _, exists := h.teammates[name]; exists {
		h.mu.Unlock()
		return ipc.AgentStartResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: fmt.Sprintf("a teammate named %q already exists — use agent.send to message it, or pick another name", name)}
	}
	h.mu.Unlock()

	// the FIRST task mentions its name so the agent knows its identity
	fullTask := fmt.Sprintf("You are a persistent teammate named %q. %s", name, task)
	sid, rpcErr := h.spawnDetached(fullTask, "teammate:"+name, "", "")
	if rpcErr != nil {
		return ipc.AgentStartResult{}, rpcErr
	}
	h.registerTeammate(name, sid, "gui")
	h.emitTurn("", ipc.NotifyTeammates, map[string]any{})
	return ipc.AgentStartResult{SessionID: sid, Name: name}, nil
}

// SendTeammate delivers a follow-up message to a named agent: appended to
// its transcript and a new turn starts on the same session (multi-turn
// continuity). Same caps as spawn; refused while the teammate's turn is
// still running.
func (h *serveHandler) SendTeammate(name, message string) (bool, *ipc.RPCError) {
	message = strings.TrimSpace(message)
	if message == "" {
		return false, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "message text is required"}
	}
	// lock discipline (DECISIONS #21): ONE explicit critical section for the
	// lookup+state checks; the earlier draft held the lock across the whole
	// function and re-locked mid-way — a self-deadlock the teammate tests
	// caught before shipping
	h.mu.Lock()
	tm := h.teammates[name]
	if tm == nil {
		names := make([]string, 0, len(h.teammates))
		for n := range h.teammates {
			names = append(names, n)
		}
		h.mu.Unlock()
		return false, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: fmt.Sprintf("no teammate named %q (known: %v)", name, names)}
	}
	ws := h.ws[tm.Workspace]
	st := ws.open[tm.SessionID]
	if st == nil {
		h.mu.Unlock()
		return false, &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf("teammate %q is not loaded — resume session %s first", name, tm.SessionID)}
	}
	if st.activeRunning {
		h.mu.Unlock()
		return false, &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf("teammate %q is still running — wait for its turn to complete", name)}
	}
	if ws.spend.OverCap(h.cfg.dailyTokenCap) {
		h.mu.Unlock()
		return false, &ipc.RPCError{Code: ipc.CodeServerError, Message: "daily token cap reached — send paused until midnight"}
	}
	if h.workers >= h.cfg.maxWorkers {
		h.mu.Unlock()
		return false, &ipc.RPCError{Code: ipc.CodeServerError, Message: "worker cap reached — wait for an agent to finish"}
	}
	h.workers++
	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	st.activeCancel = cancel
	st.activeRunning = true
	st.turnStart = time.Now()
	sess, sid := st.sess, st.sess.ID
	tm.LastSend = time.Now()
	beforeIn, beforeOut := sess.Totals()
	h.mu.Unlock()

	// the RPC returns immediately; the follow-up turn runs detached (same
	// grammar as spawns — a send must never block the caller)
	go func() {
		runErr := ws.engine.RunTurn(engine.TurnOpts{}, serveListener{h: h, sid: sid}, ctx, sess, message)
		// Turn totals are cumulative for the whole session. Charge only the
		// delta this follow-up added; adding TotalIn+TotalOut again charged
		// every earlier turn on every follow-up and prematurely hit the cap.
		afterIn, afterOut := sess.Totals()
		ws.spend.Add((afterIn - beforeIn) + (afterOut - beforeOut))
		h.mu.Lock()
		st.activeRunning = false
		st.activeCancel = nil
		h.workers--
		h.mu.Unlock()
		outcome := ipc.TurnOutcome{SessionID: sid}
		if runErr == nil {
			outcome.Reason = "done"
		} else if errors.Is(runErr, engine.ErrInterrupted) {
			outcome.Reason = "interrupted"
		} else if errors.Is(runErr, engine.ErrTurnBudget) {
			outcome.Reason = "budget"
		} else if errors.Is(runErr, engine.ErrMaxSteps) {
			outcome.Reason = "max_steps"
		} else {
			outcome.Reason = "error"
			outcome.Error = runErr.Error()
		}
		ws.engine.Events().Worker("-", sid, "teammate:"+name, "ended:"+outcome.Reason)
		h.emitTurn(sid, ipc.NotifyTurnComplete, outcome)
		h.emitTurn("", ipc.NotifyTeammates, map[string]any{}) // refresh live running dots
		h.notifyBoardChanged()
	}()
	return true, nil
}

// TeammateList reports the named agents (capability RPC).
func (h *serveHandler) TeammateList() ipc.TeammatesResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []ipc.UITeammate{}
	for name, tm := range h.teammates {
		running := false
		if ws := h.ws[tm.Workspace]; ws != nil {
			if st := ws.open[tm.SessionID]; st != nil {
				running = st.activeRunning
			}
		}
		out = append(out, ipc.UITeammate{Name: name, SessionID: tm.SessionID, Running: running})
	}
	return ipc.TeammatesResult{Teammates: out}
}

// spawnDetached is the shared spawn path for GUI spawns, the model's
// spawn_agent tool, and agent presets: slot cap → spend cap → session →
// detached turn. label names the spawner in the event log. preset names a
// configured agent preset ("") — its model profile and thinking effort are
// applied per turn without touching the workspace default.
func (h *serveHandler) spawnDetached(text, label, preset, reasoning string) (string, *ipc.RPCError) {
	ws := h.activeWS()
	opts := engine.TurnOpts{ReasoningEffort: reasoning}
	if preset != "" {
		h.mu.Lock()
		p, ok := h.cfg.agentPresets[preset]
		h.mu.Unlock()
		if !ok {
			return "", &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "unknown agent preset " + preset}
		}
		if p.Effort != "" {
			opts.ReasoningEffort = p.Effort // preset overrides the dropdown when it specifies one
		}
		if p.Model != "" {
			h.mu.Lock()
			m, known := h.cfg.modelProfiles[p.Model]
			nc := h.cfg
			h.mu.Unlock()
			if !known {
				return "", &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "preset " + preset + " references model profile " + p.Model + ", which is no longer configured"}
			}
			// run the agent on the preset's provider (worker-directive style:
			// per-turn provider, workspace default untouched)
			nc.Backend, nc.BaseURL, nc.Model, nc.APIKey = m.Backend, m.BaseURL, m.Model, m.APIKey
			nc.APIKeyRef = m.APIKeyRef // resolved by newProvider
			opts.Provider = newProvider(nc)
		}
	}
	if ws.spend.OverCap(h.cfg.dailyTokenCap) {
		return "", &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf(
			"daily token cap reached (%d of %d today) — agent spawn paused until midnight",
			ws.spend.Today(), h.cfg.dailyTokenCap)}
	}
	h.mu.Lock()
	if h.workers >= h.cfg.maxWorkers {
		n := h.cfg.maxWorkers
		h.mu.Unlock()
		return "", &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf("worker cap reached (%d) — wait for an agent to finish or raise agents.max_workers", n)}
	}
	h.workers++ // reserve; released on every path below
	h.mu.Unlock()
	releaseSlot := func() {
		h.mu.Lock()
		h.workers--
		h.mu.Unlock()
	}

	s, err := session.Create(ws.sessionsDir)
	if err != nil {
		releaseSlot()
		return "", rpcInternal(err)
	}
	h.mu.Lock()
	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	ws.open[s.ID] = &serveSession{sess: s, activeCancel: cancel, activeRunning: true, turnStart: time.Now()}
	h.sid2ws[s.ID] = ws.name
	parentID := h.activeSess
	h.mu.Unlock()
	h.trackSpawnedFrom(s.ID, label, "", parentID) // parent recorded for completion routing
	parentSession := h.sessionByID(parentID)      // announcements land in the recorded parent
	ws.engine.Events().Worker("-", s.ID, label, "spawned")
	beforeIn, beforeOut := s.Totals()
	go func() {
		runErr := ws.engine.RunTurn(opts, serveListener{h: h, sid: s.ID}, ctx, s, text)
		afterIn, afterOut := s.Totals()
		ws.spend.Add((afterIn - beforeIn) + (afterOut - beforeOut))
		h.mu.Lock()
		if st := ws.open[s.ID]; st != nil {
			st.activeRunning = false
			st.activeCancel = nil
		}
		h.workers--
		h.mu.Unlock()
		outcome := ipc.TurnOutcome{SessionID: s.ID}
		switch {
		case runErr == nil:
			outcome.Reason = "done"
		case errors.Is(runErr, engine.ErrInterrupted):
			outcome.Reason = "interrupted"
		case errors.Is(runErr, engine.ErrMaxSteps):
			outcome.Reason = "max_steps"
		case errors.Is(runErr, engine.ErrTurnBudget):
			outcome.Reason = "budget"
		default:
			outcome.Reason = "error"
			outcome.Error = runErr.Error()
		}
		ws.engine.Events().Worker("-", s.ID, label, "ended:"+outcome.Reason)
		h.emitTurn(s.ID, ipc.NotifyTurnComplete, outcome)
		// delegation feedback: announce INTO the recorded spawning session
		// (registry-backed routing, not the active-session heuristic)
		h.injectCompletionBySession(parentSession, s.ID, outcome)
		if strings.HasPrefix(label, "teammate:") {
			h.emitTurn("", ipc.NotifyTeammates, map[string]any{}) // spawn-turn finished: refresh dot
		}
		h.maybeDispatch()
	}()
	return s.ID, nil
}

// sessionByID returns the live session object for parent-routed completion
// announcements, or nil if it is no longer open.
func (h *serveHandler) sessionByID(id string) *session.Session {
	if id == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	name, ok := h.sid2ws[id]
	if !ok {
		return nil
	}
	if ws := h.ws[name]; ws != nil {
		if st := ws.open[id]; st != nil {
			return st.sess
		}
	}
	return nil
}

// activeParentSession returns the session the user last interacted with
// (new/resume/submit set it), or nil.
func (h *serveHandler) activeParentSession() *session.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	sid := h.activeSess
	if sid == "" {
		return nil
	}
	name, ok := h.sid2ws[sid]
	if !ok {
		return nil
	}
	if st := h.ws[name].open[sid]; st != nil {
		return st.sess
	}
	return nil
}

// injectCompletionBySession appends a completion announcement for a spawned
// session into its RECORDED parent session (registry-backed routing, v1.1
// teammates — not the active-session heuristic). Best-effort: skipped when
// the parent is unknown or mid-turn. System-role message so the parent
// agent reads it naturally on its next turn.
func (h *serveHandler) injectCompletionBySession(parentSession *session.Session, childID string, outcome ipc.TurnOutcome) {
	if parentSession == nil {
		return // nothing to announce into (spawned before any session was open)
	}
	h.mu.Lock()
	var running bool
	for _, ws := range h.ws {
		for _, st := range ws.open {
			if st.sess != nil && st.sess.ID == parentSession.ID && st.activeRunning {
				running = true
			}
		}
	}
	h.mu.Unlock()
	if running {
		return // never inject into a mid-flight parent turn
	}
	res, err := h.agentResult(childID)
	if err != nil {
		return
	}
	summary := fmt.Sprintf("[sub-agent %s finished: %s] %s",
		shortID(childID), outcome.Reason, clipSummary(res.FinalText, 600))
	if outcome.Reason == "error" {
		summary = fmt.Sprintf("[sub-agent %s FAILED: %v] %s", shortID(childID), outcome.Error, clipSummary(res.FinalText, 600))
	}
	_ = parentSession.Append(provider.Message{
		Role:    provider.RoleSystem,
		Content: summary,
		Meta:    &provider.Meta{At: time.Now()},
	})
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func clipSummary(s string, n int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(no text output — inspect with agent_result)"
	}
	if len(s) > n {
		return s[:n] + " …"
	}
	return s
}

// spawnedInfo tracks one session this server spawned (delegation feedback).
type spawnedInfo struct {
	Label     string // "agent" | "model-spawned" | "worker-…" | "teammate:…"
	CardID    string // board card ("" for plain spawns)
	StartedAt time.Time
	// ParentSessionID is the session that spawned this agent (v1.1
	// teammates): completion announcements route THERE specifically, not to
	// whatever session happens to be active when the agent finishes
	ParentSessionID string
}

// AgentResultData is what the agent_result tool returns about one spawned
// session (v1.1 delegation feedback).
type AgentResultData struct {
	SessionID string
	Status    string // "running" | "done" | ...
	FinalText string // last assistant message
	ToolCalls int
	TokensIn  int
	TokensOut int
	ErrHint   string // "one or more tool calls were denied" when present
}

func (h *serveHandler) trackSpawned(sid, label, cardID string) {
	h.trackSpawnedFrom(sid, label, cardID, h.activeSess)
}

// trackSpawnedFrom records a spawned session with its spawning parent
// (completion announcements route to the parent, v1.1 teammates).
func (h *serveHandler) trackSpawnedFrom(sid, label, cardID, parentSessionID string) {
	h.mu.Lock()
	if h.spawned == nil {
		h.spawned = map[string]*spawnedInfo{}
	}
	h.spawned[sid] = &spawnedInfo{Label: label, CardID: cardID, StartedAt: time.Now(), ParentSessionID: parentSessionID}
	h.mu.Unlock()
}

func (h *serveHandler) isSpawned(sid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.spawned[sid] != nil
}

// agentResult reads a spawned session's transcript and summarizes it for
// the parent agent. Accepts a session id OR a teammate name (v1.1
// teammates — names resolve through the teammate registry).
func (h *serveHandler) agentResult(sidOrName string) (*AgentResultData, error) {
	sid := sidOrName
	h.mu.Lock()
	if tm := h.teammates[sidOrName]; tm != nil {
		sid = tm.SessionID // teammate name → its session
	}
	spawned := h.spawned[sid] != nil
	h.mu.Unlock()
	if !spawned {
		return nil, fmt.Errorf("session %q was not spawned by this server — agent_result only reads spawned agents and teammates; use `omni sessions -view %s` to inspect arbitrary sessions", sidOrName, sidOrName)
	}
	ws := h.wsFor(sid)
	h.mu.Lock()
	st := ws.open[sid]
	status := "done"
	var liveMsgs []provider.Message
	var liveIn, liveOut int
	if st == nil {
		status = "exited"
	} else {
		if st.activeRunning {
			status = "running"
		}
		liveMsgs = st.sess.SnapshotMessages()
		liveIn, liveOut = st.sess.Totals()
	}
	h.mu.Unlock()

	var (
		msgs     []provider.Message
		totalIn  int
		totalOut int
	)
	if st != nil {
		// Prefer the live, synchronized in-memory transcript while the agent
		// is running or open; reading the append-only file concurrently can
		// observe an in-flight line.
		msgs, totalIn, totalOut = liveMsgs, liveIn, liveOut
	} else {
		path, err := sessionIDArg(ws.sessionsDir, sid)
		if err != nil {
			return nil, err
		}
		trans, err := session.Load(path)
		if err != nil {
			return nil, fmt.Errorf("could not load the transcript of %s: %v", sid, err)
		}
		defer trans.Close()
		msgs = trans.SnapshotMessages()
		totalIn, totalOut = trans.Totals()
	}

	out := &AgentResultData{SessionID: sid, Status: status}
	out.TokensIn, out.TokensOut = totalIn, totalOut
	for _, m := range msgs {
		if m.Role == provider.RoleTool {
			out.ToolCalls++
			if m.Meta != nil && m.Meta.Denied {
				out.ErrHint = "one or more tool calls were denied"
			}
		}
		if m.Role == provider.RoleAssistant && strings.TrimSpace(m.Content) != "" {
			out.FinalText = m.Content // last assistant text wins
		}
	}
	return out, nil
}

// AgentResultByID is the protocol form of agent_result (session id or
// teammate name accepted).
func (h *serveHandler) AgentResultByID(idOrName string) (ipc.AgentResultWire, *ipc.RPCError) {
	res, err := h.agentResult(idOrName)
	if err != nil {
		return ipc.AgentResultWire{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: err.Error()}
	}
	return ipc.AgentResultWire{
		SessionID: res.SessionID,
		Status:    res.Status,
		FinalText: res.FinalText,
		ToolCalls: res.ToolCalls,
		TokensIn:  res.TokensIn,
		TokensOut: res.TokensOut,
		ErrHint:   res.ErrHint,
	}, nil
}

func (h *serveHandler) Snapshot(id string) (ipc.Snapshot, *ipc.RPCError) {
	ws := h.wsFor(id)
	h.mu.Lock()
	defer h.mu.Unlock()
	st := ws.open[id]
	if st == nil {
		return ipc.Snapshot{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: "session not open: " + id}
	}
	snap := h.snapshotLocked(st.sess)
	snap.Running = st.activeRunning
	return snap, nil
}

func (h *serveHandler) Attach(e ipc.Emitter) {
	h.mu.Lock()
	h.emitters = append(h.emitters, e)
	h.mu.Unlock()
}

func (h *serveHandler) Detach(e ipc.Emitter) {
	h.mu.Lock()
	for i, x := range h.emitters {
		if x == e {
			h.emitters = append(h.emitters[:i], h.emitters[i+1:]...)
			break
		}
	}
	h.mu.Unlock()
}

// ---- helpers ----

// emitTurn broadcasts a session-tagged turn notification to every attached
// connection — the property that makes reconnect trivial: a fresh client
// simply starts receiving the live stream. Multi-session clients route by
// the sessionId field.
func (h *serveHandler) emitTurn(sessionID, method string, params any) {
	if m, ok := params.(map[string]any); ok {
		m["sessionId"] = sessionID
	}
	if m, ok := params.(map[string]string); ok {
		m["sessionId"] = sessionID
	}
	h.mu.Lock()
	es := append([]ipc.Emitter(nil), h.emitters...)
	h.mu.Unlock()
	for _, e := range es {
		e.Emit(method, params)
	}
}

// Broadcast exposes emitTurn to the ipc package (optional capability used
// for submit-rejection turn.complete notifications). Params carry their own
// sessionId when the caller knows it.
func (h *serveHandler) Broadcast(method string, params any) { h.emitTurn("", method, params) }

func (h *serveHandler) snapshotLocked(s *session.Session) ipc.Snapshot {
	raw := s.SnapshotMessages()
	msgs := make([]ipc.SnapshotMessage, 0, len(raw))
	for _, m := range raw {
		content, capped := ipc.CapPreview(m.Content)
		msgs = append(msgs, ipc.SnapshotMessage{
			Role:      string(m.Role),
			Content:   content,
			Truncated: capped || (m.Meta != nil && m.Meta.Truncated),
			ToolName:  m.ToolName,
			Summary:   m.Meta != nil && m.Meta.Summary,
		})
	}
	totalIn, totalOut := s.Totals()
	return ipc.Snapshot{SessionID: s.ID, Model: h.info.Model, Messages: msgs, TotalIn: totalIn, TotalOut: totalOut}
}

func rpcInternal(err error) *ipc.RPCError {
	return &ipc.RPCError{Code: ipc.CodeServerError, Message: err.Error()}
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// ---- http auth (v1.1) ----

// httpTokenPath pins the token next to the config (~/.omni-harness) —
// a cwd-relative path made the token depend on the launch directory, so a
// browser cookie and a server started elsewhere silently diverged (found
// in the field, v1.1).
func httpTokenPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".omni-harness", "http-token"), nil
}

// httpTokenPathFn is a test seam for the persisted token location.
var httpTokenPathFn = httpTokenPath

// validOmniToken requires 24 random bytes hex-encoded (192 bits). Anything
// else in the token file (including a workspace-planted weak value from an
// old migration scheme) is rejected and rotated rather than trusted.
func validOmniToken(t string) bool {
	if len(t) != 48 {
		return false
	}
	_, err := hex.DecodeString(t)
	return err == nil
}

// loadOrCreateToken returns the persisted HTTP/TCP token, creating or rotating
// it on first use. It deliberately does NOT adopt a cwd-relative
// `.omni/http-token`: a workspace file is attacker-influenced input and must
// never become the credential that unlocks the server.
func loadOrCreateToken() (string, error) {
	path, err := httpTokenPathFn()
	if err != nil {
		return "", err
	}
	if b, err := os.ReadFile(path); err == nil {
		if t := strings.TrimSpace(string(b)); validOmniToken(t) {
			return t, nil
		}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		// ephemeral fallback: restricted environment (unwritable home) —
		// serve stays usable, the token just won't survive a restart
		return token, nil
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		return token, nil // same ephemeral fallback
	}
	return token, nil
}

// authMiddleware gates every HTTP request on the token:
//   - `/?token=<token>` is accepted only as a GET bootstrap, sets the
//     HttpOnly/SameSite=Strict (and Secure under TLS) cookie, then redirects
//     to `/` so the token is stripped from the address bar and subsequent
//     requests never carry it in a URL.
//   - X-Omni-Token header authenticates CLI clients on every request.
//   - The cookie authenticates browser reads; unsafe methods additionally
//     require the custom X-Omni-CSRF header and a same-origin Origin. That
//     forces a CORS preflight cross-origin and blocks same-site cross-port
//     forms/text-plain fetches from another local service.
func authMiddleware(token string, tlsEnabled bool, next http.Handler) http.Handler {
	check := func(got string) bool { return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1 }
	scheme := "http"
	if tlsEnabled {
		scheme = "https"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query().Get("token"); q != "" {
			if !check(q) || r.Method != http.MethodGet || r.URL.Path != "/" {
				unauthorized(w)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name: "omni_token", Value: token, Path: "/", MaxAge: 30 * 24 * 3600,
				HttpOnly: true, Secure: tlsEnabled, SameSite: http.SameSiteStrictMode,
			})
			http.Redirect(w, r, "/", http.StatusFound) // strip token from URL/history
			return
		}
		if check(r.Header.Get("X-Omni-Token")) {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie("omni_token"); err == nil && check(c.Value) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				// safe reads (HTML/SSE) allowed with cookie alone
			default:
				if r.Header.Get("X-Omni-CSRF") != "1" {
					forbidden(w, "missing X-Omni-CSRF header on cookie-authenticated write — the GUI sends it automatically; CLI clients should send X-Omni-Token")
					return
				}
				if origin := r.Header.Get("Origin"); origin != "" && !strings.EqualFold(origin, scheme+"://"+r.Host) {
					forbidden(w, "cross-origin cookie-authenticated write refused")
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		unauthorized(w)
	})
}

func forbidden(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintln(w, "omni: forbidden — "+why)
}

// isLoopbackListenAddr reports whether addr explicitly binds loopback.
// Empty/0.0.0.0/[::] wildcards and arbitrary hostnames are not loopback.
func isLoopbackListenAddr(addr string) (bool, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false, fmt.Errorf("invalid listen address %q: %v", addr, err)
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true, nil
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback(), nil
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	fmt.Fprintln(w, "omni: unauthorized")
	fmt.Fprintln(w, "open the URL printed at server startup WITH its ?token=... parameter once —")
	fmt.Fprintln(w, "the server sets a cookie and redirects to a clean URL. CLI clients: send X-Omni-Token.")
}

// ---- commands ----

func serveCmd(args []string) error {
	c := loadConfig()
	if err := validateConfig(&c); err != nil {
		return err
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	socket := fs.String("socket", "", "listen on a Unix-domain socket (unix) instead of stdio")
	tcpAddr := fs.String("tcp", "", "listen on a TCP address, e.g. 127.0.0.1:8421 (the Windows-viable local transport)")
	httpAddr := fs.String("http", "", "serve the web GUI + HTTP transport, e.g. 127.0.0.1:8460 (POST /rpc + SSE /events)")
	model := fs.String("model", "", "override the model id")
	pidfile := fs.String("pidfile", "", "write the process id to this file (service managers use it)")
	tlsCert := fs.String("tls-cert", "", "PEM certificate for --http (required for non-loopback binds)")
	tlsKey := fs.String("tls-key", "", "PEM private key for --http (required with --tls-cert)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		return fmt.Errorf("--tls-cert and --tls-key must be provided together")
	}
	if *pidfile != "" {
		if err := os.WriteFile(*pidfile, []byte(fmt.Sprintf("%d", os.Getpid())), 0o644); err != nil {
			return fmt.Errorf("could not write the pidfile: %v", err)
		}
		defer os.Remove(*pidfile)
	}
	if *model != "" {
		c.Model = *model
	}
	m, err := resolveModel(c)
	if err != nil {
		return err
	}
	c.Model = m

	h, err := newServeHandler(c)
	if err != nil {
		return err
	}
	h.activeWS().engine.SetApprover(h) // approvals ride the protocol
	// background-job output streams to every client (workspace-tagged)
	h.activeWS().engine.Tools.Env().SetJobNotifier(func(jobID, chunk string) {
		h.emitTurn("", ipc.NotifyJobOutput, map[string]any{"jobId": jobID, "chunk": chunk, "workspace": "default"})
	})
	// board tool mutations refresh every GUI board view AND feed the
	// auto-pickup dispatcher
	h.activeWS().engine.Tools.Env().SetBoardOnChange(func() {
		h.notifyBoardChanged()
		h.maybeDispatch()
	})
	// the MODEL can spawn detached sub-agents (spawn_agent tool): same
	// caps and session-routed notifications as GUI spawns; agent_result
	// reads their transcripts back
	h.activeWS().engine.Tools.Env().SetAgentSpawner(func(task string) (string, error) {
		sid, rpcErr := h.spawnDetached(task, "model-spawned", "", "")
		if rpcErr != nil {
			return "", fmt.Errorf("%s", rpcErr.Message)
		}
		return sid, nil
	})
	// named durable teammates: the MODEL can create and message them
	h.activeWS().engine.Tools.Env().SetTeammateSpawner(func(name, task string) (string, error) {
		res, rpcErr := h.SpawnTeammate(name, task)
		if rpcErr != nil {
			return "", fmt.Errorf("%s", rpcErr.Message)
		}
		return res.SessionID, nil
	})
	h.activeWS().engine.Tools.Env().SetTeammateSender(func(name, message string) (bool, error) {
		return h.SendTeammate(name, message)
	})
	h.activeWS().engine.Tools.Env().SetAgentResulter(func(sessionID string) (string, error) {
		res, err := h.agentResult(sessionID)
		if err != nil {
			return "", err
		}
		out := "status: " + res.Status + " · tool calls: " + fmt.Sprint(res.ToolCalls) +
			" · tokens: " + fmt.Sprint(res.TokensIn) + "/" + fmt.Sprint(res.TokensOut)
		if res.ErrHint != "" {
			out += " · " + res.ErrHint
		}
		if res.Status == "running" {
			return out + "\n(the agent is still running — poll again later)", nil
		}
		return out + "\nfinal answer:\n" + res.FinalText, nil
	})
	// auto-pickup: drain pre-existing todo cards at boot (opt-in)
	if c.autoPickup {
		go func() {
			time.Sleep(2 * time.Second)
			h.maybeDispatch()
		}()
	}
	// reaper tick: stale-claim cleanup runs every minute even without
	// auto-pickup (it is independent of dispatching)
	go func() {
		for {
			time.Sleep(time.Minute)
			h.maybeDispatch()
		}
	}()
	// Graceful shutdown: first Ctrl-C drains running turns (up to 10s) while
	// the listener stays up so UIs can still observe/approve them; a second
	// Ctrl-C forces exit. A single signal channel is essential: NotifyContext
	// plus a second Notify channel would BOTH receive the first SIGINT, and
	// the second handler would os.Exit immediately, defeating the drain.
	ctx, cancelServe := stdctx.WithCancel(stdctx.Background())
	defer cancelServe()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt)
	defer signal.Stop(sigs)
	go func() {
		<-sigs
		fmt.Fprintln(os.Stderr, "\nomni serve: shutting down — waiting for running turns (up to 10s; Ctrl-C again to force)")
		drained := make(chan struct{})
		go func() {
			h.Drain(10 * time.Second)
			// Closing listeners after the drain stops new connections; the
			// HTTP server is closed by its ctx watcher once cancelServe fires.
			h.mu.Lock()
			for _, l := range h.listeners {
				l.Close()
			}
			h.mu.Unlock()
			cancelServe()
			close(drained)
		}()
		select {
		case <-sigs:
			fmt.Fprintln(os.Stderr, "\nomni serve: second interrupt — exiting immediately")
			os.Exit(130)
		case <-drained:
		}
	}()

	if *socket == "" && *tcpAddr == "" && *httpAddr == "" {
		fmt.Fprintln(os.Stderr, "omni serve: speaking the omni JSON-RPC protocol on stdio (model "+m+")")
		go func() {
			<-ctx.Done()
			_ = os.Stdin.Close() // unblock Serve's blocking read on shutdown
		}()
		ipc.NewServer(os.Stdout, h).Serve(ctx, os.Stdin)
		return nil
	}

	if *httpAddr != "" {
		loopback, lerr := isLoopbackListenAddr(*httpAddr)
		if lerr != nil {
			return lerr
		}
		tlsOn := *tlsCert != "" && *tlsKey != ""
		if !loopback && !tlsOn {
			return fmt.Errorf("refusing plaintext HTTP on non-loopback %q: the bearer token/cookie would cross the network in clear text — bind 127.0.0.1/[::1], or supply --tls-cert and --tls-key", *httpAddr)
		}
		token, err := loadOrCreateToken()
		if err != nil {
			return fmt.Errorf("could not prepare the http auth token: %v", err)
		}
		mux := http.NewServeMux()
		ipc.NewHTTPTransport(h).Register(mux)
		handler := authMiddleware(token, tlsOn, mux)
		srv := &http.Server{
			Addr: *httpAddr, Handler: handler, ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout: 120 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		}
		ln, lerr := net.Listen("tcp", *httpAddr)
		if lerr != nil {
			return fmt.Errorf("could not listen on %s: %v", *httpAddr, lerr)
		}
		scheme := "http"
		if tlsOn {
			scheme = "https"
		}
		fmt.Fprintf(os.Stderr, "omni serve: web GUI at %s://%s/ (model %s)\n", scheme, ln.Addr(), m)
		fmt.Fprintf(os.Stderr, "  first open: %s://%s/?token=%s — sets an HttpOnly cookie and redirects to a clean URL\n", scheme, ln.Addr(), token)
		if p, perr := httpTokenPath(); perr == nil {
			fmt.Fprintf(os.Stderr, "  token file: %s (clients read it automatically; rotate by deleting it while stopped)\n", p)
		}
		go func() {
			<-ctx.Done()
			srv.Close()
		}()
		var serr error
		if tlsOn {
			serr = srv.ServeTLS(ln, *tlsCert, *tlsKey)
		} else {
			serr = srv.Serve(ln)
		}
		if serr != nil && ctx.Err() == nil {
			return fmt.Errorf("http serve failed: %v", serr)
		}
		return nil
	}

	var ln net.Listener
	tcpToken := ""
	if *tcpAddr != "" {
		loopback, lerr := isLoopbackListenAddr(*tcpAddr)
		if lerr != nil {
			return lerr
		}
		if !loopback {
			return fmt.Errorf("raw --tcp on %q is refused: the protocol is for local clients only and its bearer token would cross plaintext — bind 127.0.0.1/[::1]; use --http with TLS for remote clients", *tcpAddr)
		}
		tcpToken, err = loadOrCreateToken()
		if err != nil {
			return fmt.Errorf("could not prepare the TCP auth token: %v", err)
		}
		ln, err = net.Listen("tcp", *tcpAddr)
	} else {
		if err := os.Remove(*socket); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("could not clear old socket file: %v", err)
		}
		ln, err = net.Listen("unix", *socket)
	}
	if err != nil {
		return fmt.Errorf("could not listen: %v", err)
	}
	defer ln.Close()
	fmt.Fprintf(os.Stderr, "omni serve: listening on %s (model %s)\n", ln.Addr(), m)
	if tcpToken != "" {
		fmt.Fprintln(os.Stderr, "  raw TCP requires the persisted omni token; omni-tui and omni ipc-client -tcp read it automatically")
	}
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			default:
				return fmt.Errorf("accept failed: %v", err)
			}
		}
		go func() {
			defer conn.Close()
			srv := ipc.NewServer(conn, h)
			if tcpToken != "" {
				srv.RequireToken(tcpToken)
			}
			srv.Serve(ctx, conn)
		}()
	}
}

// ipcClientCmd speaks the protocol from the command line — the debugging
// surface for the wire format (and what the live tests drive).
func ipcClientCmd(args []string) error {
	fs := flag.NewFlagSet("ipc-client", flag.ExitOnError)
	socket := fs.String("socket", "", "Unix-domain socket to connect to")
	tcpAddr := fs.String("tcp", "", "TCP address to connect to, e.g. 127.0.0.1:8421 (default: in-process server)")
	script := fs.String("script", "", "semicolon-separated script: init | list | new | resume=<id> | submit=<text> | interrupt | snapshot | wait=<sec>")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// implemented in ipc_client.go (kept short here)
	return runIPCClient(*socket, *tcpAddr, *script)
}
