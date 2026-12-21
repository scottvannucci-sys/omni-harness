// Package mcp implements a minimal MCP (Model Context Protocol) client:
// spawn a server process, initialize, list its tools, call them. Protocol:
// newline-delimited JSON-RPC 2.0 over the child's stdio — the same dialect
// our own IPC speaks, so the client is small. Spec version 2024-11-05.
package mcp

import (
	"bufio"
	stdctx "context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ProtocolVersion is the MCP spec revision this client speaks.
const ProtocolVersion = "2024-11-05"

// ServerConfig is one MCP server entry (config mcp.servers.<name>).
type ServerConfig struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// ToolAnnotations are the advisory hints an MCP server publishes alongside a
// tool. Only readOnlyHint is consumed today: relaxed approval mode trusts an
// explicit true to skip the prompt for a read-only MCP operation. Missing or
// false hints stay approval-required.
type ToolAnnotations struct {
	ReadOnlyHint *bool `json:"readOnlyHint,omitempty"`
}

// Tool is one tool advertised by an MCP server.
type Tool struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// CallResult is the normalized result of tools/call.
type CallResult struct {
	IsError bool
	Text    string
}

// Client is a connection to one MCP server process (stdio) or remote
// endpoint (HTTP, v1.1 connectivity round).
type Client struct {
	name string
	cmd  *exec.Cmd // nil in httpMode
	in   io.WriteCloser
	r    *bufio.Reader

	// HTTP transport (v1.1): httpMode routes every call through
	// callHTTP instead of the stdio pipe
	httpMode      bool
	httpURL       string
	hc            *http.Client
	headers       map[string]string
	httpSessionID string // Mcp-Session-Id from a stateful streamable-HTTP server

	wmu     sync.Mutex // serializes ALL writes to c.in (requests + responses)
	mu      sync.Mutex // guards nextID + pending
	nextID  int
	pending map[int]chan rpcReply

	sampler SampleFunc // nil = sampling/createMessage is refused

	stderrLog io.WriteCloser
	closed    chan struct{}
	dead      bool
}

// SampleMessage is one message of a sampling request.
type SampleMessage struct {
	Role string // "user" | "assistant"
	Text string
}

// SampleRequest is the client-side view of sampling/createMessage params.
type SampleRequest struct {
	Messages     []SampleMessage
	SystemPrompt string
	MaxTokens    int
}

// SampleFunc answers a server's sampling request. Implementations call a
// model and return the sampled text. Errors surface to the server as
// JSON-RPC errors (well-behaved servers degrade gracefully).
type SampleFunc func(req SampleRequest) (string, error)

type rpcReply struct {
	Result json.RawMessage
	Err    *RPCError
}

// RPCError is a JSON-RPC error from the server.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("mcp %d: %s", e.Code, e.Message) }

// Start spawns the server process and performs the initialize handshake.
func Start(name string, cfg ServerConfig, stderrLog io.WriteCloser) (*Client, error) {
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Stderr = stderrLog
	// merge: inherit the harness environment, then apply config overrides
	// (e.g. npm_config_cache for npx-based servers in restricted dirs)
	if len(cfg.Env) > 0 {
		env := os.Environ()
		for k, v := range cfg.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: could not start server %q (%s %s): %v", name, cfg.Command, strings.Join(cfg.Args, " "), err)
	}

	c := &Client{
		name:      name,
		cmd:       cmd,
		in:        in,
		r:         bufio.NewReader(out),
		pending:   map[int]chan rpcReply{},
		stderrLog: stderrLog,
		closed:    make(chan struct{}),
	}
	go c.readLoop()

	if _, err := c.call("initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "omni-harness", "version": "1.1"},
	}); err != nil {
		c.Close()
		return nil, fmt.Errorf("mcp: initialize with %q failed: %v", name, err)
	}
	// spec: notify initialized before using the server
	_ = c.notify("notifications/initialized", nil)
	return c, nil
}

