package main

// Config validation (v1.1 production round): fail fast at startup with
// precise, actionable errors instead of surprising behavior mid-session.
// `omni config check` runs the same validation without serving.

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"omni-harness/internal/engine"
)

// knownTopLevel is the set of sections this version models; unknown keys
// warn (they may be from a newer version or a typo) but do not fail.
var knownTopLevel = map[string]bool{
	"provider": true, "engine": true, "ui": true, "safety": true,
	"sessions_dir": true, "projects": true, "models": true, "mcp": true,
	"agents": true,
}

// validateConfig checks semantic correctness beyond JSON parsing. It
// returns the first hard error; warnings print without failing.
func validateConfig(c *cfg) error {
	if c.maxSteps <= 0 {
		return fmt.Errorf("engine.max_steps must be >= 1 (got %d) — this bounds how many tool steps a turn may take", c.maxSteps)
	}
	if c.maxOutput <= 0 {
		return fmt.Errorf("engine.max_tool_output_bytes must be > 0 (got %d)", c.maxOutput)
	}
	if c.reserveOutput <= 0 {
		return fmt.Errorf("engine.reserve_output must be > 0 (got %d)", c.reserveOutput)
	}
	if c.BaseURL == "" {
		return fmt.Errorf("provider.base_url is empty — set it to your endpoint, e.g. %s", defaultBaseURL())
	}
	if u, err := url.Parse(c.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("provider.base_url %q is not a valid http(s) URL", c.BaseURL)
	}
	// NOTE: an empty provider.model is VALID — serve resolves it from the
	// endpoint's /models (resolveModel); validation must not reject that
	// contract. Callers that cannot resolve it surface resolveModel's
	// precise error instead ("could not list models … set OMNI_MODEL").
	if c.sandboxMemMB < 0 {
		return fmt.Errorf("safety.max_process_memory_mb must be >= 0 (got %d; 0 disables the cap)", c.sandboxMemMB)
	}
	if !engine.ValidApprovalMode(c.approvalMode) {
		return fmt.Errorf("safety.approval_mode %q is invalid — use \"strict\" (ask beyond the read-only list), \"relaxed\" (also pre-approve curated dev workflows and read-only MCP tools), or \"auto\" (only the deny-list still gates)", c.approvalMode)
	}
	if c.maxWorkers < 0 {
		return fmt.Errorf("agents.max_workers must be >= 0 (got %d)", c.maxWorkers)
	}
	if c.workerMaxSteps < 0 {
		return fmt.Errorf("agents.worker_max_steps must be >= 0 (got %d; 0 = engine default)", c.workerMaxSteps)
	}
	if c.workerMaxTurnTokens < 0 {
		return fmt.Errorf("agents.worker_max_turn_tokens must be >= 0 (got %d; 0 = engine default)", c.workerMaxTurnTokens)
	}
	if c.maxTurnTokens < 0 {
		return fmt.Errorf("engine.max_turn_tokens must be >= 0 (got %d; 0 = unlimited)", c.maxTurnTokens)
	}
	for name, path := range c.projects {
		if strings.TrimSpace(path) == "" {
			return fmt.Errorf("projects.%s has an empty path", name)
		}
	}
	for name, s := range c.mcpServers {
		if strings.TrimSpace(s.URL) != "" {
			u, err := url.Parse(s.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("mcp.%s.url must be an http(s) URL", name)
			}
			continue
		}
		if strings.TrimSpace(s.Command) == "" {
			return fmt.Errorf("mcp.%s needs a command (stdio) or url (streamable HTTP)", name)
		}
	}
	for name, m := range c.modelProfiles {
		if m.BaseURL == "" || m.Model == "" {
			return fmt.Errorf("models.%s needs both base_url and model", name)
		}
	}
	return nil
}

// warnUnknownSections prints top-level keys this version does not model.
func warnUnknownSections(raw map[string]json.RawMessage) {
	var unknown []string
	for k := range raw {
		if !knownTopLevel[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return
	}
	sort.Strings(unknown)
	fmt.Fprintf(os.Stderr, "note: ignoring unknown config section(s): %s (typo, or written by a newer omni?)\n", strings.Join(unknown, ", "))
}

// configCmd is `omni config check` — validate the config and exit nonzero
// on the first hard problem (service managers and CI use it as a gate).
func configCmd(args []string) error {
	fs := flag.NewFlagSet("config", flag.ExitOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.Arg(0) != "check" && fs.NArg() != 0 {
		return fmt.Errorf("usage: omni config check")
	}
	c := loadConfig()
	if err := validateConfig(&c); err != nil {
		return fmt.Errorf("config is invalid: %v", err)
	}
	// an empty model is resolved (auto-discovered) like serve does; if that
	// fails, surface its precise guidance rather than a generic complaint
	if _, err := resolveModel(c); err != nil {
		return fmt.Errorf("config is invalid: %v", err)
	}
	if p, err := configFilePath(); err == nil {
		fmt.Printf("config OK — %s\n", p)
	} else {
		fmt.Println("config OK")
	}
	fmt.Printf("  model    %s @ %s\n", c.Model, c.BaseURL)
	fmt.Printf("  projects %d · mcp servers %d · model profiles %d\n", len(c.projects), len(c.mcpServers), len(c.modelProfiles))
	fmt.Printf("  workers  max %d (auto-pickup: %v) · sandbox %v\n", c.maxWorkers, c.autoPickup, c.sandbox)
	return nil
}
