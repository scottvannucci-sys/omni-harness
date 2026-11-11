// Package conformance is the provider conformance suite (ROADMAP v0.5):
// six scripted scenarios every provider adapter must pass before it is
// trusted by the engine. Adding provider #3 = implement the Provider
// interface + pass this suite with zero engine changes (DECISIONS.md #2).
//
// Scenarios and the contract each asserts:
//
//	S1 TextOnly        — streamed text arrives fully; Done has no tool calls
//	S2 SingleToolCall  — one call arrives intact (assembly is the adapter's job)
//	S3 ParallelTools   — ≥2 calls in one turn, emitted in adapter order
//	S4 MalformedArgs   — invalid argument JSON → ParseErr set, RawArgs kept
//	S5 CutStream       — truncated stream → terminal error wrapping CutStream
//	S6 RetryThenOK     — 5xx/429 then success → transparent retry (synthetic
//	                     drivers only: a live endpoint cannot be forced to fail)
//
// Drivers: Synthetic (Fake, httptest servers — full scenario coverage) and
// Live (real endpoints — S1–S5 only, S6 skipped by construction).
package conformance

import (
	stdctx "context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

type Kind int

const (
	Synthetic Kind = iota
	Live
)

// NewProvider creates a fresh provider instance pointed at a backend that
// will serve the given scenario. Synthetic backends script their responses;
// live backends ignore the scenario and serve whatever model they host.
type NewProvider func(t *testing.T, scenario string) provider.Provider

// helper: drain a stream to its terminal event, collecting deltas/reasoning.
type turn struct {
	text      strings.Builder
	reasoning strings.Builder
	calls     []provider.ToolCall
	usage     *provider.Usage
	err       error
}

func drain(t *testing.T, p provider.Provider, msgs []provider.Message, tools []provider.ToolDef) turn {
	t.Helper()
	evs, err := p.Stream(stdctx.Background(), msgs, tools)
	if err != nil {
		t.Fatalf("Stream setup failed: %v", err)
	}
	var tr turn
	terminal := false
	for ev := range evs {
		if terminal {
			t.Fatalf("events received after the terminal event: %+v", ev)
		}
		switch ev.Kind {
		case provider.EventDelta:
			tr.text.WriteString(ev.Text)
		case provider.EventReasoning:
			tr.reasoning.WriteString(ev.Text)
		case provider.EventDone:
			terminal = true
			tr.calls = ev.ToolCalls
			tr.usage = ev.Usage
		case provider.EventError:
			terminal = true
			tr.err = ev.Err
		}
	}
	return tr
}

var userHi = []provider.Message{{Role: provider.RoleUser, Content: "hi"}}
var oneTool = []provider.ToolDef{{Name: "get_time", Description: "returns the time", Parameters: []byte(`{"type":"object","properties":{}}`)}}

// Run executes the suite against one adapter for the given scenarios.
func Run(t *testing.T, name string, kind Kind, New NewProvider, scenarios []string) {
	for _, scenario := range scenarios {
		scenario := scenario
		t.Run(name+"/"+scenario, func(t *testing.T) {
			p := New(t, scenario)
			if p == nil {
				t.Skipf("%s: driver returned nil (endpoint not configured?)", scenario)
			}
			switch scenario {
			case "S1":
				runTextOnly(t, p)
			case "S2":
				runSingleToolCall(t, p)
			case "S3":
				runParallelTools(t, p)
			case "S4":
				runMalformedArgs(t, p)
			case "S5":
				runCutStream(t, p)
			case "S6":
				runRetryThenOK(t, p)
			default:
				t.Fatalf("unknown scenario %q", scenario)
			}
		})
	}
	if kind == Live {
		t.Logf("%s: S6 (retry-then-success) skipped for live driver — server failures cannot be forced", name)
	}
}

func runTextOnly(t *testing.T, p provider.Provider) {
	tr := drain(t, p, userHi, nil)
	if tr.err != nil {
		t.Fatalf("unexpected error: %v", tr.err)
	}
	if !strings.Contains(tr.text.String(), "hello") {
		t.Fatalf("text incomplete: %q", tr.text.String())
	}
	if len(tr.calls) != 0 {
		t.Fatalf("text-only turn emitted tool calls: %+v", tr.calls)
	}
}

func runSingleToolCall(t *testing.T, p provider.Provider) {
	tr := drain(t, p, userHi, oneTool)
	if tr.err != nil {
		t.Fatalf("unexpected error: %v", tr.err)
	}
	if len(tr.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(tr.calls))
	}
	tc := tr.calls[0]
	if tc.Name != "get_time" {
		t.Fatalf("call name = %q", tc.Name)
	}
	if tc.ParseErr != "" {
		t.Fatalf("healthy call must not carry ParseErr: %q", tc.ParseErr)
	}
	if !jsonValid(tc.Args) {
		t.Fatalf("arguments must be valid JSON: %s", tc.Args)
	}
}

func runParallelTools(t *testing.T, p provider.Provider) {
	tr := drain(t, p, userHi, oneTool)
	if tr.err != nil {
		t.Fatalf("unexpected error: %v", tr.err)
	}
	if len(tr.calls) < 2 {
		t.Fatalf("calls = %d, want ≥2", len(tr.calls))
	}
	for i, tc := range tr.calls {
		if tc.Name == "" {
			t.Fatalf("call %d has no name", i)
		}
		if !jsonValid(tc.Args) {
			t.Fatalf("call %d args invalid: %s", i, tc.Args)
		}
	}
}

func runMalformedArgs(t *testing.T, p provider.Provider) {
	tr := drain(t, p, userHi, oneTool)
	if tr.err != nil {
		t.Fatalf("malformed args must surface in the call, not kill the stream: %v", tr.err)
	}
	if len(tr.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(tr.calls))
	}
	tc := tr.calls[0]
	if tc.ParseErr == "" {
		t.Fatal("invalid argument JSON must set ParseErr")
	}
	if tc.RawArgs == "" {
		t.Fatal("RawArgs must preserve the original text for guidance")
	}
}

func runCutStream(t *testing.T, p provider.Provider) {
	tr := drain(t, p, userHi, oneTool)
	if tr.err == nil {
		t.Fatal("cut stream must produce a terminal error")
	}
	if !errors.Is(tr.err, provider.ErrCutStream) {
		t.Fatalf("error must wrap ErrCutStream: %v", tr.err)
	}
}

func runRetryThenOK(t *testing.T, p provider.Provider) {
	tr := drain(t, p, userHi, nil)
	if tr.err != nil {
		t.Fatalf("retry must be transparent: %v", tr.err)
	}
	if !strings.Contains(tr.text.String(), "recovered") {
		t.Fatalf("expected the post-retry answer, got %q", tr.text.String())
	}
}

func jsonValid(b []byte) bool {
	return len(b) > 0 && json.Valid(b)
}
