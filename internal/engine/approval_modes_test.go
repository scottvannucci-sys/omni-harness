package engine

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omni-harness/internal/provider"
	"omni-harness/internal/tools"
)

// hintedStub stands in for an MCP tool with optional readOnlyHint annotation.
type hintedStub struct {
	name     string
	readOnly bool
}

func (s hintedStub) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        s.name,
		Description: "test stub",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`),
	}
}

func (s hintedStub) PermLevel() tools.Permission { return tools.PermApprovalRequired }
func (s hintedStub) ReadOnlyHinted() bool        { return s.readOnly }
func (s hintedStub) Exec(stdctx.Context, json.RawMessage) (string, error) {
	return "stub:" + s.name, nil
}

func TestRelaxedModePreApprovesTrustedWorkflowsHeadless(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"go test ./..."}`)}},
		{ToolCalls: []provider.ToolCall{call("c2", "run_command", `{"command":"git status --short | head -20"}`)}},
		{ToolCalls: []provider.ToolCall{call("c3", "run_command", `{"command":"echo still gated"}`)}},
		textStep("done"),
	}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{
		ApprovalMode:         ApprovalModeRelaxed,
		DefaultAllowReadonly: true,
	}) // no approver: headless default-deny still applies to untrusted calls

	if err := eng.Run(stdctx.Background(), sess, "verify"); err != nil {
		t.Fatal(err)
	}
	got := map[string]provider.Message{}
	for _, m := range sess.Messages {
		if m.Role == provider.RoleTool {
			got[m.ToolCallID] = m
		}
	}
	for _, id := range []string{"c1", "c2"} {
		m, ok := got[id]
		if !ok || (m.Meta != nil && m.Meta.Denied) {
			t.Fatalf("%s should run without approval, got %+v", id, m)
		}
	}
	m, ok := got["c3"]
	if !ok || m.Meta == nil || !m.Meta.Denied || !strings.Contains(m.Content, "headless") {
		t.Fatalf("untrusted command must still headless-deny, got %+v", m)
	}
}

func TestRelaxedModeStillAsksForUnknownCommand(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo needs-human"}`)}},
		textStep("done"),
	}
	ap := &approverStub{answers: []Decision{AllowOnce}}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{
		ApprovalMode:         ApprovalModeRelaxed,
		DefaultAllowReadonly: true,
	})
	eng.SetApprover(ap)

	if err := eng.Run(stdctx.Background(), sess, "speak"); err != nil {
		t.Fatal(err)
	}
	if len(ap.seen) != 1 {
		t.Fatalf("relaxed mode asked %d times, want 1 for an unknown command", len(ap.seen))
	}
	content, denied := firstToolContent(t, sess)
	if denied || !strings.Contains(content, "needs-human") {
		t.Fatalf("approved command should execute, got %q denied=%v", content, denied)
	}
}

func TestStrictModeStillAsksForCuratedDevWorkflow(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"go test ./..."}`)}},
		textStep("done"),
	}
	ap := &approverStub{answers: []Decision{AllowOnce}}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{
		ApprovalMode:         ApprovalModeStrict,
		DefaultAllowReadonly: true,
	})
	eng.SetApprover(ap)

	if err := eng.Run(stdctx.Background(), sess, "test"); err != nil {
		t.Fatal(err)
	}
	if len(ap.seen) != 1 || ap.seen[0].Tool != "run_command" {
		t.Fatalf("strict mode must ask for dev workflows, asks=%d seen=%+v", len(ap.seen), ap.seen)
	}
}

func TestAutoModeNeverAsksButDenyListStaysAbsolute(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo auto-ok"}`)}},
		{ToolCalls: []provider.ToolCall{call("c2", "run_command", `{"command":"rm -rf /"}`)}},
		{ToolCalls: []provider.ToolCall{call("c3", "write_file", `{"path":"auto.txt","content":"written without review"}`)}},
		textStep("done"),
	}
	ap := &approverStub{} // any call would return Deny and be recorded
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{
		ApprovalMode: ApprovalModeAuto,
		ReviewEdits:  true,
	})
	dl, err := tools.NewDenyList(nil)
	if err != nil {
		t.Fatal(err)
	}
	eng.Tools.Env().SetDenyList(dl)
	eng.SetApprover(ap)

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	if len(ap.seen) != 0 {
		t.Fatalf("auto mode must never ask, got %d request(s): %+v", len(ap.seen), ap.seen)
	}
	got := map[string]provider.Message{}
	for _, m := range sess.Messages {
		if m.Role == provider.RoleTool {
			got[m.ToolCallID] = m
		}
	}
	if m := got["c1"]; m.Meta != nil && m.Meta.Denied || !strings.Contains(m.Content, "auto-ok") {
		t.Fatalf("auto mode should execute ordinary commands, got %+v", m)
	}
	if m := got["c2"]; m.Meta == nil || !m.Meta.Denied || !strings.Contains(m.Content, "deny-list") {
		t.Fatalf("deny-list must still stop auto mode, got %+v", m)
	}
	if m := got["c3"]; m.Meta != nil && m.Meta.Denied {
		t.Fatalf("auto mode should bypass review prompts, got %+v", m)
	}
	if _, err := os.Stat(filepath.Join(eng.Tools.Env().WorkDir, "auto.txt")); err != nil {
		t.Fatalf("auto-approved write did not land: %v", err)
	}
}

