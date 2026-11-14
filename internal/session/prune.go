package session

// Prune (v1.1 session lifecycle): delete transcript files older than a
// cutoff, except sessions the caller wants kept (board-linked sessions are
// keepable by the CLI). Open sessions are the caller's responsibility —
// the CLI refuses to prune a workspace with open sessions via the handler.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PrunedSummary reports what Prune did.
type PrunedSummary struct {
	Removed []string
	Kept    []string
	Bytes   int64
}

// Prune removes .jsonl transcripts in dir whose modification time is older
// than cutoff, skipping ids in keep. With delete=false it is a scan-only
// dry run (nothing is removed) — the CLI's default. Returns what was (or
// would be) removed and how many bytes are involved.
func Prune(dir string, olderThan time.Duration, keep map[string]bool, delete bool) (*PrunedSummary, error) {
	cutoff := time.Now().Add(-olderThan)
	sum := &PrunedSummary{Removed: []string{}, Kept: []string{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return sum, nil // nothing to prune
		}
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(name, ".jsonl")
		if keep[id] {
			sum.Kept = append(sum.Kept, id)
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(cutoff) {
			sum.Kept = append(sum.Kept, id)
			continue
		}
		// scan-only dry run: report the candidate, touch nothing
		if !delete {
			sum.Removed = append(sum.Removed, id)
			sum.Bytes += info.Size()
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return sum, fmt.Errorf("could not remove %s: %v", name, err)
		}
		sum.Removed = append(sum.Removed, id)
		sum.Bytes += info.Size()
	}
	return sum, nil
}
