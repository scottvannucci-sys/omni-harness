package engine

import (
	stdctx "context"
	"os"
	"path/filepath"
	"testing"

	"omni-harness/internal/provider"
)

type usageListener struct {
	nilListener
	seen []UsageInfo
}

func (u *usageListener) Usage(info UsageInfo) { u.seen = append(u.seen, info) }

func TestUsageTelemetry(t *testing.T) {
	// two model STEPS: a tool call, then the final text (text-only ends the turn)
	f := &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: []byte(`{"path":"a.txt"}`)}},
			Usage: &provider.Usage{InputTokens: 100, OutputTokens: 40}},
		{Deltas: []provider.FakeDelta{{Text: "two"}}, Usage: &provider.Usage{InputTokens: 150, OutputTokens: 60}},
	}}
	eng, sess := newEngine(t, f, Config{})
	os.WriteFile(filepath.Join(eng.Tools.Env().WorkDir, "a.txt"), []byte("x"), 0o644)
	eng.SetContextWindow(32000, 100)
	ul := &usageListener{}
	eng.L = ul

	if err := eng.Run(stdctx.Background(), sess, "hi"); err != nil {
		t.Fatal(err)
	}
	// two steps ran; each reported usage
	if len(ul.seen) != 2 {
		t.Fatalf("usage events = %d, want 2", len(ul.seen))
	}
	first, second := ul.seen[0], ul.seen[1]
	if first.OutTokens != 40 || second.OutTokens != 60 {
		t.Fatalf("out tokens wrong: %+v %+v", first, second)
	}
	if first.WindowTokens != 32000 {
		t.Fatalf("window not surfaced: %+v", first)
	}
	if first.ContextTokens <= 0 {
		t.Fatalf("context estimate must be positive: %+v", first)
	}
	// EMA: first step = raw rate, second blends
	if first.TokPerSec <= 0 || second.TokPerSec <= 0 {
		t.Fatalf("tok/s must be positive: %+v %+v", first, second)
	}
	// durations are real (stream returns fast, but > 0 measurement)
	if first.DurationMS < 0 {
		t.Fatalf("duration must be non-negative: %+v", first)
	}
	// LastUsage mirrors the latest
	if eng.LastUsage().OutTokens != 60 {
		t.Fatalf("LastUsage = %+v", eng.LastUsage())
	}
}
