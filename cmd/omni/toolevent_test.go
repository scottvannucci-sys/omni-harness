package main

// Regression (found in the field, v1.1 polish 3): the tool.event "done"
// notification omitted the tool name, so the GUI rendered "✓ undefined".

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
)

func TestToolDoneEventCarriesName(t *testing.T) {
	h, em := testServeHandler(t, []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: []byte(`{"path":"a.txt"}`)}}},
		{Deltas: []provider.FakeDelta{{Text: "done"}}},
	})
	if err := os.WriteFile(filepath.Join(h.activeWS().engine.Tools.Env().WorkDir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := mustSession(t, h)
	if err := h.activeWS().engine.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}

	// find the last tool.event frame and require phase=done WITH a name
	var done map[string]any
	for _, raw := range em.frame["tool.event"] {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if m["phase"] == "done" {
			done = m
		}
	}
	if done == nil {
		t.Fatal("no done tool.event emitted")
	}
	if done["name"] != "read_file" {
		t.Fatalf("done event name = %v, want read_file (GUI renders this — undefined means broken)", done["name"])
	}
}

var _ = ipc.ProtocolVersion
