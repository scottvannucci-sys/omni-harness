package provider

// OpenAI-dialect adapter: the superset spoken by vLLM, LM Studio, llama.cpp
// server, tensorfold, and OpenAI itself. See docs/specs/providers-local.md.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// OpenAIConfig configures the OpenAI-dialect adapter.
type OpenAIConfig struct {
	BaseURL   string // e.g. http://192.168.50.206:8888/v1 (trailing slash tolerated)
	APIKey    string // sent as Bearer; dummy used when empty (vLLM/LM Studio compat)
	Model     string // e.g. GLM-5.3-Flash
	MaxTokens int    // optional max_tokens cap (0 = unset); used by bounded calls
	// ReasoningEffort asks a reasoning model for low|medium|high thinking
	// (sent as reasoning_effort; empty = omit, model default). Ignored by
	// endpoints that don't know the field.
	ReasoningEffort string
}

// OpenAI is a Provider over any OpenAI-dialect chat-completions endpoint.
type OpenAI struct {
	cfg    OpenAIConfig
	client *http.Client
}

func NewOpenAI(cfg OpenAIConfig) *OpenAI {
	return &OpenAI{cfg: cfg, client: &http.Client{}}
}

func (o *OpenAI) Name() string { return "openai-dialect(" + o.cfg.Model + ")" }

// ---- wire types ----

type wireMsg struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
}

type wireToolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function wireFunc `json:"function"`
}

type wireFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireToolDef struct {
	Type     string  `json:"type"`
	Function ToolDef `json:"function"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatRequest struct {
	Model         string         `json:"model"`
	Messages      []wireMsg      `json:"messages"`
	Tools         []wireToolDef  `json:"tools,omitempty"`
	Stream        bool           `json:"stream"`
	StreamOptions *streamOptions `json:"stream_options,omitempty"`
	MaxTokens     int            `json:"max_tokens,omitempty"`
	// reasoning_effort: low|medium|high on reasoning-capable models; omitted
	// when empty so strict/older endpoints see an unchanged payload
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type chatResponseError struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

type sseChunk struct {
	Choices []struct {
		Delta struct {
			Role             string `json:"role"`
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// ---- canonical → wire ----

func contentPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func toolCallArgsString(tc ToolCall) string {
	if len(tc.Args) > 0 {
		return string(tc.Args)
	}
	if tc.RawArgs != "" {
		return tc.RawArgs
	}
	return "{}"
}

func toWire(msgs []Message) []wireMsg {
	out := make([]wireMsg, 0, len(msgs))
	for _, m := range MapFromCanonical(msgs) {
		w := wireMsg{Role: string(m.Role)}
		switch m.Role {
		case RoleTool:
			w.ToolCallID = m.ToolCallID
			w.Content = &m.Content
		case RoleAssistant:
			w.Content = contentPtr(m.Content)
			for _, tc := range m.ToolCalls {
				w.ToolCalls = append(w.ToolCalls, wireToolCall{
					ID:       tc.ID,
					Type:     "function",
					Function: wireFunc{Name: tc.Name, Arguments: toolCallArgsString(tc)},
				})
			}
		default:
			w.Content = &m.Content
		}
		out = append(out, w)
	}
	return out
}

// ---- errors in the guidance register ----

func guidanceErr(format string, args ...any) error {
	return errors.New(fmt.Sprintf(format, args...)) //nolint:staticcheck // single-wrap helper
}

// ---- Stream ----

func (o *OpenAI) Stream(ctx context.Context, msgs []Message, tools []ToolDef) (<-chan Event, error) {
	return o.StreamWithEffort(ctx, msgs, tools, "")
}

// StreamWithEffort is Stream with a per-call reasoning effort override
// (low|medium|high; empty = the configured/default effort). EffortProvider
// lets the engine apply the GUI's thinking dropdown per turn without
// mutating the shared provider.
func (o *OpenAI) StreamWithEffort(ctx context.Context, msgs []Message, tools []ToolDef, effort string) (<-chan Event, error) {
	reqBody := chatRequest{
		Model:         o.cfg.Model,
		Messages:      toWire(msgs),
		Stream:        true,
		StreamOptions: &streamOptions{IncludeUsage: true},
		MaxTokens:     o.cfg.MaxTokens,
	}
	effort = normalizeEffort(effort, o.cfg.ReasoningEffort)
	if effort == "low" || effort == "medium" || effort == "high" {
		reqBody.ReasoningEffort = effort
	} // "off" = omit for openai-dialect (the field cannot disable reasoning)
	wireNames, err := mapWireToolNames(&reqBody, tools)
	if err != nil {
		return nil, guidanceErr("invalid tool catalog: %v", err)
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
	go o.parseWithToolNames(ctx, resp, events, wireNames)
	return events, nil
}

// normalizeEffort resolves the per-call effort against the configured one
// ("default"/unknown → configured → omitted).
func normalizeEffort(effort, configured string) string {
	norm := strings.TrimSpace(strings.ToLower(effort))
	switch norm {
	case "low", "medium", "high", "off":
		return norm
	default:
		return strings.TrimSpace(strings.ToLower(configured))
	}
}

func (o *OpenAI) endpoint() string {
	return strings.TrimRight(o.cfg.BaseURL, "/") + "/chat/completions"
}

// CompleteRaw performs one non-streaming, tool-less completion with no
// history — for internal callers like the summarizer, never the agent loop.
// Returns the message content; reasoning-only or length-cut replies surface
// as errors so callers can fall back.
func (o *OpenAI) CompleteRaw(ctx context.Context, system, user string) (string, error) {
	res, err := o.CompleteRawWithUsage(ctx, system, user)
	return res.Text, err
}

// CompleteRawWithUsage is CompleteRaw plus provider-reported token usage.
func (o *OpenAI) CompleteRawWithUsage(ctx context.Context, system, user string) (RawCompletion, error) {
	var zero RawCompletion
	payload, err := json.Marshal(chatRequest{
		Model: o.cfg.Model,
		Messages: []wireMsg{
			{Role: "system", Content: &system},
			{Role: "user", Content: &user},
		},
		MaxTokens: o.cfg.MaxTokens,
	})
	if err != nil {
		return zero, guidanceErr("internal: could not encode request: %v", err)
	}
	resp, err := o.postWithRetry(ctx, payload)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return zero, guidanceErr("reading the summarizer response failed: %v", err)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return zero, guidanceErr("could not parse the summarizer response: %v", err)
	}
	if len(out.Choices) == 0 {
		return zero, guidanceErr("summarizer response contained no choices")
	}
	content := strings.TrimSpace(out.Choices[0].Message.Content)
	if out.Choices[0].FinishReason == "length" {
		return zero, guidanceErr("summarizer response was cut off at the token limit (finish_reason length)")
	}
	if content == "" {
		// reasoning models can spend the whole budget thinking; treat an
		// empty answer as a failure so the caller falls back
		return zero, guidanceErr("summarizer produced no content (finish_reason %s) — reasoning consumed the token budget", out.Choices[0].FinishReason)
	}
	res := RawCompletion{Text: content}
	if out.Usage != nil {
		res.InputTokens, res.OutputTokens = out.Usage.PromptTokens, out.Usage.CompletionTokens
	}
	return res, nil
}

// postWithRetry sends the request, retrying 429/5xx 3x with exponential
// backoff; non-retryable failures come back in the guidance register.
func (o *OpenAI) postWithRetry(ctx context.Context, payload []byte) (*http.Response, error) {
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
		key := o.cfg.APIKey
		if key == "" {
			key = "dummy" // vLLM/LM Studio accept any Bearer value
		}
		req.Header.Set("Authorization", "Bearer "+key)

		resp, err := o.client.Do(req)
		if err != nil {
			lastErr = guidanceErr("could not reach the model server at %s: %v — check that it is running and reachable from this machine", o.cfg.BaseURL, err)
			continue // network errors are retryable
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		var apiErr chatResponseError
		msg := strings.TrimSpace(string(body))
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error.Message != "" {
			msg = apiErr.Error.Message
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = guidanceErr("model server returned %s (attempt %d/%d): %s", resp.Status, attempt+1, attempts, msg)
			continue
		}
		return nil, guidanceErr("model server rejected the request with %s: %s — check the model name (%q) and that the server has tool calling enabled", resp.Status, msg, o.cfg.Model)
	}
	return nil, lastErr
}

// parse consumes the SSE stream into events. Exactly one terminal event
// (EventDone or EventError) is sent, then the channel closes.
func (o *OpenAI) parse(ctx context.Context, resp *http.Response, events chan<- Event) {
	o.parseWithToolNames(ctx, resp, events, nil)
}

func (o *OpenAI) parseWithToolNames(ctx context.Context, resp *http.Response, events chan<- Event, wireNames map[string]string) {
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
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20) // tool-call JSON can produce long lines

	type assembler struct {
		id, name string
		args     strings.Builder
	}
	calls := map[int]*assembler{}
	sawFinish, doneSent := false, false
	var lastUsage *Usage

	finish := func() {
		if doneSent {
			return
		}
		doneSent = true
		var tcs []ToolCall
		indices := make([]int, 0, len(calls))
		for i, a := range calls {
			if a != nil {
				indices = append(indices, i)
			}
		}
		sort.Ints(indices)
		for _, i := range indices { // deterministic order by index; tolerate sparse indices
			a := calls[i]
			raw := a.args.String()
			name := a.name

			if wireNames != nil {
				canonical, ok := wireNames[name]

				if !ok {
					send(Event{
						Kind: EventError,
						Err: guidanceErr(
							"model requested an unadvertised tool; no calls dispatched",
						),
					})
					return
				}

				name = canonical
			}

			tc := ToolCall{ID: a.id, Name: name}
			if raw == "" {
				tc.Args = json.RawMessage("{}")
			} else if json.Valid([]byte(raw)) {
				tc.Args = json.RawMessage(raw)
			} else {
				tc.ParseErr = "the model emitted tool arguments that are not valid JSON"
				tc.RawArgs = raw
			}
			tcs = append(tcs, tc)
		}
		send(Event{Kind: EventDone, ToolCalls: tcs, Usage: lastUsage})
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			finish()
			return
		}
		var chunk sseChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			// Recoverable: skip malformed chunk rather than kill the stream.
			continue
		}
		if chunk.Usage != nil {
			lastUsage = &Usage{InputTokens: chunk.Usage.PromptTokens, OutputTokens: chunk.Usage.CompletionTokens}
		}
		for _, choice := range chunk.Choices {
			if choice.FinishReason != nil {
				sawFinish = true
			}
			d := choice.Delta
			if d.Content != "" {
				if !send(Event{Kind: EventDelta, Text: d.Content}) {
					return
				}
			}
			if d.ReasoningContent != "" {
				if !send(Event{Kind: EventReasoning, Text: d.ReasoningContent}) {
					return
				}
			}
			for _, dtc := range d.ToolCalls {
				idx := 0
				if dtc.Index != nil {
					idx = *dtc.Index
				}
				a := calls[idx]
				if a == nil {
					a = &assembler{}
					calls[idx] = a
				}
				if dtc.ID != "" {
					a.id = dtc.ID
				}
				if dtc.Function.Name != "" {
					a.name = dtc.Function.Name
				}
				a.args.WriteString(dtc.Function.Arguments)
			}
		}
	}

	if ctx.Err() != nil {
		return
	}
	if err := scanner.Err(); err != nil {
		// A transport error before a finish_reason/[DONE] is always a cut
		// stream — even when tool-call fragments were already accumulated.
		if !sawFinish && !doneSent {
			send(Event{Kind: EventError, Err: fmt.Errorf("%w: %v", ErrCutStream, err)})
			return
		}
	}
	// Clean EOF without any terminal marker is also a cut, regardless of
	// whether content or only tool-call argument fragments arrived.
	if !sawFinish && !doneSent {
		send(Event{Kind: EventError, Err: fmt.Errorf("%w: connection closed without a finish reason", ErrCutStream)})
		return
	}
	finish()
}
