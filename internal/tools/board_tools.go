package tools

// Board tools (v1.1 multi-agent, docs/specs/board.md): the model reads and
// updates the workspace kanban board. The board file is harness-owned
// metadata (.omni/board.json) — not user files — so mutators are
// read-permissioned (no approval prompt); recorded in DECISIONS #33.

import (
	stdctx "context"
	"encoding/json"
	"fmt"

	"omni-harness/internal/board"
	"omni-harness/internal/provider"
)

// boardFor returns the workspace board (per Env workdir), memoized per call.
func boardFor(e *Env) (*board.Board, error) {
	b, err := board.Load(e.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("could not load the board: %v", err)
	}
	if f := e.boardOnChange; f != nil {
		b.SetOnChange(f)
	}
	return b, nil
}

type boardListTool struct{ env *Env }

func (t boardListTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "board_list",
		Description: "Read the workspace kanban board: every card with id, column, claimant, and notes. Use it to see available work and report status.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	}
}
func (t boardListTool) PermLevel() Permission { return PermReadOnly }
func (t boardListTool) Exec(_ stdctx.Context, _ json.RawMessage) (string, error) {
	b, err := boardFor(t.env)
	if err != nil {
		return "", err
	}
	cards := b.Cards()
	if len(cards) == 0 {
		return "(the board is empty — add cards with board_add)", nil
	}
	out := ""
	for _, c := range cards {
		out += fmt.Sprintf("%s [%s] %s", c.ID, c.Column, c.Title)
		if c.Agent != "" {
			out += fmt.Sprintf(" (claimed by %s, session %s)", c.Agent, c.Session)
		}
		for _, n := range c.Notes {
			out += fmt.Sprintf("\n      note: %s", n)
		}
		out += "\n"
	}
	return out, nil
}

type boardAddTool struct{ env *Env }

func (t boardAddTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "board_add",
		Description: "Add a card to the workspace kanban board (column defaults to todo; one of backlog|todo|in-progress|review|done). Use it to record new work items the user or you identified.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"title":{"type":"string","description":"what the work is"},"column":{"type":"string","enum":["backlog","todo","in-progress","review","done"]}},` +
			`"required":["title"]}`),
	}
}
func (t boardAddTool) PermLevel() Permission { return PermReadOnly }
func (t boardAddTool) Exec(_ stdctx.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Title  string `json:"title"`
		Column string `json:"column"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	b, err := boardFor(t.env)
	if err != nil {
		return "", err
	}
	card, err := b.Add(a.Title, a.Column)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("added %s [%s] %s", card.ID, card.Column, card.Title), nil
}

type boardMoveTool struct{ env *Env }

func (t boardMoveTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "board_move",
		Description: "Move a board card to another column (backlog|todo|in-progress|review|done). Move a card you finished to review; move it to done after the user confirms.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"id":{"type":"string","description":"card id, e.g. c-001"},` +
			`"column":{"type":"string","enum":["backlog","todo","in-progress","review","done"]}},` +
			`"required":["id","column"]}`),
	}
}
func (t boardMoveTool) PermLevel() Permission { return PermReadOnly }
func (t boardMoveTool) Exec(_ stdctx.Context, raw json.RawMessage) (string, error) {
	var a struct {
		ID     string `json:"id"`
		Column string `json:"column"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	b, err := boardFor(t.env)
	if err != nil {
		return "", err
	}
	if err := b.Move(a.ID, a.Column); err != nil {
		return "", err
	}
	return fmt.Sprintf("moved %s to %s", a.ID, a.Column), nil
}

type boardNoteTool struct{ env *Env }

func (t boardNoteTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "board_note",
		Description: "Append a note to a board card (findings, acceptance criteria, blockers). Notes are visible to the user and other agents.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"id":{"type":"string","description":"card id"},"text":{"type":"string","description":"the note"}},` +
			`"required":["id","text"]}`),
	}
}
func (t boardNoteTool) PermLevel() Permission { return PermReadOnly }
func (t boardNoteTool) Exec(_ stdctx.Context, raw json.RawMessage) (string, error) {
	var a struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	b, err := boardFor(t.env)
	if err != nil {
		return "", err
	}
	if err := b.Note(a.ID, a.Text); err != nil {
		return "", err
	}
	return fmt.Sprintf("noted on %s", a.ID), nil
}

// RegisterBoardTools adds the kanban tools (called from RegisterBuiltins).
func RegisterBoardTools(reg *Registry) {
	env := reg.Env()
	for _, t := range []Tool{
		boardListTool{env}, boardAddTool{env}, boardMoveTool{env}, boardNoteTool{env},
	} {
		_ = reg.Register(t)
	}
}
