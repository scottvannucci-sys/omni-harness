// Package ipc implements the omni JSON-RPC 2.0 wire protocol (ARCHITECTURE
// §3): newline-delimited messages, versioned by an initialize handshake.
// This package is deliberately decoupled from the engine and session
// packages — it speaks protocol types only, so any language can implement
// either side of it (the Rust TUI is the proof).
package ipc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// ProtocolVersion is the protocol generation. Breaking changes bump it;
// the handshake rejects mismatches instead of misinterpreting frames.
const ProtocolVersion = 1

// Client→server methods.
const (
	MethodInitialize      = "initialize"
	MethodSessionList     = "session.list"
	MethodSessionNew      = "session.new"
	MethodSessionResume   = "session.resume"
	MethodTurnSubmit      = "turn.submit"
	MethodTurnInterrupt   = "turn.interrupt"
	MethodStateSnapshot   = "state.snapshot"
	MethodApprovalRespond = "approval.respond"
)

// Server→client notifications.
const (
	NotifyStreamDelta     = "stream.delta"
	NotifyStreamReasoning = "stream.reasoning"
	NotifyToolEvent       = "tool.event"
	NotifyCompacted       = "compacted"
	NotifyTurnComplete    = "turn.complete"
	NotifyApprovalRequest = "approval.request"
	NotifyUsage           = "usage"             // v1.0: tok/s + context telemetry (additive)
	NotifyJobOutput       = "job.output"        // v1.1: streaming background-job output
	NotifyBoardUpdate     = "board.updated"     // v1.1: kanban board changed (additive)
	NotifyTeammates       = "teammates.updated" // v1.1: named-agent roster changed (additive)
)

// JSON-RPC error codes used by this server.
const (
	CodeParse          = -32700
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeServerError    = -32000 // state errors: turn running, session missing, duplicate key
)

// ---- framing ----

type frame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("rpc %d: %s", e.Code, e.Message) }

// Request is one decoded client message; Notifications have ID == nil.
type Request struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

// decodeFrame parses one line into a request-shaped frame.
func decodeFrame(line []byte) (*Request, *RPCError) {
	var f frame
	if err := json.Unmarshal(line, &f); err != nil {
		return nil, &RPCError{Code: CodeParse, Message: "could not parse message: " + err.Error()}
	}
	if f.JSONRPC != "2.0" {
		return nil, &RPCError{Code: CodeParse, Message: `messages must carry "jsonrpc":"2.0"`}
	}
	if f.Method == "" {
		return nil, &RPCError{Code: CodeParse, Message: "missing method"}
	}
	return &Request{ID: f.ID, Method: f.Method, Params: f.Params}, nil
}

// encodeRequest renders a client→server request or notification.
func encodeRequest(id json.RawMessage, method string, params any) ([]byte, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	f := frame{JSONRPC: "2.0", ID: id, Method: method, Params: p}
	if len(id) == 0 {
		f.ID = nil
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// encodeResult renders a success response for the given id.
func encodeResult(id json.RawMessage, result any) ([]byte, error) {
	r, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(frame{JSONRPC: "2.0", ID: id, Result: r})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// encodeError renders an error response for the given id.
func encodeError(id json.RawMessage, e *RPCError) ([]byte, error) {
	b, err := json.Marshal(frame{JSONRPC: "2.0", ID: id, Error: e})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// encodeNotification renders a server→client notification (no id).
func encodeNotification(method string, params any) ([]byte, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(frame{JSONRPC: "2.0", Method: method, Params: p})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// WriteMessage writes one framed message; writes are the caller's
// responsibility to serialize (Server holds a mutex around them).
func WriteMessage(w io.Writer, b []byte) error {
	_, err := w.Write(b)
	return err
}

// Reader decodes newline-delimited frames from r.
type Reader struct{ sc *bufio.Scanner }

func NewReader(r io.Reader) *Reader {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20) // snapshots can be large
	return &Reader{sc: sc}
}

// Next returns the next line, or io.EOF at end of stream.
func (r *Reader) Next() ([]byte, error) {
	if !r.sc.Scan() {
		if err := r.sc.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	line := strings.TrimSpace(r.sc.Text())
	if line == "" {
		return r.Next() // skip blank lines
	}
	return []byte(line), nil
}
