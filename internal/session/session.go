// Package session persists transcripts as append-only JSONL: one header line,
// then one line per message — exactly what the model saw, post-truncation.
// Crash-safe by construction; grep-able; the transcript doubles as eval input.
package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"omni-harness/internal/provider"
)

// Session is one conversation: an open JSONL file plus its in-memory history.
type Session struct {
	mu       sync.Mutex
	ID       string
	Messages []provider.Message
	TotalIn  int
	TotalOut int

	path string
	file *os.File
	// closed distinguishes a closed on-disk session from an in-memory one
	// (file==nil is legitimate only for NewMemory sessions).
	closed bool
}

type header struct {
	Type      string    `json:"type"`
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
}

type envelope struct {
	Type    string           `json:"type"` // "msg"
	Message provider.Message `json:"message"`
}

// NewID is a sortable, human-readable session id.
func NewID() string {
	now := time.Now()
	return now.Format("20060102-150405") + "-" + fmt.Sprintf("%04x", now.UnixNano()&0xffff)
}

// NewMemory returns a session that exists only in RAM — for sub-agents
// whose transcript has no standalone value. Close is a no-op.
func NewMemory() *Session {
	return &Session{ID: "memory-" + NewID()}
}

// Create opens a new session file under dir and writes the header line.
func Create(dir string) (*Session, error) {
	id := NewID()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, id+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s := &Session{ID: id, path: path, file: f}
	if err := s.writeLine(header{Type: "header", ID: id, CreatedAt: time.Now()}); err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

// Load reopens an existing session file and replays its messages.
func Load(path string) (*Session, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := &Session{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), path: path}
	validLen := 0
	rest := data
	for len(rest) > 0 {
		idx := bytes.IndexByte(rest, '\n')
		line, hadNL := rest, false
		if idx >= 0 {
			line, hadNL = rest[:idx], true
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var h header
			if !(json.Unmarshal(trimmed, &h) == nil && h.Type == "header") {
				var env envelope
				if err := json.Unmarshal(trimmed, &env); err != nil {
					// A crash can leave only the final line partial. Drop it
					// before appending: leaving torn bytes in place would make
					// the next append part of the same invalid line and every
					// later reload would silently lose those recovered writes.
					// Corruption followed by more lines is not a torn tail.
					if hadNL && len(rest[idx+1:]) > 0 {
						return nil, fmt.Errorf("corrupt session %s: invalid JSON record before end of file: %v", filepath.Base(path), err)
					}
					break
				}
				if env.Type == "msg" {
					s.record(&env.Message)
				}
			}
		}
		if !hadNL {
			validLen += len(line)
			break
		}
		validLen += len(line) + 1
		rest = rest[idx+1:]
	}
	if validLen < len(data) {
		if err := os.Truncate(path, int64(validLen)); err != nil {
			return nil, fmt.Errorf("could not repair torn session tail: %v", err)
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s.file = f
	// A valid final record that lacks its newline (rare partial metadata
	// case) must still be separated from the next append.
	if validLen == len(data) && validLen > 0 && data[validLen-1] != '\n' {
		if _, werr := f.Write([]byte{'\n'}); werr != nil {
			f.Close()
			return nil, fmt.Errorf("could not normalize session tail: %v", werr)
		}
	}
	return s, nil
}

// Append stores a message: memory, then disk (disk failure is fatal to the turn).
func (s *Session) Append(m provider.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeLine(envelope{Type: "msg", Message: m}); err != nil {
		return err
	}
	s.record(&m)
	return nil
}

func (s *Session) record(m *provider.Message) {
	s.Messages = append(s.Messages, *m)
	if m.Meta != nil {
		s.TotalIn += m.Meta.InputTokens
		s.TotalOut += m.Meta.OutputTokens
	}
}

func (s *Session) writeLine(v any) error {
	if s.file == nil {
		if s.closed {
			return fmt.Errorf("session %s is closed", s.ID)
		}
		return nil // memory session: nothing to persist
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	n, err := s.file.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return s.file.Sync()
}

// Close flushes and closes the file (no-op for memory sessions).
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	s.closed = true
	return err
}

// SnapshotMessages returns a copy of the transcript that callers can range
// over without racing concurrent appends (e.g. completion announcements).
func (s *Session) SnapshotMessages() []provider.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]provider.Message(nil), s.Messages...)
}

// MessageCount returns the number of committed messages.
func (s *Session) MessageCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Messages)
}

// Totals returns the cumulative reported token totals.
func (s *Session) Totals() (in, out int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.TotalIn, s.TotalOut
}

// Info describes a saved session for listing purposes.
type Info struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	FirstTask string    `json:"firstTask"`
	Modified  time.Time `json:"modified"`
	SizeBytes int64     `json:"sizeBytes"`
	TotalIn   int       `json:"totalIn"`
	TotalOut  int       `json:"totalOut"`
	Messages  int       `json:"messages"`
}

// Search returns sessions whose transcript contains all terms
// (case-insensitive), newest first. Exhaustive but fine at JSONL scale;
// SQLite stays deferred (ROADMAP v0.6).
func Search(dir string, terms []string) ([]Info, error) {
	infos, err := List(dir)
	if err != nil || len(terms) == 0 {
		return infos, err
	}
	lower := make([]string, len(terms))
	for i, t := range terms {
		lower[i] = strings.ToLower(t)
	}
	var hits []Info
	for _, in := range infos {
		data, err := os.ReadFile(in.Path)
		if err != nil {
			continue
		}
		blob := strings.ToLower(string(data))
		all := true
		for _, t := range lower {
			if !strings.Contains(blob, t) {
				all = false
				break
			}
		}
		if all {
			hits = append(hits, in)
		}
	}
	return hits, nil
}

// ForkFrom copies messages 0..n (inclusive, 0-based) of src into a new
// session in dir — a branch point for resuming "what if" paths. n < 0
// forks the whole session. Returns the new session (open).
func ForkFrom(src *Session, dir string, n int) (*Session, error) {
	dst, err := Create(dir)
	if err != nil {
		return nil, err
	}
	if n < 0 || n >= len(src.Messages) {
		n = len(src.Messages) - 1
	}
	for i := 0; i <= n; i++ {
		if err := dst.Append(src.Messages[i]); err != nil {
			dst.Close()
			return nil, err
		}
	}
	return dst, nil
}

// List summarizes the sessions in dir, newest first. FirstTask is the first
// user message (truncated); scanning stops as soon as it is found.
func List(dir string) ([]Info, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	infos := make([]Info, 0, len(matches))
	for _, path := range matches {
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		info := Info{
			ID:        strings.TrimSuffix(filepath.Base(path), ".jsonl"),
			Path:      path,
			Modified:  st.ModTime(),
			SizeBytes: st.Size(),
		}
		if f, err := os.Open(path); err == nil {
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
			for sc.Scan() {
				var env envelope
				if json.Unmarshal(sc.Bytes(), &env) != nil || env.Type != "msg" {
					continue
				}
				info.Messages++
				if env.Message.Meta != nil {
					info.TotalIn += env.Message.Meta.InputTokens
					info.TotalOut += env.Message.Meta.OutputTokens
				}
				if env.Message.Role == provider.RoleUser && info.FirstTask == "" && !(env.Message.Meta != nil && env.Message.Meta.Summary) {
					info.FirstTask = strings.TrimSpace(env.Message.Content)
					if len(info.FirstTask) > 80 {
						info.FirstTask = info.FirstTask[:80] + "…"
					}
				}
			}
			f.Close()
		}
		infos = append(infos, info)
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Modified.After(infos[j].Modified) })
	return infos, nil
}
