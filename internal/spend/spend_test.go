package spend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrackerCountsAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spend.json")
	tr := New(path)
	tr.Add(100)
	tr.Add(50)
	if got := tr.Today(); got != 150 {
		t.Fatalf("Today = %d, want 150", got)
	}
	// persisted across trackers
	tr2 := New(path)
	if got := tr2.Today(); got != 150 {
		t.Fatalf("persisted Today = %d, want 150", got)
	}
	if tr.Path() != path {
		t.Fatal("path mismatch")
	}
}

func TestTrackerResetsAtDateChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spend.json")
	tr := New(path)
	tr.Add(500)
	// simulate the next day
	tr.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	if got := tr.Today(); got != 0 {
		t.Fatalf("new day Today = %d, want 0 (reset)", got)
	}
	tr.Add(10)
	if got := tr.Today(); got != 10 {
		t.Fatalf("after reset add = %d, want 10", got)
	}
}

func TestTrackerNilSafe(t *testing.T) {
	var tr *Tracker
	tr.Add(100) // no-op
	if tr.Today() != 0 {
		t.Fatal("nil Today must be 0")
	}
	if tr.OverCap(1) {
		t.Fatal("nil never over cap")
	}
	if tr.Path() != "" {
		t.Fatal("nil path empty")
	}
}

func TestOverCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spend.json")
	tr := New(path)
	if tr.OverCap(100) {
		t.Fatal("empty tracker under cap")
	}
	tr.Add(100)
	if !tr.OverCap(100) {
		t.Fatal("at cap must be over")
	}
	if tr.OverCap(0) {
		t.Fatal("cap 0 = unlimited")
	}
	// file shape sanity
	b, _ := os.ReadFile(path)
	var f map[string]any
	if json.Unmarshal(b, &f) != nil || f["tokens"].(float64) != 100 {
		t.Fatalf("file shape wrong: %s", b)
	}
	if filepath.Dir(path) == "" {
		t.Fatal("unreachable")
	}
	_ = filepath.Join
}
