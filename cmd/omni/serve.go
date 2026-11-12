package main

// omni serve — exposes the engine over the omni JSON-RPC protocol (stdio or
// a Unix-domain socket). The handler owns the live state: one current
// session, one active turn, and the set of attached client emitters. This
// state outlives any single client: killing the TUI never kills a turn, and
// a reconnecting client re-attaches to the running stream.

import (
	stdctx "context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"omni-harness/internal/engine"
	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

// serveHandler implements ipc.Handler over a live engine.
type serveHandler struct {
	mu     sync.Mutex
	info   ipc.InitializeResult
	cfg    cfg
	engine *engine.Engine
	sess   *session.Session // current session (nil until new/resume)

	activeTurnID  string
	activeKey     string
	activeCancel  stdctx.CancelFunc
	activeRunning bool
	turnStart     time.Time

	// approval flow (v0.4): at most one pending request; responses race
	// with turn cancellation
	approvalPending bool
	approvalChan    chan engine.Decision

	emitters []ipc.Emitter // every attached connection sees the turn stream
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
	h := &serveHandler{cfg: c, engine: eng}
	h.info = ipc.InitializeResult{
		Protocol:      ipc.ProtocolVersion,
		Server:        "omni",
		Version:       "0.3.0",
		Model:         c.Model,
		BaseURL:       c.BaseURL,
		ContextWindow: c.contextWindow,
	}
	return h, nil
}

// serveApprover marks serveHandler as an engine.Approver over the protocol.
// RequestApproval broadcasts approval.request and waits for approval.respond
// (or turn interrupt/cancel).
func (h *serveHandler) RequestApproval(ctx stdctx.Context, req engine.ApprovalRequest) (engine.Decision, error) {
	h.mu.Lock()
	if h.approvalPending {
		h.mu.Unlock()
		return engine.Deny, fmt.Errorf("another approval is pending")
	}
	ch := make(chan engine.Decision, 1)
	h.approvalChan = ch
	h.approvalPending = true
	es := append([]ipc.Emitter(nil), h.emitters...)
	h.mu.Unlock()

	params := map[string]any{"tool": req.Tool, "summary": req.Summary}
	if req.Diff != "" {
		params["path"] = req.Path
		params["diff"] = req.Diff
	}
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
		h.approvalChan = nil
		h.approvalPending = false
		h.mu.Unlock()
		return "", ctx.Err()
	}
}

type serveListener struct{ h *serveHandler }

func (l serveListener) Delta(text string) {
	l.h.emitTurn(ipc.NotifyStreamDelta, map[string]string{"text": text})
}
func (l serveListener) Reasoning(text string) {
	l.h.emitTurn(ipc.NotifyStreamReasoning, map[string]string{"text": text})
}
func (l serveListener) ToolStart(call provider.ToolCall) {
	l.h.emitTurn(ipc.NotifyToolEvent, map[string]any{"phase": "start", "name": call.Name, "argsPreview": oneLine(string(call.Args))})
}
func (l serveListener) ToolResult(_ provider.ToolCall, result string, durMS int64) {
	prev, capped := ipc.CapPreview(result)
	l.h.emitTurn(ipc.NotifyToolEvent, map[string]any{"phase": "done", "resultPreview": prev, "durationMs": durMS, "truncated": capped})
}
func (l serveListener) Compacted(evicted, kept int) {
	l.h.emitTurn(ipc.NotifyCompacted, map[string]any{"evicted": evicted, "kept": kept})
}

