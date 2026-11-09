package provider

import (
	"context"
	"sync/atomic"
)

// FakeStep is one scripted model turn.
type FakeStep struct {
	Deltas    []FakeDelta // ordered stream chunks
	ToolCalls []ToolCall  // emitted with EventDone
	Usage     *Usage
	Err       error // terminal error instead of EventDone (e.g. ErrCutStream)
}

// FakeDelta is one scripted stream chunk.
type FakeDelta struct {
	Text      string
	Reasoning bool
}

// Fake is a scripted Provider for tests and offline development. Each Stream
// call replays the next step; exhaust behaves like a misconfigured server.
type Fake struct {
	Steps []FakeStep
	next  atomic.Int64
}

func (f *Fake) Name() string { return "fake" }

func (f *Fake) Stream(ctx context.Context, msgs []Message, tools []ToolDef) (<-chan Event, error) {
	i := int(f.next.Add(1)) - 1
	if i >= len(f.Steps) {
		return nil, guidanceErr("fake provider: scripted steps exhausted (call %d)", i+1)
	}
	step := f.Steps[i]
	events := make(chan Event, len(step.Deltas)+2)
	go func() {
		defer close(events)
		for _, d := range step.Deltas {
			kind := EventDelta
			if d.Reasoning {
				kind = EventReasoning
			}
			select {
			case events <- Event{Kind: kind, Text: d.Text}:
			case <-ctx.Done():
				return
			}
		}
		if step.Err != nil {
			events <- Event{Kind: EventError, Err: step.Err}
			return
		}
		events <- Event{Kind: EventDone, ToolCalls: step.ToolCalls, Usage: step.Usage}
	}()
	return events, nil
}
