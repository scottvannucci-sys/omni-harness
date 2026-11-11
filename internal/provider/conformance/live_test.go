package conformance

// Live smoke test, guarded by OMNI_LIVE_BASE_URL (skipped otherwise):
//
//	OMNI_LIVE_BASE_URL=http://host:port/v1 OMNI_LIVE_MODEL=<id> go test -run TestLiveOpenAISmoke ./internal/provider/conformance/
//
// Scope note: S2/S3-style tool scenarios are not forced live — inducing
// parallel tool calls from a free-form model needs scenario-specific prompts
// (that is the v0.7 eval harness, not a conformance gate). The synthetic
// suite owns the tool contract; this smoke proves a real endpoint still
// streams text end to end through the adapter.

import (
	stdctx "context"
	"os"
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

func TestLiveOpenAISmoke(t *testing.T) {
	base := os.Getenv("OMNI_LIVE_BASE_URL")
	if base == "" {
		t.Skip("OMNI_LIVE_BASE_URL not set — live smoke skipped")
	}
	model := os.Getenv("OMNI_LIVE_MODEL")
	if model == "" {
		t.Skip("OMNI_LIVE_MODEL not set — live smoke skipped")
	}
	p := provider.NewOpenAI(provider.OpenAIConfig{BaseURL: base, Model: model})

	evs, err := p.Stream(stdctx.Background(), []provider.Message{
		{Role: provider.RoleUser, Content: "Reply with exactly: OK"},
	}, nil)
	if err != nil {
		t.Fatalf("stream setup: %v", err)
	}
	var text strings.Builder
	done := false
	for ev := range evs {
		switch ev.Kind {
		case provider.EventDelta:
			text.WriteString(ev.Text)
		case provider.EventDone:
			done = true
		case provider.EventError:
			t.Fatalf("stream error: %v", ev.Err)
		}
	}
	if !done {
		t.Fatal("stream ended without a Done event")
	}
	if !strings.Contains(strings.ToUpper(text.String()), "OK") {
		t.Fatalf("expected OK in reply, got %q", text.String())
	}
	t.Logf("live smoke OK: %d chars from %s (%s)", text.Len(), base, model)
}
