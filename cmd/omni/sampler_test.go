package main

import (
	"strings"
	"testing"

	"omni-harness/internal/mcp"
	"omni-harness/internal/provider"
)

func TestEngineSamplerStreamsAndCaps(t *testing.T) {
	eng, err := newEngineFor(cfg{
		OpenAIConfig: provider.OpenAIConfig{BaseURL: "http://unused", Model: "fake"},
		maxSteps:     5, maxOutput: 16 << 10, sessionsDir: t.TempDir(), subagents: false,
	}, t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	eng.Provider = &provider.Fake{Steps: []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: "sampled answer"}, {Text: " tail"}}},
	}}

	s := engineSampler(eng, "demo")
	got, err := s(mcp.SampleRequest{
		Messages:     []mcp.SampleMessage{{Role: "user", Text: "say hi"}},
		SystemPrompt: "be terse",
		MaxTokens:    100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "sampled answer tail" {
		t.Fatalf("sampler result = %q", got)
	}
}

func TestEngineSamplerCapsOversizedMaxTokens(t *testing.T) {
	eng, err := newEngineFor(cfg{
		OpenAIConfig: provider.OpenAIConfig{BaseURL: "http://unused", Model: "fake"},
		maxSteps:     5, maxOutput: 16 << 10, sessionsDir: t.TempDir(), subagents: false,
	}, t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 30000)
	eng.Provider = &provider.Fake{Steps: []provider.FakeStep{
		{Deltas: []provider.FakeDelta{{Text: big}}},
	}}
	s := engineSampler(eng, "demo")
	got, err := s(mcp.SampleRequest{Messages: []mcp.SampleMessage{{Role: "user", Text: "go"}}, MaxTokens: 99999})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 4096*4 {
		t.Fatalf("cap not applied: %d chars", len(got))
	}
}

func TestUIToolsInfoListsCatalog(t *testing.T) {
	h, _ := testServeHandler(t, nil)
	payload := h.UIToolsInfo()
	if len(payload.Tools) == 0 {
		t.Fatal("builtin tools missing from the catalog")
	}
	found := map[string]string{}
	for _, tl := range payload.Tools {
		found[tl.Name] = tl.Perm
	}
	if found["web_fetch"] != "readonly" {
		t.Fatalf("web_fetch should be readonly, got %q", found["web_fetch"])
	}
	if found["run_command"] != "approval-required" {
		t.Fatalf("run_command should be approval-required, got %q", found["run_command"])
	}
	if found["grep"] != "readonly" {
		t.Fatalf("grep should be readonly, got %q", found["grep"])
	}
}
