package tools

import (
	stdctx "context"
	"encoding/json"
	"strings"
	"testing"
)

func TestSpawnAgentToolCallsHook(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	var got string
	env.SetAgentSpawner(func(task string) (string, error) {
		got = task
		return "sess-123", nil
	})
	reg := NewRegistry(env)
	if err := reg.RegisterBuiltins(); err != nil {
		t.Fatal(err)
	}
	tool, ok := reg.Get("spawn_agent")
	if !ok {
		t.Fatal("spawn_agent not registered in builtins")
	}
	out, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"task":"Research the vendored deps and write a summary file"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got != "Research the vendored deps and write a summary file" {
		t.Fatalf("hook got %q", got)
	}
	if !strings.Contains(out, "sess-123") || !strings.Contains(out, "detached") {
		t.Fatalf("result should name the session and detached semantics: %q", out)
	}
	// read-permissioned by design (spawned work is gated normally)
	if PermissionFor(tool) != PermReadOnly {
		t.Fatal("spawn_agent must be read-permissioned")
	}
}

func TestSpawnAgentShortTaskRefused(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	called := false
	env.SetAgentSpawner(func(task string) (string, error) {
		called = true
		return "x", nil
	})
	tool := spawnAgentTool{env}
	if _, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"task":"go"}`)); err == nil {
		t.Fatal("too-short task must be refused (not self-contained)")
	}
	if called {
		t.Fatal("hook must not fire for refused tasks")
	}
}

func TestSpawnAgentWithoutHookIsGuidance(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096) // no spawner installed (CLI mode)
	tool := spawnAgentTool{env}
	_, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"task":"research something thoroughly please"}`))
	if err == nil || !strings.Contains(err.Error(), "no agent spawner") {
		t.Fatalf("missing hook must surface guidance: %v", err)
	}
}

func TestSpawnAgentCapErrorSurfaces(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	env.SetAgentSpawner(func(task string) (string, error) {
		return "", &capErr{"worker cap reached (3)"}
	})
	tool := spawnAgentTool{env}
	_, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"task":"do a thing thoroughly and completely"}`))
	if err == nil || !strings.Contains(err.Error(), "worker cap reached") {
		t.Fatalf("cap errors must surface as guidance: %v", err)
	}
}

type capErr struct{ msg string }

func (e *capErr) Error() string { return e.msg }
