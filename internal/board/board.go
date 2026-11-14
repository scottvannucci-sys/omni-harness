// Package board implements the kanban board (docs/specs/board.md): a
// file-backed card list per workspace at <workspace>/.omni/board.json.
// File-backed (not SQLite) keeps it greppable, diffable, and
// zero-dependency; concurrency uses a mutex plus write-temp-rename.
package board

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Columns are the board's fixed stages.
var Columns = []string{"backlog", "todo", "in-progress", "review", "done"}

// Card is one unit of work.
type Card struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Column  string    `json:"column"`
	Session string    `json:"session,omitempty"` // linked omni session
	Agent   string    `json:"agent,omitempty"`   // claimant (worker name)
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	Notes   []string  `json:"notes,omitempty"`
}

type boardFile struct {
	Cards []Card `json:"cards"`
}

// Board is one workspace's card list.
type Board struct {
	mu    sync.Mutex
	path  string
	cards []Card
	// onChange fires after every successful mutation (GUI refresh hook);
	// set via SetOnChange. Called without the mutex held.
	onChange func()
}

// Path returns the canonical board path for a workspace.
func Path(workDir string) string { return filepath.Join(workDir, ".omni", "board.json") }

// Load reads (or initializes) the board at workDir.
func Load(workDir string) (*Board, error) {
	b := &Board{path: Path(workDir)}
	data, err := os.ReadFile(b.path)
	if err != nil {
		if os.IsNotExist(err) {
			return b, nil // empty board
		}
		return nil, err
	}
	var f boardFile
	if err := json.Unmarshal(data, &f); err != nil {
		// a torn tail (kill mid-write) keeps the readable prefix like sessions
		return b, nil
	}
	b.cards = f.Cards
	return b, nil
}

// SetOnChange installs the mutation hook.
func (b *Board) SetOnChange(f func()) { b.mu.Lock(); b.onChange = f; b.mu.Unlock() }

// Cards returns a copy, ordered by column then id.
func (b *Board) Cards() []Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := append([]Card(nil), b.cards...)
	sort.Slice(out, func(i, j int) bool {
		ci, cj := indexOf(Columns, out[i].Column), indexOf(Columns, out[j].Column)
		if ci != cj {
			return ci < cj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return len(list)
}

// Add creates a card (column defaults to todo) and persists.
func (b *Board) Add(title, column string) (Card, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Card{}, fmt.Errorf("card title is required")
	}
	if column == "" {
		column = "todo"
	}
	if !validColumn(column) {
		return Card{}, fmt.Errorf("unknown column %q — use one of: %s", column, strings.Join(Columns, ", "))
	}
	b.mu.Lock()
	id := fmt.Sprintf("c-%03d", len(b.cards)+1)
	for _, c := range b.cards { // never reuse an id
		if c.ID == id {
			id = fmt.Sprintf("c-%03d", time.Now().UnixNano()%1000)
			break
		}
	}
	card := Card{ID: id, Title: title, Column: column, Created: time.Now(), Updated: time.Now()}
	b.cards = append(b.cards, card)
	err := b.saveLocked()
	b.mu.Unlock()
	b.changed()
	return card, err
}

// Move moves a card to a column and persists.
func (b *Board) Move(id, column string) error {
	if !validColumn(column) {
		return fmt.Errorf("unknown column %q — use one of: %s", column, strings.Join(Columns, ", "))
	}
	b.mu.Lock()
	card := b.findLocked(id)
	if card == nil {
		b.mu.Unlock()
		return fmt.Errorf("unknown card %q", id)
	}
	card.Column = column
	card.Updated = time.Now()
	err := b.saveLocked()
	b.mu.Unlock()
	b.changed()
	return err
}

// Note appends a note to a card and persists.
func (b *Board) Note(id, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("note text is required")
	}
	b.mu.Lock()
	card := b.findLocked(id)
	if card == nil {
		b.mu.Unlock()
		return fmt.Errorf("unknown card %q", id)
	}
	card.Notes = append(card.Notes, text)
	card.Updated = time.Now()
	err := b.saveLocked()
	b.mu.Unlock()
	b.changed()
	return err
}

// Claim assigns a card to a worker (column → in-progress) and persists.
func (b *Board) Claim(id, agent, session string) error {
	b.mu.Lock()
	card := b.findLocked(id)
	if card == nil {
		b.mu.Unlock()
		return fmt.Errorf("unknown card %q", id)
	}
	if card.Agent != "" && card.Agent != agent {
		b.mu.Unlock()
		return fmt.Errorf("card %s is already claimed by %s", id, card.Agent)
	}
	card.Agent = agent
	card.Session = session
	card.Column = "in-progress"
	card.Updated = time.Now()
	err := b.saveLocked()
	b.mu.Unlock()
	b.changed()
	return err
}

// Release clears a card's claim (worker finished or failed).
func (b *Board) Release(id string) error {
	b.mu.Lock()
	card := b.findLocked(id)
	if card == nil {
		b.mu.Unlock()
		return fmt.Errorf("unknown card %q", id)
	}
	card.Agent = ""
	card.Updated = time.Now()
	err := b.saveLocked()
	b.mu.Unlock()
	b.changed()
	return err
}

func (b *Board) findLocked(id string) *Card {
	for i := range b.cards {
		if b.cards[i].ID == id {
			return &b.cards[i]
		}
	}
	return nil
}

func validColumn(c string) bool { return indexOf(Columns, c) < len(Columns) }

// saveLocked writes atomically (temp + rename). Caller holds b.mu.
// Concurrent renames onto the same target transiently fail on Windows
// ("Access is denied" while another renamer holds the target) — retry
// briefly; the mutex makes retries safe because memory state is unchanged.
func (b *Board) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(b.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(boardFile{Cards: b.cards}, "", "  ")
	if err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		err = os.Rename(tmp, b.path)
		if err == nil {
			return nil
		}
		if attempt >= 20 { // ~1s of backoff, then report honestly
			return fmt.Errorf("could not persist the board after retries: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (b *Board) changed() {
	b.mu.Lock()
	f := b.onChange
	b.mu.Unlock()
	if f != nil {
		f()
	}
}

// Summary renders one line per non-done card for the system prompt.
func (b *Board) Summary() string {
	cards := b.Cards()
	var lines []string
	for _, c := range cards {
		if c.Column == "done" {
			continue
		}
		line := fmt.Sprintf("%s [%s] %s", c.ID, c.Column, c.Title)
		if c.Agent != "" {
			line += fmt.Sprintf(" (claimed by %s)", c.Agent)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}
