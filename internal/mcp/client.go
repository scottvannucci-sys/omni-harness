// Package mcp implements a minimal MCP (Model Context Protocol) client:
// spawn a server process, initialize, list its tools, call them. Protocol:
// newline-delimited JSON-RPC 2.0 over the child's stdio — the same dialect
// our own IPC speaks, so the client is small. Spec version 2024-11-05.
package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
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

// Tool is one tool advertised by an MCP server.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// CallResult is the normalized result of tools/call.
type CallResult struct {
	IsError bool
	Text    string
}

// Client is a connection to one MCP server process.
type Client struct {
	name string
	cmd  *exec.Cmd
	in   io.WriteCloser
	r    *bufio.Reader

	mu      sync.Mutex
	nextID  int
	pending map[int]chan rpcReply

	stderrLog io.WriteCloser
	closed    chan struct{}
	dead      bool
}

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

// readLoop routes replies to waiting callers. Server→client requests are not
// supported in v1 (ignored); notifications are dropped.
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
			Result json.RawMessage `json:"result"`
			Error  *RPCError       `json:"error"`
		}
		if json.Unmarshal([]byte(line), &f) != nil {
			continue
		}
		if f.ID == nil {
			continue // notification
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
	if _, err := fmt.Fprintf(c.in, "%s\n", req); err != nil {
		return nil, fmt.Errorf("mcp: write failed: %v", err)
	}
	reply := <-ch
	if reply.Err != nil {
		return nil, reply.Err
	}
	return reply.Result, nil
}

func (c *Client) notify(method string, params any) error {
	req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	if params != nil {
		req, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	}
	_, err := fmt.Fprintf(c.in, "%s\n", req)
	return err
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
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	res, err := c.call("tools/call", map[string]any{"name": tool, "arguments": args})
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

// Alive reports whether the server process is still running.
func (c *Client) Alive() bool {
	select {
	case <-c.closed:
		return false
	default:
	}
	return c.cmd.Process != nil && c.cmd.ProcessState == nil
}

// Close shuts the server down: stdin close → wait → hard kill on timeout.
func (c *Client) Close() error {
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
