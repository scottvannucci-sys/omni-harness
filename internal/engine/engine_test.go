package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omni-harness/internal/provider"
	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

type nilListener struct{}

func (nilListener) Delta(string)                                {}
func (nilListener) Reasoning(string)                            {}
func (nilListener) ToolStart(provider.ToolCall)                 {}
func (nilListener) ToolResult(provider.ToolCall, string, int64) {}
func (nilListener) Compacted(evicted, kept int)                 {}
func (nilListener) ApprovalRequested(tool, args string)         {}
func (nilListener) Usage(info UsageInfo)                        {}
func (nilListener) Preview(path, diff string)                   {}
func (nilListener) JobOutput(jobID, chunk string)               {}
func (nilListener) PreCompacted(n int)                          {}

func newToolRegistry(t *testing.T) *tools.Registry {
	t.Helper()
	reg := tools.NewRegistry(tools.NewEnv(t.TempDir(), 4096))
	if err := reg.RegisterBuiltins(); err != nil {
		t.Fatal(err)
	}
	return reg
}

func newSession(t *testing.T) *session.Session {
	t.Helper()
	sess, err := session.Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess
}

func newEngine(t *testing.T, p provider.Provider, cfg Config) (*Engine, *session.Session) {
	t.Helper()
	reg := newToolRegistry(t)
	sess := newSession(t)
	if cfg.MaxSteps == 0 {
		cfg.MaxSteps = 25
	}
	if cfg.MaxToolOutputBytes == 0 {
		cfg.MaxToolOutputBytes = 4096
	}
	return &Engine{Provider: p, Tools: reg, Cfg: cfg, L: nilListener{}}, sess
}

func call(id, name, args string) provider.ToolCall {
	return provider.ToolCall{ID: id, Name: name, Args: json.RawMessage(args)}
}

func textStep(text string) provider.FakeStep {
	return provider.FakeStep{Deltas: []provider.FakeDelta{{Text: text}}}
}

func TestTextOnlyTurn(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{{
		Deltas: []provider.FakeDelta{{Text: "Hello"}, {Text: ", world!"}},
		Usage:  &provider.Usage{InputTokens: 3, OutputTokens: 2},
	}}}
	eng, sess := newEngine(t, f, Config{})

	if err := eng.Run(context.Background(), sess, "hi"); err != nil {
		t.Fatal(err)
	}
	if len(sess.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(sess.Messages))
	}
	last := sess.Messages[1]
	if last.Role != provider.RoleAssistant || last.Content != "Hello, world!" {
		t.Fatalf("final message = %+v", last)
	}
	if sess.TotalIn != 3 || sess.TotalOut != 2 {
		t.Fatalf("token totals = %d/%d, want 3/2", sess.TotalIn, sess.TotalOut)
	}
}

func TestToolLoopThenAnswer(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "read_file", `{"path":"notes.txt"}`)}},
		textStep("File read: two lines."),
	}}
	eng, sess := newEngine(t, f, Config{})

	os.WriteFile(filepath.Join(eng.Tools.Env().WorkDir, "notes.txt"), []byte("alpha\nbeta\n"), 0o644)

	if err := eng.Run(context.Background(), sess, "read notes.txt and summarize"); err != nil {
		t.Fatal(err)
	}
	if len(sess.Messages) != 4 {
		t.Fatalf("messages = %d, want 4 (user, assistant+call, tool, assistant)", len(sess.Messages))
	}
	toolMsg := sess.Messages[2]
	if toolMsg.Role != provider.RoleTool || toolMsg.ToolCallID != "c1" || toolMsg.ToolName != "read_file" {
		t.Fatalf("tool message = %+v", toolMsg)
	}
	if !strings.Contains(toolMsg.Content, "1→alpha") {
		t.Fatalf("tool result missing numbered content: %q", toolMsg.Content)
	}
	if sess.Messages[3].Content != "File read: two lines." {
		t.Fatalf("final answer = %q", sess.Messages[3].Content)
	}
}

func TestUnknownToolIsGuidance(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "delete_everything", "{}")}},
		textStep("understood, using available tools"),
	}}
	eng, sess := newEngine(t, f, Config{})

	if err := eng.Run(context.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	out := sess.Messages[2].Content
	if !strings.Contains(out, "unknown tool") || !strings.Contains(out, "Available tools") {
		t.Fatalf("unknown-tool result should teach alternatives, got %q", out)
	}
}

func TestMalformedArgsAreGuidance(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "read_file", `{"path": 12}`)}},
		textStep("recovered"),
	}}
	eng, sess := newEngine(t, f, Config{})

	if err := eng.Run(context.Background(), sess, "go"); err != nil {
		t.Fatal(err)
	}
	if out := sess.Messages[2].Content; !strings.Contains(out, "valid JSON") {
		t.Fatalf("malformed args should return guidance, got %q", out)
	}
}

func TestMaxStepsIsResumable(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "read_file", `{"path":"a.txt"}`)}},
		{ToolCalls: []provider.ToolCall{call("c2", "read_file", `{"path":"b.txt"}`)}},
	}}
	eng, sess := newEngine(t, f, Config{MaxSteps: 2})

	err := eng.Run(context.Background(), sess, "loop forever")
	if !errors.Is(err, ErrMaxSteps) {
		t.Fatalf("want ErrMaxSteps, got %v", err)
	}
	// user + 2 assistant + 2 tool: everything the model saw is on disk.
	if len(sess.Messages) != 5 {
		t.Fatalf("messages = %d, want 5", len(sess.Messages))
	}
}

func TestCutStreamPreservesPartial(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{{
		Deltas: []provider.FakeDelta{{Text: "partial an"}},
		Err:    provider.ErrCutStream,
	}}}
	eng, sess := newEngine(t, f, Config{})

	err := eng.Run(context.Background(), sess, "hi")
	if !errors.Is(err, ErrCutStream) {
		t.Fatalf("want ErrCutStream, got %v", err)
	}
	var partial string
	for _, m := range sess.Messages {
		if m.Role == provider.RoleAssistant {
			partial = m.Content
		}
	}
	if partial != "partial an" {
		t.Fatalf("partial text not preserved, got %q", partial)
	}
}
