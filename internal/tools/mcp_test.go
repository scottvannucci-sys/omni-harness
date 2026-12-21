package tools

import (
	stdctx "context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"omni-harness/internal/mcp"
)

func mcpTestClient(t *testing.T) *mcp.Client {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "fakemcp")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", exe, "../../internal/mcp/fakemcp")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake server: %v\n%s", err, out)
	}
	c, err := mcp.Start("fs", mcp.ServerConfig{Command: exe}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestRegisterMCPToolsNamespaced(t *testing.T) {
	reg := NewRegistry(NewEnv(t.TempDir(), 4096))
	client := mcpTestClient(t)
	restart := func() (*mcp.Client, error) { return mcpTestClient(t), nil }

	names, err := RegisterMCPTools(reg, "fs", client, restart)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 4 {
		t.Fatalf("registered = %v, want 4", names)
	}
	tool, ok := reg.Get("fs.echo")
	if !ok {
		t.Fatal("namespaced tool fs.echo missing from registry")
	}
	def := tool.Def()
	if !strings.HasPrefix(def.Name, "fs.echo") || !strings.Contains(def.Description, "[MCP:fs]") {
		t.Fatalf("def not namespaced/described: %+v", def)
	}
	// schema passed through from the server
	if !strings.Contains(string(def.Parameters), `"text"`) {
		t.Fatalf("inputSchema not passed through: %s", def.Parameters)
	}
	// fail closed: approval-required
	if PermissionFor(tool) != PermApprovalRequired {
		t.Fatal("MCP tools must be approval-required (fail closed)")
	}
	// Advisory MCP annotations are parsed but never change the permission
	// class; only relaxed mode consults an explicit readOnlyHint=true.
	if !DeclaresReadOnly(tool) {
		t.Fatal("fs.echo advertises annotations.readOnlyHint=true")
	}
	boom, _ := reg.Get("fs.boom")
	if PermissionFor(boom) != PermApprovalRequired || DeclaresReadOnly(boom) {
		t.Fatal("readOnlyHint=false must stay approval-required and not declare read-only")
	}
	crash, _ := reg.Get("fs.crash")
	if DeclaresReadOnly(crash) {
		t.Fatal("a missing annotations object must not declare read-only")
	}
	// exec through the adapter
	out, err := tool.Exec(stdctx.Background(), json.RawMessage(`{"text":"through the bridge"}`))
	if err != nil || !strings.Contains(out, "echo: through the bridge") {
		t.Fatalf("bridge exec failed: %v %q", err, out)
	}
}

func TestMCPToolErrorIsGuidance(t *testing.T) {
	reg := NewRegistry(NewEnv(t.TempDir(), 4096))
	client := mcpTestClient(t)
	restart := func() (*mcp.Client, error) { return mcpTestClient(t), nil }
	if _, err := RegisterMCPTools(reg, "fs", client, restart); err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get("fs.boom")
	_, err := tool.Exec(stdctx.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "reported an error") || !strings.Contains(err.Error(), "synthetic failure") {
		t.Fatalf("isError must surface as guidance: %v", err)
	}
}

func TestMCPReconnectAfterCrash(t *testing.T) {
	// the crash tool kills the server process; the NEXT call must
	// transparently reconnect (round 2) and succeed
	reg := NewRegistry(NewEnv(t.TempDir(), 4096))
	client := mcpTestClient(t)
	restarts := 0
	restart := func() (*mcp.Client, error) {
		restarts++
		return mcpTestClient(t), nil
	}
	if _, err := RegisterMCPTools(reg, "fs", client, restart); err != nil {
		t.Fatal(err)
	}

	crash, _ := reg.Get("fs.crash")
	echo, _ := reg.Get("fs.echo")

	// 1. crash the server: this call fails with guidance
	_, err := crash.Exec(stdctx.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "failed during the call") {
		t.Fatalf("crash call should fail with reconnect guidance, got: %v", err)
	}
	// 2. next use reconnects and succeeds
	out, err := echo.Exec(stdctx.Background(), json.RawMessage(`{"text":"after reconnect"}`))
	if err != nil || !strings.Contains(out, "echo: after reconnect") {
		t.Fatalf("reconnect path failed: %v %q", err, out)
	}
	if restarts != 1 {
		t.Fatalf("restarts = %d, want exactly 1", restarts)
	}
	// 3. subsequent calls reuse the new connection (no extra restarts)
	if _, err := echo.Exec(stdctx.Background(), json.RawMessage(`{"text":"again"}`)); err != nil {
		t.Fatalf("post-reconnect call failed: %v", err)
	}
	if restarts != 1 {
		t.Fatalf("restarts = %d after healthy reuse, want 1", restarts)
	}
}
