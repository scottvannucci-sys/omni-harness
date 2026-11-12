package mcp

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeServerStart compiles+runs the in-repo fake MCP server over stdio.
func fakeServerStart(t *testing.T) *Client {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "fakemcp")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", exe, "../../internal/mcp/fakemcp")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake server failed: %v\n%s", err, out)
	}
	c, err := Start("fake", ServerConfig{Command: exe}, os.Stderr)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestHandshakeListAndCall(t *testing.T) {
	c := fakeServerStart(t)

	tools, err := c.ListTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 3 {
		t.Fatalf("tools = %d, want 3", len(tools))
	}
	found := map[string]bool{}
	for _, tl := range tools {
		found[tl.Name] = true
		if len(tl.InputSchema) == 0 {
			t.Errorf("tool %q has no inputSchema", tl.Name)
		}
	}
	for _, want := range []string{"echo", "boom", "crash"} {
		if !found[want] {
			t.Errorf("missing tool %q", want)
		}
	}

	res, err := c.CallTool("echo", []byte(`{"text":"hello mcp"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Text, "echo: hello mcp") {
		t.Fatalf("echo result wrong: %+v", res)
	}
}

func TestCallToolIsErrorMaps(t *testing.T) {
	c := fakeServerStart(t)
	res, err := c.CallTool("boom", []byte(`{}`))
	if err != nil {
		t.Fatalf("isError=true must be a normal result: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text, "synthetic failure") {
		t.Fatalf("boom result wrong: %+v", res)
	}
}

func TestServerCrashIsGuidance(t *testing.T) {
	c := fakeServerStart(t)
	_, err := c.CallTool("crash", []byte(`{}`))
	if err == nil {
		t.Fatal("call after crash must error")
	}
	// subsequent calls fail fast with a clean message (no hang)
	deadline := time.Now().Add(5 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		_, last = c.CallTool("echo", []byte(`{"text":"x"}`))
		if last != nil && strings.Contains(last.Error(), "not running") {
			return // pass
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("post-crash calls must fail fast with 'not running', got: %v", last)
}
