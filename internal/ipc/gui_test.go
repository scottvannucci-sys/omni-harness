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

func TestGUIShellMarkup(t *testing.T) {
	for _, want := range []string{`id="side"`, `id="openList"`, `id="recentList"`, `id="toolsList"`, `id="mcpList"`, `class="meterwrap"`, `mdToHtml`, `id="modalWrap"`, `gearBtn`, `gearTop`, `id="sideScroll"`, `paneGeneral`, `settings.get`, `row.you`, `row.ai`, `omni v`, `id="modelSel"`, `settings.useModelProfile`, `settings.addModelProfile`} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("GUI shell missing %s", want)
		}
	}
	// regression (found in the field): boot() must never write textContent
	// to #sideFoot — that wipes the gear button inside it
	if strings.Contains(indexHTML, "sideFoot.textContent") {
		t.Error("boot() writes sideFoot.textContent — this erases the gear button at page load")
	}
	if !strings.Contains(indexHTML, "footText.textContent") {
		t.Error("version must be written into #footText, not #sideFoot")
	}
}
