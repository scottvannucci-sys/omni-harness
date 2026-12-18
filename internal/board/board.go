// Package board implements the kanban board (docs/specs/board.md): a
// file-backed card list per workspace at <workspace>/.omni/board.json.
// File-backed (not SQLite) keeps it greppable, diffable, zero-dependency.
//
// Concurrency: a mutex is scoped to the canonical board path, not to one
// Board value. Every mutation reloads the file under that lock, changes one
// card, and atomically replaces the file; two independently loaded Board
// handles (tools, workers, GUI RPCs) therefore cannot overwrite each other's
// cards or reuse the same c-NNN id.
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

	"omni-harness/internal/filelock"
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

// pathLocks holds one mutex per canonical board path for this process.
var pathLocks sync.Map // string -> *sync.Mutex

func lockFor(path string) *sync.Mutex {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	key := strings.ToLower(filepath.Clean(abs))
	mu, _ := pathLocks.LoadOrStore(key, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// Board is a handle to one workspace's card list.
type Board struct {
	mu     sync.Mutex // guards cards + onChange fields only
	path   string
	fileMu *sync.Mutex // canonical path lock (shared by all handles)
	cards  []Card
	// onChange fires after every successful mutation (GUI refresh hook);
	// called without any lock held.
	onChange func()
}

// Path returns the canonical board path for a workspace.
func Path(workDir string) string { return filepath.Join(workDir, ".omni", "board.json") }

func readCards(path string) ([]Card, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var f boardFile
	if err := json.Unmarshal(data, &f); err != nil {
		// Never silently treat corruption as an empty board: the next
		// mutation would overwrite every card that was still recoverable.
		return nil, fmt.Errorf("board file %s is not valid JSON: %v — refusing to overwrite it; repair or move the file and retry", path, err)
	}
	return f.Cards, nil
}

// Load reads (or initializes) the board at workDir. The returned handle is
// cheap; reads and mutations reload the shared on-disk state under the
// process-wide path lock.
func Load(workDir string) (*Board, error) {
	path := Path(workDir)
	b := &Board{path: path, fileMu: lockFor(path)}
	b.fileMu.Lock()
	cards, err := readCards(path)
	b.fileMu.Unlock()
	if err != nil {
		return nil, err
	}
	b.cards = cards
	return b, nil
}

// SetOnChange installs the mutation hook on this handle.
func (b *Board) SetOnChange(f func()) { b.mu.Lock(); b.onChange = f; b.mu.Unlock() }

// Cards returns a snapshot ordered by column then id.
func (b *Board) Cards() []Card {
	b.fileMu.Lock()
	if cards, err := readCards(b.path); err == nil {
		b.mu.Lock()
		b.cards = cards
		b.mu.Unlock()
	}
	b.mu.Lock()
	out := append([]Card(nil), b.cards...)
	b.mu.Unlock()
	b.fileMu.Unlock()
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

// loadForMutation loads the current file while b.fileMu is held.
func (b *Board) loadForMutation() ([]Card, error) {
	cards, err := readCards(b.path)
	if err != nil {
		return nil, err
	}
	return append([]Card(nil), cards...), nil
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
	b.fileMu.Lock()
	fileLock, lerr := filelock.Acquire(b.path)
	if lerr != nil {
		b.fileMu.Unlock()
		return Card{}, lerr
	}
	cards, err := b.loadForMutation()
	if err != nil {
		fileLock.Release()
		b.fileMu.Unlock()
		return Card{}, err
	}
	used := func(id string) bool {
		for _, c := range cards {
			if c.ID == id {
				return true
			}
		}
		return false
	}
	id := fmt.Sprintf("c-%03d", len(cards)+1)
	for n := 0; used(id); n++ { // never reuse an id, even after deletions
		if n == 0 {
			id = fmt.Sprintf("c-%03d", time.Now().UnixNano()%1000)
		} else {
			id = fmt.Sprintf("c-%03d", (time.Now().UnixNano()+int64(n))%100000)
		}
	}
	now := time.Now()
	card := Card{ID: id, Title: title, Column: column, Created: now, Updated: now}
	cards = append(cards, card)
	err = b.saveLocked(cards)
	if err == nil {
		b.mu.Lock()
		b.cards = cards
		b.mu.Unlock()
	}
	fileLock.Release()
	b.fileMu.Unlock()
	if err != nil {
		return Card{}, err
	}
	b.changed()
	return card, nil
}

// Move moves a card to a column and persists.
func (b *Board) Move(id, column string) error {
	if !validColumn(column) {
		return fmt.Errorf("unknown column %q — use one of: %s", column, strings.Join(Columns, ", "))
	}
	return b.mutate(func(cards []Card) error {
		card := find(cards, id)
		if card == nil {
			return fmt.Errorf("unknown card %q", id)
		}
		card.Column = column
		card.Updated = time.Now()
		return nil
	})
}

// Note appends a note to a card and persists.
func (b *Board) Note(id, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("note text is required")
	}
	return b.mutate(func(cards []Card) error {
		card := find(cards, id)
		if card == nil {
			return fmt.Errorf("unknown card %q", id)
		}
		card.Notes = append(card.Notes, text)
		card.Updated = time.Now()
		return nil
	})
}

// Claim assigns a card to a worker (column → in-progress) and persists.
func (b *Board) Claim(id, agent, session string) error {
	return b.mutate(func(cards []Card) error {
		card := find(cards, id)
		if card == nil {
			return fmt.Errorf("unknown card %q", id)
		}
		if card.Agent != "" && card.Agent != agent {
			return fmt.Errorf("card %s is already claimed by %s", id, card.Agent)
		}
		card.Agent = agent
		card.Session = session
		card.Column = "in-progress"
		card.Updated = time.Now()
		return nil
	})
}

// Release clears a card's claim (worker finished or failed).
func (b *Board) Release(id string) error {
	return b.mutate(func(cards []Card) error {
		card := find(cards, id)
		if card == nil {
			return fmt.Errorf("unknown card %q", id)
		}
		card.Agent = ""
		card.Updated = time.Now()
		return nil
	})
}

// mutate runs one reload→change→save transaction under the path lock.
func (b *Board) mutate(fn func([]Card) error) error {
	b.fileMu.Lock()
	fileLock, lerr := filelock.Acquire(b.path)
	if lerr != nil {
		b.fileMu.Unlock()
		return lerr
	}
	cards, err := b.loadForMutation()
	if err == nil {
		if err = fn(cards); err == nil {
			err = b.saveLocked(cards)
		}
	}
	if err == nil {
		b.mu.Lock()
		b.cards = cards
		b.mu.Unlock()
	}
	fileLock.Release()
	b.fileMu.Unlock()
	if err != nil {
		return err
	}
	b.changed()
	return nil
}

func find(cards []Card, id string) *Card {
	for i := range cards {
		if cards[i].ID == id {
			return &cards[i]
		}
	}
	return nil
}

func validColumn(c string) bool { return indexOf(Columns, c) < len(Columns) }

// saveLocked writes atomically with a unique temp file. Caller holds
// b.fileMu. Windows can transiently reject a rename while another process
// reads the destination, so retry briefly.
func (b *Board) saveLocked(cards []Card) error {
	dir := filepath.Dir(b.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(boardFile{Cards: cards}, "", "  ")
	if err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, ".board-*.tmp")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o644)
	for attempt := 0; ; attempt++ {
		err = os.Rename(tmp, b.path)
		if err == nil {
			cleanup = false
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
