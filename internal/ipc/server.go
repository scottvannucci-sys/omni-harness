package ipc

// Server: dispatches requests to a Handler, streams turn events back as
// notifications. The Handler interface is the entire server surface — the
// cmd/omni glue implements it over the engine; tests implement it over fakes.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"sync"
)

// ---- params & results ----

type InitializeParams struct {
	Protocol int    `json:"protocol"`
	Client   string `json:"client,omitempty"`
	// Token authenticates raw-TCP clients against the persisted omni token.
	// HTTP clients authenticate at the middleware instead (token is stripped
	// into a header/cookie there); stdio/in-process do not require it.
	Token string `json:"token,omitempty"`
}

type InitializeResult struct {
	Protocol      int    `json:"protocol"`
	Server        string `json:"server"`
	Version       string `json:"version,omitempty"`
	Model         string `json:"model,omitempty"`
	BaseURL       string `json:"baseUrl,omitempty"`
	ContextWindow int    `json:"contextWindow,omitempty"`
}

type SessionInfo struct {
	ID        string `json:"id"`
	FirstTask string `json:"firstTask,omitempty"`
	Modified  string `json:"modified,omitempty"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
}

type SessionListResult struct {
	Sessions []SessionInfo `json:"sessions"`
}

type SessionNewResult struct {
	SessionID string `json:"sessionId"`
}

type SessionResumeParams struct {
	SessionID string `json:"sessionId"`
}

type SessionResumeResult struct {
	SessionID string   `json:"sessionId"`
	Snapshot  Snapshot `json:"snapshot"`
}

type TurnSubmitParams struct {
	SessionID      string `json:"sessionId"`
	Text           string `json:"text"`
	IdempotencyKey string `json:"idempotencyKey"`
	// Reasoning: the thinking dropdown ("" = default, low|medium|high|off);
	// applied per turn via provider EffortProvider when supported
	Reasoning string `json:"reasoning,omitempty"`
}

type TurnSubmitResult struct {
	Accepted bool `json:"accepted"`
}

type TurnInterruptResult struct {
	Interrupting bool `json:"interrupting"`
}

type ApprovalRespondParams struct {
	Decision  string `json:"decision"`
	SessionID string `json:"sessionId,omitempty"` // multi-session: which approval to answer
}

type ApprovalRespondResult struct {
	Delivered bool `json:"delivered"`
}

type StateSnapshotParams struct {
	SessionID string `json:"sessionId"`
}

type SnapshotMessage struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
	ToolName  string `json:"toolName,omitempty"`
	Summary   bool   `json:"summary,omitempty"`
}

type Snapshot struct {
	SessionID string            `json:"sessionId"`
	Model     string            `json:"model,omitempty"`
	Running   bool              `json:"running,omitempty"`
	Messages  []SnapshotMessage `json:"messages"`
	TotalIn   int               `json:"totalIn"`
	TotalOut  int               `json:"totalOut"`
}

// TurnOutcome closes one turn; Reason is done|interrupted|error|max_steps|budget.
type TurnOutcome struct {
	Reason     string `json:"reason"`
	Error      string `json:"error,omitempty"`
	TokensIn   int    `json:"tokensIn,omitempty"`
	TokensOut  int    `json:"tokensOut,omitempty"`
	DurationMS int64  `json:"durationMs,omitempty"`
	SessionID  string `json:"sessionId,omitempty"` // multi-session servers tag every outcome
}

// Emitter is a connection-bound notification writer. The handler stores
// emitters (Attach/Detach follow the connection lifecycle) and can re-point
// a running turn's stream to a newly attached client — the reconnect story.
type Emitter interface {
	Emit(method string, params any)
}

// Handler is the server-side API. SubmitTurn blocks until the turn ends
// (the Server runs it in its own goroutine so interrupt can arrive
// concurrently); all other methods must be quick.
type Handler interface {
	Initialize(p InitializeParams) (InitializeResult, *RPCError)
	SessionList() (SessionListResult, *RPCError)
	SessionNew() (SessionNewResult, *RPCError)
	// SessionResume opens a saved session; caller is this connection's
	// emitter, so a reconnecting client re-attaches to a running turn.
	SessionResume(sessionID string, caller Emitter) (SessionResumeResult, *RPCError)
	SubmitTurn(p TurnSubmitParams) *RPCError
	Interrupt() (bool, *RPCError)
	Snapshot(sessionID string) (Snapshot, *RPCError)
	// ApprovalRespond answers a pending approval.request; reports whether
	// a request was actually waiting.
	ApprovalRespond(decision string) (bool, *RPCError)
	Attach(e Emitter)
	Detach(e Emitter)
}

// PreviewCap is the wire cap for any single text crossing IPC (ARCHITECTURE
// §3): full content lives in the session store.
const PreviewCap = 8 << 10

// CapPreview truncates s to PreviewCap with a visible marker.
func CapPreview(s string) (string, bool) {
	if len(s) <= PreviewCap {
		return s, false
	}
	return s[:PreviewCap] + " …[capped]", true
}

// ---- server ----

// Server serves one connection of the line protocol.
type Server struct {
	w   io.Writer
	wmu sync.Mutex
	// respCapture, when set, redirects direct responses (not notifications)
	// to a buffer — the HTTP transport's request/response bridge.
	respCapture func([]byte)
	h           Handler
	// authToken, when non-empty, requires the first request on this
	// connection to be initialize carrying the matching token. Used by the
	// raw TCP transport, where HTTP middleware is not in the path.
	authToken string
}

func NewServer(w io.Writer, h Handler) *Server {
	return &Server{w: w, h: h}
}

// RequireToken makes a line-oriented Server refuse all requests until a
// successful initialize carrying token arrives. Invalid attempts terminate
// the connection. Tokens are compared in constant time.
func (s *Server) RequireToken(token string) *Server {
	s.authToken = token
	return s
}

// write serializes one framed message out. With respCapture set, responses
// go to the captor and notifications still go to w (the SSE stream).
func (s *Server) write(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.respCapture != nil {
		s.respCapture(b)
		return nil
	}
	return WriteMessage(s.w, b)
}

// Serve reads newline-delimited requests until EOF or ctx cancellation
// (the stdio/UDS/TCP transport). In-flight request goroutines are not
// aborted: a turn keeps running after its client disconnects.
func (s *Server) Serve(ctx context.Context, r io.Reader) {
	s.h.Attach(s)
	defer s.h.Detach(s)
	reader := NewReader(r)
	authed := s.authToken == ""
	for {
		line, err := reader.Next()
		if err != nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		default:
		}
		req, rpcErr := decodeFrame(line)
		if rpcErr != nil {
			s.tryWrite(encodeError(nil, rpcErr))
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			// client→server notifications are not defined in v1; ignore
			continue
		}
		if !authed {
			var p InitializeParams
			if req.Method != MethodInitialize || json.Unmarshal(req.Params, &p) != nil ||
				len(p.Token) != len(s.authToken) ||
				subtle.ConstantTimeCompare([]byte(p.Token), []byte(s.authToken)) != 1 {
				// Close after the failure: do not allow token probing/pipelining
				// on an unauthenticated connection.
				s.tryWrite(encodeError(req.ID, &RPCError{Code: CodeServerError, Message: "unauthorized: initialize with the omni token (omni-tui/ipc-client read ~/.omni-harness/http-token or OMNI_TOKEN automatically)"}))
				return
			}
			authed = true
		}
		go s.dispatch(req)
	}
}

// Handle processes ONE already-parsed request and returns the encoded
// response — the entry point for request/response transports like HTTP
// (POST /rpc). Streaming notifications still flow through Emit to every
// attached emitter, including this connection's.
func (s *Server) Handle(req *Request) []byte {
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return nil
	}
	var (
		out  []byte
		done = make(chan struct{})
	)
	// dispatch writes via s.write; intercept by capturing into a buffer
	s.wmu.Lock()
	prev := s.respCapture
	s.respCapture = func(b []byte) { out = append(out, b...) }
	s.wmu.Unlock()
	go func() {
		defer close(done)
		s.dispatch(req)
	}()
	<-done
	s.wmu.Lock()
	s.respCapture = prev
	s.wmu.Unlock()
	return out
}

func (s *Server) tryWrite(b []byte, err error) {
	if err != nil {
		return
	}
	_ = s.write(b)
}

func (s *Server) dispatch(req *Request) {
	respond := func(result any, rpcErr *RPCError) {
		if rpcErr != nil {
			s.tryWrite(encodeError(req.ID, rpcErr))
			return
		}
		s.tryWrite(encodeResult(req.ID, result))
	}

	switch req.Method {
	case MethodInitialize:
		var p InitializeParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: err.Error()})
			return
		}
		res, rpcErr := s.h.Initialize(p)
		respond(res, rpcErr)
	case MethodSessionList:
		res, rpcErr := s.h.SessionList()
		respond(res, rpcErr)
	case MethodSessionNew:
		res, rpcErr := s.h.SessionNew()
		respond(res, rpcErr)
	case MethodSessionResume:
		var p SessionResumeParams
		if err := json.Unmarshal(req.Params, &p); err != nil || p.SessionID == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "sessionId required"})
			return
		}
		res, rpcErr := s.h.SessionResume(p.SessionID, s)
		respond(res, rpcErr)
	case MethodTurnSubmit:
		var p TurnSubmitParams
		if err := json.Unmarshal(req.Params, &p); err != nil || p.SessionID == "" || p.Text == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "sessionId and text required"})
			return
		}
		if p.IdempotencyKey == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "idempotencyKey required"})
			return
		}
		respond(TurnSubmitResult{Accepted: true}, nil) // accepted; completion arrives via turn.complete
		go func() {
			if rpcErr := s.h.SubmitTurn(p); rpcErr != nil {
				// submit was rejected: report as an immediate failed turn.
				// Broadcast when the handler can (all attached clients —
				// SSE connections in HTTP mode); else fall back to this
				// connection only (line transports).
				outcome := TurnOutcome{Reason: "error", Error: rpcErr.Message, SessionID: p.SessionID}
				if bc, ok := s.h.(interface{ Broadcast(string, any) }); ok {
					bc.Broadcast(NotifyTurnComplete, outcome)
					return
				}
				s.Emit(NotifyTurnComplete, outcome)
			}
		}()
	case MethodTurnInterrupt:
		// optional sessionId: multi-session servers cancel just that turn
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.SessionID != "" {
			if hs, ok := s.h.(interface {
				InterruptSession(string) (bool, *RPCError)
			}); ok {
				res, rpcErr := hs.InterruptSession(p.SessionID)
				respond(res, rpcErr)
				return
			}
		}
		res, rpcErr := s.h.Interrupt()
		respond(res, rpcErr)
	case MethodApprovalRespond:
		var p ApprovalRespondParams
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Decision == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "decision required (allow_once | allow_session | deny)"})
			return
		}
		switch p.Decision {
		case "allow_once", "allow_session", "deny":
		default:
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "unknown decision: " + p.Decision})
			return
		}
		if p.SessionID != "" {
			if hs, ok := s.h.(interface {
				ApprovalRespondSession(string, string) (bool, *RPCError)
			}); ok {
				res, rpcErr := hs.ApprovalRespondSession(p.SessionID, p.Decision)
				respond(res, rpcErr)
				return
			}
		}
		res, rpcErr := s.h.ApprovalRespond(p.Decision)
		respond(res, rpcErr)
	case MethodStateSnapshot:
		var p StateSnapshotParams
		if err := json.Unmarshal(req.Params, &p); err != nil || p.SessionID == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "sessionId required"})
			return
		}
		snap, rpcErr := s.h.Snapshot(p.SessionID)
		respond(SnapshotResult{Snapshot: snap}, rpcErr)
	case "workspace.list":
		if hs, ok := s.h.(interface{ WorkspaceList() WorkspaceListResult }); ok {
			respond(hs.WorkspaceList(), nil)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "workspace.list not supported by this handler"})
	case "ui.catalog":
		if info, ok := s.h.(interface{ UIToolsInfo() UIToolsPayload }); ok {
			respond(info.UIToolsInfo(), nil)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "ui.catalog not supported by this handler"})
	case "workspace.switch":
		var p struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name required"})
			return
		}
		if hs, ok := s.h.(interface {
			WorkspaceSwitch(string) (WorkspaceSwitchResult, *RPCError)
		}); ok {
			res, rpcErr := hs.WorkspaceSwitch(p.Name)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "workspace.switch not supported by this handler"})
	case "settings.get":
		if hs, ok := s.h.(interface {
			SettingsGet() (SettingsSnapshot, *RPCError)
		}); ok {
			res, rpcErr := hs.SettingsGet()
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.addProject":
		var p struct {
			Name string `json:"name"`
			Path string `json:"path"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name and path required"})
			return
		}
		if hs, ok := s.h.(interface {
			AddProject(string, string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.AddProject(p.Name, p.Path)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.removeProject":
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name required"})
			return
		}
		if hs, ok := s.h.(interface {
			RemoveProject(string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.RemoveProject(p.Name)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.setMcpSampling":
		var p struct {
			Name string `json:"name"`
			On   bool   `json:"on"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name and on required"})
			return
		}
		if hs, ok := s.h.(interface {
			SetMCPSampling(string, bool) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.SetMCPSampling(p.Name, p.On)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.setModels":
		var p struct {
			BaseURL string `json:"baseUrl"`
			Model   string `json:"model"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "baseUrl and model required"})
			return
		}
		if hs, ok := s.h.(interface {
			SetModels(string, string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.SetModels(p.BaseURL, p.Model)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.setAgentConfig":
		var p AgentConfigSnapshot
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "agent config required"})
			return
		}
		if hs, ok := s.h.(interface {
			SetAgentConfig(AgentConfigSnapshot) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.SetAgentConfig(p)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.addAgentPreset":
		var p struct {
			Name   string `json:"name"`
			Task   string `json:"task"`
			Model  string `json:"model"`
			Effort string `json:"effort"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name and task required"})
			return
		}
		if hs, ok := s.h.(interface {
			AddAgentPreset(string, string, string, string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.AddAgentPreset(p.Name, p.Task, p.Model, p.Effort)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.removeAgentPreset":
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name required"})
			return
		}
		if hs, ok := s.h.(interface {
			RemoveAgentPreset(string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.RemoveAgentPreset(p.Name)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.addModelProfile":
		var p struct {
			Name    string `json:"name"`
			Backend string `json:"backend"`
			BaseURL string `json:"baseUrl"`
			Model   string `json:"model"`
			APIKey  string `json:"apiKey"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name, baseUrl and model required"})
			return
		}
		if hs, ok := s.h.(interface {
			AddModelProfile(string, string, string, string, string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.AddModelProfile(p.Name, p.Backend, p.BaseURL, p.Model, p.APIKey)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.removeModelProfile":
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name required"})
			return
		}
		if hs, ok := s.h.(interface {
			RemoveModelProfile(string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.RemoveModelProfile(p.Name)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "settings.useModelProfile":
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name required"})
			return
		}
		if hs, ok := s.h.(interface {
			UseModelProfile(string) (SettingsSetResult, *RPCError)
		}); ok {
			res, rpcErr := hs.UseModelProfile(p.Name)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "settings not supported by this handler"})
	case "board.get":
		if hs, ok := s.h.(interface {
			BoardGet() (BoardSnapshot, *RPCError)
		}); ok {
			res, rpcErr := hs.BoardGet()
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "board not supported by this handler"})
	case "board.add":
		var p struct {
			Title  string `json:"title"`
			Column string `json:"column"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Title == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "title required"})
			return
		}
		if hs, ok := s.h.(interface {
			BoardAdd(string, string) (BoardSnapshot, *RPCError)
		}); ok {
			res, rpcErr := hs.BoardAdd(p.Title, p.Column)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "board not supported by this handler"})
	case "board.move":
		var p struct {
			ID     string `json:"id"`
			Column string `json:"column"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.ID == "" || p.Column == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "id and column required"})
			return
		}
		if hs, ok := s.h.(interface {
			BoardMove(string, string) (BoardSnapshot, *RPCError)
		}); ok {
			res, rpcErr := hs.BoardMove(p.ID, p.Column)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "board not supported by this handler"})
	case "agent.start":
		var p struct {
			CardID string `json:"cardId"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.CardID == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "cardId required"})
			return
		}
		if hs, ok := s.h.(interface {
			AgentStart(string) (AgentStartResult, *RPCError)
		}); ok {
			res, rpcErr := hs.AgentStart(p.CardID)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "agent.start not supported by this handler"})
	case "agent.spawn":
		var p struct {
			Text      string `json:"text"`
			Preset    string `json:"preset,omitempty"`
			Reasoning string `json:"reasoning,omitempty"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "text required"})
			return
		}
		if hs, ok := s.h.(interface {
			AgentSpawn(string, string, string) (AgentStartResult, *RPCError)
		}); ok {
			res, rpcErr := hs.AgentSpawn(p.Text, p.Preset, p.Reasoning)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "agent.spawn not supported by this handler"})
	case "agent.spawnNamed":
		var p struct {
			Name string `json:"name"`
			Task string `json:"task"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name and task required"})
			return
		}
		if hs, ok := s.h.(interface {
			SpawnTeammate(string, string) (AgentStartResult, *RPCError)
		}); ok {
			res, rpcErr := hs.SpawnTeammate(p.Name, p.Task)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "agent.spawnNamed not supported by this handler"})
	case "agent.send":
		var p struct {
			Name    string `json:"name"`
			Message string `json:"message"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "name and message required"})
			return
		}
		if hs, ok := s.h.(interface {
			SendTeammate(string, string) (bool, *RPCError)
		}); ok {
			res, rpcErr := hs.SendTeammate(p.Name, p.Message)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "agent.send not supported by this handler"})
	case "agent.list":
		if hs, ok := s.h.(interface{ TeammateList() TeammatesResult }); ok {
			respond(hs.TeammateList(), nil)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "agent.list not supported by this handler"})
	case "agent_result":
		var p struct {
			SessionID string `json:"sessionId"` // session id OR teammate name
		}
		if json.Unmarshal(req.Params, &p) != nil || p.SessionID == "" {
			respond(nil, &RPCError{Code: CodeInvalidParams, Message: "sessionId (or teammate name) required"})
			return
		}
		if hs, ok := s.h.(interface {
			AgentResultByID(string) (AgentResultWire, *RPCError)
		}); ok {
			res, rpcErr := hs.AgentResultByID(p.SessionID)
			respond(res, rpcErr)
			return
		}
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "agent_result not supported by this handler"})
	default:
		respond(nil, &RPCError{Code: CodeMethodNotFound, Message: "unknown method: " + req.Method})
	}
}

