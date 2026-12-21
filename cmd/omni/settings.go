package main

// Settings surface (v1.1): the GUI reads a config snapshot and mutates it
// through capability RPCs; changes persist to ~/.omni-harness/config.json
// (unknown TOP-LEVEL keys survive; nested unknown fields under known
// sections are re-marshalled away — documented in DECISIONS #31). Model
// changes apply live to every workspace engine; project and MCP-sampling
// changes persist and apply to newly built workspaces / after restart.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"omni-harness/internal/engine"
	"omni-harness/internal/ipc"
	"omni-harness/internal/provider"
)

// fileConfigFromCfg mirrors a resolved cfg back into file form.
func fileConfigFromCfg(c cfg) fileConfig {
	var fc fileConfig
	fc.Provider.Backend = c.Backend
	fc.Provider.BaseURL = c.BaseURL
	fc.Provider.APIKey = c.APIKey
	fc.Provider.APIKeyRef = c.APIKeyRef
	fc.Provider.Model = c.Model
	fc.Engine.MaxSteps = c.maxSteps
	fc.Engine.MaxToolOutputBytes = c.maxOutput
	fc.Engine.ContextWindow = c.contextWindow
	fc.Engine.ReserveOutput = c.reserveOutput
	fc.Engine.MaxTurnTokens = c.maxTurnTokens
	sub := c.subagents
	fc.Engine.Subagents = &sub
	fc.UI.ShowReasoning = c.showReasoning
	// the agents section MUST round-trip too — omitting it silently reset
	// worker caps/spend caps on every settings write (found by tests)
	intPtr := func(v int) *int { return &v }
	fc.Agents.MaxWorkers = intPtr(c.maxWorkers)
	fc.Agents.AutoPickup = c.autoPickup
	fc.Agents.WorkerMaxTurnTokens = intPtr(c.workerMaxTurnTokens)
	fc.Agents.WorkerMaxSteps = intPtr(c.workerMaxSteps)
	fc.Agents.DailyTokenCap = intPtr(c.dailyTokenCap)
	fc.Agents.ClaimTimeoutMinutes = intPtr(c.claimTimeoutMinutes)
	fc.Agents.PricePerMTok = c.pricePerMTok
	fc.Safety.CommandDenyPatterns = c.denyPatterns
	fc.Safety.CommandAllowPatterns = c.allowPatterns
	fc.Safety.ReviewEdits = c.reviewEdits
	dar := c.defaultAllowReadonly
	fc.Safety.DefaultAllowReadonly = &dar
	fc.Safety.ApprovalMode = c.approvalMode
	sb := c.sandbox
	fc.Safety.Sandbox = &sb
	mem := c.sandboxMemMB
	fc.Safety.MaxProcessMemoryMB = &mem
	fc.SessionsDir = c.sessionsDir
	fc.Projects = c.projects
	if len(c.modelProfiles) > 0 {
		fc.Models = map[string]struct {
			Backend      string  `json:"backend"`
			BaseURL      string  `json:"base_url"`
			Model        string  `json:"model"`
			APIKey       string  `json:"api_key,omitempty"`
			APIKeyRef    string  `json:"api_key_ref,omitempty"`
			PricePerMTok float64 `json:"price_per_mtok,omitempty"`
		}{}
		for name, m := range c.modelProfiles {
			fc.Models[name] = struct {
				Backend      string  `json:"backend"`
				BaseURL      string  `json:"base_url"`
				Model        string  `json:"model"`
				APIKey       string  `json:"api_key,omitempty"`
				APIKeyRef    string  `json:"api_key_ref,omitempty"`
				PricePerMTok float64 `json:"price_per_mtok,omitempty"`
			}{m.Backend, m.BaseURL, m.Model, m.APIKey, m.APIKeyRef, m.PricePerMTok}
		}
	}
	if len(c.agentPresets) > 0 {
		fc.Agents.Presets = map[string]struct {
			Task   string `json:"task"`
			Model  string `json:"model,omitempty"`
			Effort string `json:"effort,omitempty"`
		}{}
		for name, p := range c.agentPresets {
			fc.Agents.Presets[name] = struct {
				Task   string `json:"task"`
				Model  string `json:"model,omitempty"`
				Effort string `json:"effort,omitempty"`
			}{p.Task, p.Model, p.Effort}
		}
	}
	if len(c.mcpServers) > 0 {
		fc.MCP = map[string]struct {
			Command  string            `json:"command"`
			Args     []string          `json:"args,omitempty"`
			Env      map[string]string `json:"env,omitempty"`
			Sampling bool              `json:"sampling"`
			URL      string            `json:"url,omitempty"`
			Headers  map[string]string `json:"headers,omitempty"`
		}{}
		for name, s := range c.mcpServers {
			fc.MCP[name] = struct {
				Command  string            `json:"command"`
				Args     []string          `json:"args,omitempty"`
				Env      map[string]string `json:"env,omitempty"`
				Sampling bool              `json:"sampling"`
				URL      string            `json:"url,omitempty"`
				Headers  map[string]string `json:"headers,omitempty"`
			}{s.Command, s.Args, s.Env, s.Sampling, s.URL, s.Headers}
		}
	}
	return fc
}

