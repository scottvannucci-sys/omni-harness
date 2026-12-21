package main

// First-run UX (v1.0): omni init writes a config template, omni doctor
// diagnoses the environment, omni version stamps the build.

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"omni-harness/internal/engine"
	"omni-harness/internal/ipc"
	"omni-harness/internal/mcp"
	"omni-harness/internal/provider"
	"omni-harness/internal/tools"
)

const omniVersion = "1.1.0"

func versionCmd(args []string) error {
	fmt.Printf("omni %s (protocol v%d)\n", omniVersion, ipc.ProtocolVersion)
	return nil
}

func initCmd(args []string) error {
	path, err := configFilePath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		fmt.Printf("config already exists: %s (left untouched)\n", path)
		return nil
	}
	template := map[string]any{
		"provider": map[string]any{
			"backend":  "openai",
			"base_url": defaultBaseURL(),
			"api_key":  "",
			"model":    "",
		},
		"engine": map[string]any{
			"max_steps":             25,
			"max_tool_output_bytes": 16384,
			"context_window":        0,
			"reserve_output":        4096,
			"subagents":             true,
		},
		"safety": map[string]any{
			"command_deny_patterns": []string{},
			"approval_mode":         engine.ApprovalModeRelaxed,
		},
		"ui":           map[string]any{"show_reasoning": false},
		"sessions_dir": ".omni/sessions",
	}
	data, _ := json.MarshalIndent(template, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n\nNext steps:\n", path)
	fmt.Println("  1. set provider.base_url to your endpoint (OpenAI dialect: vLLM/LM Studio; or backend \"ollama\")")
	fmt.Println("  2. set provider.model (or leave empty to auto-detect)")
	fmt.Println("  3. run: omni doctor   — verify everything connects")
	fmt.Println("  4. run: omni run \"your first task\"")
	return nil
}

// mcpReadOnlyHints counts tools whose server explicitly declared the MCP
// annotations.readOnlyHint=true advisory that relaxed mode may trust.
func mcpReadOnlyHints(toolList []mcp.Tool) int {
	count := 0
	for _, tl := range toolList {
		if tl.Annotations != nil && tl.Annotations.ReadOnlyHint != nil && *tl.Annotations.ReadOnlyHint {
			count++
		}
	}
	return count
}