type SnapshotResult struct {
	Snapshot Snapshot `json:"snapshot"`
}

// WorkspaceInfo is one configured workspace.
type WorkspaceInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type WorkspaceListResult struct {
	Workspaces []WorkspaceInfo `json:"workspaces"`
	Active     string          `json:"active"`
}

type WorkspaceSwitchResult struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// ---- settings surface (v1.1) ----

// UIMCPServerDetail is one MCP server in the settings modal.
type UIMCPServerDetail struct {
	Name     string `json:"name"`
	Command  string `json:"command"`
	URL      string `json:"url,omitempty"`
	Tools    int    `json:"tools"`
	Sampling bool   `json:"sampling"`
}

// SettingsSnapshot is everything the settings modal renders.
type SettingsSnapshot struct {
	Backend       string              `json:"backend"`
	BaseURL       string              `json:"baseUrl"`
	APIKeySet     bool                `json:"apiKeySet"`
	Model         string              `json:"model"`
	Models        []string            `json:"models"`
	Profiles      []UIModelProfile    `json:"profiles"`
	Projects      []UIProject         `json:"projects"`
	MCP           []UIMCPServerDetail `json:"mcp"`
	Sandbox       bool                `json:"sandbox"`
	SandboxMemMB  int                 `json:"sandboxMemMB"`
	AllowReadonly bool                `json:"allowReadonly"`
	ApprovalMode  string              `json:"approvalMode"`
	ReviewEdits   bool                `json:"reviewEdits"`
	MaxTurnTokens int                 `json:"maxTurnTokens"`
	Spend         SpendInfo           `json:"spend"`
	Agents        AgentConfigSnapshot `json:"agents"`
}

