// Package spend tracks aggregate token usage per workspace with a daily
// cap (v1.1 Tier-A): file-backed at <workspace>/.omni/spend.json,
// date-keyed so the counter resets at local midnight. Nil-safe like obs.
package spend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"omni-harness/internal/filelock"
)

// Tracker persists today's token total.
type Tracker struct {
	mu   sync.Mutex
	path string
	now  func() time.Time // injectable for tests
}

type spendFile struct {
	Date   string `json:"date"`
	Tokens int    `json:"tokens"`
}

// Path returns the canonical spend file for a workspace.
func Path(workDir string) string { return filepath.Join(workDir, ".omni", "spend.json") }

// New returns a tracker persisting at path.
func New(path string) *Tracker {
	return &Tracker{path: path, now: time.Now}
}

// Path returns the backing file ("" for nil).
func (t *Tracker) Path() string {
	if t == nil {
		return ""
	}
	return t.path
}

func (t *Tracker) loadLocked() spendFile {
	var f spendFile
	if data, err := os.ReadFile(t.path); err == nil {
		_ = json.Unmarshal(data, &f)
	}
	today := t.now().Format("2006-01-02")
	if f.Date != today {
		f = spendFile{Date: today} // new day: reset
	}
	return f
}

// Add records n tokens and persists (best-effort; never fails the caller).
func (t *Tracker) Add(n int) {
	if t == nil || n <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(t.path), 0o755); err != nil {
		return
	}
	// Per-Tracker mutexes do not coordinate separate omni processes (serve,
	// CLI, workers launched elsewhere); the filesystem lock serializes the
	// read-modify-write across processes as well as goroutines.
	lock, lerr := filelock.Acquire(t.path)
	if lerr != nil {
		return
	}
	defer lock.Release()
	f := t.loadLocked()
	f.Tokens += n
	b, err := json.Marshal(f)
	if err != nil {
		return
	}
	tmp := t.path + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		for attempt := 0; attempt < 20; attempt++ {
			if os.Rename(tmp, t.path) == nil {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
}

// Today returns the tokens used so far today (0 for nil).
func (t *Tracker) Today() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.loadLocked().Tokens
}

// OverCap reports whether today's usage meets or exceeds the cap
// (cap <= 0 means unlimited). Nil-safe.
func (t *Tracker) OverCap(cap int) bool {
	if t == nil || cap <= 0 {
		return false
	}
	return t.Today() >= cap
}
