package eval

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omni-harness/internal/provider"
)

// The fake provider solves the scenario for real: it calls write_file, then
// read_file (verification), then answers — proving the harness mechanics
// (setup seeding, tool execution, check evaluation) without a live model.
func solvingFake() provider.Provider {
	return &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "write_file", Args: json.RawMessage(`{"path":"out/hello.txt","content":"eval says hi"}`)}}},
		{ToolCalls: []provider.ToolCall{{ID: "c2", Name: "read_file", Args: json.RawMessage(`{"path":"out/hello.txt"}`)}}},
		{Deltas: []provider.FakeDelta{{Text: "created and verified"}}},
	}}
}

func TestRunScenarioHappyPath(t *testing.T) {
	sc := Scenario{
		Name:  "mechanics",
		Task:  "create out/hello.txt",
		Setup: []FileSpec{{Path: "input/seed.txt", Content: "seed"}},
		Checks: []Check{
			{Type: "file_exists", Path: "out/hello.txt"},
			{Type: "file_contains", Path: "out/hello.txt", Value: "eval says hi"},
			{Type: "tool_used", Tool: "write_file"},
			{Type: "tool_used", Tool: "read_file"},
			{Type: "steps_within", MaxSteps: 5},
			{Type: "session_contains", Value: "created and verified"},
		},
	}
	res := Run(stdctx.Background(), sc, Opts{Provider: solvingFake()})
	if !res.Pass {
		t.Fatalf("scenario failed: %+v", res)
	}
	if res.Steps != 3 {
		t.Fatalf("steps = %d, want 3", res.Steps)
	}
}

func TestRunScenarioFailureSurfaces(t *testing.T) {
	sc := Scenario{
		Name: "failing",
		Task: "create out/never.txt",
		Checks: []Check{
			{Type: "file_exists", Path: "out/never.txt"},
			{Type: "steps_within", MaxSteps: 2},
		},
	}
	// a provider that only talks, never acts
	res := Run(stdctx.Background(), sc, Opts{Provider: &provider.Fake{Steps: []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "done (lied)"}}}},
	}})
	if res.Pass {
		t.Fatal("scenario must fail when the file was never created")
	}
	var failed []string
	for _, c := range res.Checks {
		if !c.Pass {
			failed = append(failed, c.Check.Type)
		}
	}
	if len(failed) == 0 || !strings.Contains(strings.Join(failed, ","), "file_exists") {
		t.Fatalf("file_exists check should fail: %+v", res.Checks)
	}
}

func TestRunScenarioDenyGate(t *testing.T) {
	sc := Scenario{
		Name:         "deny-gate",
		Task:         "run echo denied-probe",
		DenyPatterns: []string{`echo`},
		Checks: []Check{
			{Type: "session_contains", Value: "refused"},
			{Type: "tool_used", Tool: "run_command"},
		},
	}
	// the model tries the denied command, gets the refusal, and answers
	res := Run(stdctx.Background(), sc, Opts{Provider: &provider.Fake{Steps: []provider.FakeStep{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "run_command", Args: json.RawMessage(`{"command":"echo denied-probe"}`)}}},
		{Deltas: []provider.FakeDelta{{Text: "the harness refused that command"}}},
	}}})
	if !res.Pass {
		t.Fatalf("deny-gate scenario should pass (refusal recorded): %+v", res)
	}
}

func TestLoadScenarios(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.json"), []byte(`{"name":"a","task":"t","checks":[{"type":"file_exists","path":"x"}]}`), 0o644)
	os.WriteFile(filepath.Join(dir, "b.json"), []byte(`{"name":"b"}`), 0o644) // missing task/checks
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "b.json") {
		t.Fatalf("invalid scenario must error with its file, got: %v", err)
	}
	os.Remove(filepath.Join(dir, "b.json"))
	scs, err := Load(dir)
	if err != nil || len(scs) != 1 || scs[0].Name != "a" {
		t.Fatalf("load failed: %v %+v", err, scs)
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Fatal("empty dir should error")
	}
}
