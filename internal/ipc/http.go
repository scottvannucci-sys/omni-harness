package ipc

// HTTP transport (ROADMAP v0.7): the same Handler and protocol semantics
// exposed as POST /rpc (request→response) + GET /events (SSE notification
// stream). The web GUI is a pure client of this; nothing about the engine
// changes. DECISIONS #15: localhost-only, no auth in v0.7.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// HTTPTransport serves the omni protocol over HTTP+SSE.
type HTTPTransport struct {
	h Handler
}

type sseConn struct {
	w       http.ResponseWriter
	flusher http.Flusher
	closed  chan struct{}
}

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

	conn := &sseConn{w: w, flusher: flusher, closed: make(chan struct{})}
	em := &sseEmitter{conn: conn}
	t.h.Attach(em)
	defer t.h.Detach(em)

	// block until the client disconnects
	<-r.Context().Done()
}

// sseEmitter writes notifications to one SSE connection.
type sseEmitter struct{ conn *sseConn }

func (e *sseEmitter) Emit(method string, params any) {
	b, err := encodeNotification(method, params)
	if err != nil {
		return
	}
	select {
	case <-e.conn.closed:
		return
	default:
	}
	fmt.Fprintf(e.conn.w, "data: %s\n\n", b[:len(b)-1]) // strip newline for SSE framing
	e.conn.flusher.Flush()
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
