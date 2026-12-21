package engine

// Approval flow (ROADMAP v0.4, docs/specs/safety.md): approval-required
// tools suspend the turn until a human decides. The deny-list runs first
// (absolute). Approval modes then decide what skips asking: strict (only
// read-only lookups/user patterns), relaxed (default: plus curated dev
// workflows, per-segment trusted chains, and MCP readOnlyHint tools), or auto
// (never ask past the deny-list). Session grants and then the Approver decide
// everything else; headless runs without an approver refuse with guidance.
// Every refusal is a guidance tool result so the transcript stays recoverable
// and provider-valid (the tool message must exist for the assistant's tool_call).

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"strings"

	"omni-harness/internal/provider"
	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

// Decision is a human's answer to an approval request.
type Decision string

const (
	AllowOnce    Decision = "allow_once"
	AllowSession Decision = "allow_session"
	Deny         Decision = "deny"
)

// ApprovalRequest describes the action awaiting a decision.
type ApprovalRequest struct {
	Tool      string
	Summary   string // one-line args preview
	Path      string `json:",omitempty"` // file-modifying tools: target path
	Diff      string `json:",omitempty"` // file-modifying tools: what will change
	SessionID string `json:",omitempty"` // multi-session servers: which session asked
}

// Approver suspends the turn and returns a human decision. Implementations
// must honor ctx cancellation (interrupt while waiting).
type Approver interface {
	RequestApproval(ctx stdctx.Context, req ApprovalRequest) (Decision, error)
}

// autoApprover approves everything that reaches it (the deny-list has
// already run). Used for `omni run --auto-approve`.
type autoApprover struct{}

func (autoApprover) RequestApproval(stdctx.Context, ApprovalRequest) (Decision, error) {
	return AllowOnce, nil
}

// SetApprover installs the human-decision hook; nil keeps headless
// default-deny. SetAutoApprove bypasses asking (deny-list still applies).
func (e *Engine) SetApprover(a Approver) { e.approver = a }
func (e *Engine) SetAutoApprove()        { e.approver = autoApprover{} }

// ClearGrants drops all allow-for-session grants (new/resumed CLI session).
func (e *Engine) ClearGrants() {
	e.stateMu.Lock()
	e.grants = map[string]bool{}
	e.stateMu.Unlock()
}

// grantKey scopes an allow_session decision to the session that asked for
// it. A workspace Engine is shared by interactive tabs, workers, teammates,
// and detached sub-agents; a bare tool name would silently grant all of them
// approval-free commands until restart.
func grantKey(sessionID, toolName string) string {
	return sessionID + "\x00" + toolName
}

func (e *Engine) hasGrant(sessionID, toolName string) bool {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.grants[grantKey(sessionID, toolName)]
}

func (e *Engine) addGrant(sessionID, toolName string) {
	e.stateMu.Lock()
	if e.grants == nil {
		e.grants = map[string]bool{}
	}
	e.grants[grantKey(sessionID, toolName)] = true
	e.stateMu.Unlock()
}

// headlessDenial is the default refusal when no approver exists.
const headlessDenial = "Error: this action requires user approval, but no approver is available in headless mode — " +
	"run `omni chat` or `omni serve` to decide interactively, restart `omni run` with -auto-approve to allow commands without asking, " +
	"or set safety.approval_mode to auto for config-wide auto-approval (the deny-list still applies)."

// editReviewTools are file-modifying tools that safety.review_edits gates
// through the approval flow with a diff preview (v1.1).
var editReviewTools = map[string]bool{"write_file": true, "edit_file": true}

