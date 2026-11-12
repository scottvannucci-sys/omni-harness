package main

// Input history (v1.1): shared ring buffer for prompt recall.
// CLI chat exposes /history + /h<N>; TUI and GUI bind it to Up/Down.

type inputHistory struct {
	items []string
	max   int
}

func newInputHistory(max int) *inputHistory { return &inputHistory{max: max} }

func (h *inputHistory) add(s string) {
	if s == "" {
		return
	}
	// skip exact duplicate of the previous entry
	if len(h.items) > 0 && h.items[len(h.items)-1] == s {
		return
	}
	h.items = append(h.items, s)
	if len(h.items) > h.max {
		h.items = h.items[len(h.items)-h.max:]
	}
}

// recall returns the entry n back (1 = previous).
func (h *inputHistory) recall(n int) (string, bool) {
	if n <= 0 || n > len(h.items) {
		return "", false
	}
	return h.items[len(h.items)-n], true
}
