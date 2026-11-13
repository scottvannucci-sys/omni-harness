package main

// Auto-pickup dispatcher tests (v1.1): workers claim new todo cards
// automatically when agents.auto_pickup is on, bounded by max_workers.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"omni-harness/internal/provider"
)

// waitClaimed polls the board until the card has a claimant (or fails).
func waitClaimed(t *testing.T, h *serveHandler, cardID string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		snap, rpcErr := h.BoardGet()
		if rpcErr == nil {
			for _, c := range snap.Cards {
				if c.ID == cardID && c.Agent != "" {
					return
				}
			}
		}
		select {
		case <-deadline:
			t.Fatalf("card %s was never claimed by the dispatcher", cardID)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// waitUnclaimed polls until the card is provably NOT claimed (cap tests).
func waitUnclaimed(t *testing.T, h *serveHandler, cardID string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		snap, rpcErr := h.BoardGet()
		if rpcErr == nil {
			unclaimed := true
			for _, c := range snap.Cards {
				if c.ID == cardID && c.Agent != "" {
					unclaimed = false
				}
			}
			if unclaimed {
				return // provably still unclaimed after the poll window
			}
		}
		select {
		case <-deadline:
			return // never claimed within the window: pass
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// quiesceAutoPickup stops the dispatcher before releasing handles: a freed
// worker triggers maybeDispatch, which would otherwise spawn a new session
// after closeHandlerSessions ran (Windows TempDir cleanup then fails on the
// open file — this raced in TestAutoPickupRespectsCap).
func quiesceAutoPickup(h *serveHandler) {
	h.mu.Lock()
	h.cfg.autoPickup = false
	h.dispatching = false
	h.mu.Unlock()
}

func TestAutoPickupClaimsNewTodoCards(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.mu.Lock()
	h.cfg.autoPickup = true
	h.cfg.maxWorkers = 2 // cfg literals don't run loadConfig defaults
	h.mu.Unlock()

	res, rpcErr := h.BoardAdd("auto-pickup me", "todo")
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	var id string
	for _, c := range res.Cards {
		if c.Title == "auto-pickup me" {
			id = c.ID
		}
	}
	waitClaimed(t, h, id)
	// the worker session must exist and be tracked (read ws directly —
	// activeWS() re-locks h.mu and deadlocks inside this critical section)
	h.mu.Lock()
	n := len(h.ws["default"].open)
	h.mu.Unlock()
	if n == 0 {
		t.Fatal("dispatcher claimed the card but no worker session exists")
	}
	t.Cleanup(func() {
		quiesceAutoPickup(h)
		h.Interrupt()
		time.Sleep(300 * time.Millisecond) // let in-flight spawns finish registering
		closeHandlerSessions(t, h)
	})
}

func TestAutoPickupRespectsCap(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.mu.Lock()
	h.cfg.autoPickup = true
	h.cfg.maxWorkers = 1
	h.mu.Unlock()
	t.Cleanup(func() {
		quiesceAutoPickup(h)
		h.Interrupt()
		time.Sleep(300 * time.Millisecond) // in-flight spawns finish registering
		closeHandlerSessions(t, h)
	})

	// a provider whose turns never finish keeps the slot occupied
	h.activeWS().engine.Provider = &neverEndingProvider{}

	r1, _ := h.BoardAdd("cap card one", "todo")
	var id1 string
	for _, c := range r1.Cards {
		if c.Title == "cap card one" {
			id1 = c.ID
		}
	}
	waitClaimed(t, h, id1) // slot taken by a never-ending worker

	r2, _ := h.BoardAdd("cap card two", "todo")
	var id2 string
	for _, c := range r2.Cards {
		if c.Title == "cap card two" {
			id2 = c.ID
		}
	}
	waitUnclaimed(t, h, id2) // cap respected: no second worker
}

func TestAutoPickupOffByDefault(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	// h.cfg.autoPickup is false (zero value) — a new card must stay unclaimed
	res, rpcErr := h.BoardAdd("no auto here", "todo")
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	var id string
	for _, c := range res.Cards {
		if c.Title == "no auto here" {
			id = c.ID
		}
	}
	waitUnclaimed(t, h, id)
}

func TestAutoPickupConfigFileParsing(t *testing.T) {
	// regression (found live): the config field was parsed into fileConfig
	// but never copied into cfg — agents.auto_pickup silently did nothing
	path := filepath.Join(t.TempDir(), "config.json")
	orig := configFilePathFn
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = orig })

	os.WriteFile(path, []byte(`{
		"provider": {"backend": "openai", "base_url": "http://x/v1", "model": "m"},
		"agents": {"max_workers": 5, "auto_pickup": true}
	}`), 0o644)
	c := loadConfig()
	if !c.autoPickup {
		t.Fatal("agents.auto_pickup: true in the config file must enable auto-pickup")
	}
	if c.maxWorkers != 5 {
		t.Fatalf("maxWorkers = %d, want 5", c.maxWorkers)
	}
}
