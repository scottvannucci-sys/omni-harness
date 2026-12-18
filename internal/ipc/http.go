package ipc

// HTTP transport (ROADMAP v0.7): the same Handler and protocol semantics
// exposed as POST /rpc (request→response) + GET /events (SSE notification
// stream). The web GUI is a pure client of this; nothing about the engine
// changes. DECISIONS #15: localhost-only, no auth in v0.7.

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

// HTTPTransport serves the omni protocol over HTTP+SSE.
type HTTPTransport struct {
	h Handler
}

type sseConn struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

const (
	sseQueueSize    = 512
	sseWriteTimeout = 5 * time.Second
)

// NewHTTPTransport wraps a handler for HTTP serving.
func NewHTTPTransport(h Handler) *HTTPTransport {
	return &HTTPTransport{h: h}
}

// Register mounts the routes on an mux: POST /rpc, GET /events.
func (t *HTTPTransport) Register(mux *http.ServeMux) {
	mux.HandleFunc("/rpc", t.handleRPC)
	mux.HandleFunc("/events", t.handleEvents)
	mux.HandleFunc("/", t.handleIndex)
}

// handleRPC answers one request synchronously; turn streams flow via SSE.
func (t *HTTPTransport) handleRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"POST only"}`, http.StatusMethodNotAllowed)
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		http.Error(w, `{"error":"Content-Type must be application/json"}`, http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, `{"error":"unreadable body"}`, http.StatusBadRequest)
		return
	}
	req, rpcErr := decodeFrame(body)
	if rpcErr != nil {
		b, _ := encodeError(json.RawMessage("null"), rpcErr)
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
		return
	}

	// one Server per request; the direct response is captured, turn
	// notifications flow to SSE subscribers (never inline — the turn runs
	// in its own goroutine after the submit response, matching the line
	// transport's accepted-then-notify contract)
	srv := &Server{w: io.Discard, h: t.h}
	var (
		out  []byte
		cmu  sync.Mutex
		done = make(chan struct{})
	)
	cmu.Lock()
	srv.respCapture = func(b []byte) { out = append(out, b...) }
	cmu.Unlock()
	go func() {
		defer close(done)
		srv.dispatch(req)
	}()
	<-done

	w.Header().Set("Content-Type", "application/json")
	if len(out) == 0 {
		out = []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"no response produced"}}`)
	}
	w.Write(out)
}

// handleEvents streams notifications as SSE. One connection = one emitter
// attached to the handler for its lifetime (N connections each see every
// notification, matching the TCP transport's broadcast semantics).
func (t *HTTPTransport) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fmt.Fprint(w, ": omni events\n\n")
	flusher.Flush()

	conn := &sseConn{w: w, flusher: flusher}
	em := newSSEEmitter(conn)
	t.h.Attach(em)
	defer func() {
		t.h.Detach(em)
		em.shutdown()
	}()

	// Wake on client disconnect or on a slow-subscriber overflow/write error.
	select {
	case <-r.Context().Done():
	case <-em.done:
	}
}

// sseEmitter decouples turn/worker goroutines from network I/O. Emit only
// enqueues onto a bounded buffer and never blocks the agent; a single writer
// goroutine serializes frames and flushes for this connection. A subscriber
// that stops reading overflows its queue or hits the write deadline and is
// disconnected rather than stalling every turn.
type sseEmitter struct {
	conn       *sseConn
	rc         *http.ResponseController
	mu         sync.Mutex
	closed     bool
	queue      chan []byte
	done       chan struct{}
	writerDone chan struct{}
}

func newSSEEmitter(conn *sseConn) *sseEmitter {
	e := &sseEmitter{
		conn:       conn,
		rc:         http.NewResponseController(conn.w),
		queue:      make(chan []byte, sseQueueSize),
		done:       make(chan struct{}),
		writerDone: make(chan struct{}),
	}
	go e.writeLoop()
	return e
}

// closeEmitter marks the connection closed. Caller may or may not hold e.mu.
func (e *sseEmitter) closeEmitterLocked() {
	if !e.closed {
		e.closed = true
		close(e.done)
	}
}

func (e *sseEmitter) closeEmitter() {
	e.mu.Lock()
	e.closeEmitterLocked()
	e.mu.Unlock()
}

func (e *sseEmitter) Emit(method string, params any) {
	b, err := encodeNotification(method, params)
	if err != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	select {
	case e.queue <- b:
	default:
		// Slow/dead subscriber: disconnect instead of blocking producers.
		e.closeEmitterLocked()
	}
}

func (e *sseEmitter) writeLoop() {
	defer close(e.writerDone)
	for {
		select {
		case <-e.done:
			return
		case b := <-e.queue:
			select {
			case <-e.done:
				return
			default:
			}
			// Bound a blocked write so a non-reading client cannot pin the
			// writer goroutine forever. Deadline support is optional for
			// wrapped ResponseWriters.
			_ = e.rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
			if _, err := fmt.Fprintf(e.conn.w, "data: %s\n\n", b[:len(b)-1]); err != nil {
				e.closeEmitter()
				return
			}
			e.conn.flusher.Flush()
		}
	}
}

// shutdown closes the emitter, interrupts a blocked write if possible, and
// waits for the writer goroutine before the handler returns its ResponseWriter.
func (e *sseEmitter) shutdown() {
	e.closeEmitter()
	if e.rc != nil {
		_ = e.rc.SetWriteDeadline(time.Now()) // unblock a write to a stalled peer
	}
	<-e.writerDone
}

func (t *HTTPTransport) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// the GUI ships inside the binary; a stale cached page would silently
	// miss new features — browsers must revalidate every load
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(t.renderIndex()))
}

// renderIndex injects server-side facts (tool catalog, MCP servers) into
// the embedded page for the sidebar, via the optional UIToolsInfo handler
// capability. Servers without the capability get an empty dataset.
func (t *HTTPTransport) renderIndex() string {
	payload := UIToolsPayload{Tools: []UITool{}, MCP: []UIMCPServer{}}
	if info, ok := t.h.(interface{ UIToolsInfo() UIToolsPayload }); ok {
		payload = info.UIToolsInfo()
	}
	b, err := json.Marshal(payload)
	if err != nil {
		b = []byte(`{"tools":[],"mcp":[]}`)
	}
	return strings.Replace(indexHTML, "__OMNI_TOOLS_JSON__", string(b), 1)
}

// UITool is one sidebar tool entry.
type UITool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Perm        string `json:"perm"` // readonly | approval-required
	Server      string `json:"server,omitempty"`
}

// UIMCPServer is one sidebar MCP server entry.
type UIMCPServer struct {
	Name     string `json:"name"`
	Tools    int    `json:"tools"`
	Sampling bool   `json:"sampling"`
}

// UIProject is one sidebar workspace entry.
type UIProject struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Active bool   `json:"active"`
}

// UIToolsPayload is the injected dataset (window.__OMNI_TOOLS__).
type UIToolsPayload struct {
	Tools    []UITool      `json:"tools"`
	MCP      []UIMCPServer `json:"mcp"`
	Projects []UIProject   `json:"projects"`
}
