package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"time"

	"omni-harness/internal/provider"
)

// RunCommand executes a shell command in the working directory and returns
// combined output. It is approval-required (ROADMAP v0.4): the deny-list
// denies outright, everything else waits for a human decision; with no
// approver configured (headless) it is refused with guidance.
type RunCommand struct{ env *Env }

func NewRunCommand(env *Env) RunCommand { return RunCommand{env: env} }

func (RunCommand) PermLevel() Permission { return PermApprovalRequired }

type runCommandArgs struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	Background     bool   `json:"background"`
}

func (RunCommand) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "run_command",
		Description: "Run a shell command in the working directory and return its combined output. " +
			"Uses PowerShell on Windows, sh elsewhere. " +
			"Default timeout 60s (max 600). Prefer read_file for reading files. " +
			"Check the exit code in the result before deciding the command succeeded. " +
			"For long-running commands (dev servers, watchers, builds) pass background:true: it starts detached, " +
			"returns a job id immediately, and you poll with job_output / stop with job_kill.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "command":         {"type": "string", "description": "The command line to run"},
    "timeout_seconds": {"type": "integer", "description": "Kill the command after this many seconds (default 60, max 600; ignored when background)"},
    "background":      {"type": "boolean", "description": "Run detached and return a job id immediately instead of waiting"}
  },
  "required": ["command"]
}`),
	}
}

func (t RunCommand) Exec(ctx context.Context, raw json.RawMessage) (string, error) {
	var a runCommandArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.Command == "" {
		return "", fmt.Errorf(`run_command requires "command"`)
	}
	if a.Background {
		job, err := t.env.Jobs.Start(a.Command, a.TimeoutSeconds)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("started background job %s — poll output with job_output {\"id\":\"%s\"}; stop it with job_kill if needed. Log: %s",
			job.ID, job.ID, job.LogPath), nil
	}
	timeout := time.Duration(a.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	if timeout > 600*time.Second {
		timeout = 600 * time.Second
	}

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(cctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", a.Command)
	} else {
		cmd = exec.CommandContext(cctx, "sh", "-c", a.Command)
	}
	cmd.Dir = t.env.WorkDir

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	// OS sandbox: suspended creation + Job Object assignment (kill-on-close
	// + memory cap, v1.1 arc 4); degraded assignment runs unsandboxed
	on, memMB := t.env.Sandbox()
	prepareCommand(cmd, on)
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("could not start the command: %v", err)
	}
	sb, serr := sandboxFor(cmd, on, memMB)
	if serr != nil {
		buf.WriteString(fmt.Sprintf("\n[sandbox] note: process-tree sandbox unavailable (%v) — the policy gate still applies\n", serr))
	}

	err := cmd.Wait()
	if sb != nil {
		sb.close() // kill-on-close reaps spawned survivors
	}

	out := buf.String()
	if ctx.Err() != nil {
		return "", fmt.Errorf("run_command: interrupted while running %q", a.Command)
	}
	if cctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("run_command: timed out after %s — increase timeout_seconds, or split the command into smaller steps", timeout)
	}
	out, _ = Cap(out, t.env.MaxOutputBytes)

	if err != nil {
		code := 1
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		}
		return fmt.Sprintf("%s\n[exit code: %d — inspect the output above and adjust before retrying]", out, code), nil
	}
	return out, nil
}
