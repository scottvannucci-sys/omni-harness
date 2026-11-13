package main

// Regression test for the v1.0 telemetry gap: serveHandler's turn flow must
// emit `usage` notifications like every other stream event.

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
	"omni-harness/internal/session"
)

type recordingEmitter struct {
	mu    sync.Mutex
	frame map[string][]json.RawMessage
}

func (r *recordingEmitter) Emit(method string, params any) {
	b, _ := json.Marshal(params)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.frame == nil {
		r.frame = map[string][]json.RawMessage{}
	}
	r.frame[method] = append(r.frame[method], b)
}

func (r *recordingEmitter) count(method string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.frame[method])
}

func testServeHandler(t *testing.T, steps []provider.FakeStep) (*serveHandler, *recordingEmitter) {
	t.Helper()
	c := cfg{
		OpenAIConfig: provider.OpenAIConfig{BaseURL: "http://unused", Model: "fake"},
		maxSteps:     5, maxOutput: 16 << 10, sessionsDir: t.TempDir(),
		subagents: false,
	}
	workDir := t.TempDir()
	eng, err := newEngineFor(c, workDir, 5)
	if err != nil {
		t.Fatal(err)
	}
	eng.Provider = &provider.Fake{Steps: steps}
	eng.SetContextWindow(32000, 100)
	h := &serveHandler{cfg: c, ws: map[string]*wsState{"default": {name: "default", path: workDir, sessionsDir: c.sessionsDir, engine: eng, open: map[string]*serveSession{}}}, active: "default", sid2ws: map[string]string{}}
	h.info = ipc.InitializeResult{Protocol: ipc.ProtocolVersion, Server: "test", Model: "fake"}
	h.activeWS().engine.L = serveListener{h: h, sid: "test"}
	em := &recordingEmitter{}
	h.Attach(em)
	return h, em
}

func TestServeHandlerEmitsUsage(t *testing.T) {
	// one tool step + final text => two model steps => two usage notifications
	h, em := testServeHandler(t, []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: []byte(`{"path":"a.txt"}`)}},
			Usage: &provider.Usage{InputTokens: 100, OutputTokens: 40}},
		{Deltas: []provider.FakeDelta{{Text: "done"}}, Usage: &provider.Usage{InputTokens: 150, OutputTokens: 60}},
	})
	// the tool needs its file
	if err := os.WriteFile(filepath.Join(h.activeWS().engine.Tools.Env().WorkDir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	sess := mustSession(t, h)
	if err := h.activeWS().engine.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}

	if got := em.count("usage"); got != 2 {
		t.Fatalf("usage notifications = %d, want 2 (frame map: %v)", got, em.frameKeys())
	}
	var u struct {
		ContextTokens int     `json:"contextTokens"`
		WindowTokens  int     `json:"windowTokens"`
		OutTokens     int     `json:"outTokens"`
		TokPerSec     float64 `json:"tokPerSec"`
	}
	raw := em.last("usage")
	if err := json.Unmarshal(raw, &u); err != nil {
		t.Fatalf("bad usage params: %v", err)
	}
	if u.OutTokens != 60 || u.WindowTokens != 32000 || u.ContextTokens <= 0 || u.TokPerSec <= 0 {
		t.Fatalf("usage payload wrong: %s", raw)
	}
}

func TestServeHandlerSubmitTurnEmitsUsageOverHandler(t *testing.T) {
	h, em := testServeHandler(t, []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "hi"}}, Usage: &provider.Usage{InputTokens: 10, OutputTokens: 5}},
	})
	sess := mustSession(t, h)

	rpcErr := h.SubmitTurn(ipc.TurnSubmitParams{SessionID: sess.ID, Text: "go", IdempotencyKey: "k1"})
	if rpcErr != nil {
		t.Fatalf("submit: %v", rpcErr)
	}
	if got := em.count("usage"); got != 1 {
		t.Fatalf("usage notifications via SubmitTurn = %d, want 1 (frames: %v)", got, em.frameKeys())
	}
	if tc := em.last("turn.complete"); tc != nil && strings.Contains(string(tc), `"reason":"error"`) {
		t.Fatalf("turn errored: %s", tc)
	}
}

// ---- tiny helpers ----

func mustSession(t *testing.T, h *serveHandler) *session.Session {
	t.Helper()
	ws := h.activeWS()
	s, err := session.Create(ws.sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	h.mu.Lock()
	ws.open[s.ID] = &serveSession{sess: s}
	h.sid2ws[s.ID] = ws.name
	h.mu.Unlock()
	return s
}

func (r *recordingEmitter) frameKeys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := make([]string, 0, len(r.frame))
	for k := range r.frame {
		keys = append(keys, k)
	}
	return keys
}

func (r *recordingEmitter) last(method string) json.RawMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := r.frame[method]
	if len(f) == 0 {
		return nil
	}
	return f[len(f)-1]
}