// UIModelProfile is one saved model preset in the picker.
type UIModelProfile struct {
	Name      string `json:"name"`
	Backend   string `json:"backend"`
	BaseURL   string `json:"baseUrl"`
	Model     string `json:"model"`
	APIKeySet bool   `json:"apiKeySet"`
	Active    bool   `json:"active"`
}

// UICard is one kanban card on the wire.
type UICard struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Column  string   `json:"column"`
	Session string   `json:"session,omitempty"`
	Agent   string   `json:"agent,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

type BoardSnapshot struct {
	Cards []UICard `json:"cards"`
}

type AgentStartResult struct {
	SessionID string `json:"sessionId"`
	CardID    string `json:"cardId,omitempty"`
	Name      string `json:"name,omitempty"` // named teammates (v1.1)
}

// UITeammate is one named persistent agent in the sidebar.
type UITeammate struct {
	Name      string `json:"name"`
	SessionID string `json:"sessionId"`
	Running   bool   `json:"running"`
}

type TeammatesResult struct {
	Teammates []UITeammate `json:"teammates"`
}

// AgentResultWire is the protocol form of a spawned agent's result
// (session id or teammate name accepted).
type AgentResultWire struct {
	SessionID string `json:"sessionId"`
	Status    string `json:"status"`
	FinalText string `json:"finalText,omitempty"`
	ToolCalls int    `json:"toolCalls"`
	TokensIn  int    `json:"tokensIn"`
	TokensOut int    `json:"tokensOut"`
	ErrHint   string `json:"errHint,omitempty"`
}

type SettingsSetResult struct {
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
}

// SpendInfo is today's token usage for the GUI/doctor.
type SpendInfo struct {
	Tokens    int     `json:"tokens"`
	Cap       int     `json:"cap,omitempty"`
	PriceMTok float64 `json:"pricePerMTok,omitempty"` // resolved from the active profile or agents default
	CostUSD   float64 `json:"costUsd,omitempty"`
}

// UIAgentPreset is one saved spawn template in the settings modal.
type UIAgentPreset struct {
	Name   string `json:"name"`
	Task   string `json:"task"`
	Model  string `json:"model,omitempty"`  // model profile name ("" = default)
	Effort string `json:"effort,omitempty"` // "" = default
}

// AgentConfigSnapshot is the live agent-pool configuration.
type AgentConfigSnapshot struct {
	MaxWorkers          int             `json:"maxWorkers"`
	AutoPickup          bool            `json:"autoPickup"`
	WorkerMaxTurnTokens int             `json:"workerMaxTurnTokens"`
	WorkerMaxSteps      int             `json:"workerMaxSteps"`
	DailyTokenCap       int             `json:"dailyTokenCap"`
	ClaimTimeoutMinutes int             `json:"claimTimeoutMinutes"`
	Presets             []UIAgentPreset `json:"presets"`
}

// Emit serializes and writes one notification on this connection. Errors
// (dead connections) are swallowed: emitters are pruned by Detach.
func (s *Server) Emit(method string, params any) {
	b, err := encodeNotification(method, params)
	if err != nil {
		return
	}
	// Notifications are not request/response payloads: bypass respCapture so
	// an asynchronous rejection goroutine never appends to the HTTP bridge's
	// response buffer after that response has been returned.
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = WriteMessage(s.w, b)
}