// readLoop routes replies to waiting callers and answers server→client
// requests (sampling when a sampler is installed; everything else is
// refused so servers degrade rather than hang).
func (c *Client) readLoop() {
	defer close(c.closed)
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			c.failAll("connection closed")
			return
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var f struct {
			ID     *json.Number    `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *RPCError       `json:"error"`
		}
		if json.Unmarshal([]byte(line), &f) != nil {
			continue
		}
		if f.ID == nil {
			continue // notification
		}
		if f.Method != "" {
			c.handleServerRequest(f.ID, f.Method, f.Params)
			continue
		}
		id, _ := f.ID.Int64()
		c.mu.Lock()
		ch, ok := c.pending[int(id)]
		delete(c.pending, int(id))
		c.mu.Unlock()
		if !ok {
			continue
		}
		reply := rpcReply{Result: f.Result}
		if f.Error != nil {
			reply.Err = f.Error
		}
		ch <- reply
	}
}

// handleServerRequest answers a server→client request.
func (c *Client) handleServerRequest(id *json.Number, method string, params json.RawMessage) {
	if method != "sampling/createMessage" || c.sampler == nil {
		c.respondError(id, -32601, "method not supported by client: "+method)
		return
	}
	var p struct {
		Messages []struct {
			Role    string `json:"role"`
			Content struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
		SystemPrompt string `json:"systemPrompt"`
		MaxTokens    int    `json:"maxTokens"`
	}
	if json.Unmarshal(params, &p) != nil {
		c.respondError(id, -32700, "unreadable sampling params")
		return
	}
	req := SampleRequest{SystemPrompt: p.SystemPrompt, MaxTokens: p.MaxTokens}
	for _, m := range p.Messages {
		req.Messages = append(req.Messages, SampleMessage{Role: m.Role, Text: m.Content.Text})
	}
	text, err := c.sampler(req)
	if err != nil {
		c.respondError(id, -32000, "sampling failed: "+err.Error())
		return
	}
	result := map[string]any{
		"role":    "assistant",
		"model":   "omni-harness",
		"content": map[string]any{"type": "text", "text": text},
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	c.writeLine(b)
}

// SetSampler enables sampling/createMessage handling for this server.
// Nil (the default) refuses sampling requests — fail closed.
func (c *Client) SetSampler(f SampleFunc) { c.sampler = f }

func (c *Client) respondError(id *json.Number, code int, msg string) {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg},
	})
	c.writeLine(b)
}

// writeLine is the single serialized write path (requests + responses).
func (c *Client) writeLine(b []byte) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	fmt.Fprintf(c.in, "%s\n", b)
}

func (c *Client) failAll(reason string) {
	c.mu.Lock()
	if c.dead {
		c.mu.Unlock()
		return
	}
	c.dead = true
	for id, ch := range c.pending {
		ch <- rpcReply{Err: &RPCError{Code: -32000, Message: reason + " (" + c.name + ")"}}
		delete(c.pending, id)
	}
	c.mu.Unlock()
}

func (c *Client) call(method string, params any) (json.RawMessage, error) {
	// Background helpers (stdio handshake/list) still get a bounded wait, so
	// a wedged MCP server cannot hang serve startup forever.
	ctx, cancel := stdctx.WithTimeout(stdctx.Background(), mcpHTTPDefaultTimeout)
	defer cancel()
	return c.callContext(ctx, method, params)
}

func (c *Client) callContext(ctx stdctx.Context, method string, params any) (json.RawMessage, error) {
	if c.httpMode {
		return c.callHTTP(ctx, method, params)
	}
	c.mu.Lock()
	if c.dead {
		c.mu.Unlock()
		return nil, fmt.Errorf("server %q is not running", c.name)
	}
	c.nextID++
	id := c.nextID
	ch := make(chan rpcReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	c.writeLine(req)
	select {
	case reply := <-ch:
		if reply.Err != nil {
			return nil, reply.Err
		}
		return reply.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id) // late reply is ignored by readLoop
		c.mu.Unlock()
		return nil, fmt.Errorf("mcp %s %s canceled: %w", c.name, method, ctx.Err())
	}
}

func (c *Client) notify(method string, params any) error {
	var req []byte
	if params != nil {
		req, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	} else {
		req, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	}
	c.writeLine(req)
	return nil
}

// ListTools returns the server's advertised tools.
func (c *Client) ListTools() ([]Tool, error) {
	res, err := c.call("tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, fmt.Errorf("mcp: tools/list response unreadable: %v", err)
	}
	return out.Tools, nil
}

// CallTool invokes one tool and maps the content blocks to text.
func (c *Client) CallTool(tool string, args json.RawMessage) (CallResult, error) {
	return c.CallToolContext(stdctx.Background(), tool, args)
}

// CallToolContext is CallTool with cancellation propagated to the transport.
func (c *Client) CallToolContext(ctx stdctx.Context, tool string, args json.RawMessage) (CallResult, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	res, err := c.callContext(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return CallResult{}, err
	}
	var out struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return CallResult{}, fmt.Errorf("mcp: tools/call response unreadable: %v", err)
	}
	var texts []string
	for _, c := range out.Content {
		if c.Type == "text" || c.Text != "" {
			texts = append(texts, c.Text)
		}
	}
	return CallResult{IsError: out.IsError, Text: strings.Join(texts, "\n")}, nil
}

// Alive reports whether the transport is usable: a process for stdio, or
// "not shut down" for HTTP (liveness is per-call over HTTP).
func (c *Client) Alive() bool {
	if c.httpMode {
		select {
		case <-c.closed:
			return false
		default:
			return true
		}
	}
	select {
	case <-c.closed:
		return false
	default:
	}
	return c.cmd.Process != nil && c.cmd.ProcessState == nil
}

// Close shuts the server down: stdin close → wait → hard kill on timeout.
// In httpMode it just marks the client closed (no process to kill).
func (c *Client) Close() error {
	if c.httpMode {
		c.failAll("client shutting down")
		select {
		case <-c.closed:
		default:
			close(c.closed)
		}
		return nil
	}
	c.failAll("client shutting down")
	c.in.Close()
	done := make(chan struct{})
	go func() { c.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		c.cmd.Process.Kill()
	}
	if c.stderrLog != nil && c.stderrLog != os.Stderr {
		c.stderrLog.Close()
	}
	return nil
}
