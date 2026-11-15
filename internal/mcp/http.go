package mcp

// HTTP transport (v1.1 connectivity round): connect to remote MCP servers
// over streamable HTTP — POST JSON-RPC to a URL, accept either a plain
// JSON response or an SSE stream carrying the reply. No child process;
// the same *Client surface (ListTools/CallTool/Alive/Close) is served by
// callHTTP instead of the stdio pipe. Config: mcp.servers.<name>.url.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// StartHTTP connects to a remote MCP server: performs the initialize
// handshake over HTTP and returns a ready Client (httpMode).
func StartHTTP(name, url string, headers map[string]string) (*Client, error) {
	c := &Client{
		name:     name,
		httpMode: true,
		httpURL:  url,
		hc:       &http.Client{},
		headers:  headers,
		pending:  map[int]chan rpcReply{},
		closed:   make(chan struct{}),
	}
	if _, err := c.callHTTP("initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "omni-harness", "version": "1.1"},
	}); err != nil {
		return nil, fmt.Errorf("mcp: initialize with %q over HTTP failed: %v", name, err)
	}
	return c, nil
}

// callHTTP posts one JSON-RPC request and extracts the reply — from either
// a single JSON body or an SSE stream (data: lines).
func (c *Client) callHTTP(method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()
	reqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	})
	req, err := http.NewRequest("POST", c.httpURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %v", c.httpURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, c.httpURL, strings.TrimSpace(string(body)))
	}
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var f struct {
				ID     *json.Number    `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *RPCError       `json:"error"`
			}
			if json.Unmarshal([]byte(payload), &f) != nil || f.ID == nil {
				continue // notifications skipped
			}
			if f.Error != nil {
				return nil, f.Error
			}
			return f.Result, nil
		}
		return nil, fmt.Errorf("SSE stream from %s ended without a reply", c.httpURL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var f struct {
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if json.Unmarshal(body, &f) != nil {
		return nil, fmt.Errorf("unreadable response from %s", c.httpURL)
	}
	if f.Error != nil {
		return nil, f.Error
	}
	return f.Result, nil
}

// httpPending is a placeholder to satisfy the sync import while keeping
// the stdio paths untouched.
var _ sync.Mutex
