package tools

import (
	stdctx "context"
	"encoding/json"
	"strings"
	"testing"
)

func TestAgentResultToolCallsHook(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	var gotID string
	env.SetAgentResulter(func(sessionID string) (string, error) {
		gotID = sessionID
		return "status: done · tool calls: 3 · tokens: 500/100\nfinal answer:\nThe answer is 42.", nil
	})
	reg := NewRegistry(env)
	if err := reg.RegisterBuiltins(); err != nil {
		t.Fatal(err)
	}
	tool, ok := reg.Get("agent_result")
	if !ok {
		t.Fatal("agent_result not registered in builtins")
	}
	if PermissionFor(tool) != PermReadOnly {
		t.Fatal("agent_result must be read-permissioned")
	}
	out, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"sessionId":"sess-9"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gotID != "sess-9" {
		t.Fatalf("hook got %q", gotID)
	}
	if !strings.Contains(out, "The answer is 42") || !strings.Contains(out, "status: done") {
		t.Fatalf("result not passed through: %q", out)
	}
}

func TestAgentResultRequiresSessionID(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	env.SetAgentResulter(func(string) (string, error) { return "", nil })
	tool := agentResultTool{env}
	if _, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"sessionId":""}`)); err == nil {
		t.Fatal("empty sessionId must be refused")
	}
}

func TestAgentResultWithoutHookIsGuidance(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096) // no hook (CLI mode)
	tool := agentResultTool{env}
	_, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"sessionId":"sess-1"}`))
	if err == nil || !strings.Contains(err.Error(), "no agent result reader") {
		t.Fatalf("missing hook must surface guidance: %v", err)
	}
}
