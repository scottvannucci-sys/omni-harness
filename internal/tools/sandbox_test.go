package tools

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func isWindows() bool { return runtime.GOOS == "windows" }

func sandboxEnv(t *testing.T) *Env {
	t.Helper()
	env := NewEnv(t.TempDir(), 4096)
	env.SetSandbox(true, 2048)
	return env
}

func TestSandboxKillsProcessTree(t *testing.T) {
	if !isWindows() {
		t.Skip("Job Object sandbox is Windows-specific")
	}
	env := sandboxEnv(t)
	// spawn a tree: the job's powershell spawns two long-running children
	// (Start-Process detaches them); the sandbox must reap ALL of them
	tree := `Start-Process timeout -ArgumentList '/t','60' -WindowStyle Hidden; Start-Process timeout -ArgumentList '/t','60' -WindowStyle Hidden; Start-Sleep -Seconds 60`
	before := countTimeoutProcesses(t)
	job, err := env.Jobs.Start(tree, 300)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(4 * time.Second) // let the children spawn
	mid := countTimeoutProcesses(t)
	if mid < before+2 {
		t.Fatalf("test setup failed: children did not spawn (before=%d mid=%d)", before, mid)
	}
	if _, err := env.Jobs.Kill(job.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // give the OS a moment to reap
	after := countTimeoutProcesses(t)
	if after > before {
		t.Fatalf("process tree survived the kill: before=%d mid=%d after=%d", before, mid, after)
	}
}

func TestSandboxKillOnCloseAfterNormalExit(t *testing.T) {
	if !isWindows() {
		t.Skip("Job Object sandbox is Windows-specific")
	}
	env := sandboxEnv(t)
	// the command exits normally after a short hold but leaves a detached
	// orphan behind; kill-on-close must reap it when the job handle closes
	orphan := `Start-Process timeout -ArgumentList '/t','60' -WindowStyle Hidden; Start-Sleep -Seconds 2`
	before := countTimeoutProcesses(t)
	job, err := env.Jobs.Start(orphan, 300)
	if err != nil {
		t.Fatal(err)
	}
	// wait for the job itself to exit (fast)
	deadline := time.Now().Add(15 * time.Second)
	spawned := false
	for time.Now().Before(deadline) {
		mid := countTimeoutProcesses(t)
		if mid > before {
			spawned = true // orphan confirmed alive at least once
		}
		if st, _ := job.Status(); st != "running" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !spawned {
		t.Fatal("test setup failed: orphan never spawned")
	}
	time.Sleep(3 * time.Second) // reap window after handle close
	after := countTimeoutProcesses(t)
	if after > before {
		t.Fatalf("orphaned child survived kill-on-close: before=%d after=%d", before, after)
	}
}

func TestSandboxDisabledRunsUnsandboxed(t *testing.T) {
	env := NewEnv(t.TempDir(), 4096)
	env.SetSandbox(false, 0)
	job, err := env.Jobs.Start("echo sandbox-off-probe", 60)
	if err != nil {
		t.Fatal(err)
	}
	if job.sb != nil {
		t.Fatal("sandbox disabled: no job object should exist")
	}
}

// countTimeoutProcesses counts running `timeout.exe` processes (the
// long-running grandchildren used by these tests).
func countTimeoutProcesses(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq timeout.exe", "/FO", "CSV", "/NH").Output()
	if err != nil {
		t.Fatalf("tasklist: %v", err)
	}
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "timeout.exe") {
			n++
		}
	}
	return n
}
