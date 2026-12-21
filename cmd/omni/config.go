package main

// Config resolution: defaults < ~/.omni-harness/config.json < environment.
// JSON (not YAML) keeps the v0.x toolchain stdlib-only; revisit when the
// config grows past a screenful (DECISIONS.md #9).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"omni-harness/internal/engine"
	"omni-harness/internal/provider"
)

type fileConfig struct {
	Provider struct {
		Backend string `json:"backend"` // "openai" (default) | "ollama"
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
		// APIKeyRef names a Windows Credential Manager entry (or
		// OMNI_SECRET_<NAME> elsewhere) holding the real key — the ref wins
		// when both are set (v1.1 secret hygiene)
		APIKeyRef string `json:"api_key_ref"`
		Model     string `json:"model"`
	} `json:"provider"`
	Engine struct {
		MaxSteps           int   `json:"max_steps"`
		MaxToolOutputBytes int   `json:"max_tool_output_bytes"`
		ContextWindow      int   `json:"context_window"`
		ReserveOutput      int   `json:"reserve_output"`
		Subagents          *bool `json:"subagents"`
		MaxTurnTokens      int   `json:"max_turn_tokens"`
	} `json:"engine"`
	UI struct {
		ShowReasoning bool `json:"show_reasoning"`
	} `json:"ui"`
	Agents struct {
		// Pointers distinguish an omitted field (keep default) from an
		// explicit zero, which is meaningful for every knob below.
		MaxWorkers          *int    `json:"max_workers,omitempty"`            // concurrent board workers (v1.1); 0 = no new spawns
		AutoPickup          bool    `json:"auto_pickup"`                      // workers claim new todo cards automatically (v1.1)
		WorkerMaxTurnTokens *int    `json:"worker_max_turn_tokens,omitempty"` // per-worker output budget (0 = engine default)
		WorkerMaxSteps      *int    `json:"worker_max_steps,omitempty"`       // per-worker step cap (0 = engine default)
		DailyTokenCap       *int    `json:"daily_token_cap,omitempty"`        // aggregate tokens/day (0 = unlimited, v1.1)
		ClaimTimeoutMinutes *int    `json:"claim_timeout_minutes,omitempty"`  // stale board claim auto-release (default 30, 0 = off)
		PricePerMTok        float64 `json:"price_per_mtok"`                   // cost display for spend (v1.1)
		Presets             map[string]struct {
			Task   string `json:"task"`             // task template text
			Model  string `json:"model,omitempty"`  // model profile name (optional)
			Effort string `json:"effort,omitempty"` // low|medium|high|off (optional)
		} `json:"presets"` // named agent presets (v1.1): one-click spawn templates
	} `json:"agents"`
	Safety struct {
		CommandDenyPatterns  []string `json:"command_deny_patterns"`
		CommandAllowPatterns []string `json:"command_allow_patterns"`
		ReviewEdits          bool     `json:"review_edits"`
		DefaultAllowReadonly *bool    `json:"default_allow_readonly"`
		ApprovalMode         string   `json:"approval_mode"`
		Sandbox              *bool    `json:"sandbox"`
		MaxProcessMemoryMB   *int     `json:"max_process_memory_mb"`
	} `json:"safety"`
	SessionsDir string            `json:"sessions_dir"`
	Projects    map[string]string `json:"projects"` // name → absolute workspace path (v1.1)
	Models      map[string]struct {
		Backend      string  `json:"backend"` // "openai" | "ollama"
		BaseURL      string  `json:"base_url"`
		Model        string  `json:"model"`
		APIKey       string  `json:"api_key,omitempty"`
		APIKeyRef    string  `json:"api_key_ref,omitempty"`    // Credential Manager reference (v1.1)
		PricePerMTok float64 `json:"price_per_mtok,omitempty"` // optional cost display (v1.1)
	} `json:"models"` // named model presets (v1.1); the active one is provider.*
	MCP map[string]struct {
		Command  string            `json:"command"`
		Args     []string          `json:"args,omitempty"`
		Env      map[string]string `json:"env,omitempty"`
		Sampling bool              `json:"sampling"`
		URL      string            `json:"url,omitempty"`     // HTTP transport (v1.1): remote MCP server
		Headers  map[string]string `json:"headers,omitempty"` // extra HTTP headers (auth etc.)
	} `json:"mcp"`
}

