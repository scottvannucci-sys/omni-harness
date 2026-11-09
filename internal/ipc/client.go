package ipc

// Client speaks the omni protocol from Go — the reference implementation
// the Rust TUI mirrors, and the engine behind `omni ipc-client`.

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"sync"
)

// Frame is a decoded server message: either a reply (ID set) or a
// notification (Method set).
type Frame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcReply struct {
	Result json.RawMessage
	Err    *RPCError
}

// Client routes replies to waiting callers and notifications to Notifs.
type Client struct {
	w io.Writer
	r *Reader

	mu      sync.Mutex
	nextID  int
	pending map[string]chan rpcReply

	Notifs chan Frame
	done   chan struct{}
}

// NewClient starts the read loop over r; writes are serialized on w.
func NewClient(w io.Writer, r *Reader) *Client {
	c := &Client{
		w:       w,
		r:       r,
		pending: map[string]chan rpcReply{},
		Notifs:  make(chan Frame, 256),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *Client) readLoop() {
	defer close(c.done)
	for {
		line, err := c.r.Next()
		if err != nil {
			c.failAllPending(fmt.Errorf("connection closed: %v", err))
			return
		}
		var f frame
		if err := json.Unmarshal(line, &f); err != nil {
			continue // skip malformed lines
		}
		if f.Method != "" && len(f.ID) == 0 {
			select {
			case c.Notifs <- Frame{Method: f.Method, Params: f.Params}:
			case <-c.done:
				return
			}
			continue
		}
		key := string(f.ID)
		c.mu.Lock()
		ch, ok := c.pending[key]
		delete(c.pending, key)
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

func (c *Client) failAllPending(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, ch := range c.pending {
		ch <- rpcReply{Err: &RPCError{Code: CodeServerError, Message: err.Error()}}
		delete(c.pending, k)
	}
}

// Call sends one request and waits for its reply.
func (c *Client) Call(method string, params any) (json.RawMessage, *RPCError) {
	c.mu.Lock()
	c.nextID++
	id := strconv.Itoa(c.nextID)
	ch := make(chan rpcReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	b, err := encodeRequest(json.RawMessage(id), method, params)
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, &RPCError{Code: CodeServerError, Message: err.Error()}
	}
	if err := WriteMessage(c.w, b); err != nil {
		return nil, &RPCError{Code: CodeServerError, Message: "write failed: " + err.Error()}
	}
	reply := <-ch
	return reply.Result, reply.Err
}
