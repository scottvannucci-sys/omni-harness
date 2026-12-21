package main

import (
	"strings"
	"testing"

	"omni-harness/internal/engine"
	"omni-harness/internal/mcp"
)

func TestApprovalModeDefaultsToRelaxed(t *testing.T) {
	overrideConfigFile(t, "")
	setEnv(t, nil)
	c := loadConfig()
	if c.approvalMode != engine.ApprovalModeRelaxed {
		t.Fatalf("default approval mode = %q, want relaxed", c.approvalMode)
	}
	if err := validateConfig(&c); err != nil {
		t.Fatalf("default config should validate: %v", err)
	}
}

func TestApprovalModeConfigFileEnvAndRoundTrip(t *testing.T) {
	overrideConfigFile(t, `{"safety": {"approval_mode": " STRICT "}}`)
	setEnv(t, nil)
	c := loadConfig()
	if c.approvalMode != engine.ApprovalModeStrict {
		t.Fatalf("file approval mode = %q, want strict", c.approvalMode)
	}
	if err := validateConfig(&c); err != nil {
		t.Fatalf("strict config should validate: %v", err)
	}

	// Environment wins over the file and is normalized.
	setEnv(t, map[string]string{"OMNI_APPROVAL_MODE": " AUTO "})
	c = loadConfig()
	if c.approvalMode != engine.ApprovalModeAuto {
		t.Fatalf("env approval mode = %q, want auto", c.approvalMode)
	}
	if err := validateConfig(&c); err != nil {
		t.Fatalf("auto config should validate: %v", err)
	}

	// Settings rewrites marshal the resolved mode back so GUI saves cannot
	// silently drop the chosen approval posture.
	fc := fileConfigFromCfg(c)
	if fc.Safety.ApprovalMode != engine.ApprovalModeAuto {
		t.Fatalf("round-trip approval mode = %q, want auto", fc.Safety.ApprovalMode)
	}
}

func TestApprovalModeInvalidFailsValidation(t *testing.T) {
	overrideConfigFile(t, `{"safety": {"approval_mode": "relaxd"}}`)
	setEnv(t, nil)
	c := loadConfig()
	err := validateConfig(&c)
	if err == nil {
		t.Fatal("misspelled approval mode must fail validation")
	}
	for _, want := range []string{"approval_mode", "strict", "relaxed", "auto"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("validation error should mention %q: %v", want, err)
		}
	}
}

func TestMCPReadOnlyHintCount(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	list := []mcp.Tool{
		{Name: "read", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: boolPtr(true)}},
		{Name: "write", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: boolPtr(false)}},
		{Name: "empty", Annotations: &mcp.ToolAnnotations{}},
		{Name: "unannotated"},
	}
	if got := mcpReadOnlyHints(list); got != 1 {
		t.Fatalf("mcpReadOnlyHints = %d, want 1 (only explicit true)", got)
	}
}
