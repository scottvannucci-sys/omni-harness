package main

// Durable teammate tests (v1.1 multi-agent arc): named persistent agents,
// duplicate refusal, multi-turn messaging.

import (
	"strings"
	"testing"
	"time"

	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
)

func TestTeammateSpawnDuplicateRefusal(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "ack"}}},
	})
	h.mu.Lock()
	h.cfg.maxWorkers = 3
	h.mu.Unlock()
	t.Cleanup(func() { h.Interrupt(); closeHandlerSessions(t, h) })

	if _, rpcErr := h.SpawnTeammate("scribe", "You are the scribe. Acknowledge."); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if _, rpcErr := h.SpawnTeammate("scribe", "another task"); rpcErr == nil || !strings.Contains(rpcErr.Message, "already exists") {
		t.Fatalf("duplicate teammate must be refused: %v", rpcErr)
	}
	// roster shows it
	list := h.TeammateList()
	if len(list.Teammates) != 1 || list.Teammates[0].Name != "scribe" {
		t.Fatalf("roster wrong: %+v", list.Teammates)
	}
}

func TestTeammateSendWhileRunningRejectsFast(t *testing.T) {
	// the send must return "still running" FAST while the teammate's turn
	// is in flight — never block the caller (field-reported hang)
	h, _ := testServeHandler(t, []provider.FakeStep{})
	h.mu.Lock()
	h.cfg.maxWorkers = 3
	h.mu.Unlock()
	h.activeWS().engine.Provider = &neverEndingProvider{}
	t.Cleanup(func() { h.Interrupt(); closeHandlerSessions(t, h) })

	if _, rpcErr := h.SpawnTeammate("busy", "work on something long"); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	// the first turn is running (neverEndingProvider) — a send must be
	// refused immediately
	done := make(chan error, 1)
	go func() {
		_, rpcErr := h.SendTeammate("busy", "follow-up message")
		if rpcErr == nil {
			done <- nil
			return
		}
		done <- rpcErr
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "still running") {
			t.Fatalf("send during a running turn must be refused fast: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SendTeammate BLOCKED while the teammate's turn was running — the field-reported hang")
	}
}

func TestTeammateSendStartsSecondTurn(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "ack one"}}},
		{Deltas: []provider.FakeDelta{{Text: "ack two"}}},
	})
	h.mu.Lock()
	h.cfg.maxWorkers = 3
	h.mu.Unlock()
	t.Cleanup(func() { h.Interrupt(); closeHandlerSessions(t, h) })

	if _, rpcErr := h.SpawnTeammate("scribe", "You are the scribe. Acknowledge."); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	// wait for turn 1 to finish
	waitIdle := func() {
		deadline := time.After(10 * time.Second)
		for {
			list := h.TeammateList()
			if len(list.Teammates) == 1 && !list.Teammates[0].Running {
				return
			}
			select {
			case <-deadline:
				t.Fatal("teammate never went idle")
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	waitIdle()

	if ok, rpcErr := h.SendTeammate("scribe", "now write the notes file"); rpcErr != nil || !ok {
		t.Fatalf("send failed: %v %v", ok, rpcErr)
	}
	waitIdle() // turn 2 completes on the SAME session
	list := h.TeammateList()
	sid := list.Teammates[0].SessionID
	// activeWS() takes h.mu — must be called OUTSIDE the critical section
	ws := h.activeWS()
	h.mu.Lock()
	st := ws.open[sid]
	turns := 0
	if st != nil {
		for _, m := range st.sess.Messages {
			if m.Role == provider.RoleUser {
				turns++
			}
		}
	}
	h.mu.Unlock()
	if turns != 2 {
		t.Fatalf("multi-turn continuity broken: user turns = %d, want 2", turns)
	}
}

func TestAgentResultResolvesTeammateName(t *testing.T) {
	// v1.1 teammates: agent_result accepts a teammate NAME (not just a
	// session id) — resolution goes through the teammate registry
	h, _ := testServeHandler(t, []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "first turn done"}}},
		{Deltas: []provider.FakeDelta{{Text: "second turn done"}}},
	})
	h.mu.Lock()
	h.cfg.maxWorkers = 3
	h.mu.Unlock()
	t.Cleanup(func() { h.Interrupt(); closeHandlerSessions(t, h) })

	if _, rpcErr := h.SpawnTeammate("scribe", "You are the scribe. Acknowledge."); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	// wait idle, then ask by NAME
	deadline := time.After(10 * time.Second)
	for {
		list := h.TeammateList()
		if len(list.Teammates) == 1 && !list.Teammates[0].Running {
			break
		}
		select {
		case <-deadline:
			t.Fatal("teammate never went idle")
		case <-time.After(50 * time.Millisecond):
		}
	}
	res, err := h.agentResult("scribe") // by name, not session id
	if err != nil {
		t.Fatal(err)
	}
	if res.Status == "" || res.SessionID == "" {
		t.Fatalf("name resolution failed: %+v", res)
	}
	if !strings.Contains(res.FinalText, "first turn done") {
		t.Fatalf("wrong transcript read: %+v", res)
	}
	// a session-id that was never spawned is still refused
	if _, err := h.agentResult("20260101-000000-xxxx"); err == nil {
		t.Fatal("unspawned ids must stay refused")
	}
}

func TestTeammateSendUnknownNameGuidance(t *testing.T) {
	h, _ := testServeHandler(t, []provider.FakeStep{})
	_, rpcErr := h.SendTeammate("ghost", "hello")
	if rpcErr == nil || !strings.Contains(rpcErr.Message, "no teammate named") {
		t.Fatalf("unknown teammate must list known names: %v", rpcErr)
	}
}

var _ = ipc.ProtocolVersion
