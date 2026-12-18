package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWireToolNamesCatalog(t *testing.T) {
	names := []string{
		"cena.predict",
		"cena_predict",
		"cena-predict",
		strings.Repeat("a", 100),
		"工具.查詢",
	}

	var defs []ToolDef

	for _, name := range names {
		defs = append(defs, ToolDef{Name: name})
	}

	req := chatRequest{}

	reverse, err := mapWireToolNames(&req, defs)
	if err != nil {
		t.Fatal(err)
	}

	for i, tool := range req.Tools {
		alias := tool.Function.Name

		if !validWireToolName.MatchString(alias) ||
			reverse[alias] != names[i] ||
			defs[i].Name != names[i] {
			t.Fatalf("invalid mapping: %q", alias)
		}
	}

	if req.Tools[1].Function.Name != names[1] ||
		req.Tools[2].Function.Name != names[2] {
		t.Fatal("valid tool name changed")
	}

	for _, conflict := range [][]ToolDef{
		{
			{Name: "cena.predict"},
			{Name: wireToolName("cena.predict")},
		},
		{
			{Name: "cena.predict"},
			{Name: "cena.predict"},
		},
	} {
		if _, err := mapWireToolNames(
			&chatRequest{}, conflict,
		); err == nil {
			t.Fatal("collision or duplicate accepted")
		}
	}
}

func TestWireToolNamesStream(t *testing.T) {
	canonical := "cena.predict"
	alias := wireToolName(canonical)

	requests := make(chan chatRequest, 3)

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			var req chatRequest

			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", 400)
				return
			}

			requests <- req

			w.Header().Set("Content-Type", "text/event-stream")

			name := alias

			if len(req.Messages) > 0 &&
				req.Messages[0].Content != nil &&
				*req.Messages[0].Content == "reject" {
				name = "unadvertised_tool"
			}

			chunk := map[string]any{
				"choices": []any{
					map[string]any{
						"delta": map[string]any{
							"tool_calls": []any{
								map[string]any{
									"index": 0,
									"id":    "call_1",
									"function": map[string]any{
										"name":      name,
										"arguments": "{}",
									},
								},
							},
						},
						"finish_reason": "tool_calls",
					},
				},
			}

			b, _ := json.Marshal(chunk)

			fmt.Fprintf(
				w, "data: %s\n\ndata: [DONE]\n\n", b,
			)
		},
	))

	defer server.Close()

	p := NewOpenAI(OpenAIConfig{
		BaseURL: server.URL,
		Model:   "test",
	})

	defs := []ToolDef{
		{
			Name:       canonical,
			Parameters: json.RawMessage(`{"type":"object"}`),
		},
	}

	run := func(msgs []Message) Event {
		t.Helper()

		ctx, cancel := context.WithTimeout(
			context.Background(), 5*time.Second,
		)
		defer cancel()

		ch, err := p.Stream(ctx, msgs, defs)
		if err != nil {
			t.Fatal(err)
		}

		var terminal Event

		for ev := range ch {
			terminal = ev
		}

		return terminal
	}

	ev := run([]Message{
		{Role: RoleUser, Content: "predict"},
	})

	first := <-requests

	if first.Tools[0].Function.Name != alias ||
		ev.Kind != EventDone ||
		len(ev.ToolCalls) != 1 ||
		ev.ToolCalls[0].Name != canonical {
		t.Fatalf("bad first round trip: %+v", ev)
	}

	history := []Message{
		{Role: RoleAssistant, ToolCalls: ev.ToolCalls},
		{
			Role:       RoleTool,
			ToolCallID: "call_1",
			ToolName:   canonical,
			Content:    "ok",
		},
	}

	ev = run(history)

	second := <-requests

	if second.Messages[0].ToolCalls[0].Function.Name != alias ||
		history[0].ToolCalls[0].Name != canonical ||
		ev.Kind != EventDone {
		t.Fatal("history mapping failed")
	}

	ev = run([]Message{
		{Role: RoleUser, Content: "reject"},
	})

	<-requests

	if ev.Kind != EventError || len(ev.ToolCalls) != 0 {
		t.Fatal("unadvertised call accepted")
	}
}
