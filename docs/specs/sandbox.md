# Spec: OS sandboxing

Target milestone: v1.1 (advanced-arc item 4). Owners: `internal/tools/sandbox*`,
`cmd/omni` (config/doctor), docs. Design-first: the threat model decides what
we build, and — more importantly — what we honestly do **not** claim.

## 1. Threat model

**Defended (this round):**

- **Runaway / orphaned process trees.** A model-issued command that spawns
  children which outlive it (`start /b`, background servers, fork bombs) has
  no bounded lifetime today. After this round, every `run_command` process
  tree lives inside a Job Object: when the command completes or the user
  kills the job, the OS reaps the whole tree — not just the direct child.
- **Uncontrolled resource consumption.** Each sandboxed process gets a
  memory cap (default 2 GiB per process, configurable); a runaway build or
  generator can no longer consume the machine unbounded.
- **Process-lifetime ambiguity.** Kill semantics become total: `job_kill`
  and turn interrupts terminate the job, which is definitionally the whole
  tree.

**Explicitly NOT defended yet (recorded honestly):**

- A **determined adversary** reading arbitrary files or exfiltrating via the
  network *through the shell*. The shell runs with the user's full token;
  the Job Object controls lifetime/resources, not file/network permissions.
  (Restricted tokens / AppContainer could add this — deliberately deferred;
  see §5.)
- Prompt-injection chains that convince the *user* to approve something
  harmful — the approval UI with diffs remains the boundary there.

## 2. Layering (defense in depth)

| Layer | Mechanism | Status |
|---|---|---|
| Policy | deny-list (absolute) → allow patterns → built-in read-only list → approvals | shipped v0.4–v1.1 |
| Path confinement | file tools resolve inside the workspace; outside = refuse | shipped v0.0 |
| **OS process boundary** | **Job Object per command: kill-on-close + memory cap** | **this round** |
| OS permission boundary | restricted token / AppContainer for shell children | future (§5) |

The layers are independent: the policy gate stays the primary boundary; the
Job Object is defense-in-depth that never weakens a prompt (sandboxed or
not, the same approvals apply).

## 3. Implementation (Windows, zero new dependencies)

- One Job Object per `run_command` execution (foreground and background
  jobs alike): `CreateJobObjectW` → `SetInformationJobObjectW`
  (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` + per-process memory limit via
  `JOBOBJECT_EXTENDED_LIMIT_INFORMATION`) → `AssignProcessToJobObject`
  after `cmd.Start()`.
- **Kill-on-close semantics**: the job handle is held while the command
  runs; after `Wait()` returns (or `job_kill`/interrupt fires
  `TerminateJobObject`), the handle closes and the OS kills anything still
  in the tree.
- **Graceful degradation**: if assignment fails (parent already in an
  incompatible job — some shells/CI do this), the command runs unsandboxed
  and a note goes to the tool's stderr log; the policy gate is unaffected.
  Modern Windows 8+ supports nested jobs, so this is rare.
- **Zero-dependency stance preserved**: the four syscalls are hand-rolled
  via `syscall.NewLazyDLL` — no new module, vendored tree, or cgo.
- Non-Windows builds get a documented stub (`//go:build !windows`); the
  POSIX equivalent (process groups + `setrlimit`) is future work — the
  harness's primary target is Windows.

## 4. Configuration

```json
{ "safety": { "sandbox": true, "max_process_memory_mb": 2048 } }
```

Default **on** (defense-in-depth should not be opt-in); `OMNI_SANDBOX=0`
disables entirely; `max_process_memory_mb: 0` = no memory cap (lifetime
control remains). `omni doctor` shows the sandbox state.

## 5. Future: the permission boundary

Restricted-token or AppContainer execution for shell children would add
filesystem/network denial at the OS layer. Deferred because: (a) the win is
marginal for a single-user local tool whose real boundary is the approval
prompt, (b) restricted tokens break large classes of legitimate commands
(toolchains, package managers), producing constant friction of exactly the
kind this project spent v1.1 removing, and (c) the honest failure mode of a
mis-configured permission sandbox (silent command breakage) is worse than a
clear approval prompt. Revisit only if omni gains a multi-user or
untrusted-workload story.
