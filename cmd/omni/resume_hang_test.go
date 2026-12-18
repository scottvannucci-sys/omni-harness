package main

// Regression tests for the GUI resume hang: SessionResume must return
// promptly even for a session file that a killed process left with a torn
// (partial) final line — and Load must skip torn lines, not wedge. Updated
// for the multi-session handler (v1.1): sessions live in h.open.

import (
	stdctx "context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

func newTestServeHandlerWithDir(t *testing.T) *serveHandler {
	t.Helper()
	c := cfg{
		OpenAIConfig: provider.OpenAIConfig{BaseURL: "http://unused", Model: "fake"},
		maxSteps:     5, maxOutput: 16 << 10, sessionsDir: t.TempDir(),
	}
	eng, err := newEngineFor(c, t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	eng.Provider = &provider.Fake{}
	def := &wsState{name: "default", path: t.TempDir(), sessionsDir: c.sessionsDir, engine: eng, open: map[string]*serveSession{}}
	h := &serveHandler{cfg: c, ws: map[string]*wsState{"default": def}, active: "default", sid2ws: map[string]string{}}
	h.info = ipc.InitializeResult{Protocol: ipc.ProtocolVersion, Server: "test", Model: "fake"}
	return h
}

// openTestSession registers a created session with the handler's default
// workspace (the multi-workspace equivalent of the old single h.sess field).
func openTestSession(t *testing.T, h *serveHandler) *session.Session {
	t.Helper()
	ws := h.activeWS()
	sess, err := session.Create(ws.sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	h.mu.Lock()
	ws.open[sess.ID] = &serveSession{sess: sess}
	h.sid2ws[sess.ID] = ws.name
	h.mu.Unlock()
	return sess
}

func TestSessionResumeTornLastLine(t *testing.T) {
	h := newTestServeHandlerWithDir(t)
	t.Cleanup(func() { closeHandlerSessions(t, h) })
	sess := openTestSession(t, h)
	id := sess.ID
	if err := sess.Append(mustUserMsg("remember BANANA-ROPE")); err != nil {
		t.Fatal(err)
	}
	// simulate a kill mid-write: a torn final line without newline/JSON end
	f, err := os.OpenFile(filepath.Join(h.cfg.sessionsDir, id+".jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"type":"msg","message":{"role":"assi`)
	f.Close()

	done := make(chan error, 1)
	go func() {
		_, rpcErr := h.SessionResume(id, nil)
		done <- rpcErrOr(rpcErr)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("resume of torn session must succeed or fail fast, got: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SessionResume HUNG on a torn session file — this is the GUI resume hang")
	}
	// the torn line must be skipped, the intact message kept
	h.mu.Lock()
	wsName := h.sid2ws[id]
	n := 0
	if ws := h.ws[wsName]; ws != nil && ws.open[id] != nil {
		n = len(ws.open[id].sess.Messages)
	}
	h.mu.Unlock()
	if n != 1 {
		t.Fatalf("resumed messages = %d, want 1 (torn line skipped, real message kept)", n)
	}
}

// closeHandlerSessions releases every open session file so Windows can
// delete the test TempDir.
func closeHandlerSessions(t *testing.T, h *serveHandler) {
	t.Helper()
	// Teammate/worker goroutines log and emit their completion after the turn
	// flips activeRunning/workers. Wait briefly for that tail before closing
	// files and letting t.TempDir remove the workspace; otherwise Windows
	// RemoveAll races the final event-log append and reports a flaky cleanup.
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.mu.Lock()
		busy := h.workers > 0
		for _, ws := range h.ws {
			for _, st := range ws.open {
				if st.activeRunning {
					busy = true
				}
			}
		}
		h.mu.Unlock()
		if !busy || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)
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

func TestSessionResumeWhileTurnRunning(t *testing.T) {
	// resume of a session whose turn is running must return promptly
	// (reconnect path); nothing may deadlock
	h := newTestServeHandlerWithDir(t)
	t.Cleanup(func() {
		h.Interrupt()
		closeHandlerSessions(t, h)
	})
	h.activeWS().engine.Provider = &neverEndingProvider{}
	sess := openTestSession(t, h)
	em := &recordingEmitter{}
	h.Attach(em)

	done := make(chan error, 1)
	go func() {
		rpcErr := h.SubmitTurn(ipc.TurnSubmitParams{SessionID: sess.ID, Text: "go", IdempotencyKey: "k1"})
		done <- rpcErrOr(rpcErr)
	}()
	// wait until the turn reports running
	deadline := time.After(5 * time.Second)
	for {
		h.mu.Lock()
		st := h.ws["default"].open[sess.ID]
		running := st != nil && st.activeRunning
		h.mu.Unlock()
		if running {
			break
		}
		select {
		case <-deadline:
			t.Fatal("turn never started")
		case <-time.After(10 * time.Millisecond):
		}
	}

	resumed := make(chan error, 1)
	go func() {
		_, rpcErr := h.SessionResume(sess.ID, nil)
		resumed <- rpcErrOr(rpcErr)
	}()
	select {
	case err := <-resumed:
		if err != nil {
			t.Fatalf("resume during turn errored: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SessionResume HUNG while a turn was running")
	}
}

func TestMultiSessionConcurrentTurns(t *testing.T) {
	// the headline capability: two sessions turn at the same time
	h := newTestServeHandlerWithDir(t)
	t.Cleanup(func() {
		h.Interrupt()
		closeHandlerSessions(t, h)
	})
	// a provider whose stream ends only when the context is canceled: both
	// turns stay running until we cancel one of them
	h.activeWS().engine.Provider = &neverEndingProvider{}
	s1 := openTestSession(t, h)
	s2 := openTestSession(t, h)
	em := &recordingEmitter{}
	h.Attach(em)

	errs := make(chan error, 2)
	for _, s := range []*session.Session{s1, s2} {
		go func(s *session.Session) {
			errs <- rpcErrOr(h.SubmitTurn(ipc.TurnSubmitParams{SessionID: s.ID, Text: "go", IdempotencyKey: "k-" + s.ID}))
		}(s)
	}
	// both must be running simultaneously
	deadline := time.After(5 * time.Second)
	for {
		h.mu.Lock()
		ws := h.ws["default"]
		r1 := ws.open[s1.ID] != nil && ws.open[s1.ID].activeRunning
		r2 := ws.open[s2.ID] != nil && ws.open[s2.ID].activeRunning
		h.mu.Unlock()
		if r1 && r2 {
			break
		}
		select {
		case err := <-errs:
			t.Fatalf("a turn ended early: %v", err)
		case <-deadline:
			t.Fatal("turns never both started")
		case <-time.After(10 * time.Millisecond):
		}
	}
	// same-session double submit must reject fast
	done := make(chan error, 1)
	go func() {
		rpcErr := h.SubmitTurn(ipc.TurnSubmitParams{SessionID: s1.ID, Text: "again", IdempotencyKey: "k2"})
		done <- rpcErrOr(rpcErr)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("same-session double submit must be rejected")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SubmitTurn HUNG on a same-session double submit")
	}
	// Interrupt() without an id cancels every running turn
	if ok, _ := h.Interrupt(); !ok {
		t.Fatal("Interrupt must report a canceled turn")
	}
}

func TestSubmitTurnSecondCallRejectsFast(t *testing.T) {
	h := newTestServeHandlerWithDir(t)
	t.Cleanup(func() {
		h.Interrupt()
		closeHandlerSessions(t, h)
	})
	h.activeWS().engine.Provider = &neverEndingProvider{}
	sess := openTestSession(t, h)
	em := &recordingEmitter{}
	h.Attach(em)

	go func() {
		_ = h.SubmitTurn(ipc.TurnSubmitParams{
			SessionID: sess.ID, Text: "go", IdempotencyKey: "k1",
		})
	}()
	deadline := time.After(5 * time.Second)
	for {
		h.mu.Lock()
		st := h.ws["default"].open[sess.ID]
		running := st != nil && st.activeRunning
		h.mu.Unlock()
		if running {
			break
		}
		select {
		case <-deadline:
			t.Fatal("turn never started")
		case <-time.After(10 * time.Millisecond):
		}
	}

	done := make(chan error, 1)
	go func() {
		rpcErr := h.SubmitTurn(ipc.TurnSubmitParams{
			SessionID: sess.ID, Text: "second", IdempotencyKey: "k2",
		})
		done <- rpcErrOr(rpcErr)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("second submit must be rejected")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SubmitTurn HUNG while a turn was running")
	}
}

// neverEndingProvider returns a stream that yields nothing and never closes
// until the context is canceled.
type neverEndingProvider struct{}

func (neverEndingProvider) Name() string { return "never" }

func (neverEndingProvider) Stream(ctx stdctx.Context, msgs []provider.Message, tools []provider.ToolDef) (<-chan provider.Event, error) {
	ch := make(chan provider.Event)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

// ---- tiny shared helpers ----

func mustUserMsg(text string) provider.Message {
	return provider.Message{Role: provider.RoleUser, Content: text}
}

func rpcErrOr(rpcErr *ipc.RPCError) error {
	if rpcErr == nil {
		return nil
	}
	return rpcErr
}
