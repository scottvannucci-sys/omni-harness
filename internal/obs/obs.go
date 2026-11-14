// Package obs is the structured event log (v1.1 production round): JSONL
// events at <workspace>/.omni/events.jsonl, rotated at 5 MB (one kept
// generation). All methods are nil-safe — a nil *Logger means logging is
// disabled (OMNI_EVENTS=0) and every call is a no-op.
package obs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// maxBytes is the rotation threshold (5 MB ≈ tens of thousands of events).
const maxBytes = 5 << 20

// Logger writes one JSON object per line, best-effort: logging must never
// break the harness, so write errors are swallowed.
type Logger struct {
	mu   sync.Mutex
	path string
}

// New returns a logger writing to path (created lazily), or nil when
// disabled.
func New(path string, disabled bool) *Logger {
	if disabled {
		return nil
	}
	return &Logger{path: path}
}

// Path returns the log file location ("" for a nil logger).
func (l *Logger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Event appends one event: {"ts":…,"event":kind,…fields}. Nil-safe.
func (l *Logger) Event(kind string, fields map[string]any) {
	if l == nil {
		return
	}
	entry := make(map[string]any, len(fields)+2)
	for k, v := range fields {
		entry[k] = v
	}
	entry["ts"] = time.Now().UTC().Format(time.RFC3339Nano)
	entry["event"] = kind
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	b = append(b, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return
	}
	if st, err := os.Stat(l.path); err == nil && st.Size()+int64(len(b)) > maxBytes {
		_ = os.Rename(l.path, l.path+".1") // keep one generation
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(b)
}

// TurnStart logs the beginning of a model turn.
func (l *Logger) TurnStart(sessionID, task string) {
	l.Event("turn_start", map[string]any{"session": sessionID, "task": clip(task)})
}

// TurnEnd logs the outcome of a model turn.
func (l *Logger) TurnEnd(sessionID, reason string, durationMS int64, tokensIn, tokensOut int) {
	l.Event("turn_end", map[string]any{
		"session": sessionID, "reason": reason, "duration_ms": durationMS,
		"tokens_in": tokensIn, "tokens_out": tokensOut,
	})
}

// ToolCall logs one tool execution (err empty on success).
func (l *Logger) ToolCall(sessionID, tool string, durationMS int64, err string) {
	ev := map[string]any{"session": sessionID, "tool": tool, "duration_ms": durationMS}
	if err != "" {
		ev["error"] = err
	}
	l.Event("tool_call", ev)
}

// Worker logs worker lifecycle events (spawned/ended/failed).
func (l *Logger) Worker(cardID, sessionID, worker, phase string) {
	l.Event("worker_"+phase, map[string]any{"card": cardID, "session": sessionID, "worker": worker})
}

// Dispatch logs auto-pickup outcomes.
func (l *Logger) Dispatch(cardID string, spawned bool, reason string) {
	l.Event("dispatch", map[string]any{"card": cardID, "spawned": spawned, "reason": reason})
}

func clip(s string) string {
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}