// saveConfigFileTo writes the config file, preserving unknown TOP-LEVEL
// keys from the existing file (nested unknowns under known sections are
// not preserved — the file is re-marshalled from typed config).
func saveConfigFileTo(path string, c cfg) error {
	fc := fileConfigFromCfg(c)
	fb, err := json.Marshal(fc)
	if err != nil {
		return err
	}
	out := map[string]json.RawMessage{}
	if b, rerr := os.ReadFile(path); rerr == nil {
		_ = json.Unmarshal(b, &out) // best-effort: broken file = fresh write
	}
	fm := map[string]json.RawMessage{}
	if err := json.Unmarshal(fb, &fm); err != nil {
		return err
	}
	for k, v := range fm {
		out[k] = v
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// ---- capability methods on serveHandler ----

// SettingsGet returns the full snapshot the GUI settings modal renders.
func (h *serveHandler) SettingsGet() (ipc.SettingsSnapshot, *ipc.RPCError) {
	h.mu.Lock()
	c := h.cfg
	h.mu.Unlock()
	snap := ipc.SettingsSnapshot{
		Backend:       c.Backend,
		BaseURL:       c.BaseURL,
		APIKeySet:     c.APIKey != "" || c.APIKeyRef != "",
		Model:         c.Model,
		Models:        listModels(c),
		Projects:      []ipc.UIProject{},
		MCP:           []ipc.UIMCPServerDetail{},
		Sandbox:       c.sandbox,
		SandboxMemMB:  c.sandboxMemMB,
		AllowReadonly: c.defaultAllowReadonly,
		ApprovalMode:  c.approvalMode,
		ReviewEdits:   c.reviewEdits,
		MaxTurnTokens: c.maxTurnTokens,
	}
	payload := h.UIToolsInfo()
	snap.Projects = payload.Projects
	snap.Profiles = h.modelProfilesSnapshot()
	snap.Spend = h.spendInfo()
	snap.Agents = h.agentConfigSnapshot()
	for name, sc := range c.mcpServers {
		count := 0
		for _, t := range payload.Tools {
			if t.Server == name {
				count++
			}
		}
		snap.MCP = append(snap.MCP, ipc.UIMCPServerDetail{Name: name, Command: sc.Command, URL: sc.URL, Tools: count, Sampling: sc.Sampling})
	}
	return snap, nil
}

// AddProject registers and persists a named workspace. The path must be
// absolute and exist (we do not create directories behind the user's back).
func (h *serveHandler) AddProject(name, path string) (ipc.SettingsSetResult, *ipc.RPCError) {
	name = strings.TrimSpace(name)
	if name == "" || name == "default" {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "project name required (and 'default' is reserved)"}
	}
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "path must be absolute: " + err.Error()}
	}
	if st, serr := os.Stat(abs); serr != nil || !st.IsDir() {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "path must be an existing directory: " + abs}
	}
	h.mu.Lock()
	if _, exists := h.cfg.projects[name]; exists {
		h.mu.Unlock()
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "project " + name + " already exists"}
	}
	if h.cfg.projects == nil {
		h.cfg.projects = map[string]string{}
	}
	h.cfg.projects[name] = abs
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("project added for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true, Note: "switch to it from the projects section; the workspace engine builds on first switch"}, nil
}

