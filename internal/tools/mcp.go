package tools

// MCP bridge (v1.1): MCP server tools register into the omni registry as
// namespaced adapters ("server.toolname"). JSON schema passes through;
// results map back through our guidance rules; every MCP tool is
// approval-required — fail closed (docs/specs/mcp.md).

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"strings"

	"omni-harness/internal/mcp"
	"omni-harness/internal/provider"
)

// MCPTool adapts one MCP tool.
type MCPTool struct {
	Server string
	Tool   mcp.Tool
	client *mcp.Client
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

func (t MCPTool) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	res, err := t.client.CallTool(t.Tool.Name, raw)
	if err != nil {
		// server gone or call rejected: guidance, not a stack trace
		return "", fmt.Errorf("MCP server %q failed: %v — the server may have crashed; tell the user, or continue without this tool", t.Server, err)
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

// RegisterMCPTools registers every tool from one server into the registry.
// Returns the registered names (server.tool).
func RegisterMCPTools(reg *Registry, server string, client *mcp.Client) ([]string, error) {
	tools, err := client.ListTools()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, t := range tools {
		if t.Name == "" {
			continue
		}
		if err := reg.Register(MCPTool{Server: server, Tool: t, client: client}); err != nil {
			return names, err
		}
		names = append(names, server+"."+t.Name)
	}
	return names, nil
}
