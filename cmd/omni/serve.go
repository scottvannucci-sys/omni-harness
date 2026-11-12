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

	"omni-harness/internal/engine"
	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

// serveHandler implements ipc.Handler over a live engine. Multi-session
// (v1.1): any number of sessions can be open at once, each with its own
// turn state and approval channel; turns on different sessions run
// concurrently (the engine's listener is per-turn). One handler mutex
// guards the map and per-session fields — explicit critical sections only,
// never nested (DECISIONS #21).
type serveHandler struct {
	mu     sync.Mutex
	info   ipc.InitializeResult
	cfg    cfg
	engine *engine.Engine
	open   map[string]*serveSession

	emitters []ipc.Emitter // every attached connection sees every session's stream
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
}

func (st *serveSession) id() string { return st.sess.ID }

func newServeHandler(c cfg) (*serveHandler, error) {
	workDir, err := os.Getwd()
	if err != nil {
		workDir = "."
	}
	eng, err := newEngineFor(c, workDir, c.maxSteps)
	if err != nil {
		return nil, err
	}
	h := &serveHandler{cfg: c, engine: eng, open: map[string]*serveSession{}}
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

// sessionState returns the live state for id, or nil.
func (h *serveHandler) sessionState(id string) *serveSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.open[id]
}

// serveApprover marks serveHandler as an engine.Approver over the protocol.
// RequestApproval broadcasts approval.request (with sessionId) and waits for
// approval.respond (or turn interrupt/cancel).
func (h *serveHandler) RequestApproval(ctx stdctx.Context, req engine.ApprovalRequest) (engine.Decision, error) {
	h.mu.Lock()
	st := h.open[req.SessionID]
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
	es := append([]ipc.Emitter(nil), h.emitters...)
	h.mu.Unlock()

	params := map[string]any{"tool": req.Tool, "summary": req.Summary, "sessionId": req.SessionID}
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
		if st := h.open[req.SessionID]; st != nil {
			st.approvalChan = nil
			st.approvalPending = false
		}
		h.mu.Unlock()
		return "", ctx.Err()
	}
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
func (l serveListener) ToolResult(_ provider.ToolCall, result string, durMS int64) {
	prev, capped := ipc.CapPreview(result)
	l.emit(ipc.NotifyToolEvent, map[string]any{"phase": "done", "resultPreview": prev, "durationMs": durMS, "truncated": capped})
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
	s, err := session.Create(h.cfg.sessionsDir)
	if err != nil {
		return ipc.SessionNewResult{}, rpcInternal(err)
	}
	h.mu.Lock()
	h.open[s.ID] = &serveSession{sess: s}
	h.mu.Unlock()
	return ipc.SessionNewResult{SessionID: s.ID}, nil
}

func (h *serveHandler) SessionResume(id string, caller ipc.Emitter) (ipc.SessionResumeResult, *ipc.RPCError) {
	path, err := sessionIDArg(h.cfg.sessionsDir, id)
	if err != nil {
		return ipc.SessionResumeResult{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: err.Error()}
	}
	// lock discipline: explicit sections, never nested (DECISIONS #21).
	h.mu.Lock()
	st := h.open[id]
	pending := st != nil && st.approvalPending
	h.mu.Unlock()

	if pending {
		// outside the lock; broadcast reaches every attached client
		h.emitTurn(id, ipc.NotifyApprovalRequest, map[string]string{"status": "pending"})
	}
	s, err := session.Load(path)
	if err != nil {
		return ipc.SessionResumeResult{}, rpcInternal(err)
	}

	h.mu.Lock()
	existing, ok := h.open[id]
	if ok {
		// already open: keep the live state (a running turn keeps running);
		// just refresh the session object if the caller is reconnecting
		existing.sess = s
	} else {
		h.open[id] = &serveSession{sess: s}
	}
	snap := h.snapshotLocked(s)
	h.mu.Unlock()
	return ipc.SessionResumeResult{SessionID: s.ID, Snapshot: snap}, nil
}

