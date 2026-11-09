package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"omni-harness/internal/provider"
)

// blockingTool simulates a long-running tool; Exec returns only when the
// context is canceled — the interrupt path's essential ingredient.
type blockingTool struct{ started chan struct{} }

func (b blockingTool) Def() provider.ToolDef {
	return provider.ToolDef{Name: "block", Description: "blocks until canceled",
		Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}
}

func (b blockingTool) Exec(ctx context.Context, _ json.RawMessage) (string, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-ctx.Done()
	return "", fmt.Errorf("aborted: %v", ctx.Err())
}

// captureProvider records the message lists it is asked to complete.
type captureProvider struct {
	inner    provider.Provider
	lastMsgs []provider.Message
	calls    atomic.Int64
}

func (c *captureProvider) Stream(ctx context.Context, msgs []provider.Message, tools []provider.ToolDef) (<-chan provider.Event, error) {
	c.calls.Add(1)
	c.lastMsgs = append([]provider.Message(nil), msgs...)
	return c.inner.Stream(ctx, msgs, tools)
}

func (c *captureProvider) Name() string { return "capture" }

func TestInterruptAtToolBoundary(t *testing.T) {
	block := blockingTool{started: make(chan struct{})}
	reg := newToolRegistry(t)
	if err := reg.Register(block); err != nil {
		t.Fatal(err)
	}
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{call("c1", "block", "{}")}},
	}}
	eng := &Engine{Provider: f, Tools: reg, Cfg: Config{MaxSteps: 5, MaxToolOutputBytes: 4096}, L: nilListener{}}
	eng.SetAutoApprove() // the interrupt test cares about cancellation, not approval policy
	sess := newSession(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx, sess, "start the blocking tool") }()

	select {
	case <-block.started:
	case <-time.After(5 * time.Second):
		t.Fatal("tool never started")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, ErrInterrupted) {
			t.Fatalf("want ErrInterrupted, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// transcript keeps everything the model saw, in order
	if len(sess.Messages) != 3 {
		t.Fatalf("messages = %d, want 3 (user, assistant+call, tool result)", len(sess.Messages))
	}
	if sess.Messages[2].Role != provider.RoleTool {
		t.Fatalf("third message = %+v", sess.Messages[2])
	}
	// the cancel lands during tool execution: the tool result must carry the
	// abort as guidance, and the tool message must still be on disk
	if got := sess.Messages[2].Content; got == "" {
		t.Fatalf("tool result empty after interrupt: %+v", sess.Messages[2])
	}
}

func TestMultiTurnSeesPriorContext(t *testing.T) {
	f := &provider.Fake{Steps: []provider.FakeStep{
		textStep("first reply"),
		textStep("second reply"),
	}}
	cap := &captureProvider{inner: f}
	eng, sess := newEngine(t, cap, Config{})

	if err := eng.Run(context.Background(), sess, "turn one"); err != nil {
		t.Fatal(err)
	}
	if err := eng.Run(context.Background(), sess, "turn two"); err != nil {
		t.Fatal(err)
	}
	if got := cap.calls.Load(); got != 2 {
		t.Fatalf("provider calls = %d, want 2", got)
	}
	// second call must carry: system + user1 + assistant1 + user2
	msgs := cap.lastMsgs
	if len(msgs) != 4 {
		t.Fatalf("second-turn context = %d messages, want 4: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != provider.RoleSystem {
		t.Fatalf("first message must be system, got %s", msgs[0].Role)
	}
	if msgs[1].Content != "turn one" || msgs[2].Content != "first reply" || msgs[3].Content != "turn two" {
		t.Fatalf("second-turn context wrong: %+v", msgs)
	}
	if len(sess.Messages) != 4 {
		t.Fatalf("session messages = %d, want 4", len(sess.Messages))
	}
}
