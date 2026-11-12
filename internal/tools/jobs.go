package tools

// Background jobs (ROADMAP v0.7): long-running commands start detached and
// report a job id immediately; the model polls output with job_output and
// stops them with job_kill instead of blocking a turn for minutes. Job
// output lands in workspace .omni/jobs/<id>.log (gitignored, greppable);
// jobs survive turn interrupts by design (they are detached from the turn
// context the moment they start).

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"omni-harness/internal/provider"
)

// Job is one detached command.
type Job struct {
	ID      string
	LogPath string
	cmd     *exec.Cmd
	cancel  stdctx.CancelFunc
	done    chan struct{}
	exitErr error
}

// Status reports running/exited + exit code.
func (j *Job) Status() (string, int) {
	select {
	case <-j.done:
		code := 0
		if ee, ok := j.exitErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if j.exitErr != nil {
			return "failed", -1
		}
		return "exited", code
	default:
		return "running", -1
	}
}

// Jobs is the harness-wide registry (one per Env).
type Jobs struct {
	mu    sync.Mutex
	dir   string // .omni/jobs under the workspace
	seq   atomic.Int64
	jobs  map[string]*Job
	order []string
}

func NewJobs(workDir string) *Jobs {
	return &Jobs{dir: filepath.Join(workDir, ".omni", "jobs"), jobs: map[string]*Job{}}
}

// Start launches command detached; returns the job. The command runs under
// its own cancellable context — turn cancellation does not touch it.
func (jm *Jobs) Start(command string, timeoutSeconds int) (*Job, error) {
	if err := os.MkdirAll(jm.dir, 0o755); err != nil {
		return nil, fmt.Errorf("could not create the jobs directory: %v", err)
	}
	id := fmt.Sprintf("job-%03d", jm.seq.Add(1))
	logPath := filepath.Join(jm.dir, id+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, fmt.Errorf("could not create the job log: %v", err)
	}

	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Dir = envWorkDirHint(jm.dir) // .omni/jobs sits under the workspace

	j := &Job{ID: id, LogPath: logPath, cmd: cmd, cancel: cancel, done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		cancel()
		logFile.Close()
		return nil, fmt.Errorf("could not start the command: %v", err)
	}
	go func() {
		j.exitErr = cmd.Wait()
		logFile.Close()
		close(j.done)
	}()

	jm.mu.Lock()
	jm.jobs[id] = j
	jm.order = append(jm.order, id)
	jm.mu.Unlock()
	return j, nil
}

// envWorkDirHint: Jobs is constructed with the workspace root, but Start
// only receives its own dir; the job working directory is the workspace
// root (two levels up from .omni/jobs) so relative paths behave like the
// foreground run_command. Falls back to the jobs dir if that fails.
func envWorkDirHint(jobsDir string) string {
	ws := filepath.Dir(filepath.Dir(jobsDir))
	if st, err := os.Stat(ws); err == nil && st.IsDir() {
		return ws
	}
	return jobsDir
}

// Get returns a job by id.
func (jm *Jobs) Get(id string) (*Job, bool) {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	j, ok := jm.jobs[id]
	return j, ok
}

// ActiveIDs lists known job ids (newest last).
func (jm *Jobs) ActiveIDs() []string {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	return append([]string(nil), jm.order...)
}

// Kill cancels a job and waits briefly for it to terminate, so the reported
// state is deterministic (a kill is not "fire and hope").
func (jm *Jobs) Kill(id string) (string, error) {
	j, ok := jm.Get(id)
	if !ok {
		return "", fmt.Errorf("unknown job %q. Known jobs: %v", id, jm.ActiveIDs())
	}
	status, code := j.Status()
	if status != "running" {
		return "", fmt.Errorf("job %s already %s (code %d) — nothing to kill", id, status, code)
	}
	j.cancel()
	select {
	case <-j.done:
	case <-time.After(3 * time.Second):
	}
	status, code = j.Status()
	if status != "running" {
		return fmt.Sprintf("job %s stopped (exit code %d after kill)", id, code), nil
	}
	return "", fmt.Errorf("job %s received the kill signal but is still terminating — poll job_output", id)
}

// ---- tools ----

// JobOutput reads a job's status and output tail.
type JobOutput struct{ jobs *Jobs }

func NewJobOutput(jobs *Jobs) JobOutput { return JobOutput{jobs: jobs} }

func (JobOutput) PermLevel() Permission { return PermReadOnly }

type jobOutputArgs struct {
	ID        string `json:"id"`
	TailBytes int    `json:"tail_bytes"`
}

func (JobOutput) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "job_output",
		Description: "Read the status and recent output of a background job started with run_command(background:true). " +
			"Poll it while the status is running; the exit code appears once it exits.",
		Parameters: []byte(`{
  "type": "object",
  "properties": {
    "id":        {"type": "string", "description": "Job id from the run_command result"},
    "tail_bytes": {"type": "integer", "description": "How many trailing bytes of output to return (default 4096)"}
  },
  "required": ["id"]
}`),
	}
}

func (t JobOutput) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a jobOutputArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	j, ok := t.jobs.Get(a.ID)
	if !ok {
		return "", fmt.Errorf("unknown job %q. Known jobs: %v", a.ID, t.jobs.ActiveIDs())
	}
	tail := a.TailBytes
	if tail <= 0 {
		tail = 4096
	}
	status, code := j.Status()
	out, err := tailOfFile(j.LogPath, tail)
	if err != nil {
		out = "(output unavailable: " + err.Error() + ")"
	}
	if status == "running" {
		return fmt.Sprintf("job %s: running\n--- output tail ---\n%s", j.ID, out), nil
	}
	return fmt.Sprintf("job %s: %s (exit code %d)\n--- output tail ---\n%s", j.ID, status, code, out), nil
}

// JobKill stops a running background job.
type JobKill struct{ jobs *Jobs }

func NewJobKill(jobs *Jobs) JobKill { return JobKill{jobs: jobs} }

func (JobKill) PermLevel() Permission { return PermReadOnly } // only affects jobs this harness started

type jobKillArgs struct {
	ID string `json:"id"`
}

func (JobKill) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "job_kill",
		Description: "Stop a background job that is still running. Jobs that already exited cannot be killed.",
		Parameters: []byte(`{
  "type": "object",
  "properties": {
    "id": {"type": "string", "description": "Job id from the run_command result"}
  },
  "required": ["id"]
}`),
	}
}

func (t JobKill) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a jobKillArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	status, err := t.jobs.Kill(a.ID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("job %s: kill signal sent (was %s) — poll job_output to confirm it stopped", a.ID, status), nil
}

func tailOfFile(path string, n int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := st.Size()
	offset := int64(0)
	if size > int64(n) {
		offset = size - int64(n)
	}
	buf := make([]byte, size-offset)
	if _, err := f.ReadAt(buf, offset); err != nil && err.Error() != "EOF" {
		return string(buf), err
	}
	out := string(buf)
	if offset > 0 {
		out = "[…earlier output omitted…]\n" + out
	}
	return out, nil
}
