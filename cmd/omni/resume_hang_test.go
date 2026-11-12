package main

// Regression tests for the GUI resume hang: SessionResume must return
// promptly even for a session file that a killed process left with a torn
// (partial) final line — and Load must skip torn lines, not wedge.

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
	h := &serveHandler{cfg: c, engine: eng}
	h.info = ipc.InitializeResult{Protocol: ipc.ProtocolVersion, Server: "test", Model: "fake"}
	h.engine.L = serveListener{h}
	return h
}

func TestSessionResumeTornLastLine(t *testing.T) {
	h := newTestServeHandlerWithDir(t)
	t.Cleanup(func() { closeHandlerSession(t, h) })
	sess, err := session.Create(h.cfg.sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() }) // the created file's handle must be released for TempDir cleanup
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
	n := len(h.sess.Messages)
	h.mu.Unlock()
	if n != 1 {
		t.Fatalf("resumed messages = %d, want 1 (torn line skipped, real message kept)", n)
	}
}

// closeHandlerSession releases the handler's session file so Windows can
// delete the test TempDir.
func closeHandlerSession(t *testing.T, h *serveHandler) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sess != nil {
		h.sess.Close()
		h.sess = nil
	}
}

func TestSessionResumeWhileTurnRunning(t *testing.T) {
	// resume of the CURRENT session must return while a turn is running
	// (the old "reconnect" path); nothing may deadlock
	h, _ := testServeHandlerWithTurn(t)
	t.Cleanup(func() {
		h.mu.Lock()
		if h.activeCancel != nil {
			h.activeCancel()
		}
		h.mu.Unlock()
		closeHandlerSession(t, h)
	})

	done := make(chan error, 1)
	go func() {
		_, rpcErr := h.SessionResume(h.sess.ID, nil)
		done <- rpcErrOr(rpcErr)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("resume during turn errored: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SessionResume HUNG while a turn was running")
	}
}

func TestSubmitTurnSecondCallRejectsFast(t *testing.T) {
	// the second submit while a turn runs must be rejected immediately
	h, _ := testServeHandlerWithTurn(t)

	done := make(chan error, 1)
	go func() {
		rpcErr := h.SubmitTurn(ipc.TurnSubmitParams{
			SessionID: h.sess.ID, Text: "second", IdempotencyKey: "k2",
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

// testServeHandlerWithTurn starts a real (fake-provider) turn that blocks
// forever, like a wedged model stream.
func testServeHandlerWithTurn(t *testing.T) (*serveHandler, *recordingEmitter) {
	t.Helper()
	h := newTestServeHandlerWithDir(t)
	// a provider whose stream never finishes
	h.engine.Provider = &neverEndingProvider{}
	sess := mustSession(t, h)
	h.sess = sess
	em := &recordingEmitter{}
	h.Attach(em)

	go func() {
		_ = h.SubmitTurn(ipc.TurnSubmitParams{
			SessionID: sess.ID, Text: "go", IdempotencyKey: "k1",
		})
	}()
	// wait until the turn reports running
	deadline := time.After(5 * time.Second)
	for {
		h.mu.Lock()
		running := h.activeRunning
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
	return h, em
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
