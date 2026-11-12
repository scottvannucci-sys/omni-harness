// Command fake-mcp-server is an in-repo MCP server used by the conformance
// tests: spawn it with `go run ./internal/mcp/fakemcp` and drive it over
// stdio. Implements initialize, tools/list, tools/call (echo + crash) and
// the initialized notification — the minimal 2024-11-05 surface.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type req struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *json.Number    `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func reply(id *json.Number, result any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	fmt.Println(string(b))
}

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var r req
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch r.Method {
		case "initialize":
			reply(r.ID, map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "fake", "version": "0.1"},
			})
		case "notifications/initialized":
			// notification: no reply
		case "tools/list":
			reply(r.ID, map[string]any{"tools": []tool{
				{
					Name:        "echo",
					Description: "Echoes the provided text back. Use for testing.",
					InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"text to echo"}},"required":["text"]}`),
				},
				{
					Name:        "boom",
					Description: "Always fails with isError=true. For error-path testing.",
					InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
				},
				{
					Name:        "crash",
					Description: "Kills the server process. For reconnect testing.",
					InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
				},
			}})
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			json.Unmarshal(r.Params, &p)
			switch p.Name {
			case "echo":
				var a struct {
					Text string `json:"text"`
				}
				json.Unmarshal(p.Arguments, &a)
				reply(r.ID, map[string]any{
					"content": []map[string]any{{"type": "text", "text": "echo: " + a.Text}},
				})
			case "boom":
				reply(r.ID, map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "synthetic failure for tests"}},
				})
			case "crash":
				os.Exit(7)
			default:
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": r.ID, "error": map[string]any{"code": -32602, "message": "unknown tool"}})
				fmt.Println(string(b))
			}
		default:
			if r.ID != nil {
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": r.ID, "error": map[string]any{"code": -32601, "message": "method not found: " + r.Method}})
				fmt.Println(string(b))
			}
		}
	}
}