func doctorCmd(args []string) error {
	c := loadConfig()
	failures := 0
	check := func(name, status string, ok bool, detail string) {
		mark := "✓"
		if !ok {
			mark = "✗"
			failures++
		}
		fmt.Printf("%s %-22s %s", mark, name, status)
		if detail != "" {
			fmt.Printf(" — %s", detail)
		}
		fmt.Println()
	}

	// 1. config file
	path, _ := configFilePath()
	_, statErr := os.Stat(path)
	check("config file", path, statErr == nil, map[bool]string{true: "", false: "not found (run `omni init`)"}[statErr == nil])

	// 2. deny + allow patterns compile
	if _, err := tools.NewDenyList(c.denyPatterns); err != nil {
		check("deny patterns", "invalid", false, err.Error())
	} else {
		check("deny patterns", fmt.Sprintf("%d user pattern(s) + built-ins", len(c.denyPatterns)), true, "")
	}
	if _, err := tools.NewAllowList(c.allowPatterns); err != nil {
		check("allow patterns", "invalid", false, err.Error())
	} else {
		detail := "none configured — built-in mode lists still apply"
		if len(c.allowPatterns) > 0 {
			detail = fmt.Sprintf("%d pre-approved pattern(s)", len(c.allowPatterns))
		}
		check("allow patterns", detail, true, "")
	}
	if c.defaultAllowReadonly {
		check("readonly commands", "pre-approved (dir/ls, type/cat, grep, git status/diff/log, ...)", true, "disable with safety.default_allow_readonly:false")
	} else {
		fmt.Println("· readonly commands          disabled — look-only built-ins are not pre-approved")
	}
	switch {
	case !engine.ValidApprovalMode(c.approvalMode):
		check("approval mode", fmt.Sprintf("%q is invalid", c.approvalMode), false, "use strict, relaxed, or auto in safety.approval_mode")
	case engine.NormalizeApprovalMode(c.approvalMode) == engine.ApprovalModeAuto:
		check("approval mode", "auto — never asks; the deny-list and workspace confinement still apply", true, "not a sandbox; set safety.approval_mode: strict to restore prompts")
	case engine.NormalizeApprovalMode(c.approvalMode) == engine.ApprovalModeRelaxed:
		check("approval mode", "relaxed — pre-approves curated dev workflows, safe chains, and MCP readOnlyHint tools", true, "unknown commands still ask; set safety.approval_mode: strict to opt out")
	default:
		check("approval mode", "strict — only read-only lookups and explicit allow patterns skip the prompt", true, "set safety.approval_mode: relaxed to pre-approve dev workflows")
	}
	if runtime.GOOS != "windows" {
		// sandbox_other.go is a deliberate no-op stub (no POSIX process-group/
		// rlimit sandbox yet). Do not print a green "on" check on Linux/macOS:
		// the memory cap and process-tree kill apply on Windows only.
		fmt.Printf("· process sandbox            unavailable on %s (Windows Job Objects only) — policy gates still apply; safety.max_process_memory_mb is ignored\n", runtime.GOOS)
	} else if c.sandbox {
		mem := fmt.Sprintf("%d MB per process", c.sandboxMemMB)
		if c.sandboxMemMB <= 0 {
			mem = "no memory cap"
		}
		check("process sandbox", "on — command trees die with their command (job object, "+mem+")", true, "disable with safety.sandbox:false")
	} else {
		fmt.Println("· process sandbox            disabled — spawned processes are unbounded (not recommended)")
	}
	pickup := "off - spawn workers with the board pane or agent.start"
	if c.autoPickup {
		pickup = "ON - workers claim new todo cards automatically"
	}
	check("board workers", fmt.Sprintf("max %d concurrent - auto-pickup: %s", c.maxWorkers, pickup), true, "configure agents.max_workers / agents.auto_pickup")
	if ev := os.Getenv("OMNI_EVENTS"); ev == "0" {
		fmt.Println("* event log                 disabled (OMNI_EVENTS=0)")
	} else {
		check("event log", ".omni/events.jsonl (turns, tools, workers, dispatch; rotates at 5MB)", true, "disable with OMNI_EVENTS=0")
	}
	// MCP servers configured: executable check + LIVE handshake probe
	if len(c.mcpServers) == 0 {
		fmt.Println("· mcp servers                none configured (optional — see docs/specs/mcp.md)")
	} else {
		for name, sc := range c.mcpServers {
			if sc.URL != "" {
				start := time.Now()
				client, err := mcp.StartHTTP(name, sc.URL, sc.Headers)
				if err != nil {
					check("mcp:"+name, "HTTP handshake failed", false, err.Error())
					continue
				}
				toolList, terr := client.ListTools()
				dur := time.Since(start).Round(time.Millisecond)
				client.Close()
				if terr != nil {
					check("mcp:"+name, "HTTP connected, tools/list failed", false, terr.Error())
					continue
				}
				check("mcp:"+name, fmt.Sprintf("HTTP handshake OK — %d tool(s) (%d with readOnlyHint=true), %s", len(toolList), mcpReadOnlyHints(toolList), dur), true, "")
				continue
			}
			if _, lookErr := exec.LookPath(sc.Command); lookErr != nil {
				check("mcp:"+name, sc.Command, false, "executable not found on PATH")
				continue
			}
			// live probe: start + initialize + tools/list, then shut down
			logPath := filepath.Join(".omni", "mcp-"+name+"-doctor.log")
			os.MkdirAll(filepath.Dir(logPath), 0o755)
			logFile, _ := os.Create(logPath)
			start := time.Now()
			client, err := mcp.Start(name, mcp.ServerConfig{Command: sc.Command, Args: sc.Args, Env: sc.Env}, logFile)
			if err != nil {
				check("mcp:"+name, "handshake failed", false, fmt.Sprintf("%v (stderr: %s)", err, logPath))
				continue
			}
			toolList, terr := client.ListTools()
			dur := time.Since(start).Round(100 * time.Millisecond)
			samplingNote := ""
			if sc.Sampling {
				samplingNote = ", sampling ON"
			}
			client.Close()
			if terr != nil {
				check("mcp:"+name, "started, tools/list failed", false, fmt.Sprintf("%v (stderr: %s)", terr, logPath))
				continue
			}
			check("mcp:"+name, fmt.Sprintf("live handshake OK — %d tool(s) (%d with readOnlyHint=true), %s%s", len(toolList), mcpReadOnlyHints(toolList), dur, samplingNote), true, "")
		}
	}

	// 3. endpoint reachable + model resolution
	model, err := resolveModel(c)
	if err != nil {
		check("endpoint ("+c.Backend+")", strings.TrimRight(c.BaseURL, "/"), false, err.Error())
		fmt.Println("\nfix: start the model server, or set OMNI_BASE_URL / provider.base_url; for Ollama: `ollama serve`")
		os.Exit(1)
	}
	check("endpoint ("+c.Backend+")", strings.TrimRight(c.BaseURL, "/"), true, "")
	check("model", model, true, "")

	// 4. context window
	window := discoverContextWindow(c)
	if window > 0 {
		check("context window", fmt.Sprintf("%d tokens", window), true, "")
	} else {
		check("context window", "unknown", false, "compaction disabled — set engine.context_window in the config")
	}

	// 5. a real completion round-trip (tiny, streaming)
	ok := liveRoundTrip(c, model)
	check("completion round-trip", "streaming", ok, map[bool]string{true: "", false: "the endpoint accepted /models but failed a streamed completion"}[ok])

	// 6. sessions dir writable
	if err := os.MkdirAll(c.sessionsDir, 0o755); err != nil {
		check("sessions dir", c.sessionsDir, false, err.Error())
	} else {
		check("sessions dir", c.sessionsDir, true, "")
	}

	// 7. skills dirs
	found := 0
	if home, err := os.UserHomeDir(); err == nil {
		for _, d := range []string{filepath.Join("skills"), filepath.Join(home, ".omni-harness", "skills")} {
			if st, err := os.Stat(d); err == nil && st.IsDir() {
				if n := len(skillNamesIn(d)); n > 0 {
					check("skills", fmt.Sprintf("%s (%d)", d, n), true, "")
					found++
				}
			}
		}
	}
	if found == 0 {
		fmt.Println("· skills                    none installed (optional — drop *.md into skills/)")
	}

	fmt.Println()
	if failures > 0 {
		fmt.Printf("doctor: %d problem(s) found\n", failures)
		os.Exit(1)
	}
	fmt.Println("doctor: all checks passed — ready to run")
	return nil
}

func skillNamesIn(dir string) []string {
	matches, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	names := make([]string, 0, len(matches))
	for _, m := range matches {
		names = append(names, strings.TrimSuffix(filepath.Base(m), ".md"))
	}
	return names
}

// liveRoundTrip streams a tiny completion; true on success.
func liveRoundTrip(c cfg, model string) bool {
	cc := c
	cc.Model = model
	p := newProvider(cc)
	evs, err := p.Stream(stdctx.Background(), []provider.Message{{Role: provider.RoleUser, Content: "Say OK"}}, nil)
	if err != nil {
		return false
	}
	for range evs {
	}
	return true
}
