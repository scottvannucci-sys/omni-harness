package engine

import (
	stdctx "context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"omni-harness/internal/provider"
	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

// approverStub answers from a script; every request is recorded.
type approverStub struct {
	answers []Decision
	seen    []ApprovalRequest
	wait    chan struct{} // when set, blocks before answering (interrupt tests)
}

func (a *approverStub) RequestApproval(ctx stdctx.Context, req ApprovalRequest) (Decision, error) {
	a.seen = append(a.seen, req)
	if a.wait != nil {
		select {
		case <-a.wait:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if len(a.answers) == 0 {
		return Deny, nil
	}
	d := a.answers[0]
	a.answers = a.answers[1:]
	return d, nil
}

func engineWithSafety(t *testing.T, steps []provider.FakeStep, ap Approver, userDeny []string) (*Engine, *session.Session) {
	t.Helper()
	reg := newToolRegistry(t)
	dl, err := tools.NewDenyList(userDeny)
	if err != nil {
		t.Fatal(err)
	}
	reg.Env().SetDenyList(dl)
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{})
	eng.Tools = reg
	if ap != nil {
		eng.SetApprover(ap)
	}
	return eng, sess
}

func firstToolContent(t *testing.T, sess *session.Session) (string, bool) {
	t.Helper()
	for _, m := range sess.Messages {
		if m.Role == provider.RoleTool {
			return m.Content, m.Meta != nil && m.Meta.Denied
		}
	}
	t.Fatal("no tool message in transcript")
	return "", false
}

func TestDenyListStopsDestructiveCommand(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"rm -rf /"}`)}},
		textStep("understood"),
	}
	// auto-approver: the deny-list must still stop it — absolute gate
	eng, sess := engineWithSafety(t, steps, autoApprover{}, nil)

	if err := eng.Run(stdctx.Background(), sess, "clean the disk"); err != nil {
		t.Fatal(err)
	}
	content, denied := firstToolContent(t, sess)
	if !denied {
		t.Fatalf("deny-list hit must be recorded as denied: %+v", sess.Messages)
	}
	if !strings.Contains(content, "refused") || !strings.Contains(content, "deny-list") {
		t.Fatalf("denial should explain itself: %q", content)
	}
}

func TestAllowListSkipsApproval(t *testing.T) {
	// an allow-listed command runs headless WITHOUT an approver; a
	// non-allowed command in the same session still default-denies
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"go test ./..."}`)}},
		{ToolCalls: []provider.ToolCall{call("c2", "run_command", `{"command":"rm -rf build"}`)}},
		textStep("done"),
	}
	reg := newToolRegistry(t)
	dl, _ := tools.NewDenyList(nil)
	al, _ := tools.NewAllowList([]string{`go (test|build|vet)`})
	reg.Env().SetDenyList(dl)
	reg.Env().SetAllowList(al)
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{})
	eng.Tools = reg // no approver: headless

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	var allowed, denied bool
	for _, m := range sess.Messages {
		if m.Role != provider.RoleTool {
			continue
		}
		if strings.Contains(m.Content, "package ok") || (m.ToolCallID == "c1" && !m.Meta.Denied) {
			allowed = true
		}
		if m.ToolCallID == "c2" && m.Meta.Denied {
			denied = true
		}
	}
	if !allowed {
		t.Fatal("allow-listed command must execute headless without an approver")
	}
	if !denied {
		t.Fatal("non-allowed command must still be headless-denied")
	}
}

func TestDenyBeatsAllow(t *testing.T) {
	// deny is absolute: even an allow-listed shape is refused when it hits
	// the deny-list (here: user deny pattern on echo, allow on echo too)
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo blocked"}`)}},
		textStep("ok"),
	}
	reg := newToolRegistry(t)
	dl, _ := tools.NewDenyList([]string{`echo`})
	al, _ := tools.NewAllowList([]string{`echo`})
	reg.Env().SetDenyList(dl)
	reg.Env().SetAllowList(al)
	eng, sess := newEngine(t, &provider.Fake{Steps: steps}, Config{})
	eng.Tools = reg
	eng.SetAutoApprove()

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	content, denied := firstToolContent(t, sess)
	if !denied {
		t.Fatalf("deny must beat allow, got %q", content)
	}
}
func TestDenyListUserPatterns(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"nuke-the-server.exe"}`)}},
		textStep("ok"),
	}
	eng, sess := engineWithSafety(t, steps, autoApprover{}, []string{`nuke-the-server`})

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	if _, denied := firstToolContent(t, sess); !denied {
		t.Fatal("user deny pattern must deny")
	}
}

func TestHeadlessDefaultDeny(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo hi"}`)}},
		textStep("ok"),
	}
	eng, sess := engineWithSafety(t, steps, nil, nil) // no approver at all

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	content, denied := firstToolContent(t, sess)
	if !denied || !strings.Contains(content, "headless") {
		t.Fatalf("headless runs must default-deny with guidance, got %q (denied=%v)", content, denied)
	}
}