// policyGate decides whether a call may proceed. When the second return is
// true, the first value is the guidance text to record as the tool result
// (denied / refused) and the tool must not execute.
func (e *Engine) policyGate(ctx stdctx.Context, l Listener, sess *session.Session, call provider.ToolCall) (string, bool) {
	tool, ok := e.Tools.Get(call.Name)
	if !ok {
		return "", false // unknown-tool guidance handled by dispatch
	}
	if tools.PermissionFor(tool) != tools.PermApprovalRequired && !e.editReviewApplies(call.Name) {
		return "", false // read-only / workspace-write tools self-police
	}

	// Command-shaped gates apply only to the shell tool. An MCP/custom tool
	// whose arguments happen to contain a "command" field must not borrow the
	// shell deny/allow lists (it could otherwise auto-approve itself with
	// {"command":"dir"} or be denied as if it were a shell command).
	isCommand := call.Name == "run_command"

	// 1. deny-list is absolute (runs even with grants, allows, or auto-approve)
	if cmd := commandOf(call); isCommand && cmd != "" {
		if d := e.Tools.Env().DenyList(); d != nil {
			if pat, hit := d.Match(cmd); hit {
				return tools.DenialGuidance(cmd, pat), true
			}
		}
	}

	// 2. auto mode: after the absolute deny-list, never ask (deny-list still
	//    applies to every command, grant, allow pattern and review prompt).
	if mode := NormalizeApprovalMode(e.Cfg.ApprovalMode); mode == ApprovalModeAuto {
		return "", false
	}

	// 3. allow-list: user pre-approved shapes (v1.1), plus the curated
	//    built-in read-only list (v1.1, default on) — headless included.
	//    Relaxed mode adds curated dev workflows (strictly single commands
	//    for user regex patterns) and safe chains/pipelines whose every
	//    top-level segment is itself built-in trusted.
	if cmd := commandOf(call); isCommand && cmd != "" {
		if a := e.Tools.Env().AllowList(); a != nil && a.Match(cmd) {
			return "", false
		}
		if e.Cfg.DefaultAllowReadonly && tools.MatchBuiltinReadOnly(cmd) {
			return "", false
		}
		if NormalizeApprovalMode(e.Cfg.ApprovalMode) == ApprovalModeRelaxed &&
			tools.MatchRelaxedCommand(cmd, e.Cfg.DefaultAllowReadonly) {
			return "", false
		}
	}

	// 3b. relaxed mode trusts an MCP server's explicit readOnlyHint. Missing
	//     or false annotations keep the tool approval-required, and strict
	//     mode never consults the hint at all.
	if NormalizeApprovalMode(e.Cfg.ApprovalMode) == ApprovalModeRelaxed && tools.DeclaresReadOnly(tool) {
		return "", false
	}

	// 4. session grants
	if e.hasGrant(sess.ID, call.Name) {
		return "", false
	}

	// 5. headless default-deny
	if e.approver == nil {
		if e.editReviewApplies(call.Name) {
			return "Error: this file edit requires review (safety.review_edits is on), but no approver is available in headless mode — " +
				"use `omni chat` or `omni serve` to review the diff, or disable safety.review_edits.", true
		}
		return headlessDenial, true
	}

	// 6. ask the human (turn suspends here)
	if l != nil {
		l.ApprovalRequested(call.Name, argSummary(call))
	}
	req := ApprovalRequest{Tool: call.Name, Summary: argSummary(call), SessionID: sess.ID}
	if e.editReviewApplies(call.Name) {
		if path, diff, ok := tools.PreviewFor(call.Name, call.Args, e.Tools.Env()); ok {
			req.Path, req.Diff = path, diff
		}
	}
	dec, err := e.approver.RequestApproval(ctx, req)
	switch {
	case err != nil:
		return "Error: the turn was interrupted while awaiting approval — the action was NOT executed.", true
	case dec == AllowSession:
		e.addGrant(sess.ID, call.Name)
		return "", false
	case dec == AllowOnce:
		return "", false
	default: // deny, or any unrecognized answer
		return fmt.Sprintf("Error: the user declined this action (%s %s) — do not retry it; ask how they would like to proceed or choose a different approach.", call.Name, argSummary(call)), true
	}
}

// editReviewApplies: file-modifying tools go through approval with a diff
// when safety.review_edits is on (v1.1).
func (e *Engine) editReviewApplies(name string) bool {
	return e.Cfg.ReviewEdits && editReviewTools[name]
}

// commandOf extracts the command field from run_command-style arguments.
func commandOf(call provider.ToolCall) string {
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(call.Args, &a) != nil {
		return ""
	}
	return a.Command
}

func argSummary(call provider.ToolCall) string {
	s := strings.Join(strings.Fields(string(call.Args)), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
