package provider

// Ollama adapter (docs/specs/providers-local.md §4): Ollama's native
// /api/chat speaks NDJSON (one JSON object per line, not SSE) with its own
// tool-call shape. Same Provider interface, same engine — zero engine diffs.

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

// OllamaConfig configures the native Ollama adapter.
type OllamaConfig struct {
	BaseURL   string // e.g. http://localhost:11434 (no /v1 suffix)
	Model     string // e.g. qwen3:32b
	KeepAlive string // optional, e.g. "10m" — passed through; "" = server default
}

// Ollama is a Provider over Ollama's native /api/chat.
type Ollama struct {
	cfg    OllamaConfig
	client *http.Client
}

func NewOllama(cfg OllamaConfig) *Ollama {
	return &Ollama{cfg: cfg, client: &http.Client{}}
}

func (o *Ollama) Name() string { return "ollama(" + o.cfg.Model + ")" }

// ---- wire types (subset of Ollama's chat schema) ----

// Ollama reuses the OpenAI tool-definition JSON shape for `tools`.
type ollamaChatRequest struct {
	Model     string        `json:"model"`
	Messages  []wireMsg     `json:"messages"`
	Tools     []wireToolDef `json:"tools,omitempty"`
	Stream    bool          `json:"stream"`
	KeepAlive string        `json:"keep_alive,omitempty"`
	// Think toggles a thinking model's reasoning phase (off = nil, meaning
	// the model/runtime default; the GUI's thinking dropdown maps onto it)
	Think *bool `json:"think,omitempty"`
}

