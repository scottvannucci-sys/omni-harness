package ipc

import (
	"strings"
	"testing"
)

// uiFake wraps the shared fakeHandler with the UIToolsInfo capability.
type uiFake struct{ *fakeHandler }

func (f *uiFake) UIToolsInfo() UIToolsPayload {
	return UIToolsPayload{
		Tools: []UITool{{Name: "read_file", Perm: "readonly"}, {Name: "run_command", Perm: "approval-required"}},
		MCP:   []UIMCPServer{{Name: "demo", Tools: 3, Sampling: true}},
	}
}

func TestRenderIndexInjectsCatalog(t *testing.T) {
	tr := NewHTTPTransport(&uiFake{&fakeHandler{}})
	page := tr.renderIndex()
	if strings.Contains(page, "__OMNI_TOOLS_JSON__") {
		t.Fatal("placeholder must be replaced")
	}
	for _, want := range []string{`"name":"read_file"`, `"perm":"readonly"`, `"name":"demo"`, `"sampling":true`} {
		if !strings.Contains(page, want) {
			t.Errorf("injected catalog missing %s", want)
		}
	}
	// the consumer must read the injected value, not the fallback
	if !strings.Contains(page, "window.__OMNI_TOOLS__ = ") {
		t.Fatal("injection script missing")
	}
}

func TestRenderIndexWithoutCapabilityDefaults(t *testing.T) {
	tr := NewHTTPTransport(&fakeHandler{})
	page := tr.renderIndex()
	if strings.Contains(page, "__OMNI_TOOLS_JSON__") {
		t.Fatal("placeholder must be replaced even without the capability")
	}
	if !strings.Contains(page, `"tools":[]`) || !strings.Contains(page, `"mcp":[]`) {
		t.Fatal("default empty dataset expected")
	}
}

func TestGUIActivityModel(t *testing.T) {
	// polish 3: tool plumbing collapses into a per-turn activity line, and
	// the page shows a running indicator; the old noisy rows are gone
	for _, want := range []string{"activityEnsure", "activityStart", "finalizeActivity", "details.act", "stateChip", "fmtDur", "fmtTok"} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("activity model missing %s", want)
		}
	}
	if strings.Contains(indexHTML, "'new session ' + res.sessionId") {
		t.Error("new-session id row still rendered — that is model-facing noise")
	}
	if !strings.Contains(indexHTML, "p.reason !== 'done'") {
		t.Error("successful turns must not print a bookkeeping row")
	}
}

func TestGUIReplayUsesActivityCollapse(t *testing.T) {
	// field report: session REPLAY (auto-resume of a worker's session) still
	// dumped every tool result as its own full row — renderSnapshot never
	// got the activity-collapse grammar
	for _, want := range []string{"⚙ tool activity", "repAdd(m)", "m.toolName"} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("replay collapse missing %s", want)
		}
	}
	// the old replay row for tool messages must be gone
	if strings.Contains(indexHTML, "? '     omni' : '    tool'") {
		t.Error("renderSnapshot still renders tool messages as plain rows")
	}
	// the mid-turn burst close must properly finalize (the broken
	// `v.act.open = false` left the block stuck in its working animation)
	if strings.Contains(indexHTML, "v.act.open = false") {
		t.Error("stream() uses the broken open-flag pattern — use finalizeActivity")
	}
	if !strings.Contains(indexHTML, "finalizeActivity(v, '')") {
		t.Error("stream() must finalize the activity block when assistant text starts")
	}
}

func TestGUIComposerToolbar(t *testing.T) {
	// the model dropdown must ALWAYS be populated with the current model —
	// hiding it when no profiles exist made the model look unconfigured
	// (found in the field); thinking dropdown + spawn button live beside it
	if strings.Contains(indexHTML, "modelSel.style.display") {
		t.Error("model dropdown must never hide itself — the current model is an active choice")
	}
	for _, want := range []string{`id="thinkSel"`, `thinking: low`, `thinking: high`, `id="spawnBtn"`, `agent.spawn`, `presetTask`, `saved ✓`} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("composer toolbar missing %s", want)
		}
	}
	// the preset form must be self-contained — the first version stole the
	// task from the composer (hidden behind the modal), so saves silently
	// did nothing (field report)
	if strings.Contains(indexHTML, "const task = input.value.trim()") {
		t.Error("preset save still steals the task from the composer — the form must own its textarea")
	}
}

