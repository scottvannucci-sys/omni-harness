package mcp

import (
	"fmt"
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
	if len(tools) != 4 {
		t.Fatalf("tools = %d, want 4", len(tools))
	}
	found := map[string]bool{}
	for _, tl := range tools {
		found[tl.Name] = true
		if len(tl.InputSchema) == 0 {
			t.Errorf("tool %q has no inputSchema", tl.Name)
		}
	}
	for _, want := range []string{"echo", "boom", "crash", "sample"} {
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

func TestSamplingRoundTrip(t *testing.T) {
	c := fakeServerStart(t)
	c.SetSampler(func(req SampleRequest) (string, error) {
		if len(req.Messages) == 0 || req.Messages[0].Text == "" {
			t.Errorf("sampler got empty messages: %+v", req)
		}
		if req.MaxTokens != 100 {
			t.Errorf("maxTokens = %d, want 100 (server's request honored)", req.MaxTokens)
		}
		return "sampled: " + req.Messages[0].Text, nil
	})

	res, err := c.CallTool("sample", []byte(`{"prompt":"hello sampler"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Text, "sampled: hello sampler") {
		t.Fatalf("sampling round trip failed: %+v", res)
	}
}

func TestSamplingRefusedWhenNotEnabled(t *testing.T) {
	c := fakeServerStart(t) // no SetSampler: fail closed
	// contract: the refusal surfaces as a JSON-RPC error on the tools/call
	// (the fake server then maps it to a tool error) — the call fails fast,
	// nothing hangs, the connection stays usable
	_, err := c.CallTool("sample", []byte(`{"prompt":"hello"}`))
	if err == nil || !strings.Contains(err.Error(), "sampling unavailable") {
		t.Fatalf("sampling refusal must error promptly and clearly: %v", err)
	}
	// connection still healthy afterwards
	res, err := c.CallTool("echo", []byte(`{"text":"still alive"}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, "still alive") {
		t.Fatalf("connection must survive a refused sampling: %v %+v", err, res)
	}
}

func TestConcurrentCallsWriteSafely(t *testing.T) {
	// the write mutex must keep interleaved requests on separate lines even
	// when several calls are in flight at once (sub-agents do this)
	c := fakeServerStart(t)
	done := make(chan error, 8)
	for i := 0; i < 8; i++ {
		i := i
		go func() {
			res, err := c.CallTool("echo", []byte(`{"text":"concurrent-`+fmt.Sprint(i)+`"}`))
			if err != nil {
				done <- err
				return
			}
			if !strings.Contains(res.Text, fmt.Sprintf("echo: concurrent-%d", i)) {
				done <- fmt.Errorf("mangled reply: %q", res.Text)
				return
			}
			done <- nil
		}()
	}
	for i := 0; i < 8; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
