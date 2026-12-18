package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
	"omni-harness/internal/spend"
)

func TestReviewAPIKeyRefPersistsAndProfileSwitchReplacesIt(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	origPath := configFilePathFn
	configFilePathFn = func() (string, error) { return cfgPath, nil }
	t.Cleanup(func() { configFilePathFn = origPath })
	setEnv(t, nil)
	if err := os.WriteFile(cfgPath, []byte(`{"provider":{"base_url":"http://old.invalid/v1","model":"old","api_key":"old-key","api_key_ref":"omni:old-ref"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.mu.Lock()
	h.cfg = loadConfig()
	h.mu.Unlock()
	persisted := fileConfigFromCfg(h.cfg)
	b, err := json.Marshal(persisted.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"api_key_ref":"omni:old-ref"`) {
		t.Fatalf("provider api_key_ref was lost in serialization: %s", b)
	}
	// A selected profile must replace BOTH the literal key and the old ref.
	if _, rpcErr := h.applyProvider("openai", "http://new.invalid/v1", "new-model", "profile-key", "omni:new-ref"); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	h.mu.Lock()
	got := h.cfg
	h.mu.Unlock()
	if got.APIKeyRef != "omni:new-ref" || got.APIKey != "profile-key" || got.BaseURL != "http://new.invalid/v1" {
		t.Fatalf("profile switch kept stale credential fields: ref=%q key=%q url=%q", got.APIKeyRef, got.APIKey, got.BaseURL)
	}
	saved, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `"api_key_ref": "omni:new-ref"`) || strings.Contains(string(saved), "omni:old-ref") {
		t.Fatalf("saved config did not persist the new ref cleanly: %s", saved)
	}
}

func TestReviewURLOnlyHTTPMCPConfigLoadsAndValidates(t *testing.T) {
	overrideConfigFile(t, `{
	  "provider": {"base_url": "http://127.0.0.1:9/v1", "model": "m"},
	  "mcp": {"remote": {"url": "https://example.invalid/mcp", "headers": {"Authorization": "Bearer x"}}}
	}`)
	setEnv(t, nil)
	c := loadConfig()
	sc, ok := c.mcpServers["remote"]
	if !ok || sc.URL != "https://example.invalid/mcp" || sc.Headers["Authorization"] != "Bearer x" {
		t.Fatalf("URL-only MCP server was not loaded: %+v", c.mcpServers)
	}
	if err := validateConfig(&c); err != nil {
		t.Fatalf("valid URL-only MCP config rejected: %v", err)
	}
	c.mcpServers["bad"] = mcpServerConfig{URL: "ftp://nope"}
	if err := validateConfig(&c); err == nil {
		t.Fatal("non-http MCP URL must fail validation")
	}
}

func TestReviewExplicitZeroAgentKnobsSurviveReload(t *testing.T) {
	overrideConfigFile(t, `{"provider":{"base_url":"http://127.0.0.1:9/v1","model":"m"}}`)
	setEnv(t, nil)
	origPath := configFilePathFn
	path := filepath.Join(t.TempDir(), "config.json")
	configFilePathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { configFilePathFn = origPath })
	c := loadConfig()
	c.maxWorkers, c.claimTimeoutMinutes, c.workerMaxSteps, c.workerMaxTurnTokens = 0, 0, 0, 0
	if err := saveConfigFileTo(path, c); err != nil {
		t.Fatal(err)
	}
	loaded := loadConfig()
	if loaded.maxWorkers != 0 || loaded.claimTimeoutMinutes != 0 || loaded.workerMaxSteps != 0 || loaded.workerMaxTurnTokens != 0 {
		t.Fatalf("explicit zeros reverted to defaults after reload: workers=%d reaper=%d steps=%d tokens=%d",
			loaded.maxWorkers, loaded.claimTimeoutMinutes, loaded.workerMaxSteps, loaded.workerMaxTurnTokens)
	}
}

func TestReviewTeammateFollowUpChargesOnlyNewTokens(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "ack one"}}, Usage: &provider.Usage{InputTokens: 100, OutputTokens: 40}},
		{Deltas: []provider.FakeDelta{{Text: "ack two"}}, Usage: &provider.Usage{InputTokens: 150, OutputTokens: 60}},
	})
	ws := h.activeWS()
	ws.spend = spend.New(filepath.Join(t.TempDir(), "spend.json"))
	h.mu.Lock()
	h.cfg.maxWorkers = 3
	h.mu.Unlock()
	t.Cleanup(func() { h.Interrupt(); closeHandlerSessions(t, h) })

	if _, rpcErr := h.SpawnTeammate("scribe", "acknowledge"); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	waitMateIdle(t, h)
	if got := ws.spend.Today(); got != 140 {
		t.Fatalf("first turn spend = %d, want 140", got)
	}
	if ok, rpcErr := h.SendTeammate("scribe", "follow up"); rpcErr != nil || !ok {
		t.Fatalf("send: %v %v", ok, rpcErr)
	}
	waitMateIdle(t, h)
	if got := ws.spend.Today(); got != 350 {
		t.Fatalf("spend after follow-up = %d, want 350 (140 first turn + 210 delta); cumulative history was double-charged if higher", got)
	}
}

func waitMateIdle(t *testing.T, h *serveHandler) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		list := h.TeammateList()
		if len(list.Teammates) == 1 && !list.Teammates[0].Running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("teammate never went idle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReviewResumeDuringTurnKeepsLiveSessionObject(t *testing.T) {
	h := newTestServeHandlerWithDir(t)
	t.Cleanup(func() {
		h.Interrupt()
		closeHandlerSessions(t, h)
	})
	h.activeWS().engine.Provider = &neverEndingProvider{}
	sess := openTestSession(t, h)
	original := sess
	done := make(chan struct{})
	ws := h.activeWS()
	go func() {
		_ = h.SubmitTurn(ipc.TurnSubmitParams{SessionID: sess.ID, Text: "go", IdempotencyKey: "k1"})
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		running := ws.open[sess.ID].activeRunning
		h.mu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("turn never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, rpcErr := h.SessionResume(sess.ID, nil); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	h.mu.Lock()
	live := h.ws["default"].open[sess.ID].sess
	h.mu.Unlock()
	if live != original {
		t.Fatal("SessionResume replaced the live *session.Session while the turn was still writing to it")
	}
	h.Interrupt()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("interrupted turn did not finish")
	}
}
