package main

// Tier-A tests: daily token cap enforcement, stale-claim reaper, spend
// snapshot data.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omni-harness/internal/board"
	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
	"omni-harness/internal/spend"
)

func containsStr(s, sub string) bool { return strings.Contains(s, sub) }

func TestSpendCapRefusesSubmitTurn(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	ws := h.activeWS()
	ws.spend = spend.New(filepath.Join(t.TempDir(), "spend.json"))
	ws.spend.Add(1000)
	h.mu.Lock()
	h.cfg.dailyTokenCap = 1000 // at cap
	h.mu.Unlock()

	err := h.SubmitTurn(ipc.TurnSubmitParams{SessionID: "unopen", Text: "x"})
	// cap check fires before the not-open check: the message must be the cap
	if err == nil || !containsStr(err.Message, "daily token cap reached") {
		t.Fatalf("cap must refuse with clear guidance, got: %v", err)
	}
	// under the cap: normal error (session not open) returns
	h.mu.Lock()
	h.cfg.dailyTokenCap = 2000
	h.mu.Unlock()
	err = h.SubmitTurn(ipc.TurnSubmitParams{SessionID: "unopen", Text: "x"})
	if err == nil || containsStr(err.Message, "daily token cap") {
		t.Fatalf("under-cap submit must pass the cap check, got: %v", err)
	}
}

func TestSpendAccountedAfterTurn(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.activeWS().spend = spend.New(filepath.Join(t.TempDir(), "spend.json")) // literal cfg has no tracker
	h.activeWS().engine.Provider = &provider.Fake{Steps: []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "hi"}}, Usage: &provider.Usage{InputTokens: 100, OutputTokens: 40}},
	}}
	sess := mustSession(t, h)
	if err := h.SubmitTurn(ipc.TurnSubmitParams{SessionID: sess.ID, Text: "go", IdempotencyKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	if got := h.activeWS().spend.Today(); got != 140 {
		t.Fatalf("spend after turn = %d, want 140 (100 in + 40 out)", got)
	}
}

func TestSpendCapBlocksWorkers(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.activeWS().spend = spend.New(filepath.Join(t.TempDir(), "spend.json"))
	h.activeWS().spend.Add(999)
	h.mu.Lock()
	h.cfg.dailyTokenCap = 999
	h.mu.Unlock()
	_, rpcErr := h.AgentStart("c-001")
	if rpcErr == nil || !containsStr(rpcErr.Message, "worker dispatch paused") {
		t.Fatalf("worker spawn must be capped, got: %v", rpcErr)
	}
}

func TestReaperReleasesStaleClaims(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.mu.Lock()
	h.cfg.claimTimeoutMinutes = 30
	h.mu.Unlock()
	ws := h.activeWS()

	b, _ := board.Load(ws.path)
	card, _ := b.Add("stale work", "in-progress")
	b.Claim(card.ID, "worker-dead", "")
	// fresh claim on another card: must survive
	fresh, _ := b.Add("fresh work", "in-progress")
	b.Claim(fresh.ID, "worker-alive", "")
	// staleIt LAST: in-memory board saves would clobber an earlier direct
	// file edit
	staleIt(t, ws.path, card.ID, 2*time.Hour)

	h.reapStaleClaims()

	cards := map[string]board.Card{}
	for _, c := range mustBoard(t, ws.path).Cards() {
		cards[c.ID] = c
	}
	if got := cards[card.ID]; got.Agent != "" || got.Column != "todo" {
		t.Fatalf("stale claim not reaped to todo: %+v", got)
	}
	found := false
	for _, n := range cards[card.ID].Notes {
		if containsStr(n, "auto-released") {
			found = true
		}
	}
	if !found {
		t.Fatal("reaped card missing explanatory note")
	}
	if got := cards[fresh.ID]; got.Agent != "worker-alive" {
		t.Fatalf("fresh claim must survive: %+v", got)
	}
}

func TestReaperSparesRunningWorker(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.mu.Lock()
	h.cfg.claimTimeoutMinutes = 30
	h.mu.Unlock()
	ws := h.activeWS()

	b, _ := board.Load(ws.path)
	card, _ := b.Add("running work", "in-progress")
	b.Claim(card.ID, "worker-live", "sess-live")
	staleIt(t, ws.path, card.ID, 2*time.Hour)
	// its session is open and ACTIVELY running
	h.mu.Lock()
	ws.open["sess-live"] = &serveSession{activeRunning: true}
	h.sid2ws["sess-live"] = ws.name
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(ws.open, "sess-live")
		delete(h.sid2ws, "sess-live")
		h.mu.Unlock()
	})

	h.reapStaleClaims()
	for _, c := range mustBoard(t, ws.path).Cards() {
		if c.ID == card.ID && c.Agent != "worker-live" {
			t.Fatal("actively running worker must never be reaped")
		}
	}
}

func TestReaperOffWithZeroTimeout(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.mu.Lock()
	h.cfg.claimTimeoutMinutes = 0
	h.mu.Unlock()
	ws := h.activeWS()
	b, _ := board.Load(ws.path)
	card, _ := b.Add("old claim", "in-progress")
	b.Claim(card.ID, "worker-x", "")
	staleIt(t, ws.path, card.ID, 100*time.Hour)
	h.reapStaleClaims()
	for _, c := range mustBoard(t, ws.path).Cards() {
		if c.ID == card.ID && c.Agent != "worker-x" {
			t.Fatal("reaper must be off with timeout 0")
		}
	}
}

func TestSpendInSettingsSnapshot(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.activeWS().spend = spend.New(filepath.Join(t.TempDir(), "spend.json"))
	h.activeWS().spend.Add(1234)
	h.mu.Lock()
	h.cfg.dailyTokenCap = 5000
	h.mu.Unlock()
	snap, _ := h.SettingsGet()
	if snap.Spend.Tokens != 1234 || snap.Spend.Cap != 5000 {
		t.Fatalf("spend snapshot wrong: %+v", snap.Spend)
	}
	// cost estimate when a profile price matches the active model
	h.mu.Lock()
	h.cfg.modelProfiles = map[string]modelProfile{
		"glm": {Backend: "openai", BaseURL: h.cfg.BaseURL, Model: h.cfg.Model, PricePerMTok: 0.5},
	}
	h.mu.Unlock()
	snap, _ = h.SettingsGet()
	if snap.Spend.CostUSD < 0.0006 || snap.Spend.CostUSD > 0.0007 {
		t.Fatalf("cost = %f, want ~0.000617", snap.Spend.CostUSD)
	}
}

// staleIt rewrites the card's Updated timestamp in the board file directly
// (test seam: the board package has no clock injection). Preserves the
// full card shape — a partial struct would wipe titles/agents on write.
func staleIt(t *testing.T, wsPath, cardID string, age time.Duration) {
	t.Helper()
	path := filepath.Join(wsPath, ".omni", "board.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cards []board.Card `json:"cards"`
	}
	if json.Unmarshal(b, &f) != nil {
		t.Fatal("board file unreadable")
	}
	for i := range f.Cards {
		if f.Cards[i].ID == cardID {
			f.Cards[i].Updated = time.Now().Add(-age)
		}
	}
	nb, _ := json.Marshal(f)
	if err := os.WriteFile(path, nb, 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustBoard(t *testing.T, wsPath string) *board.Board {
	t.Helper()
	b, err := board.Load(wsPath)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var _ = os.WriteFile // keep os import if unused paths evolve