func (h *serveHandler) SubmitTurn(p ipc.TurnSubmitParams) *ipc.RPCError {
	h.mu.Lock()
	st := h.open[p.SessionID]
	if st == nil {
		open := make([]string, 0, len(h.open))
		for id := range h.open {
			open = append(open, id)
		}
		h.mu.Unlock()
		return &ipc.RPCError{Code: ipc.CodeServerError, Message: fmt.Sprintf("session %q is not open (open: %v) — call session.new or session.resume first", p.SessionID, open)}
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
	sess, text := st.sess, p.Text
	h.mu.Unlock()

	// turns on different sessions run concurrently; each carries its own
	// listener tagged with the session id
	runErr := h.engine.RunWithListener(serveListener{h: h, sid: p.SessionID}, ctx, sess, text)

	h.mu.Lock()
	st.activeRunning = false
	st.activeCancel = nil
	dur := time.Since(st.turnStart).Milliseconds()
	in, out := sess.TotalIn, sess.TotalOut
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
	h.mu.Lock()
	var cancels []stdctx.CancelFunc
	var chans []chan engine.Decision
	for _, st := range h.open {
		if st.activeRunning && st.activeCancel != nil {
			cancels = append(cancels, st.activeCancel)
		}
		if st.approvalPending && st.approvalChan != nil {
			chans = append(chans, st.approvalChan)
		}
	}
	for _, st := range h.open {
		if st.approvalPending {
			st.approvalPending = false
			st.approvalChan = nil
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
	h.mu.Lock()
	st := h.open[id]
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
	for _, st := range h.open {
		if st.approvalPending && st.approvalChan != nil {
			ch = st.approvalChan
			st.approvalPending = false
			st.approvalChan = nil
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
	h.mu.Lock()
	st := h.open[id]
	if st == nil || !st.approvalPending || st.approvalChan == nil {
		h.mu.Unlock()
		return false, nil
	}
	ch := st.approvalChan
	st.approvalPending = false
	st.approvalChan = nil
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

func (h *serveHandler) Snapshot(id string) (ipc.Snapshot, *ipc.RPCError) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.open[id]
	if st == nil {
		return ipc.Snapshot{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: "session not open: " + id}
	}
	return h.snapshotLocked(st.sess), nil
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

// ---- http auth (v1.1) ----

// loadOrCreateToken returns the persisted HTTP token, creating it on first
// use (.omni/http-token, 0600). Restarting serve reuses the token so saved
// browser cookies keep working.
func loadOrCreateToken() (string, error) {
	path := filepath.Join(".omni", "http-token")
	if b, err := os.ReadFile(path); err == nil {
		if t := strings.TrimSpace(string(b)); t != "" {
			return t, nil
		}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	if err := os.MkdirAll(".omni", 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		return "", err
	}
	return token, nil
}

// authMiddleware gates every HTTP request on the token: cookie (set once via
// ?token=), X-Omni-Token header, or one-time query parameter. Wrong or
// missing → 401 with guidance.
func authMiddleware(token string, next http.Handler) http.Handler {
	check := func(got string) bool { return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1 }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query().Get("token"); q != "" {
			if !check(q) {
				unauthorized(w)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "omni_token", Value: token, Path: "/", MaxAge: 31536000, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			next.ServeHTTP(w, r) // cookie is now set for future visits
			return
		}
		if check(r.Header.Get("X-Omni-Token")) {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie("omni_token"); err == nil && check(c.Value) {
			next.ServeHTTP(w, r)
			return
		}
		unauthorized(w)
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	fmt.Fprintln(w, "omni: unauthorized")
	fmt.Fprintln(w, "open the URL printed at server startup WITH its ?token=... parameter once —")
	fmt.Fprintln(w, "the browser then remembers the token via a cookie. CLI clients: send the X-Omni-Token header.")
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
		token, err := loadOrCreateToken()
		if err != nil {
			return fmt.Errorf("could not prepare the http auth token: %v", err)
		}
		mux := http.NewServeMux()
		ipc.NewHTTPTransport(h).Register(mux)
		handler := authMiddleware(token, mux)
		srv := &http.Server{Addr: *httpAddr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		ln, lerr := net.Listen("tcp", *httpAddr)
		if lerr != nil {
			return fmt.Errorf("could not listen on %s: %v", *httpAddr, lerr)
		}
		fmt.Fprintf(os.Stderr, "omni serve: web GUI at http://%s/ (model %s)\n", ln.Addr(), m)
		fmt.Fprintf(os.Stderr, "  auth token: %s\n", token)
		fmt.Fprintf(os.Stderr, "  first open: http://%s/?token=%s — the browser remembers it (cookie)\n", ln.Addr(), token)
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
