package tools

import (
	stdctx "context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- diff helper ----

func TestUnifiedDiffBasics(t *testing.T) {
	d := UnifiedDiff("a\nb\nc\n", "a\nB\nc\n")
	if !strings.Contains(d, "- b") || !strings.Contains(d, "+ B") {
		t.Fatalf("changed line not shown as -/+: %q", d)
	}
	if strings.Contains(d, "- a") || strings.Contains(d, "+ a") {
		t.Fatalf("unchanged context must not be -/+: %q", d)
	}
	if d2 := UnifiedDiff("same\n", "same\n"); d2 != "(no changes)" {
		t.Fatalf("identical content must say so: %q", d2)
	}
}

func TestUnifiedDiffNewFileAndCap(t *testing.T) {
	d := UnifiedDiff("", "one\ntwo\n")
	if !strings.Contains(d, "+ one") || !strings.Contains(d, "+ two") {
		t.Fatalf("new-file diff missing + lines: %q", d)
	}
	// cap: 100 changed lines → capped marker
	var old, nw strings.Builder
	for i := 0; i < 100; i++ {
		old.WriteString("old line\n")
		nw.WriteString("new line\n")
	}
	d = UnifiedDiff(old.String(), nw.String())
	if !strings.Contains(d, "more diff lines") {
		t.Fatalf("long diff must be capped: %q", d)
	}
}

// ---- preview computation ----

func TestPreviewForWriteAndEdit(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	os.WriteFile(filepath.Join(env.WorkDir, "f.txt"), []byte("hello\n"), 0o644)

	// write_file over an existing file
	path, diff, ok := PreviewFor("write_file", json.RawMessage(`{"path":"f.txt","content":"goodbye\n"}`), env)
	if !ok || path != "f.txt" || !strings.Contains(diff, "- hello") || !strings.Contains(diff, "+ goodbye") {
		t.Fatalf("write preview wrong: ok=%v path=%q diff=%q", ok, path, diff)
	}

	// edit_file in memory
	path, diff, ok = PreviewFor("edit_file", json.RawMessage(`{"path":"f.txt","old_string":"hello","new_string":"hi"}`), env)
	if !ok || !strings.Contains(diff, "- hello") || !strings.Contains(diff, "+ hi") {
		t.Fatalf("edit preview wrong: ok=%v diff=%q", ok, diff)
	}

	// unknown tool → not ok
	if _, _, ok := PreviewFor("run_command", json.RawMessage(`{}`), env); ok {
		t.Fatal("run_command must not produce a file diff")
	}
}

// ---- job notifier ----

func TestJobNotifierStreamsOutput(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	var mu sync.Mutex
	var chunks []string
	env.SetJobNotifier(func(jobID, chunk string) {
		mu.Lock()
		chunks = append(chunks, chunk)
		mu.Unlock()
	})

	run := RunCommand{env: env}
	out, err := run.Exec(stdctx.Background(), json.RawMessage(`{"command":"echo stream-marker-42","background":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "started background job") {
		t.Fatalf("start result: %q", out)
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		joined := strings.Join(chunks, "")
		mu.Unlock()
		if strings.Contains(joined, "stream-marker-42") {
			return // pass
		}
		time.Sleep(200 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("marker never streamed; chunks=%v", chunks)
}