type mcpServerConfig struct {
	Command  string
	Args     []string
	Env      map[string]string
	Sampling bool
	URL      string            // HTTP transport (v1.1)
	Headers  map[string]string // HTTP headers
}

type cfg struct {
	provider.OpenAIConfig        // embedded: BaseURL, APIKey, Model (openai dialect)
	Backend               string // "openai" | "ollama"; selects the adapter
	APIKeyRef             string // Credential Manager reference (v1.1); resolves at newProvider
	maxSteps              int
	maxOutput             int
	sessionsDir           string
	showReasoning         bool
	contextWindow         int // 0 = auto-discover from the endpoint
	reserveOutput         int // tokens kept for the model's reply when compacting
	denyPatterns          []string
	allowPatterns         []string
	reviewEdits           bool    // write/edit go through approval with a diff
	defaultAllowReadonly  bool    // curated read-only commands pre-approved (default true)
	approvalMode          string  // strict | relaxed (default) | auto
	sandbox               bool    // OS process sandbox (Job Objects); default true
	sandboxMemMB          int     // per-process memory cap; default 2048 (0 = none)
	subagents             bool    // task tool enabled (v0.6); default true
	maxWorkers            int     // concurrent board workers (v1.1); default 3
	autoPickup            bool    // workers auto-claim new todo cards (v1.1); default false
	workerMaxTurnTokens   int     // per-worker output budget (v1.1); default 20000
	workerMaxSteps        int     // per-worker step cap (v1.1); default 20
	dailyTokenCap         int     // aggregate tokens/day across turns+workers (v1.1); 0 = unlimited
	claimTimeoutMinutes   int     // stale board claim reaper (v1.1); default 30, 0 = off
	pricePerMTok          float64 // default cost display (v1.1); 0 = hide
	maxTurnTokens         int     // per-turn output budget (0 = unlimited)
	mcpServers            map[string]mcpServerConfig
	projects              map[string]string       // named workspaces (v1.1)
	modelProfiles         map[string]modelProfile // named model presets (v1.1)
	agentPresets          map[string]agentPreset  // named spawn templates (v1.1)
}

// agentPreset is one reusable spawn template: task text plus optional
// model profile and thinking effort.
type agentPreset struct {
	Task   string
	Model  string // model profile name ("" = workspace default)
	Effort string // "" = default; low|medium|high|off
}

// modelProfile is one saved endpoint+model preset.
type modelProfile struct {
	Backend      string
	BaseURL      string
	Model        string
	APIKey       string
	APIKeyRef    string // Credential Manager reference (v1.1)
	PricePerMTok float64
}

func configFilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".omni-harness", "config.json"), nil
}

// configFilePathFn is the seam tests use to redirect the config file.
var configFilePathFn = configFilePath

func defaultBaseURL() string { return "http://192.168.50.206:8888/v1" }

