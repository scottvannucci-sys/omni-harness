package ipc

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHandler implements Handler with controllable turn behavior.
type fakeHandler struct {
	mu       sync.Mutex
	emitters []Emitter

	turnStarted   chan struct{}
	releaseTurn   chan struct{}
	interruptHook func() // invoked by Interrupt()

	gotKey string
}

func (f *fakeHandler) Attach(e Emitter) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emitters = append(f.emitters, e)
}

func (f *fakeHandler) Detach(e Emitter) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, x := range f.emitters {
		if x == e {
			f.emitters = append(f.emitters[:i], f.emitters[i+1:]...)
			return
		}
	}
}

func (f *fakeHandler) emit(method string, params any) {
	f.mu.Lock()
	es := append([]Emitter(nil), f.emitters...)
	f.mu.Unlock()
	for _, e := range es {
		e.Emit(method, params)
	}
}

func (f *fakeHandler) Initialize(p InitializeParams) (InitializeResult, *RPCError) {
	if p.Protocol != ProtocolVersion {
		return InitializeResult{}, &RPCError{Code: CodeServerError, Message: "protocol mismatch"}
	}
	return InitializeResult{Protocol: ProtocolVersion, Server: "fake", Model: "m"}, nil
}

func (f *fakeHandler) SessionList() (SessionListResult, *RPCError) {
	return SessionListResult{Sessions: []SessionInfo{{ID: "s1", FirstTask: "task one"}}}, nil
}

func (f *fakeHandler) SessionNew() (SessionNewResult, *RPCError) {
	return SessionNewResult{SessionID: "s-new"}, nil
}

func (f *fakeHandler) SessionResume(id string, _ Emitter) (SessionResumeResult, *RPCError) {
	if id != "s1" {
		return SessionResumeResult{}, &RPCError{Code: CodeServerError, Message: "no such session"}
	}
	return SessionResumeResult{SessionID: id, Snapshot: Snapshot{SessionID: id, Messages: []SnapshotMessage{{Role: "user", Content: "hello"}}}}, nil
}

func (f *fakeHandler) SubmitTurn(p TurnSubmitParams) *RPCError {
	f.mu.Lock()
	if f.gotKey == p.IdempotencyKey {
		f.mu.Unlock()
		return &RPCError{Code: CodeServerError, Message: "duplicate idempotency key"}
	}
	f.gotKey = p.IdempotencyKey
	f.mu.Unlock()

	select {
	case <-f.turnStarted:
	default:
		close(f.turnStarted)
	}
	big := strings.Repeat("x", PreviewCap+500)
	capped, wasCap := CapPreview(big)
	if !wasCap {
		panic("expected cap")
	}
	f.emit(NotifyToolEvent, map[string]any{"sessionId": p.SessionID, "phase": "start", "name": "run_command", "argsPreview": `{"command":"big"}`})
	f.emit(NotifyToolEvent, map[string]any{"sessionId": p.SessionID, "phase": "done", "name": "run_command", "resultPreview": capped, "durationMs": 12, "truncated": false})
	f.emit(NotifyStreamDelta, map[string]string{"sessionId": p.SessionID, "text": "work"})
	f.emit(NotifyStreamReasoning, map[string]string{"sessionId": p.SessionID, "text": "hmm"})
	f.emit(NotifyCompacted, map[string]any{"sessionId": p.SessionID, "evicted": 3, "kept": 2})
	<-f.releaseTurn
	f.emit(NotifyTurnComplete, TurnOutcome{Reason: "interrupted", TokensIn: 5, TokensOut: 1})
	return nil
}

func (f *fakeHandler) Interrupt() (bool, *RPCError) {
	if f.interruptHook != nil {
		f.interruptHook()
	}
	return true, nil
}

func (f *fakeHandler) ApprovalRespond(decision string) (bool, *RPCError) {
	return false, nil // not exercised by the protocol tests
}