type ollamaChatLine struct {
	Message struct {
		Role      string `json:"role"`
		Content   string `json:"content"`
		Thinking  string `json:"thinking"`
		ToolCalls []struct {
			Function struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason,omitempty"`
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
}

type ollamaError struct {
	Error string `json:"error"`
}

// Stream implements Provider. Ollama streams NDJSON: text accumulates in
// message.content; tool calls arrive as complete objects (no argument
// fragmentation on current versions — code stays fragment-tolerant anyway).
func (o *Ollama) Stream(ctx stdctx.Context, msgs []Message, tools []ToolDef) (<-chan Event, error) {
	return o.StreamWithEffort(ctx, msgs, tools, "")
}

// StreamWithEffort maps the thinking dropdown onto Ollama's `think` flag:
// low/medium/high → think:true, off → think:false, default → omit.
func (o *Ollama) StreamWithEffort(ctx stdctx.Context, msgs []Message, tools []ToolDef, effort string) (<-chan Event, error) {
	reqBody := ollamaChatRequest{
		Model:     o.cfg.Model,
		Messages:  toWire(msgs),
		Tools:     toOllamaTools(tools),
		Stream:    true,
		KeepAlive: o.cfg.KeepAlive,
	}
	switch normalizeEffort(effort, "") {
	case "low", "medium", "high":
		think := true
		reqBody.Think = &think
	case "off":
		think := false
		reqBody.Think = &think
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, guidanceErr("internal: could not encode request: %v", err)
	}

	resp, err := o.postWithRetry(ctx, payload)
	if err != nil {
		return nil, err
	}

	events := make(chan Event, 64)
	go o.parse(ctx, resp, events)
	return events, nil
}

func toOllamaTools(tools []ToolDef) []wireToolDef {
	if len(tools) == 0 {
		return nil
	}
	out := make([]wireToolDef, 0, len(tools))
	for _, t := range tools {
		out = append(out, wireToolDef{Type: "function", Function: t})
	}
	return out
}

// CompleteRaw performs a non-streaming, tool-less summary completion using
// Ollama's native /api/chat, so compaction works identically with the Ollama
// backend instead of accidentally calling an OpenAI-dialect endpoint.
func (o *Ollama) CompleteRaw(ctx stdctx.Context, system, user string) (string, error) {
	res, err := o.CompleteRawWithUsage(ctx, system, user)
	return res.Text, err
}

// CompleteRawWithUsage is CompleteRaw plus Ollama's prompt/eval token counts.
func (o *Ollama) CompleteRawWithUsage(ctx stdctx.Context, system, user string) (RawCompletion, error) {
	var zero RawCompletion
	payload, err := json.Marshal(ollamaChatRequest{
		Model:    o.cfg.Model,
		Messages: []wireMsg{{Role: "system", Content: &system}, {Role: "user", Content: &user}},
		Stream:   false,
	})
	if err != nil {
		return zero, guidanceErr("internal: could not encode Ollama summary request: %v", err)
	}
	resp, err := o.postWithRetry(ctx, payload)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return zero, guidanceErr("reading the Ollama summarizer response failed: %v", err)
	}
	var l ollamaChatLine
	if err := json.Unmarshal(body, &l); err != nil {
		return zero, guidanceErr("could not parse the Ollama summarizer response: %v", err)
	}
	text := strings.TrimSpace(l.Message.Content)
	if text == "" {
		return zero, guidanceErr("Ollama summarizer produced no content (done_reason %s)", l.DoneReason)
	}
	return RawCompletion{Text: text, InputTokens: l.PromptEvalCount, OutputTokens: l.EvalCount}, nil
}

func (o *Ollama) endpoint() string {
	return strings.TrimRight(o.cfg.BaseURL, "/") + "/api/chat"
}

func (o *Ollama) postWithRetry(ctx stdctx.Context, payload []byte) (*http.Response, error) {
	const attempts = 3
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(500*(1<<uint(attempt-1))) * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint(), bytes.NewReader(payload))
		if err != nil {
			return nil, guidanceErr("internal: bad request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := o.client.Do(req)
		if err != nil {
			lastErr = guidanceErr("could not reach the Ollama server at %s: %v — is `ollama serve` running and reachable from this machine?", o.cfg.BaseURL, err)
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		var apiErr ollamaError
		msg := strings.TrimSpace(string(body))
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != "" {
			msg = apiErr.Error
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = guidanceErr("Ollama returned %s (attempt %d/%d): %s", resp.Status, attempt+1, attempts, msg)
			continue
		}
		return nil, guidanceErr("Ollama rejected the request with %s: %s — check the model name (%q; `ollama pull %s` may be needed) and that the model supports tool calling", resp.Status, msg, o.cfg.Model, o.cfg.Model)
	}
	return nil, lastErr
}

// parse consumes the NDJSON stream. Exactly one terminal event is sent.
func (o *Ollama) parse(ctx stdctx.Context, resp *http.Response, events chan<- Event) {
	defer close(events)
	defer resp.Body.Close()

	send := func(e Event) bool {
		select {
		case events <- e:
			return true
		case <-ctx.Done():
			return false
		}
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)

	var content, reasoning strings.Builder
	var calls []ToolCall
	var usage *Usage
	doneSent := false

	finish := func(cut error) {
		if doneSent {
			return
		}
		doneSent = true
		if cut != nil {
			send(Event{Kind: EventError, Err: cut})
			return
		}
		tc := calls
		if tc == nil {
			tc = []ToolCall{}
		}
		send(Event{Kind: EventDone, Text: "", ToolCalls: tc, Usage: usage})
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var l ollamaChatLine
		if err := json.Unmarshal(line, &l); err != nil {
			continue // skip malformed lines; NDJSON stays frame-aligned
		}
		if l.Message.Content != "" {
			content.WriteString(l.Message.Content)
			if !send(Event{Kind: EventDelta, Text: l.Message.Content}) {
				return
			}
		}
		if l.Message.Thinking != "" {
			reasoning.WriteString(l.Message.Thinking)
			if !send(Event{Kind: EventReasoning, Text: l.Message.Thinking}) {
				return
			}
		}
		for _, tc := range l.Message.ToolCalls {
			args := tc.Function.Arguments
			if len(args) == 0 {
				args = json.RawMessage("{}")
			}
			c := ToolCall{ID: fmt.Sprintf("ollama_%d", len(calls)+1), Name: tc.Function.Name}
			if json.Valid(args) {
				c.Args = args
			} else {
				c.ParseErr = "the model emitted tool arguments that are not valid JSON"
				c.RawArgs = string(args)
			}
			calls = append(calls, c)
		}
		if l.Done {
			if l.PromptEvalCount > 0 || l.EvalCount > 0 {
				usage = &Usage{InputTokens: l.PromptEvalCount, OutputTokens: l.EvalCount}
			}
			finish(nil)
			return
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		finish(fmt.Errorf("%w: %v", ErrCutStream, err))
		return
	}
	if ctx.Err() != nil {
		return
	}
	// stream closed without done: cut
	finish(fmt.Errorf("%w: connection closed without a done frame", ErrCutStream))
}
