// Package filelock provides a small cross-process advisory lock using an
// atomically-created lock directory. It is stdlib-only and works on Windows
// and Unix. Intended for short best-effort state mutations (board.json,
// spend.json) — not for long-running workload ownership.
package filelock

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultWait  = 10 * time.Second
	staleAfter   = 30 * time.Second
	retryBackoff = 15 * time.Millisecond
)

// Lock is an held lock. Release removes the lock directory. It is safe to
// call Release more than once.
type Lock struct {
	path    string
	released bool
}

// Acquire locks target+".lock". The parent directory of target must exist.
// A lock directory older than staleAfter is assumed abandoned by a crashed
// process and removed; operations guarded by this package are short.
func Acquire(target string) (*Lock, error) {
	lockPath := target + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("could not create lock parent for %s: %w", lockPath, err)
	}
	deadline := time.Now().Add(defaultWait)
	for {
		err := os.Mkdir(lockPath, 0o700)
		if err == nil {
			return &Lock{path: lockPath}, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("could not acquire lock %s: %w", lockPath, err)
		}
		if st, serr := os.Stat(lockPath); serr == nil && time.Since(st.ModTime()) > staleAfter {
			// Stale recovery: a crashed holder cannot run RemoveAll. Two
			// waiters may race here, but only one can win the next Mkdir.
			_ = os.RemoveAll(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for lock %s (another omni process may be updating this workspace)", lockPath)
		}
		time.Sleep(retryBackoff)
	}
}

// Release removes the lock directory. Call exactly once per Acquire.
func (l *Lock) Release() {
	if l == nil || l.released {
		return
	}
	l.released = true
	_ = os.RemoveAll(l.path)
}