func (f *fakeHandler) Snapshot(id string) (Snapshot, *RPCError) {
	content, capped := CapPreview(strings.Repeat("r", PreviewCap+100))
	return Snapshot{SessionID: id, Messages: []SnapshotMessage{
		{Role: "tool", Content: content, Truncated: capped, ToolName: "run_command"},
	}}, nil
}

type frameMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

// harness wires a Server to an in-memory pipe and collects frames.
type harness struct {
	out   *Reader
	send  func(method string, params any) json.RawMessage
	inbox chan frameMsg
}

func newHarness(t *testing.T, h Handler) *harness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := NewServer(outW, h)
	go srv.Serve(stdctx.Background(), inR)

	inbox := make(chan frameMsg, 64)
	go func() {
		rd := NewReader(outR)
		for {
			line, err := rd.Next()
			if err != nil {
				close(inbox)
				return
			}
			var f frameMsg
			if json.Unmarshal(line, &f) == nil {
				inbox <- f
			}
		}
	}()

	var mu sync.Mutex
	nextID := 0
	send := func(method string, params any) json.RawMessage {
		mu.Lock()
		nextID++
		id := json.RawMessage(fmt.Sprintf("%d", nextID))
		mu.Unlock()
		b, err := encodeRequest(id, method, params)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteMessage(inW, b); err != nil {
			t.Fatal(err)
		}
		return id
	}
	return &harness{out: NewReader(outR), send: send, inbox: inbox}
}

func (h *harness) waitResult(t *testing.T, id json.RawMessage, timeout time.Duration) frameMsg {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-h.inbox:
			if !ok {
				t.Fatal("stream closed before result")
			}
			if string(f.ID) == string(id) {
				return f
			}
			// notification or out-of-order response: keep scanning
		case <-deadline:
			t.Fatalf("timed out waiting for result %s", id)
		}
	}
}

func TestEndToEndHandshakeAndTurn(t *testing.T) {
	h := &fakeHandler{turnStarted: make(chan struct{}), releaseTurn: make(chan struct{})}
	h.interruptHook = func() { close(h.releaseTurn) }
	conn := newHarness(t, h)

	// initialize handshake
	id := conn.send(MethodInitialize, InitializeParams{Protocol: ProtocolVersion, Client: "test"})
	res := conn.waitResult(t, id, 2*time.Second)
	if res.Error != nil {
		t.Fatalf("initialize failed: %v", res.Error)
	}
	var ir InitializeResult
	if json.Unmarshal(res.Result, &ir) != nil || ir.Protocol != ProtocolVersion || ir.Server != "fake" {
		t.Fatalf("bad initialize result: %s", res.Result)
	}

	// turn submit: notifications flow, then turn.complete
	id = conn.send(MethodTurnSubmit, TurnSubmitParams{SessionID: "s1", Text: "go", IdempotencyKey: "k1"})
	select {
	case <-h.turnStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("turn never started")
	}
	conn.send(MethodTurnInterrupt, map[string]any{})

	var sawTool, sawDelta, sawReasoning, sawCompacted bool
	var complete *TurnOutcome
	deadline := time.After(3 * time.Second)
	for complete == nil {
		select {
		case f, ok := <-conn.inbox:
			if !ok {
				t.Fatal("stream closed")
			}
			switch f.Method {
			case NotifyToolEvent:
				var p map[string]any
				json.Unmarshal(f.Params, &p)
				if p["phase"] == "done" {
					sawTool = true
					prev := p["resultPreview"].(string)
					if len(prev) > PreviewCap+20 {
						t.Fatalf("tool preview not capped: %d bytes", len(prev))
					}
					if !strings.Contains(prev, "capped") {
						t.Fatalf("capped preview must be marked: %q", prev[len(prev)-30:])
					}
				}
			case NotifyStreamDelta:
				sawDelta = true
			case NotifyStreamReasoning:
				sawReasoning = true
			case NotifyCompacted:
				sawCompacted = true
			case NotifyTurnComplete:
				var o TurnOutcome
				if json.Unmarshal(f.Params, &o) != nil {
					t.Fatalf("bad turn.complete: %s", f.Params)
				}
				complete = &o
			}
		case <-deadline:
			t.Fatal("timed out waiting for turn.complete")
		}
	}
	if !sawTool || !sawDelta || !sawReasoning || !sawCompacted {
		t.Fatalf("missing notifications: tool=%v delta=%v reasoning=%v compacted=%v", sawTool, sawDelta, sawReasoning, sawCompacted)
	}
	if complete.Reason != "interrupted" {
		t.Fatalf("reason = %q, want interrupted", complete.Reason)
	}
	_ = id
}

