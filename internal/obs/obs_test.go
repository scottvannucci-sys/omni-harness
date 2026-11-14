package obs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEventWritesJSONLAndNilSafety(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	l := New(path, false)
	l.TurnStart("s1", "do the thing with a very long task description that should be clipped at some point because it is excessive in length beyond the clip boundary of one hundred twenty characters exactly plus ellipsis")
	l.ToolCall("s1", "run_command", 42, "")
	l.ToolCall("s1", "edit_file", 10, "not found")
	l.TurnEnd("s1", "done", 1000, 100, 20)
	l.Worker("c-001", "s2", "worker-1", "spawned")
	l.Dispatch("c-002", false, "cap reached")

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 6 {
		t.Fatalf("lines = %d, want 6", len(lines))
	}
	var first map[string]any
	if json.Unmarshal([]byte(lines[0]), &first) != nil {
		t.Fatal("not JSON")
	}
	if first["event"] != "turn_start" || first["session"] != "s1" {
		t.Fatalf("first event wrong: %v", first)
	}
	task := first["task"].(string)
	if !strings.HasSuffix(task, "…") || len(task) > 130 {
		t.Fatalf("task not clipped: %q", task)
	}
	// nil logger: every call is a no-op, no panic
	var nilLog *Logger
	nilLog.TurnStart("x", "y")
	nilLog.Event("x", nil)
	if nilLog.Path() != "" {
		t.Fatal("nil logger path must be empty")
	}
}

func TestRotationKeepsOneGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	l := New(path, false)
	for i := 0; i < 3000; i++ { // 3000 * ~60B ≈ 180KB; force many small writes is slow — use direct big event
		l.Event("filler", map[string]any{"pad": strings.Repeat("x", 2500)})
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("current log missing")
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatal("rotated generation missing")
	}
	// the current file stays under the threshold after rotation
	if st, _ := os.Stat(path); st.Size() > maxBytes {
		t.Fatalf("current log = %d bytes, over threshold", st.Size())
	}
}