// RemoveProject unregisters a workspace (files on disk are untouched).
// Open sessions in it keep working; it leaves the workspace list.
func (h *serveHandler) RemoveProject(name string) (ipc.SettingsSetResult, *ipc.RPCError) {
	h.mu.Lock()
	if _, exists := h.cfg.projects[name]; !exists {
		h.mu.Unlock()
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "unknown project " + name}
	}
	delete(h.cfg.projects, name)
	wasActive := h.active == name
	if wasActive {
		h.active = "default"
	}
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	note := ""
	if wasActive {
		note = "active workspace reset to default"
	}
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("removed for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true, Note: note}, nil
}

// SetMCPSampling toggles a server's sampling flag (persisted; applies to
// newly built workspace engines and after restart).
func (h *serveHandler) SetMCPSampling(name string, on bool) (ipc.SettingsSetResult, *ipc.RPCError) {
	h.mu.Lock()
	sc, ok := h.cfg.mcpServers[name]
	if !ok {
		h.mu.Unlock()
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "unknown mcp server " + name}
	}
	sc.Sampling = on
	h.cfg.mcpServers[name] = sc
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("toggled for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true, Note: "applies to newly built workspaces and after restart"}, nil
}

// spendInfo reports today's token usage + cap + estimated cost (pricing:
// the active model profile's price_per_mtok, else agents.price_per_mtok).
func (h *serveHandler) spendInfo() ipc.SpendInfo {
	h.mu.Lock()
	ws := h.ws[h.active]
	cap := h.cfg.dailyTokenCap
	price := h.cfg.pricePerMTok
	if price == 0 && h.cfg.Model != "" {
		for _, m := range h.cfg.modelProfiles {
			if m.BaseURL == h.cfg.BaseURL && m.Model == h.cfg.Model && m.PricePerMTok > 0 {
				price = m.PricePerMTok
			}
		}
	}
	h.mu.Unlock()
	info := ipc.SpendInfo{Cap: cap, PriceMTok: price}
	if ws != nil {
		info.Tokens = ws.spend.Today()
	}
	if price > 0 {
		info.CostUSD = float64(info.Tokens) / 1e6 * price
	}
	return info
}

// agentConfigSnapshot renders the live agent pool + presets.
func (h *serveHandler) agentConfigSnapshot() ipc.AgentConfigSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := ipc.AgentConfigSnapshot{
		MaxWorkers:          h.cfg.maxWorkers,
		AutoPickup:          h.cfg.autoPickup,
		WorkerMaxTurnTokens: h.cfg.workerMaxTurnTokens,
		WorkerMaxSteps:      h.cfg.workerMaxSteps,
		DailyTokenCap:       h.cfg.dailyTokenCap,
		ClaimTimeoutMinutes: h.cfg.claimTimeoutMinutes,
		Presets:             []ipc.UIAgentPreset{},
	}
	for name, p := range h.cfg.agentPresets {
		out.Presets = append(out.Presets, ipc.UIAgentPreset{Name: name, Task: p.Task, Model: p.Model, Effort: p.Effort})
	}
	return out
}

// SetAgentConfig persists the agent-pool knobs. All are applied live:
// the enforcement points read h.cfg at call time, so the next spawn,
// dispatch, or reaper pass uses the new values. maxWorkers cannot drop
// below currently-running workers (the cap simply stops new spawns until
// slots free up naturally).
func (h *serveHandler) SetAgentConfig(p ipc.AgentConfigSnapshot) (ipc.SettingsSetResult, *ipc.RPCError) {
	if p.MaxWorkers < 0 || p.WorkerMaxTurnTokens < 0 || p.WorkerMaxSteps < 0 || p.DailyTokenCap < 0 || p.ClaimTimeoutMinutes < 0 {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "negative values are not allowed (0 is meaningful: unlimited cap / reaper off / engine defaults)"}
	}
	h.mu.Lock()
	h.cfg.maxWorkers = p.MaxWorkers
	h.cfg.autoPickup = p.AutoPickup
	h.cfg.workerMaxTurnTokens = p.WorkerMaxTurnTokens
	h.cfg.workerMaxSteps = p.WorkerMaxSteps
	h.cfg.dailyTokenCap = p.DailyTokenCap
	h.cfg.claimTimeoutMinutes = p.ClaimTimeoutMinutes
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("applied for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true, Note: "applied live — new spawns and dispatch use these immediately"}, nil
}

