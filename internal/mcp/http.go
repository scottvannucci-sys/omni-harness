package mcp

// HTTP transport (streamable HTTP): POST JSON-RPC to a URL, accept either a
// plain JSON response or an SSE stream carrying the reply. Requests are
// context/deadline bounded, redirects are refused so configured auth headers
// cannot be forwarded to another host, and a stateful server's
// Mcp-Session-Id is echoed on follow-up calls.

import (
	"bufio"
	"bytes"
	stdctx "context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const mcpHTTPDefaultTimeout = 2 * time.Minute

// StartHTTP connects to a remote MCP server: performs the initialize
// handshake over HTTP (30s bound) and returns a ready Client.
func StartHTTP(name, url string, headers map[string]string) (*Client, error) {
	c := &Client{
		name:     name,
		httpMode: true,
		httpURL:  url,
		hc: &http.Client{
			// Never replay custom auth headers (X-API-Key etc.) to a
			// redirect target. Any 3xx surfaces as a non-2xx error below.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		headers: headers,
		pending: map[int]chan rpcReply{},
		closed:  make(chan struct{}),
	}
	ctx, cancel := stdctx.WithTimeout(stdctx.Background(), 30*time.Second)
	defer cancel()
	if _, err := c.callHTTP(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "omni-harness", "version": "1.1"},
	}); err != nil {
		return nil, fmt.Errorf("mcp: initialize with %q over HTTP failed: %v", name, err)
	}
	// Streamable HTTP requires this client notification after initialize.
	// Best-effort: a few stateless endpoints answer notifications oddly, and
	// the initialize handshake already proved the endpoint usable.
	_ = c.notifyHTTP(ctx, "notifications/initialized", nil)
	return c, nil
}

func (c *Client) newHTTPRequest(ctx stdctx.Context, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.httpURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	c.mu.Lock()
	sid := c.httpSessionID
	c.mu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	return req, nil
}

// notifyHTTP sends a JSON-RPC notification (no id) and discards the reply body.
func (c *Client) notifyHTTP(ctx stdctx.Context, method string, params any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel stdctx.CancelFunc
		ctx, cancel = stdctx.WithTimeout(ctx, mcpHTTPDefaultTimeout)
		defer cancel()
	}
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	body, _ := json.Marshal(msg)
	req, err := c.newHTTPRequest(ctx, body)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.httpSessionID = sid
		c.mu.Unlock()
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, c.httpURL)
	}
	return nil
}

// callHTTP posts one JSON-RPC request and extracts the reply — from either
// a single JSON body or an SSE stream (data: lines).
func (c *Client) callHTTP(ctx stdctx.Context, method string, params any) (json.RawMessage, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel stdctx.CancelFunc
		ctx, cancel = stdctx.WithTimeout(ctx, mcpHTTPDefaultTimeout)
		defer cancel()
	}
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()
	reqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	})
	req, err := c.newHTTPRequest(ctx, reqBody)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %v", c.httpURL, err)
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.httpSessionID = sid
		c.mu.Unlock()
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		loc := resp.Header.Get("Location")
		if loc != "" {
			return nil, fmt.Errorf("HTTP %d from %s (redirect to %s refused): %s", resp.StatusCode, c.httpURL, loc, strings.TrimSpace(string(body)))
		}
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
				continue // notifications/server requests are not our reply
			}
			rid, err := f.ID.Int64()
			if err != nil || int(rid) != id {
				continue // stale/foreign response id
			}
			if f.Error != nil {
				return nil, f.Error
			}
			return f.Result, nil
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("reading SSE reply from %s failed: %v", c.httpURL, err)
		}
		return nil, fmt.Errorf("SSE stream from %s ended without a reply", c.httpURL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var f struct {
		ID     *json.Number    `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if json.Unmarshal(body, &f) != nil {
		return nil, fmt.Errorf("unreadable response from %s", c.httpURL)
	}
	if f.ID == nil {
		return nil, fmt.Errorf("response from %s has no request id", c.httpURL)
	}
	if rid, err := f.ID.Int64(); err != nil || int(rid) != id {
		return nil, fmt.Errorf("response from %s has mismatched id %s (want %d)", c.httpURL, f.ID.String(), id)
	}
	if f.Error != nil {
		return nil, f.Error
	}
	return f.Result, nil
}