// Usage forwards step telemetry to all attached clients (TUI/GUI status).
func (l serveListener) Usage(info engine.UsageInfo) {
	l.h.emitTurn(ipc.NotifyUsage, map[string]any{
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
	l.h.emitTurn(ipc.NotifyToolEvent, map[string]any{"phase": "preview", "name": "diff", "path": path, "diff": d, "truncated": capped})
}

// JobOutput streams background-job output to every attached client.
func (l serveListener) JobOutput(jobID, chunk string) {
	c, capped := ipc.CapPreview(chunk)
	l.h.emitTurn(ipc.NotifyJobOutput, map[string]any{"jobId": jobID, "chunk": c, "truncated": capped})
}

// PreCompacted broadcasts that a background summary is cached for the next
// eviction (GUI/TUI can show "compaction ready").
func (l serveListener) PreCompacted(n int) {
	l.h.emitTurn(ipc.NotifyCompacted, map[string]any{"evicted": n, "kept": -1, "precompacted": true})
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
	infos, err := session.List(h.cfg.sessionsDir)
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
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.activeRunning {
		return ipc.SessionNewResult{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: "a turn is running; interrupt it first"}
	}
	if h.sess != nil {
		h.sess.Close()
	}
	s, err := session.Create(h.cfg.sessionsDir)
	if err != nil {
		return ipc.SessionNewResult{}, rpcInternal(err)
	}
	h.sess = s
	return ipc.SessionNewResult{SessionID: s.ID}, nil
}

func (h *serveHandler) SessionResume(id string, caller ipc.Emitter) (ipc.SessionResumeResult, *ipc.RPCError) {
	path, err := sessionIDArg(h.cfg.sessionsDir, id)
	if err != nil {
		return ipc.SessionResumeResult{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: err.Error()}
	}
	// lock discipline: acquire/release in explicit sections — a second
	// h.mu.Lock() inside the critical section self-deadlocked resume (the
	// GUI session-picker hang), and Go mutexes are not reentrant.
	h.mu.Lock()
	if h.activeRunning && h.activeTurnID == id {
		// reconnect: the fresh client is attached already and will receive
		// subsequent turn notifications via broadcast
		_ = caller
	}
	pending := h.approvalPending
	var old *session.Session
	if h.sess != nil && h.sess.ID != id {
		old = h.sess
	}
	h.mu.Unlock()

	if pending {
		// outside the lock; broadcast reaches every attached client
		h.Broadcast(ipc.NotifyApprovalRequest, map[string]string{"status": "pending"})
	}
	if old != nil {
		old.Close()
	}
	s, err := session.Load(path)
	if err != nil {
		return ipc.SessionResumeResult{}, rpcInternal(err)
	}

	h.mu.Lock()
	h.sess = s
	snap := h.snapshotLocked(s)
	h.mu.Unlock()
	return ipc.SessionResumeResult{SessionID: s.ID, Snapshot: snap}, nil
}

func (h *serveHandler) SubmitTurn(p ipc.TurnSubmitParams) *ipc.RPCError {
	h.mu.Lock()
	if h.activeRunning {
		h.mu.Unlock()
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: "a turn is already running — interrupt it first"}
	}
	if h.sess == nil || h.sess.ID != p.SessionID {
		id := ""
		if h.sess != nil {
			id = h.sess.ID
		}
		h.mu.Unlock()
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf("session %q is not open (open session: %q) — call session.new or session.resume first", p.SessionID, id)}
	}
	if h.activeKey == p.IdempotencyKey && p.IdempotencyKey != "" {
		h.mu.Unlock()
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: "duplicate idempotency key"}
	}

	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	h.activeCancel = cancel
	h.activeTurnID = p.SessionID
	h.activeKey = p.IdempotencyKey
	h.activeRunning = true
	h.turnStart = time.Now()
	h.engine.L = serveListener{h}
	sess, text := h.sess, p.Text
	h.mu.Unlock()

	runErr := h.engine.Run(ctx, sess, text)

	h.mu.Lock()
	h.activeRunning = false
	h.activeCancel = nil
	dur := time.Since(h.turnStart).Milliseconds()
	in, out := sess.TotalIn, sess.TotalOut
	h.mu.Unlock()

	outcome := ipc.TurnOutcome{DurationMS: dur, TokensIn: in, TokensOut: out}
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
	h.emitTurn(ipc.NotifyTurnComplete, outcome)
	return nil
}

func (h *serveHandler) Interrupt() (bool, *ipc.RPCError) {
	h.mu.Lock()
	cancel := h.activeCancel
	running := h.activeRunning
	h.mu.Unlock()
	if !running || cancel == nil {
		return false, nil
	}
	cancel()
	// an approval that can no longer be answered must not wedge the turn
	h.mu.Lock()
	if ch := h.approvalChan; ch != nil {
		close(ch)
		h.approvalChan = nil
		h.approvalPending = false
	}
	h.mu.Unlock()
	return true, nil
}

