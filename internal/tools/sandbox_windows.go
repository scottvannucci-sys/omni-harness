//go:build windows

package tools

// OS process sandbox (docs/specs/sandbox.md, v1.1 arc 4): every
// run_command process tree lives in a Job Object — kill-on-close reaps
// spawned children when the command completes or is killed, and a
// per-process memory cap bounds runaway allocation. Hand-rolled stdlib
// syscalls: the harness keeps its zero-dependency principle.

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	jobObjectExtendedLimitInfo = 9 // JobObjectExtendedLimitInformation
	jobLimitKillOnJobClose     = 0x00002000
	jobLimitProcessMemory      = 0x00000100
)

type ioCounters struct {
	ReadOperationCount  uint64
	ReadTransferCount   uint64
	WriteOperationCount uint64
	WriteTransferCount  uint64
	OtherOperationCount uint64
	OtherTransferCount  uint64
}

type jobBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobExtendedLimitInformation struct {
	Basic                 jobBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	modkernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = modkernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = modkernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modkernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = modkernel32.NewProc("TerminateJobObject")
	procOpenProcess              = modkernel32.NewProc("OpenProcess")
	procIsProcessInJob           = modkernel32.NewProc("IsProcessInJob")
)

var procNtResumeProcess = syscall.NewLazyDLL("ntdll.dll").NewProc("NtResumeProcess")

const processSetQuotaOrTerminate = 0x0101 // PROCESS_SET_QUOTA | PROCESS_TERMINATE

// resumeChild resumes a child created with CREATE_SUSPENDED:
// OpenProcess(PROCESS_SUSPEND_RESUME) → NtResumeProcess(handle).
const processSuspendResume = 0x0800

func resumeChild(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	h, _, _ := procOpenProcess.Call(processSuspendResume, 0, uintptr(cmd.Process.Pid))
	if h == 0 {
		return // nothing more we can do; Start's Wait will still work
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	procNtResumeProcess.Call(h)
}

// sandbox owns one Job Object handle.
type sandbox struct {
	handle syscall.Handle
}

// startSandbox creates the Job Object and assigns the process (by PID —
// the child's handle is not exported). maxMemMB <= 0 means no memory cap.
func startSandbox(pid int, maxMemMB int) (*sandbox, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return nil, fmt.Errorf("CreateJobObjectW: %v", err)
	}
	sb := &sandbox{handle: syscall.Handle(h)}

	info := jobExtendedLimitInformation{}
	info.Basic.LimitFlags = jobLimitKillOnJobClose
	if maxMemMB > 0 {
		info.Basic.LimitFlags |= jobLimitProcessMemory
		info.ProcessMemoryLimit = uintptr(maxMemMB) << 20
	}
	r1, _, err := procSetInformationJobObject.Call(
		uintptr(sb.handle),
		jobObjectExtendedLimitInfo,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		sb.close()
		return nil, fmt.Errorf("SetInformationJobObject: %v", err)
	}
	hProc, _, err := procOpenProcess.Call(processSetQuotaOrTerminate, 0, uintptr(pid))
	if hProc == 0 {
		sb.close()
		return nil, fmt.Errorf("OpenProcess(%d): %v", pid, err)
	}
	defer syscall.CloseHandle(syscall.Handle(hProc))
	r1, _, err = procAssignProcessToJobObject.Call(uintptr(sb.handle), hProc)
	if r1 == 0 {
		sb.close()
		return nil, fmt.Errorf("AssignProcessToJobObject: %v", err)
	}
	return sb, nil
}

// terminate kills every process in the job (the whole tree).
func (sb *sandbox) terminate() {
	procTerminateJobObject.Call(uintptr(sb.handle), 1)
}

// close closes the job handle; with KILL_ON_JOB_CLOSE the OS reaps any
// process still in the tree.
func (sb *sandbox) close() {
	syscall.CloseHandle(sb.handle)
}

// prepareCommand marks a command for sandboxed creation: CREATE_SUSPENDED
// (assign before it can spawn escapees) with CREATE_BREAKAWAY_FROM_JOB so
// assignment works even if an outer job exists. Call before cmd.Start().
func prepareCommand(cmd *exec.Cmd, enabled bool) {
	if !enabled || cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags = 0x10000000 | 0x4 // CREATE_BREAKAWAY_FROM_JOB | CREATE_SUSPENDED
}

// sandboxFor assigns the freshly started (still suspended) command to a new
// Job Object, then resumes it. Nil + nil = disabled; nil + error = degraded
// (the child is resumed unsandboxed; the policy gate remains primary).
func sandboxFor(cmd *exec.Cmd, enabled bool, maxMemMB int) (*sandbox, error) {
	if !enabled || cmd == nil || cmd.Process == nil {
		resumeChild(cmd)
		return nil, nil
	}
	sb, err := startSandbox(cmd.Process.Pid, maxMemMB)
	resumeChild(cmd) // in both paths: never leave a suspended child behind
	if err != nil {
		return nil, err
	}
	return sb, nil
}
