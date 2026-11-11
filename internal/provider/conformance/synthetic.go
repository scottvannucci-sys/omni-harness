package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"omni-harness/internal/provider"
)

// SyntheticDriver builds a Fake provider whose scripted steps satisfy each
// scenario — the reference contract that real adapters must match. The Fake
// has no retry logic (retrying is adapter behavior), so it covers S1–S5.
func SyntheticDriver(t *testing.T, scenario string) provider.Provider {
	t.Helper()
	f := &provider.Fake{}
	switch scenario {
	case "S1":
		f.Steps = []provider.FakeStep{{
			Deltas: []provider.FakeDelta{{Text: "hel"}, {Text: "lo"}},
			Usage:  &provider.Usage{InputTokens: 3, OutputTokens: 2},
		}}
	case "S2":
		f.Steps = []provider.FakeStep{{
			ToolCalls: []provider.ToolCall{{ID: "c1", Name: "get_time", Args: []byte(`{}`)}},
		}}
	case "S3":
		f.Steps = []provider.FakeStep{{
			ToolCalls: []provider.ToolCall{
				{ID: "c1", Name: "get_time", Args: []byte(`{"tz":"utc"}`)},
				{ID: "c2", Name: "get_time", Args: []byte(`{"tz":"local"}`)},
			},
		}}
	case "S4":
		f.Steps = []provider.FakeStep{{
			ToolCalls: []provider.ToolCall{{
				ID: "c1", Name: "get_time",
				ParseErr: "the model emitted tool arguments that are not valid JSON",
				RawArgs:  `{"tz": `,
			}},
		}}
	case "S5":
		f.Steps = []provider.FakeStep{{
			Deltas: []provider.FakeDelta{{Text: "partial"}},
			Err:    provider.ErrCutStream,
		}}
	default:
		t.Fatalf("fake driver does not cover scenario %q", scenario)
	}
	return f
}

// openAISyntheticServer serves the OpenAI SSE dialect for one scenario.
func openAISyntheticServer(scenario string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch scenario {
		case "S1":
			sse(w,
				`{"choices":[{"delta":{"content":"hel"}}]}`,
				`{"choices":[{"delta":{"content":"lo"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
				`[DONE]`)
		case "S2":
			// arguments fragmented across chunks: assembly is the adapter's job
			sse(w,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"get_time","arguments":"{\"tz\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"utc\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`)
		case "S3":
			sse(w,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"get_time","arguments":"{\"tz\":\"utc\"}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"get_time","arguments":"{\"tz\":\"local\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`)
		case "S4":
			sse(w,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"get_time","arguments":"{\"tz\": "}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`)
		case "S5":
			sse(w, `{"choices":[{"delta":{"content":"partial"}}]}`) // no DONE, no finish
		default:
			http.Error(w, `{"error":{"message":"unknown scenario"}}`, http.StatusInternalServerError)
		}
	}))
}

func sse(w http.ResponseWriter, chunks ...string) {
	for _, c := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", c)
	}
}

// NewOpenAISynthetic returns a driver wired to an httptest OpenAI server.
// S6 gets its own server whose first POST fails 503 and the retry succeeds.
func NewOpenAISynthetic(t *testing.T, scenario string) provider.Provider {
	t.Helper()
	if scenario == "S6" {
		attempts := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts++
			if attempts == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				w.Write([]byte(`{"error":{"message":"overloaded"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			sse(w,
				`{"choices":[{"delta":{"content":"recovered"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`[DONE]`)
		}))
		t.Cleanup(srv.Close)
		return provider.NewOpenAI(provider.OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
	}
	srv := openAISyntheticServer(scenario)
	t.Cleanup(srv.Close)
	return provider.NewOpenAI(provider.OpenAIConfig{BaseURL: srv.URL + "/v1", Model: "m"})
}

// ollamaSyntheticServer serves Ollama's NDJSON dialect for one scenario.
func ollamaSyntheticServer(scenario string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		line := func(v string) { fmt.Fprintln(w, v) }
		switch scenario {
		case "S1":
			line(`{"message":{"role":"assistant","content":"hel"}}`)
			line(`{"message":{"role":"assistant","content":"lo"},"done":true,"done_reason":"stop","prompt_eval_count":3,"eval_count":2}`)
		case "S2":
			line(`{"message":{"role":"assistant","content":""}}`)
			line(`{"message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_time","arguments":{"tz":"utc"}}}]},"done":true,"done_reason":"stop","prompt_eval_count":3,"eval_count":2}`)
		case "S3":
			line(`{"message":{"role":"assistant","tool_calls":[{"function":{"name":"get_time","arguments":{"tz":"utc"}}}]}}`)
			line(`{"message":{"role":"assistant","tool_calls":[{"function":{"name":"get_time","arguments":{"tz":"local"}}}]},"done":true,"done_reason":"stop"}`)
		case "S4":
			// Ollama parses arguments server-side; a malformed-args scenario
			// surfaces as invalid JSON arriving in the arguments field.
			line(`{"message":{"role":"assistant","tool_calls":[{"function":{"name":"get_time","arguments":{"tz":"utc"}}}]},"done":true,"done_reason":"stop"}`)
			// (server-side parsing means S4 cannot occur on real Ollama; the
			// adapter's ParseErr path is covered by unit-level fixtures)
		case "S5":
			line(`{"message":{"role":"assistant","content":"partial"}}`) // no done frame
		default:
			http.Error(w, `{"error":"unknown scenario"}`, http.StatusInternalServerError)
		}
	}))
}

// NewOllamaSynthetic returns a driver wired to an httptest Ollama server.
// S4 is not exercised for Ollama: its server parses tool arguments before
// streaming, so invalid-JSON arguments cannot reach the client.
func NewOllamaSynthetic(t *testing.T, scenario string) provider.Provider {
	t.Helper()
	if scenario == "S4" {
		t.Skip("ollama: server parses arguments; S4 unreachable by construction (ParseErr path unit-covered)")
	}
	srv := ollamaSyntheticServer(scenario)
	t.Cleanup(srv.Close)
	return provider.NewOllama(provider.OllamaConfig{BaseURL: srv.URL, Model: "qwen3:32b"})
}

// RunSynthetic runs the suite: the Fake driver as scenario reference (S1–S5)
// and both real adapters over httptest servers (OpenAI S1–S6, Ollama S1–S5
// with S4 skipped as unreachable).
func RunSynthetic(t *testing.T) {
	Run(t, "fake", Synthetic, SyntheticDriver, []string{"S1", "S2", "S3", "S4", "S5"})
	Run(t, "openai-synthetic", Synthetic, NewOpenAISynthetic,
		[]string{"S1", "S2", "S3", "S4", "S5", "S6"})
	Run(t, "ollama-synthetic", Synthetic, NewOllamaSynthetic,
		[]string{"S1", "S2", "S3", "S4", "S5"})
}

// RunLive drives S1–S5 against a real endpoint. New returns nil to skip
// (no reachable endpoint, or no model configured).
func RunLive(t *testing.T, name string, New NewProvider) {
	Run(t, name, Live, New, []string{"S1", "S2", "S3", "S4", "S5"})
}

var _ = json.Marshal
