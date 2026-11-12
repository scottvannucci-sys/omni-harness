// Package session persists transcripts as append-only JSONL: one header line,
// then one line per message — exactly what the model saw, post-truncation.
// Crash-safe by construction; grep-able; the transcript doubles as eval input.
package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"omni-harness/internal/provider"
)

// Session is one conversation: an open JSONL file plus its in-memory history.
type Session struct {
	ID       string
	Messages []provider.Message
	TotalIn  int
	TotalOut int

	path string
	file *os.File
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
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s := &Session{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), path: path, file: f}

	rf, err := os.Open(path)
	if err != nil {
		f.Close()
		return nil, err
	}
	defer rf.Close()
	sc := bufio.NewScanner(rf)
	sc.Buffer(make([]byte, 0, 64<<10), 32<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var h header
		if json.Unmarshal(line, &h) == nil && h.Type == "header" {
			continue
		}
		var env envelope
		if err := json.Unmarshal(line, &env); err != nil {
			// a torn line can only be the file tail (kill mid-write with
			// O_APPEND): keep the intact prefix instead of refusing the
			// whole transcript — crash recovery beats strictness here
			break
		}
		if env.Type == "msg" {
			s.record(&env.Message)
		}
	}
	return s, sc.Err()
}

// Append stores a message: memory, then disk (disk failure is fatal to the turn).
func (s *Session) Append(m provider.Message) error {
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
		return nil // memory session: nothing to persist
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.file.Write(append(data, '\n'))
	return s.file.Sync()
}

// Close flushes and closes the file (no-op for memory sessions).
func (s *Session) Close() error {
	if s.file == nil {
		return nil
	}
	return s.file.Close()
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