func TestGUIShellMarkup(t *testing.T) {
	for _, want := range []string{
		`id="side"`, `id="openList"`, `id="recentList"`, `id="projList"`,
		`id="modalWrap"`, `gearTop`, `id="sideScroll"`,
		`paneGeneral`, `paneAgents`, `paneTools`, `paneMCP`, `paneSafety`,
		`settings.get`, `row.you`, `row.ai`, `omni v`,
		`id="modelSel"`, `settings.useModelProfile`, `settings.addModelProfile`,
		`toolSearch`, `mdcopy`, `mdlang`, `textarea id="in"`, `shift+enter`,
		`spendChip`, `id="spendFoot"`, `reviewBadge`, `id="boardPane"`,
		`function toast`, `bcard b-`, `id="presetSel"`, `settings.setAgentConfig`,
		`settings.addAgentPreset`, `renderAgents`,
	} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("GUI shell missing %s", want)
		}
	}
	// the sidebar must NOT carry the dead tools/mcp lists anymore (they live
	// in the settings modal; DECISIONS #36)
	for _, gone := range []string{`id="toolsList"`, `id="mcpList"`, `class="toolscroll"`} {
		if strings.Contains(indexHTML, gone) {
			t.Errorf("sidebar still contains %s — move it to the settings modal", gone)
		}
	}
	// regression (found in the field): boot() must never write textContent
	// to the footer container — that wipes any buttons inside it
	if strings.Contains(indexHTML, "sideFoot.textContent") {
		t.Error("boot() writes footer textContent — this erases footer children at page load")
	}
	if !strings.Contains(indexHTML, "footText.innerHTML") {
		t.Error("version must be written into #footText")
	}
	// regression (polish 3, field report): a `\\'` escape inside a JS
	// single-quoted string is an escaped backslash + string TERMINATOR —
	// one SyntaxError kills the whole script and the GUI shows
	// "connecting…" forever. The embedded page must never contain one.
	if strings.Contains(indexHTML, `\\'`) {
		t.Error("indexHTML contains a backslash-quote escape — this is a JS syntax error that dead-loads the entire GUI")
	}
}

func TestGUIWebUIAccessibilityAndResponsiveShell(t *testing.T) {
	for _, want := range []string{
		`<html lang="en">`, `name="viewport"`, `@media (max-width:900px)`, `@media (max-width:640px)`,
		`@media (prefers-reduced-motion: reduce)`, `--faint:#8b8b96`, `outline:2px solid var(--accent)`,
		`id="menuBtn"`, `id="sideBackdrop"`, `aria-controls="side"`, `aria-expanded="false"`,
		`role="dialog" aria-modal="true" aria-labelledby="settingsTitle"`, `aria-label="Close settings"`,
		`role="tablist"`, `role="tabpanel"`, `role="alertdialog"`, `Allow for session`,
		`id="stateText"`, `aria-label="Message omni"`, `aria-label="Thinking effort"`,
	} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("accessible/responsive shell missing %s", want)
		}
	}
	// Invalid shorthand font declarations were silently dropped by browsers.
	for _, bad := range []string{"font:10px inherit", "font:12px inherit"} {
		if strings.Contains(indexHTML, bad) {
			t.Errorf("invalid CSS font shorthand remains: %s", bad)
		}
	}
}

func TestGUIWebUIRunningStateStopAndBoardPolish(t *testing.T) {
	for _, want := range []string{
		"function syncRunningUI()", "interruptActive()", "turn.interrupt",
		"sendBtn.textContent = running ? '■ stop' : 'send'", "v.running = !!(res.snapshot && res.snapshot.running)",
		"v.el.className = 'logview' + (sid === id ? ' active' : '')", "syncRunningUI();",
		"if (v.running) return;", "input.value = text; autoGrow();",
		"function renderEmptyState(sid)", "What should we work on?", "prompt-chip",
		"function sessionLabel(sid)", "const sessionTitles = {}",
		"document.getElementById('frow').style.display = boardMode ? 'none' : ''",
		"setBoardStatus(", "c.notes", "bnote-item", "retry worker", "boardStatus",
	} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("web UI behavior wiring missing %s", want)
		}
	}
	// Worker completion must no longer clear the global chip unconditionally;
	// the active view's running flag drives it instead.
	if strings.Contains(indexHTML, "stateChip.classList.remove('on');\n      renderRecent();") {
		t.Error("turn.complete still clears stateChip globally instead of syncing the active session")
	}
	// Board toolbar is hidden in Board mode; chat composer already hidden.
	if !strings.Contains(indexHTML, "document.getElementById('frow').style.display = boardMode ? 'none' : '';") {
		t.Error("chat-only #frow toolbar still visible in Board mode")
	}
}

func TestGUIProjectSidebarAddAndReviewBadge(t *testing.T) {
	for _, want := range []string{
		`id="addProjectBtn"`, `aria-controls="projectAdd"`, `id="projectAdd"`,
		`id="projectName"`, `id="projectPath"`, `id="projectSave"`, `id="projectCancel"`,
		`id="projectErr"`, `id="projectFeedback"`, `add &amp; switch`,
		"function updateReviewBadgeEl(badge)", "badge.hidden = !n;", "function submitNewProject()",
		"settings.addProject", "await refreshCatalog();", "await switchWorkspace(name, null);",
		"b.dataset.project = pr.name;", "reviewCount = inReview.length;",
		"reviewCount = 0;", "if (reviewCount > 0) { closeSidebar(); setPane('board'); }",
		"await refreshCatalog();\n    await refreshBoardBadges();\n    renderSidebar();",
	} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("project sidebar wiring missing %s", want)
		}
	}
	// An empty review count used to leave an outlined empty pill on the active project.
	if strings.Contains(indexHTML, "badgeEl.textContent = inReview.length || ''") {
		t.Error("review badge still renders an empty pill for a zero count")
	}
	// Both the Settings modal and the sidebar use the same persistence RPC;
	// adding from the sidebar must refresh the live catalog before switching.
	if !strings.Contains(indexHTML, "async function switchWorkspace(name, btn)") {
		t.Error("sidebar workspace switching is not centralized for add-and-switch flow")
	}
}
