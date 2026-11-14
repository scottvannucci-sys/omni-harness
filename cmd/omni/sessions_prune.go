package main

// sessions prune (v1.1 session lifecycle): delete old transcripts with a
// dry-run default; board-linked sessions are kept (the board references
// them); open sessions abort the prune (the handler refuses).

import (
	"fmt"
	"time"

	"omni-harness/internal/board"
	"omni-harness/internal/session"
)

func sessionsPrune(c cfg, days int, yes bool) error {
	keep := map[string]bool{}
	// board-linked sessions survive (cards point at them)
	if b, err := board.Load("."); err == nil {
		for _, card := range b.Cards() {
			if card.Session != "" {
				keep[card.Session] = true
			}
		}
	}
	// dry run FIRST (scan-only, deletes nothing) — the -yes gate is real:
	// the first version called Prune unconditionally and the "dry run"
	// deleted files (found before any user data was harmed beyond test
	// sessions, v1.1)
	sum, err := session.Prune(c.sessionsDir, time.Duration(days)*24*time.Hour, keep, yes)
	if err != nil {
		return err
	}
	if len(sum.Removed) == 0 {
		fmt.Println("nothing to prune — all transcripts are within the retention window or board-linked")
		return nil
	}
	freed := ""
	if sum.Bytes > 1<<20 {
		freed = fmt.Sprintf(" (%.1f MB freed)", float64(sum.Bytes)/(1<<20))
	} else {
		freed = fmt.Sprintf(" (%d KB freed)", sum.Bytes/1024)
	}
	if !yes {
		fmt.Printf("DRY RUN — %d session(s) would be deleted%s:\n", len(sum.Removed), freed)
		for _, id := range sum.Removed {
			fmt.Println("  " + id)
		}
		fmt.Printf("re-run with -yes to delete (kept: %d board-linked or recent)\n", len(sum.Kept))
		return nil
	}
	fmt.Printf("pruned %d session(s)%s (kept %d board-linked or recent)\n", len(sum.Removed), freed, len(sum.Kept))
	return nil
}