func TestRelaxedModeTrustsOnlyExplicitReadOnlyMCPHints(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		readOnly   bool
		approver   *approverStub
		wantDenied bool
		wantAsks   int
	}{
		{name: "relaxed read-only skips prompt", mode: ApprovalModeRelaxed, readOnly: true},
		{name: "relaxed false or missing hint stays headless-denied", mode: ApprovalModeRelaxed, readOnly: false, wantDenied: true},
		{name: "relaxed false or missing hint asks interactively", mode: ApprovalModeRelaxed, readOnly: false, approver: &approverStub{answers: []Decision{AllowOnce}}, wantAsks: 1},
		{name: "strict ignores true hint and asks", mode: ApprovalModeStrict, readOnly: true, approver: &approverStub{answers: []Decision{AllowOnce}}, wantAsks: 1},
		{name: "strict ignores true hint and headless-denies", mode: ApprovalModeStrict, readOnly: true, wantDenied: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := []provider.FakeStep{
				{ToolCalls: []provider.ToolCall{call("c1", "mcp.read", `{"path":"notes.txt"}`)}},
				textStep("done"),
			}
			eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{ApprovalMode: tc.mode})
			if err := eng.Tools.Register(hintedStub{name: "mcp.read", readOnly: tc.readOnly}); err != nil {
				t.Fatal(err)
			}
			if tc.approver != nil {
				eng.SetApprover(tc.approver)
			}
			if err := eng.Run(stdctx.Background(), sess, "read"); err != nil {
				t.Fatal(err)
			}
			content, denied := firstToolContent(t, sess)
			if denied != tc.wantDenied {
				t.Fatalf("denied=%v want %v (content %q)", denied, tc.wantDenied, content)
			}
			if tc.approver != nil && len(tc.approver.seen) != tc.wantAsks {
				t.Fatalf("asks=%d want %d", len(tc.approver.seen), tc.wantAsks)
			}
			if !denied && (!strings.Contains(content, "stub:mcp.read")) {
				t.Fatalf("allowed tool should execute, got %q", content)
			}
		})
	}
}

func TestShellListsDoNotApplyToNonShellToolCommandArgs(t *testing.T) {
	// A non-shell tool (e.g. MCP) may have a "command" argument of its own.
	// It must not borrow run_command's read-only pre-approval or deny-list.
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "mcp.other", `{"command":"git status"}`)}},
		textStep("done"),
	}
	ap := &approverStub{answers: []Decision{AllowOnce}}
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{
		ApprovalMode:         ApprovalModeRelaxed,
		DefaultAllowReadonly: true,
	})
	if err := eng.Tools.Register(hintedStub{name: "mcp.other", readOnly: false}); err != nil {
		t.Fatal(err)
	}
	eng.SetApprover(ap)

	if err := eng.Run(stdctx.Background(), sess, "call mcp"); err != nil {
		t.Fatal(err)
	}
	if len(ap.seen) != 1 {
		t.Fatalf("non-shell tool must be gated by its own permission, asks=%d", len(ap.seen))
	}
	content, denied := firstToolContent(t, sess)
	if denied || !strings.Contains(content, "stub:mcp.other") {
		t.Fatalf("approved MCP-like call should run, got %q denied=%v", content, denied)
	}
}

func TestApprovalModeAliases(t *testing.T) {
	for input, want := range map[string]string{
		"":          ApprovalModeStrict,
		"strict":    ApprovalModeStrict,
		" RELAXED ": ApprovalModeRelaxed,
		"Auto":      ApprovalModeAuto,
		"yolo-typo": ApprovalModeStrict, // fail closed until config validation
	} {
		if got := NormalizeApprovalMode(input); got != want {
			t.Errorf("NormalizeApprovalMode(%q)=%q want %q", input, got, want)
		}
	}
	if ValidApprovalMode("yolo-typo") || !ValidApprovalMode("Relaxed") {
		t.Fatal("ValidApprovalMode mismatch")
	}
}
