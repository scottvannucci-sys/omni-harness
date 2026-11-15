package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// httpTestServer is a minimal streamable-HTTP MCP server for tests: plain
// JSON responses (the SSE path is exercised by the response-type branch).
func httpTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     *json.Number    `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		reply := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		}
		switch req.Method {
		case "initialize":
			reply(map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "http-test", "version": "0.1"},
			})
		case "notifications/initialized":
			reply(map[string]any{})
		case "tools/list":
			reply(map[string]any{"tools": []map[string]any{
				{"name": "ping", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
			}})
		case "tools/call":
			reply(map[string]any{"content": []map[string]any{{"type": "text", "text": "pong over http"}}})
		default:
			if req.ID != nil {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found: " + req.Method}})
			}
		}
	}))
}

func TestHTTPTransportHandshakeListCall(t *testing.T) {
	srv := httpTestServer(t)
	defer srv.Close()

	c, err := StartHTTP("remote", srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	tools, err := c.ListTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "ping" {
		t.Fatalf("tools = %+v", tools)
	}
	if !c.Alive() {
		t.Fatal("http client must report alive")
	}
	res, err := c.CallTool("ping", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Text, "pong over http") {
		t.Fatalf("call result wrong: %+v", res)
	}
}

func TestHTTPTransportUnreachableIsActionable(t *testing.T) {
	_, err := StartHTTP("dead", "http://127.0.0.1:9/rpc", nil)
	if err == nil || !strings.Contains(err.Error(), "initialize with") {
		t.Fatalf("unreachable endpoint must fail at handshake with guidance: %v", err)
	}
}

func TestHTTPTransportHeadersAndSSEResponses(t *testing.T) {
	// a server that replies in SSE framing (data: lines) — the parser must
	// handle it; also asserts custom headers reach the server
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var req struct {
			ID  *json.Number `json:"id"`
			Res string       `json:"result"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[]}}\n\n", req.ID)
	}))
	defer srv.Close()

	c, err := StartHTTP("sse", srv.URL, map[string]string{"Authorization": "Bearer test-key"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if gotAuth != "Bearer test-key" {
		t.Fatalf("custom headers not sent: %q", gotAuth)
	}
	if _, err := c.ListTools(); err != nil {
		t.Fatal(err)
	}
}
