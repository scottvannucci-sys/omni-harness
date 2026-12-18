package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOllamaRawSummaryUsesNativeEndpointAndReportsUsage(t *testing.T) {
	var gotPath string
	var req struct {
		Model    string    `json:"model"`
		Stream   bool      `json:"stream"`
		Messages []wireMsg `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&req)
		_, _ = w.Write([]byte(`{"model":"qwen","message":{"role":"assistant","content":" condensed summary "},"done":true,"prompt_eval_count":123,"eval_count":45}`))
	}))
	defer srv.Close()
	o := NewOllama(OllamaConfig{BaseURL: srv.URL, Model: "qwen"})
	res, err := o.CompleteRawWithUsage(context.Background(), "system prompt", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/chat" || req.Stream || len(req.Messages) != 2 || req.Messages[0].Role != "system" {
		t.Fatalf("wrong native request: path=%s req=%+v", gotPath, req)
	}
	if res.Text != "condensed summary" || res.InputTokens != 123 || res.OutputTokens != 45 {
		t.Fatalf("summary/usage wrong: %+v", res)
	}
}