func TestDuplicateIdempotencyKeyRejected(t *testing.T) {
	h := &fakeHandler{turnStarted: make(chan struct{}), releaseTurn: make(chan struct{})}
	// do not wire interrupt: the first turn would block forever on releaseTurn,
	// which is exactly what we want while the duplicate is rejected
	conn := newHarness(t, h)
	go func() {
		conn.send(MethodTurnSubmit, TurnSubmitParams{SessionID: "s1", Text: "go", IdempotencyKey: "dup"})
		<-h.turnStarted
		conn.send(MethodTurnSubmit, TurnSubmitParams{SessionID: "s1", Text: "go again", IdempotencyKey: "dup"})
	}()
	// contract: a rejected submit surfaces as turn.complete(error), since the
	// submit itself is accepted before the handler runs
	deadline := time.After(3 * time.Second)
	for {
		select {
		case f, ok := <-conn.inbox:
			if !ok {
				t.Fatal("stream closed")
			}
			if f.Method != NotifyTurnComplete {
				continue
			}
			var o TurnOutcome
			if json.Unmarshal(f.Params, &o) != nil {
				t.Fatalf("bad turn.complete: %s", f.Params)
			}
			if o.Reason == "error" && strings.Contains(o.Error, "duplicate") {
				return // pass
			}
		case <-deadline:
			t.Fatal("duplicate key was not rejected")
		}
	}
}

func TestUnknownMethodAndBadParams(t *testing.T) {
	h := &fakeHandler{turnStarted: make(chan struct{}), releaseTurn: make(chan struct{})}
	conn := newHarness(t, h)

	id := conn.send("no.such.method", map[string]any{})
	f := conn.waitResult(t, id, 2*time.Second)
	if f.Error == nil || f.Error.Code != CodeMethodNotFound {
		t.Fatalf("want method-not-found, got %+v", f.Error)
	}

	id = conn.send(MethodTurnSubmit, map[string]any{"text": "no key"})
	f = conn.waitResult(t, id, 2*time.Second)
	if f.Error == nil || f.Error.Code != CodeInvalidParams {
		t.Fatalf("want invalid-params, got %+v", f.Error)
	}
}

func TestCodecRoundTrip(t *testing.T) {
	b, err := encodeRequest(json.RawMessage("7"), "m", map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	req, rpcErr := decodeFrame(b[:len(b)-1])
	if rpcErr != nil || req.Method != "m" || string(req.ID) != "7" {
		t.Fatalf("request round-trip failed: %+v %+v", req, rpcErr)
	}

	b, _ = encodeNotification("n", map[string]any{"b": 2})
	req, rpcErr = decodeFrame(b[:len(b)-1])
	if rpcErr != nil || req.Method != "n" || len(req.ID) != 0 {
		t.Fatalf("notification round-trip failed: %+v %+v", req, rpcErr)
	}

	bad, _ := encodeRequest(json.RawMessage("1"), "m", map[string]any{})
	_, rpcErr = decodeFrame([]byte(`{"jsonrpc":"1.0","id":1,"method":"m"}`))
	if rpcErr == nil {
		t.Fatal("wrong protocol version must be rejected")
	}
	_, rpcErr = decodeFrame(bad[:len(bad)-1])
	if rpcErr != nil {
		t.Fatalf("valid frame rejected: %v", rpcErr)
	}
}
