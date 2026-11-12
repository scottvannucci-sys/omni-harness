package tools

import (
	stdctx "context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"
)

func sleepCmd(d string) string {
	if runtime.GOOS == "windows" {
		return "Start-Sleep -Seconds " + d
	}
	return "sleep " + d
}

func TestBackgroundJobLifecycle(t *testing.T) {
	_, reg := testRegistry(t)
	run := mustTool(t, reg, "run_command")

	// start detached
	out, err := run.Exec(stdctx.Background(), json.RawMessage(`{"command":"`+sleepCmd("30")+`","background":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "started background job job-001") {
		t.Fatalf("start result unexpected: %q", out)
	}

	jo := mustTool(t, reg, "job_output")
	poll, err := jo.Exec(stdctx.Background(), json.RawMessage(`{"id":"job-001"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(poll, "running") {
		t.Fatalf("job should be running: %q", poll)
	}

	// kill it
	jk := mustTool(t, reg, "job_kill")
	killOut, err := jk.Exec(stdctx.Background(), json.RawMessage(`{"id":"job-001"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(killOut, "stopped (exit code") {
		t.Fatalf("kill result unexpected: %q", killOut)
	}

	// second kill fails cleanly
	if _, err := jk.Exec(stdctx.Background(), json.RawMessage(`{"id":"job-001"}`)); err == nil || !strings.Contains(err.Error(), "already exited") {
		t.Fatalf("killing an exited job should report it, got: %v", err)
	}
}

func TestBackgroundJobCompletesWithOutput(t *testing.T) {
	_, reg := testRegistry(t)
	run := mustTool(t, reg, "run_command")
	echo := "echo job-done-marker"
	if runtime.GOOS != "windows" {
		echo = "echo job-done-marker"
	}
	out, err := run.Exec(stdctx.Background(), json.RawMessage(`{"command":"`+echo+`","background":true}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = out

	jo := mustTool(t, reg, "job_output")
	deadline := time.Now().Add(15 * time.Second)
	var final string
	for time.Now().Before(deadline) {
		final, err = jo.Exec(stdctx.Background(), json.RawMessage(`{"id":"job-001"}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(final, "exited") {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !strings.Contains(final, "exited (exit code 0)") {
		t.Fatalf("job did not exit cleanly: %q", final)
	}
	if !strings.Contains(final, "job-done-marker") {
		t.Fatalf("output tail lost: %q", final)
	}
}

func TestJobUnknownIDIsGuidance(t *testing.T) {
	_, reg := testRegistry(t)
	jo := mustTool(t, reg, "job_output")
	if _, err := jo.Exec(stdctx.Background(), json.RawMessage(`{"id":"job-999"}`)); err == nil || !strings.Contains(err.Error(), "Known jobs") {
		t.Fatalf("unknown job should list known ids, got: %v", err)
	}
}

func TestForegroundUnaffected(t *testing.T) {
	_, reg := testRegistry(t)
	run := mustTool(t, reg, "run_command")
	out, err := run.Exec(stdctx.Background(), json.RawMessage(`{"command":"echo fg-ok"}`))
	if err != nil || !strings.Contains(out, "fg-ok") {
		t.Fatalf("foreground path broken: %v %q", err, out)
	}
}
