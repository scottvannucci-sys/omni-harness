package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Full streamed tool-call sequence: text deltas, fragmented tool arguments
// across two chunks, finish_reason, usage, then [DONE] — the shape confirmed
// on the real endpoint (GLM-5.3-Flash / tensorfold).
const sseFixture = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"pa\"}}]}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"th\\\":\\\"x.txt\\\"}\"}}]}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n" +
	"data: [DONE]\n\n"

func TestOpenAIParsesStreamedToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %q", r.URL.Path)
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer dummy" {
			t.Errorf("auth header = %q, want dummy bearer", got)
		}
		io.WriteString(w, sseFixture)
	}))
	defer srv.Close()

	p := NewOpenAI(OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	tools := []ToolDef{{Name: "read_file", Description: "d", Parameters: json.RawMessage(`{"type":"object"}`)}}
	evs, err := p.Stream(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, tools)
	if err != nil {
		t.Fatal(err)
	}

	var text strings.Builder
	var done *Event
	for ev := range evs {
		switch ev.Kind {
		case EventDelta:
			text.WriteString(ev.Text)
		case EventDone:
			e := ev
			done = &e
		case EventError:
			t.Fatalf("unexpected stream error: %v", ev.Err)
		}
	}
	if text.String() != "Hello" {
		t.Fatalf("content = %q, want %q", text.String(), "Hello")
	}
	if done == nil {
		t.Fatal("no EventDone received")
	}
	if len(done.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(done.ToolCalls))
	}
	tc := done.ToolCalls[0]
	if tc.ID != "c1" || tc.Name != "read_file" || string(tc.Args) != `{"path":"x.txt"}` {
		t.Fatalf("assembled call = %+v", tc)
	}
	if done.Usage == nil || done.Usage.InputTokens != 10 || done.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v", done.Usage)
	}
}

func TestOpenAIRetriesServerErrors(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusBadGateway)
			return
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := NewOpenAI(OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	evs, err := p.Stream(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	for ev := range evs {
		if ev.Kind == EventError {
			t.Fatalf("unexpected error after retry: %v", ev.Err)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want 2 (one retry)", got)
	}
}

func TestOpenAINonRetryableIsGuidance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
	}))
	defer srv.Close()

	p := NewOpenAI(OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	_, err := p.Stream(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "model not found") || !strings.Contains(err.Error(), "404") {
		t.Fatalf("error should carry status and server message, got: %v", err)
	}
}

func TestOpenAICutStreamBecomesErrCutStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		// no [DONE], no finish_reason — connection closes
	}))
	defer srv.Close()

	p := NewOpenAI(OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	evs, err := p.Stream(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var last *Event
	for ev := range evs {
		e := ev
		last = &e
	}
	if last == nil || last.Kind != EventError || !errors.Is(last.Err, ErrCutStream) {
		t.Fatalf("want terminal EventError wrapping ErrCutStream, got %+v", last)
	}
}

func TestMetaStrippedBeforeSend(t *testing.T) {
	fixed := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	msgs := []Message{{Role: RoleAssistant, Content: "x", Meta: &Meta{At: fixed, OutputTokens: 9}}}
	mapped := MapFromCanonical(msgs)
	if mapped[0].Meta != nil {
		t.Fatal("Meta must be stripped before the wire")
	}
}
