package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReviewTruncatedToolCallIsCutStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{\\\"command\\\":\\\"echo hi\"}}]}}]}\n\n")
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
		t.Fatalf("truncated tool-call stream must end EventError(ErrCutStream), got %+v", last)
	}
}

func TestReviewSparseToolCallIndicesDoNotPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":2,\"id\":\"c3\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"x\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	p := NewOpenAI(OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	evs, err := p.Stream(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, []ToolDef{
		{
			Name:       "read_file",
			Parameters: []byte(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var done *Event
	for ev := range evs {
		e := ev
		if e.Kind == EventDone {
			done = &e
		}
	}
	if done == nil || len(done.ToolCalls) != 1 || done.ToolCalls[0].ID != "c3" || done.ToolCalls[0].Name != "read_file" {
		t.Fatalf("sparse tool index not assembled: %+v", done)
	}
}
