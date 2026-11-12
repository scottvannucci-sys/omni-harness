package engine

import (
	stdctx "context"
	"strings"
	"testing"

	"omni-harness/internal/provider"
	"omni-harness/internal/tools"
)

func TestDefaultAllowReadonlyHeadless(t *testing.T) {
	// with the default knob on, a read-only command runs headless without
	// an approver; a mutating command is still refused
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"git status"}`)}},
		{ToolCalls: []provider.ToolCall{call("c2", "run_command", `{"command":"echo not-readonly"}`)}},
		textStep("done"),
	}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{DefaultAllowReadonly: true}) // no approver

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	var readonlyRan, mutatingDenied bool
	for _, m := range sess.Messages {
		if m.Role != provider.RoleTool {
			continue
		}
		if m.ToolCallID == "c1" && !m.Meta.Denied {
			readonlyRan = true
		}
		if m.ToolCallID == "c2" && m.Meta.Denied && strings.Contains(m.Content, "headless") {
			mutatingDenied = true
		}
	}
	if !readonlyRan {
		t.Fatal("read-only command must run headless with DefaultAllowReadonly")
	}
	if !mutatingDenied {
		t.Fatal("mutating command must still be headless-denied")
	}
}

func TestDefaultAllowReadonlyOff(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"git status"}`)}},
		textStep("ok"),
	}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{DefaultAllowReadonly: false}) // strict

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	content, denied := firstToolContent(t, sess)
	if !denied {
		t.Fatalf("knob off: read-only command must prompt/deny as before, got %q", content)
	}
}

func TestWebFetchIsReadOnlyAndRegistered(t *testing.T) {
	reg := newToolRegistry(t)
	tool, ok := reg.Get("web_fetch")
	if !ok {
		t.Fatal("web_fetch not registered in builtins")
	}
	if tools.PermissionFor(tool) != tools.PermReadOnly {
		t.Fatal("web_fetch must be read-only (no approval gate)")
	}
}
