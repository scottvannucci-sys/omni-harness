package tools

// MCP bridge (v1.1, round 2 adds reconnect-with-backoff): MCP server tools
// register into the omni registry as namespaced adapters ("server.tool").
// JSON schema passes through; results map back through our guidance rules;
// every MCP tool is approval-required — fail closed (docs/specs/mcp.md);
// relaxed approval mode may honor an explicit annotations.readOnlyHint=true,
// while strict mode and missing/false hints keep every call gated.
// If the server process dies, the next use reconnects (capped attempts),
// so a crash degrades to one failed call, not a dead toolset.

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"omni-harness/internal/mcp"
	"omni-harness/internal/provider"
)

// mcpConn is the shared, reconnecting connection state for one server.
type mcpConn struct {
	name     string
	mu       sync.Mutex
	client   *mcp.Client
	restarts int
	start    func() (*mcp.Client, error)
}

const (
	mcpMaxRestarts = 3
	// exponential: 500ms, 1s, 2s
	mcpRestartBase = 500 * time.Millisecond
)

// live returns a live client, reconnecting if the process died.
func (c *mcpConn) live() (*mcp.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil && c.client.Alive() {
		return c.client, nil
	}
	if c.client != nil {
		c.client.Close()
		c.client = nil
	}
	var lastErr error
	for attempt := 0; attempt < mcpMaxRestarts; attempt++ {
		if attempt > 0 {
			time.Sleep(mcpRestartBase << uint(attempt-1))
		}
		client, err := c.start()
		if err == nil {
			c.client = client
			c.restarts++
			return client, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("could not reconnect after %d attempts: %v — the server process keeps failing; check its stderr log (.omni/mcp-%s.log)", mcpMaxRestarts, lastErr, c.name)
}

// MCPTool adapts one MCP tool over a shared connection.
type MCPTool struct {
	Server string
	Tool   mcp.Tool
	conn   *mcpConn
}

func (t MCPTool) Def() provider.ToolDef {
	name := t.Server + "." + t.Tool.Name
	schema := t.Tool.InputSchema
	if len(schema) == 0 {
		schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return provider.ToolDef{
		Name:        name,
		Description: fmt.Sprintf("[MCP:%s] %s", t.Server, firstSentence(t.Tool.Description)),
		Parameters:  schema,
	}
}

func (t MCPTool) PermLevel() Permission { return PermApprovalRequired } // fail closed

// ReadOnlyHinted reports the server's explicit MCP annotations.readOnlyHint.
// It never changes the tool's permission class: strict mode still asks for
// every MCP call; relaxed mode may skip the prompt for an explicit true.
func (t MCPTool) ReadOnlyHinted() bool {
	return t.Tool.Annotations != nil &&
		t.Tool.Annotations.ReadOnlyHint != nil &&
		*t.Tool.Annotations.ReadOnlyHint
}

func (t MCPTool) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	client, err := t.conn.live()
	if err != nil {
		return "", fmt.Errorf("MCP server %q is unavailable: %v — its tools are offline; tell the user or continue without them", t.Server, err)
	}
	res, err := client.CallToolContext(ctx, t.Tool.Name, raw)
	if err != nil {
		// the call may have killed the server (or it died mid-call): the
		// next use reconnects; this call is guidance
		return "", fmt.Errorf("MCP server %q failed during the call: %v — the harness will try to reconnect on the next use; tell the user if this keeps failing", t.Server, err)
	}
	if res.IsError {
		text := res.Text
		if text == "" {
			text = "(no error detail provided)"
		}
		return "", fmt.Errorf("MCP tool %s reported an error: %s — adjust the arguments or skip this step", t.Tool.Name, text)
	}
	text := strings.TrimSpace(res.Text)
	if text == "" {
		return "(the tool returned no output)", nil
	}
	return text, nil
}

func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "MCP tool"
	}
	if i := strings.IndexAny(s, ".\n"); i > 0 && i < 200 {
		return s[:i]
	}
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// RegisterMCPTools registers every tool from one server into the registry,
// sharing one reconnecting connection. Returns registered names
// (server.tool).
func RegisterMCPTools(reg *Registry, server string, client *mcp.Client, restart func() (*mcp.Client, error)) ([]string, error) {
	tools, err := client.ListTools()
	if err != nil {
		return nil, err
	}
	conn := &mcpConn{name: server, client: client, start: restart}
	var names []string
	for _, t := range tools {
		if t.Name == "" {
			continue
		}
		if err := reg.Register(MCPTool{Server: server, Tool: t, conn: conn}); err != nil {
			return names, err
		}
		names = append(names, server+"."+t.Name)
	}
	return names, nil
}
