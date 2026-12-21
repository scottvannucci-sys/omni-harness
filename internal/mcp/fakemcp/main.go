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
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations,omitempty"`
}

func reply(id *json.Number, result any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	fmt.Println(string(b))
}

func main() {
	// sampling state: when a tools/call(sample) starts an LLM round trip we
	// must remember the ORIGINAL call id — replying to the sampling
	// request's id instead would drop the client's pending call (this bug
	// hung both sides; caught by TestSamplingRoundTrip)
	pendingSampleReplyID := ""
	pendingSampleCallID := ""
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
					Annotations: map[string]any{"title": "Echo", "readOnlyHint": true},
				},
				{
					Name:        "boom",
					Description: "Always fails with isError=true. For error-path testing.",
					InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
					Annotations: map[string]any{"readOnlyHint": false},
				},
				{
					Name:        "crash",
					Description: "Kills the server process. For reconnect testing.",
					InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
				},
				{
					Name:        "sample",
					Description: "Requests LLM sampling from the client and returns the sampled text.",
					InputSchema: json.RawMessage(`{"type":"object","properties":{"prompt":{"type":"string","description":"prompt to sample"}},"required":["prompt"]}`),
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
			case "sample":
				var a struct {
					Prompt string `json:"prompt"`
				}
				json.Unmarshal(p.Arguments, &a)
				// server→client request: sampling/createMessage; the original
				// tools/call id is stashed — the tool result answers THAT
				reqID := json.Number("9001")
				b, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0", "id": &reqID, "method": "sampling/createMessage",
					"params": map[string]any{
						"messages": []map[string]any{
							{"role": "user", "content": map[string]any{"type": "text", "text": a.Prompt}},
						},
						"maxTokens": 100,
					},
				})
				fmt.Println(string(b))
				pendingSampleReplyID = "9001"
				pendingSampleCallID = r.ID.String()
			default:
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": r.ID, "error": map[string]any{"code": -32602, "message": "unknown tool"}})
				fmt.Println(string(b))
			}
		default:
			if r.ID != nil && pendingSampleReplyID != "" && r.ID.String() == pendingSampleReplyID {
				// the client's sampling reply: answer the ORIGINAL tools/call
				callID := json.Number(pendingSampleCallID)
				pendingSampleReplyID = ""
				pendingSampleCallID = ""
				if r.Error == nil && r.Result != nil {
					var res struct {
						Content struct {
							Text string `json:"text"`
						} `json:"content"`
					}
					if json.Unmarshal(r.Result, &res) == nil && res.Content.Text != "" {
						reply(&callID, map[string]any{
							"content": []map[string]any{{"type": "text", "text": "sampled: " + res.Content.Text}},
						})
						continue
					}
				}
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": &callID, "error": map[string]any{"code": -32000, "message": "sampling unavailable or empty"}})
				fmt.Println(string(b))
				continue
			}
			if r.ID != nil {
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": r.ID, "error": map[string]any{"code": -32601, "message": "method not found: " + r.Method}})
				fmt.Println(string(b))
			}
		}
	}
}