// loadConfig merges defaults < config file < environment. Empty file/env
// values never clobber a higher-precedence layer.
func loadConfig() cfg {
	c := cfg{
		Backend: "openai",
		OpenAIConfig: provider.OpenAIConfig{
			BaseURL: defaultBaseURL(),
			APIKey:  "",
			Model:   "",
		},
		maxSteps:             25,
		maxOutput:            16 << 10,
		sessionsDir:          ".omni/sessions",
		showReasoning:        false,
		contextWindow:        0,
		reserveOutput:        4096,
		subagents:            true,
		defaultAllowReadonly: true,
		approvalMode:         engine.ApprovalModeRelaxed,
		sandbox:              true,
		sandboxMemMB:         2048,
		maxWorkers:           3,
		workerMaxTurnTokens:  20000,
		workerMaxSteps:       20,
		claimTimeoutMinutes:  30,
	}

	if path, err := configFilePathFn(); err == nil {
		if data, err := os.ReadFile(path); err == nil {
			var raw map[string]json.RawMessage
			_ = json.Unmarshal(data, &raw) // best-effort; unknown-section warning
			warnUnknownSections(raw)
			var fc fileConfig
			if err := json.Unmarshal(data, &fc); err != nil {
				fmt.Fprintf(os.Stderr, "warning: ignoring malformed %s: %v\n", path, err)
			} else {
				if v := strings.TrimSpace(fc.Provider.Backend); v != "" {
					c.Backend = v
				}
				if v := strings.TrimSpace(fc.Provider.BaseURL); v != "" {
					c.BaseURL = v
				}
				if v := strings.TrimSpace(fc.Provider.APIKey); v != "" {
					c.APIKey = v
				}
				// secret hygiene (v1.1): a credential reference resolves at
				// provider construction (newProvider), not here — but we
				// record it so newProvider can resolve it
				if v := strings.TrimSpace(fc.Provider.APIKeyRef); v != "" {
					c.APIKeyRef = v
				}
				if v := strings.TrimSpace(fc.Provider.Model); v != "" {
					c.Model = v
				}
				if fc.Engine.MaxSteps > 0 {
					c.maxSteps = fc.Engine.MaxSteps
				}
				if fc.Engine.MaxToolOutputBytes > 0 {
					c.maxOutput = fc.Engine.MaxToolOutputBytes
				}
				if fc.Engine.ContextWindow > 0 {
					c.contextWindow = fc.Engine.ContextWindow
				}
				if fc.Engine.ReserveOutput > 0 {
					c.reserveOutput = fc.Engine.ReserveOutput
				}
				c.denyPatterns = append(c.denyPatterns, fc.Safety.CommandDenyPatterns...)
				c.allowPatterns = append(c.allowPatterns, fc.Safety.CommandAllowPatterns...)
				c.reviewEdits = fc.Safety.ReviewEdits
				if fc.Safety.DefaultAllowReadonly != nil {
					c.defaultAllowReadonly = *fc.Safety.DefaultAllowReadonly
				}
				if v := strings.ToLower(strings.TrimSpace(fc.Safety.ApprovalMode)); v != "" {
					c.approvalMode = v
				}
				if fc.Safety.Sandbox != nil {
					c.sandbox = *fc.Safety.Sandbox
				}
				if fc.Safety.MaxProcessMemoryMB != nil {
					c.sandboxMemMB = *fc.Safety.MaxProcessMemoryMB
				}
				for name, s := range fc.MCP {
					// Remote HTTP servers are URL-only; stdio servers need a
					// command. Reject neither/both ambiguity at load time.
					if strings.TrimSpace(s.URL) == "" && strings.TrimSpace(s.Command) == "" {
						continue
					}
					if c.mcpServers == nil {
						c.mcpServers = map[string]mcpServerConfig{}
					}
					c.mcpServers[name] = mcpServerConfig{Command: s.Command, Args: s.Args, Env: s.Env, Sampling: s.Sampling, URL: s.URL, Headers: s.Headers}
				}
				for name, path := range fc.Projects {
					if path == "" {
						continue
					}
					if abs, aerr := filepath.Abs(path); aerr == nil {
						if c.projects == nil {
							c.projects = map[string]string{}
						}
						c.projects[name] = abs
					}
				}
				for name, m := range fc.Models {
					if m.BaseURL == "" || m.Model == "" {
						continue
					}
					backend := m.Backend
					if backend == "" {
						backend = "openai"
					}
					if c.modelProfiles == nil {
						c.modelProfiles = map[string]modelProfile{}
					}
					c.modelProfiles[name] = modelProfile{Backend: backend, BaseURL: m.BaseURL, Model: m.Model, APIKey: m.APIKey, APIKeyRef: m.APIKeyRef, PricePerMTok: m.PricePerMTok}
				}
				if fc.Engine.Subagents != nil {
					c.subagents = *fc.Engine.Subagents
				}
				if fc.Engine.MaxTurnTokens > 0 {
					c.maxTurnTokens = fc.Engine.MaxTurnTokens
				}
				if fc.Agents.MaxWorkers != nil {
					c.maxWorkers = *fc.Agents.MaxWorkers
				}
				if fc.Agents.AutoPickup {
					c.autoPickup = true
				}
				if fc.Agents.WorkerMaxTurnTokens != nil {
					c.workerMaxTurnTokens = *fc.Agents.WorkerMaxTurnTokens
				}
				if fc.Agents.WorkerMaxSteps != nil {
					c.workerMaxSteps = *fc.Agents.WorkerMaxSteps
				}
				if fc.Agents.DailyTokenCap != nil {
					c.dailyTokenCap = *fc.Agents.DailyTokenCap
				}
				if fc.Agents.ClaimTimeoutMinutes != nil {
					c.claimTimeoutMinutes = *fc.Agents.ClaimTimeoutMinutes
				}
				if fc.Agents.PricePerMTok > 0 {
					c.pricePerMTok = fc.Agents.PricePerMTok
				}
				for name, p := range fc.Agents.Presets {
					if strings.TrimSpace(p.Task) == "" {
						continue
					}
					if c.agentPresets == nil {
						c.agentPresets = map[string]agentPreset{}
					}
					c.agentPresets[name] = agentPreset{Task: p.Task, Model: p.Model, Effort: p.Effort}
				}
				if v := strings.TrimSpace(fc.SessionsDir); v != "" {
					c.sessionsDir = v
				}
				c.showReasoning = fc.UI.ShowReasoning
			}
		}
	}

	// environment wins over the file
	if v := strings.TrimSpace(os.Getenv("OMNI_BACKEND")); v != "" {
		c.Backend = v
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_BASE_URL")); v != "" {
		c.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_API_KEY")); v != "" {
		c.APIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_MODEL")); v != "" {
		c.Model = v
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_MAX_STEPS")); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			c.maxSteps = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_MAX_OUTPUT")); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			c.maxOutput = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_SESSIONS")); v != "" {
		c.sessionsDir = v
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_CONTEXT_WINDOW")); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			c.contextWindow = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_RESERVE_OUTPUT")); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			c.reserveOutput = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_SHOW_REASONING")); v == "1" || strings.EqualFold(v, "true") {
		c.showReasoning = true
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_COMMAND_DENY_PATTERNS")); v != "" {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.denyPatterns = append(c.denyPatterns, p)
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_COMMAND_ALLOW_PATTERNS")); v != "" {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.allowPatterns = append(c.allowPatterns, p)
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_REVIEW_EDITS")); v == "1" || strings.EqualFold(v, "true") {
		c.reviewEdits = true
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_DEFAULT_ALLOW_READONLY")); v == "0" || strings.EqualFold(v, "false") {
		c.defaultAllowReadonly = false
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("OMNI_APPROVAL_MODE"))); v != "" {
		c.approvalMode = v
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_SANDBOX")); v == "0" || strings.EqualFold(v, "false") {
		c.sandbox = false
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_AUTO_PICKUP")); v == "1" || strings.EqualFold(v, "true") {
		c.autoPickup = true
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_MAX_TURN_TOKENS")); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			c.maxTurnTokens = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("OMNI_SUBAGENTS")); v == "0" || strings.EqualFold(v, "false") {
		c.subagents = false
	}
	return c
}