// ApprovalRespond answers the pending approval request.
func (h *serveHandler) ApprovalRespond(decision string) (bool, *ipc.RPCError) {
	h.mu.Lock()
	ch := h.approvalChan
	h.approvalChan = nil
	h.approvalPending = false
	h.mu.Unlock()
	if ch == nil {
		return false, nil
	}
	switch decision {
	case "allow_once":
		ch <- engine.AllowOnce
	case "allow_session":
		ch <- engine.AllowSession
	case "deny":
		ch <- engine.Deny
	}
	return true, nil
}

func (h *serveHandler) Snapshot(id string) (ipc.Snapshot, *ipc.RPCError) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sess == nil || h.sess.ID != id {
		return ipc.Snapshot{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: "session not open: " + id}
	}
	return h.snapshotLocked(h.sess), nil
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

// emitTurn broadcasts a turn notification to every attached connection —
// the property that makes reconnect trivial: a fresh client simply starts
// receiving the live stream.
func (h *serveHandler) emitTurn(method string, params any) {
	h.mu.Lock()
	es := append([]ipc.Emitter(nil), h.emitters...)
	h.mu.Unlock()
	for _, e := range es {
		e.Emit(method, params)
	}
}

// Broadcast exposes emitTurn to the ipc package (optional capability used
// for submit-rejection turn.complete notifications).
func (h *serveHandler) Broadcast(method string, params any) { h.emitTurn(method, params) }

func (h *serveHandler) snapshotLocked(s *session.Session) ipc.Snapshot {
	msgs := make([]ipc.SnapshotMessage, 0, len(s.Messages))
	for _, m := range s.Messages {
		content, capped := ipc.CapPreview(m.Content)
		msgs = append(msgs, ipc.SnapshotMessage{
			Role:      string(m.Role),
			Content:   content,
			Truncated: capped || (m.Meta != nil && m.Meta.Truncated),
			ToolName:  m.ToolName,
			Summary:   m.Meta != nil && m.Meta.Summary,
		})
	}
	return ipc.Snapshot{SessionID: s.ID, Model: h.info.Model, Messages: msgs, TotalIn: s.TotalIn, TotalOut: s.TotalOut}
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

// ---- commands ----

func serveCmd(args []string) error {
	c := loadConfig()
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	socket := fs.String("socket", "", "listen on a Unix-domain socket (unix) instead of stdio")
	tcpAddr := fs.String("tcp", "", "listen on a TCP address, e.g. 127.0.0.1:8421 (the Windows-viable local transport)")
	httpAddr := fs.String("http", "", "serve the web GUI + HTTP transport, e.g. 127.0.0.1:8460 (POST /rpc + SSE /events)")
	model := fs.String("model", "", "override the model id")
	if err := fs.Parse(args); err != nil {
		return err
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
	h.engine.SetApprover(h) // approvals ride the protocol
	ctx, stop := signal.NotifyContext(stdctx.Background(), os.Interrupt)
	defer stop()

	if *socket == "" && *tcpAddr == "" && *httpAddr == "" {
		fmt.Fprintln(os.Stderr, "omni serve: speaking the omni JSON-RPC protocol on stdio (model "+m+")")
		ipc.NewServer(os.Stdout, h).Serve(ctx, os.Stdin)
		return nil
	}

	if *httpAddr != "" {
		mux := http.NewServeMux()
		ipc.NewHTTPTransport(h).Register(mux)
		srv := &http.Server{Addr: *httpAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		ln, lerr := net.Listen("tcp", *httpAddr)
		if lerr != nil {
			return fmt.Errorf("could not listen on %s: %v", *httpAddr, lerr)
		}
		fmt.Fprintf(os.Stderr, "omni serve: web GUI at http://%s/ (model %s)\n", ln.Addr(), m)
		go func() {
			<-ctx.Done()
			srv.Close()
		}()
		serr := srv.Serve(ln)
		if serr != nil && ctx.Err() == nil {
			return fmt.Errorf("http serve failed: %v", serr)
		}
		return nil
	}

	var ln net.Listener
	if *tcpAddr != "" {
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
			ipc.NewServer(conn, h).Serve(ctx, conn)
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