func TestAutoApproveRunsCommands(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo hi"}`)}},
		textStep("ok"),
	}
	eng, sess := engineWithSafety(t, steps, autoApprover{}, nil)

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	content, denied := firstToolContent(t, sess)
	if denied || !strings.Contains(content, "hi") {
		t.Fatalf("auto-approve must execute, got %q (denied=%v)", content, denied)
	}
}

func TestApprovalDecisions(t *testing.T) {
	for _, tc := range []struct {
		dec        Decision
		wantDenied bool
		wantAsks   int // allow_session grants after the first ask
		wantGrant  bool
	}{
		{AllowOnce, false, 2, false},
		{AllowSession, false, 1, true},
		{Deny, true, 2, false},
	} {
		// two tool steps, then the final text (a text-only step ends the turn)
		steps := []provider.FakeStep{
			{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo one"}`)}},
			{ToolCalls: []provider.ToolCall{call("c2", "run_command", `{"command":"echo two"}`)}},
			textStep("done"),
		}
		ap := &approverStub{answers: []Decision{tc.dec, tc.dec}}
		eng, sess := engineWithSafety(t, steps, ap, nil)

		if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
			t.Fatal(err)
		}
		if len(ap.seen) != tc.wantAsks {
			t.Fatalf("%s: approvals asked = %d, want %d", tc.dec, len(ap.seen), tc.wantAsks)
		}
		if tc.wantGrant && !eng.hasGrant(sess.ID, "run_command") {
			t.Fatalf("%s: session grant not set", tc.dec)
		}
		// find the FIRST tool message and check its denial flag
		content, denied := firstToolContent(t, sess)
		if denied != tc.wantDenied {
			t.Fatalf("%s: first tool denied=%v, want %v (%q)", tc.dec, denied, tc.wantDenied, content)
		}
	}
}

func TestSessionGrantSkipsAsking(t *testing.T) {
	// two tool steps, then the final text
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo one"}`)}},
		{ToolCalls: []provider.ToolCall{call("c2", "run_command", `{"command":"echo two"}`)}},
		textStep("done"),
	}
	ap := &approverStub{answers: []Decision{AllowSession}}
	eng, sess := engineWithSafety(t, steps, ap, nil)

	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	if len(ap.seen) != 1 {
		t.Fatalf("approvals asked = %d, want 1 (grant covers the second)", len(ap.seen))
	}
	eng.ClearGrants()
	if len(eng.grants) != 0 {
		t.Fatal("ClearGrants must empty the grant set")
	}
}

func TestInterruptWhileAwaitingApproval(t *testing.T) {
	steps := []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "run_command", `{"command":"echo hi"}`)}},
		textStep("never reached"),
	}
	ap := &approverStub{wait: make(chan struct{})}
	eng, sess := engineWithSafety(t, steps, ap, nil)

	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx, sess, "go") }()

	deadline := time.After(2 * time.Second)
	for len(ap.seen) == 0 { // wait until the turn is suspended in approval
		select {
		case <-deadline:
			t.Fatal("approval never requested")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrInterrupted) {
			t.Fatalf("want ErrInterrupted, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after interrupt during approval")
	}
	// the transcript must show the non-execution guidance
	content, denied := firstToolContent(t, sess)
	if !denied || !strings.Contains(content, "NOT executed") {
		t.Fatalf("interrupted approval must be recorded as not-executed guidance, got %q", content)
	}
}

func TestArgSummaryAndCommandOf(t *testing.T) {
	c := call("c1", "run_command", `{"command":"echo hi"}`)
	if commandOf(c) != "echo hi" {
		t.Fatalf("commandOf = %q", commandOf(c))
	}
	if argSummary(c) != `{"command":"echo hi"}` {
		t.Fatalf("argSummary = %q", argSummary(c))
	}
	long := strings.Repeat("x", 300)
	if got := argSummary(provider.ToolCall{Args: json.RawMessage(`{"command":"` + long + `"}`)}); len(got) > 205 {
		t.Fatalf("argSummary not capped: %d", len(got))
	}
}
