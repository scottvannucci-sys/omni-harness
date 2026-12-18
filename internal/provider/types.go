// Package provider defines the model-provider interface and the canonical
// message types used across the harness. One canonical shape lives here;
// adapters map it to/from provider wire formats.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Role is the canonical message role.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message is the canonical message type. The session store records it
// verbatim (post-truncation): the transcript is exactly what the model saw.
type Message struct {
	Role       Role       `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`  // assistant only
	ToolCallID string     `json:"toolCallId,omitempty"` // tool only
	ToolName   string     `json:"toolName,omitempty"`   // tool only
	Meta       *Meta      `json:"meta,omitempty"`       // harness bookkeeping, never sent to the model
}

// ToolCall is one invocation requested by the model.
type ToolCall struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Args     json.RawMessage `json:"args,omitempty"`
	ParseErr string          `json:"parseErr,omitempty"` // set when args/fragment assembly failed
	RawArgs  string          `json:"rawArgs,omitempty"`  // original text when Args could not be parsed
}

// Meta is sidecar data: adapters strip it before sending; the store keeps it.
type Meta struct {
	At           time.Time `json:"at,omitempty"`
	InputTokens  int       `json:"inputTokens,omitempty"`
	OutputTokens int       `json:"outputTokens,omitempty"`
	Reasoning    string    `json:"reasoning,omitempty"` // reasoning-model thinking text; not re-sent to the model
	DurationMS   int64     `json:"durationMs,omitempty"`
	Truncated    bool      `json:"truncated,omitempty"`
	Interrupted  bool      `json:"interrupted,omitempty"`
	Summary      bool      `json:"summary,omitempty"` // auto-compaction summary message
	Denied       bool      `json:"denied,omitempty"`  // safety gate refusal, not executed
}

// ToolDef describes a tool to the model. The description is prompt material:
// write it like system-prompt instructions (when to use it, parameter
// semantics, failure modes), not like API docs.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Usage reports token consumption for one model turn.
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// EventKind discriminates stream events.
type EventKind int

const (
	EventDelta     EventKind = iota // content chunk
	EventReasoning                  // reasoning-model thinking chunk (delta.reasoning_content)
	EventDone                       // turn finished; ToolCalls/Usage populated
	EventError                      // failure; Err is in the guidance register
)

// Event is one item of a provider stream.
type Event struct {
	Kind      EventKind
	Text      string     // EventDelta / EventReasoning
	ToolCalls []ToolCall // EventDone
	Usage     *Usage     // EventDone, may be nil
	Err       error      // EventError
}

// ErrCutStream marks a stream that ended before completion; the engine
// reacts with re-issue guidance rather than treating it as a model answer.
var ErrCutStream = errors.New("provider stream ended before completion")

// Provider abstracts a chat-completions backend. Implementations must:
//   - buffer streamed tool-call argument fragments into complete ToolCalls,
//   - retry 429/5xx connect failures (3x, exponential backoff),
//   - translate provider errors into guidance-register errors,
//   - strip Meta before sending (canonical types are store-shaped, not wire-shaped).
type Provider interface {
	Stream(ctx context.Context, msgs []Message, tools []ToolDef) (<-chan Event, error)
	Name() string
}

// EffortProvider is optionally implemented by adapters that can tune a
// reasoning model's thinking per call (the GUI's thinking dropdown).
// Effort: "low"|"medium"|"high" (more thinking), "off" (disable where the
// protocol allows), "" (provider default). The engine type-asserts this per
// turn without mutating the shared provider.
type EffortProvider interface {
	StreamWithEffort(ctx context.Context, msgs []Message, tools []ToolDef, effort string) (<-chan Event, error)
}

// RawCompletion is one non-streaming, tool-less internal completion plus the
// provider-reported usage so the caller can account for its spend.
type RawCompletion struct {
	Text         string
	InputTokens  int
	OutputTokens int
}

// RawCompleter is optionally implemented by adapters that can perform an
// internal text-only completion (compaction summaries). Both built-in
// adapters implement it; optional so fake/custom Providers stay small.
type RawCompleter interface {
	CompleteRawWithUsage(ctx context.Context, system, user string) (RawCompletion, error)
}

// MapFromCanonical converts canonical messages to adapter wire messages and
// strips Meta (store-shaped fields never reach the wire). Wire types are
// adapter-local; this helper is the shared pre-send gate.
func MapFromCanonical(msgs []Message) []Message {
	out := make([]Message, len(msgs))
	for i, m := range msgs {
		c := m
		c.Meta = nil
		out[i] = c
	}
	return out
}