// AddAgentPreset saves a named spawn template (task + optional model
// profile + effort), persisted.
func (h *serveHandler) AddAgentPreset(name, task, model, effort string) (ipc.SettingsSetResult, *ipc.RPCError) {
	name = strings.TrimSpace(name)
	task = strings.TrimSpace(task)
	if name == "" || task == "" {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "preset name and task are required"}
	}
	if model != "" {
		h.mu.Lock()
		_, known := h.cfg.modelProfiles[model]
		h.mu.Unlock()
		if !known {
			return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "model profile " + model + " is not configured — add it under the Model tab first"}
		}
	}
	if effort != "" {
		switch effort {
		case "low", "medium", "high", "off":
		default:
			return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "effort must be low, medium, high, or off"}
		}
	}
	h.mu.Lock()
	if _, exists := h.cfg.agentPresets[name]; exists {
		h.mu.Unlock()
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "preset " + name + " already exists"}
	}
	if h.cfg.agentPresets == nil {
		h.cfg.agentPresets = map[string]agentPreset{}
	}
	h.cfg.agentPresets[name] = agentPreset{Task: task, Model: model, Effort: effort}
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("saved for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true, Note: "pick it from the preset dropdown by the spawn button"}, nil
}

// RemoveAgentPreset deletes a spawn template.
func (h *serveHandler) RemoveAgentPreset(name string) (ipc.SettingsSetResult, *ipc.RPCError) {
	h.mu.Lock()
	if _, exists := h.cfg.agentPresets[name]; !exists {
		h.mu.Unlock()
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "unknown preset " + name}
	}
	delete(h.cfg.agentPresets, name)
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("removed for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true}, nil
}

// modelProfilesSnapshot renders the saved model presets with Active
// detection (a profile is active when it matches the live provider fields).
func (h *serveHandler) modelProfilesSnapshot() []ipc.UIModelProfile {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []ipc.UIModelProfile{}
	for name, m := range h.cfg.modelProfiles {
		active := m.BaseURL == h.cfg.BaseURL && m.Model == h.cfg.Model
		out = append(out, ipc.UIModelProfile{
			Name: name, Backend: m.Backend, BaseURL: m.BaseURL, Model: m.Model,
			APIKeySet: m.APIKey != "" || m.APIKeyRef != "", Active: active,
		})
	}
	return out
}

// AddModelProfile saves a named endpoint+model preset (persisted). The API
// key is stored in the config file (like provider.api_key) and never sent
// back to the GUI.
func (h *serveHandler) AddModelProfile(name, backend, baseURL, model, apiKey string) (ipc.SettingsSetResult, *ipc.RPCError) {
	name = strings.TrimSpace(name)
	baseURL = strings.TrimSpace(baseURL)
	model = strings.TrimSpace(model)
	if name == "" || baseURL == "" || model == "" {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "name, baseURL and model are required"}
	}
	if backend == "" {
		backend = "openai"
	}
	if backend != "openai" && backend != "ollama" {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "backend must be openai or ollama"}
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "baseURL must be http(s)"}
	}
	h.mu.Lock()
	if _, exists := h.cfg.modelProfiles[name]; exists {
		h.mu.Unlock()
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "model profile " + name + " already exists"}
	}
	if h.cfg.modelProfiles == nil {
		h.cfg.modelProfiles = map[string]modelProfile{}
	}
	h.cfg.modelProfiles[name] = modelProfile{Backend: backend, BaseURL: baseURL, Model: model, APIKey: apiKey}
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("saved for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true, Note: "switch to it from the model picker"}, nil
}

// RemoveModelProfile deletes a preset (the live provider is untouched).
func (h *serveHandler) RemoveModelProfile(name string) (ipc.SettingsSetResult, *ipc.RPCError) {
	h.mu.Lock()
	if _, exists := h.cfg.modelProfiles[name]; !exists {
		h.mu.Unlock()
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "unknown model profile " + name}
	}
	delete(h.cfg.modelProfiles, name)
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("removed for this session, but persisting failed: %v", saveErr))
	}
	return ipc.SettingsSetResult{OK: true}, nil
}

