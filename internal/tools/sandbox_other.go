//go:build !windows

package tools

import "os/exec"

// OS process sandbox (docs/specs/sandbox.md): Windows implements Job
// Objects (kill-on-close + memory cap); other platforms get the documented
// stub — the POSIX equivalent (process groups + setrlimit) is future work.
// The policy gate (deny-list/approvals) is platform-independent and remains
// the primary boundary everywhere.

type sandbox struct{}

func prepareCommand(cmd *exec.Cmd, enabled bool) {}

func sandboxFor(cmd *exec.Cmd, enabled bool, maxMemMB int) (*sandbox, error) {
	return nil, nil // no OS sandbox on this platform yet
}

func (sb *sandbox) terminate() {}
func (sb *sandbox) close()     {}
