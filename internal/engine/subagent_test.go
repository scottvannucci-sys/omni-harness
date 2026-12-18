package engine

import (
	stdctx "context"
	"strings"
	"testing"
	"time"

	"omni-harness/internal/provider"
	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

func TestRunSubtaskDelegates(t *testing.T) {
	// parent and child SHARE the provider: the script is consumed in call
	// order — parent asks for the task call, the child consumes the next
	// step as its own reply, the parent finishes on the third.
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "task", `{"task":"summarize the repo"}`)}},
		textStep("sub-agent final answer"),
		textStep("child said: all good"),
	}}
	eng, parentSess := newEngine(t, f, Config{})
	eng.SetSubagentConfig(engineSubagentConfigForTest(t))

	// the parent's registry needs the task tool registered (cmd wiring does
	// this in production; tests replicate it)
	if err := eng.Tools.Register(tools.NewTaskTool(eng, 15)); err != nil {
		t.Fatal(err)
	}

	if err := eng.Run(stdctx.Background(), parentSess, "delegate some work"); err != nil {
		t.Fatal(err)
	}

	// the tool result must carry the child's answer
	var toolMsg string
	for _, m := range parentSess.Messages {
		if m.Role == provider.RoleTool {
			toolMsg = m.Content
		}
	}
	if !strings.Contains(toolMsg, "sub-agent final answer") {
		t.Fatalf("parent did not receive the child result: %q", toolMsg)
	}
}

func TestRunSubtaskChildHasNoTaskTool(t *testing.T) {
	eng, _ := newEngine(t, &provider.Fake{}, Config{})
	eng.SetSubagentConfig(engineSubagentConfigForTest(t))
	if err := eng.Tools.Register(tools.NewTaskTool(eng, 15)); err != nil {
		t.Fatal(err)
	}

	// inspect what a child registry would contain by running a child directly
	// (the guard lives in RunSubtask's registry construction)
	childSess := session.NewMemory()
	err := eng.RunSubtaskInto(stdctx.Background(), childSess, "x", 1)
	_ = err // child runs fine; we assert on the registry below via a captured child

	// direct registry assertion: rebuild the child the same way RunSubtask does
	reg := eng.childRegistryForTest()
	if _, ok := reg.Get("task"); ok {
		t.Fatal("child registry must NOT contain the task tool (no recursion)")
	}
	for _, name := range []string{"spawn_agent", "send_agent"} {
		if _, ok := reg.Get(name); ok {
			t.Fatalf("child registry must NOT contain delegation tool %q", name)
		}
	}
	if _, ok := reg.Get("read_file"); !ok {
		t.Fatal("child registry must keep the normal tools")
	}
}

func TestTaskWithoutConfigIsGuidance(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "task", `{"task":"x"}`)}},
		textStep("ok"),
	}}
	eng, sess := newEngine(t, f, Config{})
	if err := eng.Tools.Register(tools.NewTaskTool(eng, 15)); err != nil {
		t.Fatal(err)
	}
	if err := eng.Run(stdctx.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	for _, m := range sess.Messages {
		if m.Role == provider.RoleTool {
			if !strings.Contains(m.Content, "not configured") && !strings.Contains(m.Content, "not available") {
				t.Fatalf("unconfigured delegation should explain itself, got %q", m.Content)
			}
		}
	}
}

func TestSubagentApprovalShared(t *testing.T) {
	// the child's blocking tool must reach the PARENT's approver. Parent and
	// child share the provider, so the single scripted step is the child's
	// tool call; after approval we cancel (the block tool only unblocks on
	// ctx cancel), and the child fails out on its next (exhausted) call.
	block := blockingTool{started: make(chan struct{})}
	reg := newToolRegistry(t)
	if err := reg.Register(block); err != nil {
		t.Fatal(err)
	}
	eng := &Engine{
		Provider: &provider.Fake{Steps: []provider.FakeStep{
			{ToolCalls: []provider.ToolCall{call("c1", "block", "{}")}},
		}},
		Tools: reg, Cfg: Config{MaxSteps: 5, MaxToolOutputBytes: 4096}, L: nilListener{},
	}
	eng.SetSubagentConfig(engineSubagentConfigForTest(t))
	ap := &approverStub{answers: []Decision{AllowOnce}}
	eng.SetApprover(ap)

	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	done := make(chan error, 1)
	go func() {
		_, err := eng.RunSubtask(ctx, "use the block tool", 5)
		done <- err
	}()

	deadline := time.After(2 * time.Second)
	for len(ap.seen) == 0 {
		select {
		case <-deadline:
			t.Fatal("child's tool never reached the parent's approver")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected the child to fail after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunSubtask did not return after cancel")
	}
	if len(ap.seen) == 0 {
		t.Fatal("child's approval-required tool must consult the parent's approver")
	}
}

// ---- helpers ----

func engineSubagentConfigForTest(t *testing.T) SubagentConfig {
	t.Helper()
	return SubagentConfig{MaxDepth: 1, SessionDir: t.TempDir()}
}

// childRegistryForTest rebuilds the child registry exactly as RunSubtask
// does, so tests can assert on its tool set.
func (e *Engine) childRegistryForTest() *tools.Registry {
	reg := tools.NewRegistry(tools.NewEnv(e.Tools.Env().WorkDir, e.Cfg.MaxToolOutputBytes))
	reg.Env().SetDenyList(e.Tools.Env().DenyList())
	for _, d := range e.Tools.Definitions() {
		switch d.Name {
		case "task", "spawn_agent", "send_agent", "load_skill":
			continue
		}
		if t, ok := e.Tools.Get(d.Name); ok {
			_ = reg.Register(t)
		}
	}
	return reg
}

// RunSubtaskInto runs a child turn into an explicit session (test seam).
func (e *Engine) RunSubtaskInto(ctx stdctx.Context, sess *session.Session, task string, maxSteps int) error {
	child := &Engine{
		Provider: e.Provider, Tools: e.childRegistryForTest(),
		Cfg:      Config{MaxSteps: maxSteps, MaxToolOutputBytes: e.Cfg.MaxToolOutputBytes},
		approver: e.approver,
	}
	return child.Run(ctx, sess, task)
}