// UseModelProfile switches the live provider to a saved preset: applies to
// every workspace engine immediately and persists the provider section.
// The endpoint is probed first (model discovery) so an unreachable preset
// is rejected before engines are touched.
func (h *serveHandler) UseModelProfile(name string) (ipc.SettingsSetResult, *ipc.RPCError) {
	h.mu.Lock()
	m, ok := h.cfg.modelProfiles[name]
	h.mu.Unlock()
	if !ok {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "unknown model profile " + name}
	}
	probe := listModels(cfg{
		Backend:      m.Backend,
		OpenAIConfig: provider.OpenAIConfig{BaseURL: m.BaseURL, APIKey: m.APIKey, Model: m.Model},
		APIKeyRef:    m.APIKeyRef,
	})
	if probe == nil {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeServerError, Message: "endpoint " + m.BaseURL + " is unreachable (no models listed) — nothing was switched"}
	}
	return h.applyProvider(m.Backend, m.BaseURL, m.Model, m.APIKey, m.APIKeyRef)
}

// applyProvider swaps the live provider on every workspace engine and
// persists the provider section (shared by SetModels and UseModelProfile).
func (h *serveHandler) applyProvider(backend, baseURL, model, apiKey, apiKeyRef string) (ipc.SettingsSetResult, *ipc.RPCError) {
	h.mu.Lock()
	h.cfg.Backend = backend
	h.cfg.BaseURL = baseURL
	h.cfg.Model = model
	h.cfg.APIKey = apiKey
	h.cfg.APIKeyRef = apiKeyRef
	nc := h.cfg
	saveErr := saveConfigFileTo(mustConfigPath(), h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		return ipc.SettingsSetResult{}, rpcInternal(fmt.Errorf("switched for this session, but persisting failed: %v", saveErr))
	}
	ec := effectiveCredential(nc, true)
	ec.APIKeyRef = "" // already resolved; never hand the raw reference to an adapter
	h.mu.Lock()
	for _, ws := range h.ws {
		ws.engine.Provider = newProviderFromConfig(ec)
		// Summaries follow the newly active adapter (OpenAI-dialect or native
		// Ollama) instead of staying pinned to the startup provider.
		ws.engine.SetSummarizer(engine.NewProviderSummarizer(ws.engine.Provider))
		if ws.engine.ContextWindow() == 0 {
			ws.engine.SetContextWindow(discoverContextWindow(nc), nc.reserveOutput)
		}
	}
	h.mu.Unlock()
	return ipc.SettingsSetResult{OK: true, Note: "model switched live on all workspaces"}, nil
}

// SetModels switches provider endpoint/model live: the config persists and
// every workspace engine gets a fresh provider. Running turns finish on
// the old provider.
func (h *serveHandler) SetModels(baseURL, model string) (ipc.SettingsSetResult, *ipc.RPCError) {
	baseURL = strings.TrimSpace(baseURL)
	model = strings.TrimSpace(model)
	if baseURL == "" || model == "" {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "baseURL and model are required"}
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return ipc.SettingsSetResult{}, &ipc.RPCError{Code: ipc.CodeInvalidParams, Message: "baseURL must be http(s)"}
	}
	h.mu.Lock()
	apiKey := h.cfg.APIKey
	apiKeyRef := h.cfg.APIKeyRef
	h.mu.Unlock()
	return h.applyProvider("openai", baseURL, model, apiKey, apiKeyRef)
}

func mustConfigPath() string {
	p, err := configFilePathFn()
	if err != nil {
		return "config.json"
	}
	return p
}

// listModels discovers model ids from the endpoint (best-effort, 3s).
func listModels(c cfg) []string {
	c = effectiveCredential(c, false)
	client := &http.Client{Timeout: 3 * time.Second}
	if c.Backend == "ollama" {
		b, err := getJSON(client, strings.TrimRight(c.BaseURL, "/")+"/api/tags", "")
		if err != nil {
			return nil
		}
		var v struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		if json.Unmarshal(b, &v) != nil {
			return nil
		}
		out := make([]string, 0, len(v.Models))
		for _, m := range v.Models {
			out = append(out, m.Name)
		}
		return out
	}
	b, err := getJSON(client, strings.TrimRight(c.BaseURL, "/")+"/models", c.APIKey)
	if err != nil {
		return nil
	}
	var v struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &v) != nil {
		return nil
	}
	out := make([]string, 0, len(v.Data))
	for _, m := range v.Data {
		out = append(out, m.ID)
	}
	return out
}

func getJSON(client *http.Client, url, apiKey string) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GET %s: %d", url, resp.StatusCode)
	}
	buf := make([]byte, 0, 64<<10)
	tmp := make([]byte, 32<<10)
	for {
		n, rerr := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if rerr != nil || len(buf) > 4<<20 {
			break
		}
	}
	return buf, nil
}
