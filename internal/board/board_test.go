package board

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestBoardCRUDAndPersistence(t *testing.T) {
	ws := t.TempDir()
	b, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Cards()) != 0 {
		t.Fatal("fresh board must be empty")
	}
	card, err := b.Add("write the report", "")
	if err != nil || card.ID == "" || card.Column != "todo" {
		t.Fatalf("add: %v %+v", err, card)
	}
	if _, err := b.Add("", ""); err == nil {
		t.Fatal("empty title must fail")
	}
	if _, err := b.Add("x", "nowhere"); err == nil {
		t.Fatal("bad column must fail")
	}
	if err := b.Move(card.ID, "in-progress"); err != nil {
		t.Fatal(err)
	}
	if err := b.Note(card.ID, "needs numbers from finance"); err != nil {
		t.Fatal(err)
	}
	if err := b.Claim(card.ID, "worker-1", "sess-1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Claim(card.ID, "worker-2", "sess-2"); err == nil {
		t.Fatal("double claim must fail")
	}
	// persistence: reload and verify everything survived
	b2, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	cards := b2.Cards()
	if len(cards) != 1 {
		t.Fatalf("cards after reload = %d", len(cards))
	}
	c := cards[0]
	if c.Column != "in-progress" || c.Agent != "worker-1" || c.Session != "sess-1" || len(c.Notes) != 1 {
		t.Fatalf("state lost across reload: %+v", c)
	}
	if err := b2.Move("c-999", "done"); err == nil {
		t.Fatal("unknown card must fail")
	}
	if err := b2.Release(card.ID); err != nil {
		t.Fatal(err)
	}
	if c3 := b2.Cards()[0]; c3.Agent != "" {
		t.Fatalf("claim not released: %+v", c3)
	}
}

func TestBoardSummaryExcludesDone(t *testing.T) {
	ws := t.TempDir()
	b, _ := Load(ws)
	a, _ := b.Add("task one", "todo")
	c, _ := b.Add("task two", "done")
	s := b.Summary()
	if !strings.Contains(s, a.ID) || !strings.Contains(s, "task one") {
		t.Fatalf("summary missing open card: %q", s)
	}
	if strings.Contains(s, c.ID) || strings.Contains(s, "task two") {
		t.Fatalf("summary must exclude done cards: %q", s)
	}
	if s2 := (func() string { b3, _ := Load(t.TempDir()); return b3.Summary() })(); s2 != "" {
		t.Fatalf("empty board summary = %q", s2)
	}
}

func TestBoardConcurrentMutations(t *testing.T) {
	ws := t.TempDir()
	b, _ := Load(ws)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			card, err := b.Add(string(rune('a'+i%26)), "backlog")
			if err != nil {
				t.Errorf("add: %v", err)
				return
			}
			if err := b.Note(card.ID, "note"); err != nil {
				t.Errorf("note: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if got := len(b.Cards()); got != 20 {
		t.Fatalf("cards = %d, want 20 (lost updates?)", got)
	}
	if _, err := os.Stat(filepath.Join(ws, ".omni", "board.json")); err != nil {
		t.Fatal("board file missing")
	}
}

func TestBoardOnChangeHook(t *testing.T) {
	ws := t.TempDir()
	b, _ := Load(ws)
	hits := 0
	b.SetOnChange(func() { hits++ })
	b.Add("x", "")
	b.Move(b.Cards()[0].ID, "done")
	if hits != 2 {
		t.Fatalf("onChange fired %d times, want 2", hits)
	}
}

func TestReviewSeparateBoardHandlesDoNotLoseUpdates(t *testing.T) {
	ws := t.TempDir()
	// Two independently loaded handles model a tool call and a worker/RPC
	// operating concurrently. Each must see the other's committed card.
	a, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.Add("from A", "todo")
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.Add("from B", "todo")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Note(first.ID, "A note"); err != nil {
		t.Fatal(err)
	}
	if err := b.Move(second.ID, "review"); err != nil {
		t.Fatal(err)
	}
	final, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	cards := final.Cards()
	if len(cards) != 2 || cards[0].ID == cards[1].ID {
		t.Fatalf("lost update or duplicate id across handles: %+v", cards)
	}
	byID := map[string]Card{}
	for _, c := range cards {
		byID[c.ID] = c
	}
	if len(byID[first.ID].Notes) != 1 || byID[second.ID].Column != "review" {
		t.Fatalf("cross-handle mutations overwritten: %+v", cards)
	}
}

func TestReviewConcurrentSeparateHandles(t *testing.T) {
	ws := t.TempDir()
	const n = 12
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			b, err := Load(ws)
			if err == nil {
				_, err = b.Add(string(rune('a'+i)), "todo")
			}
			errs <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	final, err := Load(ws)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(final.Cards()); got != n {
		t.Fatalf("cards = %d, want %d (lost concurrent updates)", got, n)
	}
}
