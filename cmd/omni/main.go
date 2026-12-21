// Command omni is the entry point: `run` executes one task (resumable),
// `chat` is the streaming REPL, `sessions` lists saved transcripts, and
// `models` lists what the endpoint serves.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	hcontext "omni-harness/internal/context"
	"omni-harness/internal/engine"
	"omni-harness/internal/mcp"
	"omni-harness/internal/obs"
	"omni-harness/internal/provider"
	"omni-harness/internal/secrets"
	"omni-harness/internal/session"
	"omni-harness/internal/tools"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = runCmd(os.Args[2:])
	case "chat":
		err = chatCmd(os.Args[2:])
	case "serve":
		err = serveCmd(os.Args[2:])
	case "ipc-client":
		err = ipcClientCmd(os.Args[2:])
	case "sessions":
		err = sessionsCmd(os.Args[2:])
	case "eval":
		err = evalCmd(os.Args[2:])
	case "init":
		err = initCmd(os.Args[2:])
	case "doctor":
		err = doctorCmd(os.Args[2:])
	case "version":
		err = versionCmd(os.Args[2:])
	case "models":
		err = modelsCmd(os.Args[2:])
	case "config":
		err = configCmd(os.Args[2:])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`omni — a local-first agent harness (v1.1)

Usage:
  omni run "task"          Run one task with the agent and print the result
  omni run -auto-approve   ... allowing commands without asking (deny-list still applies)
  omni run -resume <id>    Continue a saved session with a new task
  omni run -v "task"       Also show reasoning and tool results live
  omni chat                Streaming multi-turn REPL (Ctrl-C soft-interrupts)
  omni chat -resume <id>   Start the REPL from a saved session
  omni serve               Speak the omni JSON-RPC protocol on stdio
  omni serve --socket <p>  ... or on a Unix-domain socket for TUI/GUI clients
  omni serve --tcp <addr>  ... loopback TCP for omni-tui (no HTTP auth; keep it local)
  omni serve --http <addr> ... web GUI + HTTP RPC with token auth (use https for remote access)
  omni ipc-client          Scriptable protocol client (debug/verification)
  omni sessions            List saved sessions
  omni sessions -grep ...  ... only those whose transcript matches all terms
  omni sessions -prune N [-yes]   Dry-run/delete transcripts older than N days
  omni run -resume <id> -fork-at <n>   Branch from message n into a new session
  omni eval                Run scenario evals from evals/*.json
  omni init                Write a starter config (~/.omni-harness/config.json)
  omni doctor              Diagnose endpoint, model, context, safety setup
  omni version             Print the version
  omni models              List models served at the endpoint
  omni config check        Validate the effective configuration

Configuration (first match wins: env > ~/.omni-harness/config.json > defaults):
  OMNI_BASE_URL        OpenAI-dialect endpoint (default http://192.168.50.206:8888/v1)
  OMNI_API_KEY         bearer token; any value works on most local servers
  OMNI_MODEL           model id (default: first model reported by the endpoint)
  OMNI_MAX_STEPS       step budget per turn (default 25)
  OMNI_MAX_OUTPUT      tool output cap in bytes (default 16384)
  OMNI_SESSIONS        transcript directory (default .omni/sessions)
  OMNI_SHOW_REASONING  1|true to show reasoning live in chat

Interrupting with Ctrl-C keeps the transcript written so far.
`)
}

// ---- shared construction ----

// newProvider builds the backend adapter, resolving any credential
// reference first (v1.1 secret hygiene: the config stores api_key_ref, the
// real key lives in the Windows Credential Manager / OMNI_SECRET_<NAME>).
// A missing credential fails construction with actionable guidance.
// effectiveCredential returns a copy of c with its credential reference
// resolved. The reference itself stays on the persisted config; callers that
// only need an ephemeral provider (engine construction, probes) use this copy
// so the OpenAI adapter, summarizer, discovery, and profiler all see the same
// effective key.
func effectiveCredential(c cfg, warn bool) cfg {
	if c.APIKeyRef != "" {
		key, err := secrets.Read(c.APIKeyRef)
		if err != nil {
			// fail soft: build the provider without a key (endpoints that
			// need one will return 401, and the log carries the guidance)
			if warn {
				fmt.Fprintf(os.Stderr, "note: %v — requests may be rejected until the credential exists\n", err)
			}
		} else {
			c.APIKey = key
		}
	}
	return c
}

// newProviderFromConfig constructs an adapter from already-resolved
// configuration (APIKey holds the effective key). It never touches the vault.
func newProviderFromConfig(c cfg) provider.Provider {
	if c.Backend == "ollama" {
		return provider.NewOllama(provider.OllamaConfig{
			BaseURL: c.BaseURL,
			Model:   c.Model,
		})
	}
	return provider.NewOpenAI(c.OpenAIConfig)
}

// newProvider resolves a credential reference at most once per construction.
func newProvider(c cfg) provider.Provider {
	return newProviderFromConfig(effectiveCredential(c, true))
}

// engineSampler returns an mcp.SampleFunc backed by the engine's provider:
// server messages map to canonical messages (server system prompt honored),
// maxTokens is capped at 4096 (a server cannot demand unlimited generation
// through us), and text streams until done. Provider errors surface as the
// sampler's error (the client turns them into JSON-RPC errors so servers
// degrade gracefully).
func engineSampler(eng *engine.Engine, server string) mcp.SampleFunc {
	return func(req mcp.SampleRequest) (string, error) {
		maxTok := req.MaxTokens
		if maxTok <= 0 || maxTok > 4096 {
			maxTok = 4096
		}
		msgs := make([]provider.Message, 0, len(req.Messages)+1)
		if req.SystemPrompt != "" {
			msgs = append(msgs, provider.Message{Role: provider.RoleSystem, Content: req.SystemPrompt})
		}
		for _, m := range req.Messages {
			role := provider.RoleUser
			if m.Role == "assistant" {
				role = provider.RoleAssistant
			}
			msgs = append(msgs, provider.Message{Role: role, Content: m.Text})
		}
		if len(msgs) == 0 {
			return "", fmt.Errorf("sampling request carried no messages")
		}
		sampleCtx, cancel := context.WithCancel(context.Background())
		defer cancel() // stop the provider stream if we return early at the cap
		stream, err := eng.Provider.Stream(sampleCtx, msgs, nil)
		if err != nil {
			return "", err
		}
		inputEstimate := hcontext.MessagesTokens(msgs)
		reported := false
		report := func(in, out int) {
			if !reported {
				reported = true
				eng.ReportUsage(in, out)
			}
		}
		var text string
		for ev := range stream {
			switch ev.Kind {
			case provider.EventDelta:
				text += ev.Text
				if len(text) > maxTok*4 { // ~chars cap; provider has no maxTokens knob
					text = text[:maxTok*4]
					// No terminal usage frame was received; charge a bounded
					// estimate so server-initiated sampling is not free.
					report(inputEstimate, len(text)/4)
					return text, nil
				}
			case provider.EventDone:
				if ev.Usage != nil {
					report(ev.Usage.InputTokens, ev.Usage.OutputTokens)
				} else {
					report(inputEstimate, len(strings.TrimSpace(text))/4)
				}
				return strings.TrimSpace(text), nil
			case provider.EventError:
				report(inputEstimate, len(text)/4)
				return "", ev.Err
			}
		}
		report(inputEstimate, len(strings.TrimSpace(text))/4)
		return strings.TrimSpace(text), nil
	}
}

func samplingSuffix(on bool) string {
	if on {
		return " [sampling on]"
	}
	return ""
}

// newEngineFor builds the engine with builtin tools rooted at workDir,
// context-window management enabled (config value or auto-discovered from
// the endpoint), the model-driven rolling summarizer installed, and the
// command deny-list always active. Callers set the approver (auto-approve
// for headless, interactive/IPC flows otherwise).
func newEngineFor(c cfg, workDir string, maxSteps int) (*engine.Engine, error) {
	// Resolve the vault reference once here so the provider, summarizer, and
	// context-window discovery all use the same effective credential. The
	// reference is not passed into the engine as a literal key.
	ec := effectiveCredential(c, true)
	ec.APIKeyRef = ""
	dl, err := tools.NewDenyList(c.denyPatterns)
	if err != nil {
		return nil, err
	}
	al, err := tools.NewAllowList(c.allowPatterns)
	if err != nil {
		return nil, err
	}
	reg := tools.NewRegistry(tools.NewEnv(workDir, c.maxOutput))
	reg.Env().SetDenyList(dl)
	reg.Env().SetAllowList(al)
	// OS process sandbox (v1.1 arc 4): command trees die with their command
	reg.Env().SetSandbox(c.sandbox, c.sandboxMemMB)
	if err := reg.RegisterBuiltins(); err != nil {
		return nil, err
	}
	eng := &engine.Engine{
		Provider: newProviderFromConfig(ec),
		Tools:    reg,
		Cfg: engine.Config{
			MaxSteps: maxSteps, MaxToolOutputBytes: c.maxOutput,
			ReviewEdits: c.reviewEdits, DefaultAllowReadonly: c.defaultAllowReadonly,
			ApprovalMode: engine.NormalizeApprovalMode(c.approvalMode), MaxTurnTokens: c.maxTurnTokens,
		},
	}
	// stream background-job output to the active surface's listener
	reg.Env().SetJobNotifier(func(jobID, chunk string) {
		if eng.L != nil {
			eng.L.JobOutput(jobID, chunk)
		}
	})
	// always-on instructions: workspace omni.md + user instructions.md
	if instr, found := tools.LoadInstructions(workDir); found {
		eng.SetInstructions(instr)
	}

	// MCP servers (v1.1): their tools join the registry, namespaced
	// server.tool; every MCP tool is approval-required (fail closed).
	// Transports: stdio (command) or HTTP (url, v1.1 connectivity round).
	for name, sc := range c.mcpServers {
		var client *mcp.Client
		if sc.URL != "" {
			// HTTP transport: remote MCP server, no child process
			client, err = mcp.StartHTTP(name, sc.URL, sc.Headers)
			if err != nil {
				fmt.Fprintf(os.Stderr, "note: mcp server %q did not connect over HTTP (%v) — its tools are unavailable\n", name, err)
				continue
			}
		} else {
			logPath := filepath.Join(workDir, ".omni", "mcp-"+name+".log")
			os.MkdirAll(filepath.Dir(logPath), 0o755)
			logFile, lerr := os.Create(logPath)
			if lerr != nil {
				return nil, fmt.Errorf("mcp %q: could not open stderr log: %v", name, lerr)
			}
			client, err = mcp.Start(name, mcp.ServerConfig{Command: sc.Command, Args: sc.Args, Env: sc.Env}, logFile)
			if err != nil {
				logFile.Close()
				fmt.Fprintf(os.Stderr, "note: mcp server %q did not start (%v) — its tools are unavailable; see %s\n", name, err, logPath)
				continue
			}
		}
		restart := func() (*mcp.Client, error) {
			if sc.URL != "" {
				return mcp.StartHTTP(name, sc.URL, sc.Headers)
			}
			lf, lerr := os.Create(filepath.Join(workDir, ".omni", "mcp-"+name+".log"))
			if lerr != nil {
				return nil, lerr
			}
			return mcp.Start(name, mcp.ServerConfig{Command: sc.Command, Args: sc.Args, Env: sc.Env}, lf)
		}
		names, err := tools.RegisterMCPTools(reg, name, client, restart)
		if err != nil {
			client.Close()
			return nil, fmt.Errorf("mcp %q: %v", name, err)
		}
		if sc.Sampling {
			// opt-in server-initiated sampling (DECISIONS #25): this server
			// may ask our model for completions, answered by the provider
			client.SetSampler(engineSampler(eng, name))
		}
		fmt.Fprintf(os.Stderr, "▸ mcp %s: %d tool(s)%s: %s\n", name, len(names), samplingSuffix(sc.Sampling), strings.Join(names, ", "))
	}
	eng.SetContextWindow(discoverContextWindow(ec), ec.reserveOutput)
	// structured event log (v1.1 production round): .omni/events.jsonl,
	// OMNI_EVENTS=0 disables
	eng.SetEventLog(obs.New(filepath.Join(workDir, ".omni", "events.jsonl"),
		os.Getenv("OMNI_EVENTS") == "0"))
	// Model-written summaries use whichever provider adapter is active
	// (OpenAI-dialect CompleteRaw or Ollama /api/chat stream:false). If a
	// custom provider cannot do raw completions, SetSummarizer(nil) leaves the
	// deterministic naive fallback in place instead of guessing an endpoint.
	eng.SetSummarizer(engine.NewProviderSummarizer(eng.Provider))
	// skills: workspace skills/ shadows user-level ~/.omni-harness/skills
	// (catalog joins the prompt AND load_skill joins the registry — a catalog
	// without its tool sends the model hunting through the filesystem)
	if home, err := os.UserHomeDir(); err == nil {
		eng.SetSkillStore(tools.NewSkillStore(
			filepath.Join(workDir, "skills"),
			filepath.Join(home, ".omni-harness", "skills"),
		))
	} else {
		eng.SetSkillStore(tools.NewSkillStore(filepath.Join(workDir, "skills")))
	}
	if eng.SkillStore() != nil {
		if err := reg.Register(tools.NewLoadSkill(eng.SkillStore())); err != nil {
			return nil, err
		}
	}

	// sub-agents: task tool delegates to a fresh child engine (no recursion)
	if c.subagents {
		eng.SetSubagentConfig(engine.SubagentConfig{
			MaxDepth:   1,
			SessionDir: c.sessionsDir,
		})
		if err := reg.Register(tools.NewTaskTool(eng, 15)); err != nil {
			return nil, err
		}
	}
	return eng, nil
}

// discoverContextWindow returns the configured window, or asks /models for
// the first model's context_length. Failures return 0 (compaction disabled)
// with a note on stderr — never fatal.
func discoverContextWindow(c cfg) int {
	c = effectiveCredential(c, false)
	if c.contextWindow > 0 {
		return c.contextWindow
	}
	if c.Backend == "ollama" {
		return discoverOllamaContextWindow(c)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/models", nil)
	if err != nil {
		return 0
	}
	key := c.APIKey
	if key == "" {
		key = "dummy"
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "note: could not auto-discover the context window (%v); compaction disabled\n", err)
		return 0
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var list struct {
		Data []struct {
			ContextLength int `json:"context_length"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &list) != nil || len(list.Data) == 0 || list.Data[0].ContextLength <= 0 {
		fmt.Fprintln(os.Stderr, "note: endpoint reports no context_length; set engine.context_window in the config to enable compaction")
		return 0
	}
	return list.Data[0].ContextLength
}

// discoverOllamaContextWindow asks /api/show for the model's context length.
func discoverOllamaContextWindow(c cfg) int {
	c = effectiveCredential(c, false)
	payload := fmt.Sprintf(`{"model":%q}`, c.Model)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Post(
		strings.TrimRight(c.BaseURL, "/")+"/api/show", "application/json", strings.NewReader(payload))
	if err != nil {
		fmt.Fprintf(os.Stderr, "note: could not auto-discover the Ollama context window (%v); compaction disabled\n", err)
		return 0
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var show struct {
		ModelInfo map[string]struct {
			ContextLength int `json:"context_length"`
		} `json:"model_info"`
	}
	if json.Unmarshal(body, &show) != nil {
		fmt.Fprintln(os.Stderr, "note: could not read Ollama model_info; set engine.context_window to enable compaction")
		return 0
	}
	for _, info := range show.ModelInfo {
		if info.ContextLength > 0 {
			return info.ContextLength
		}
	}
	fmt.Fprintln(os.Stderr, "note: Ollama reports no context_length; set engine.context_window to enable compaction")
	return 0
}

// resolveModel fills in the model id from the endpoint when unset:
// /v1/models for the OpenAI dialect, /api/tags for Ollama.
func resolveModel(c cfg) (string, error) {
	c = effectiveCredential(c, false)
	if c.Model != "" {
		return c.Model, nil
	}
	if c.Backend == "ollama" {
		return resolveOllamaModel(c)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/models", nil)
	if err != nil {
		return "", err
	}
	key := c.APIKey
	if key == "" {
		key = "dummy"
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not list models at %s: %v — is the server up? or set OMNI_MODEL explicitly", c.BaseURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Data) == 0 {
		return "", fmt.Errorf("could not read a model list from %s/models — set OMNI_MODEL explicitly", c.BaseURL)
	}
	return list.Data[0].ID, nil
}

// resolveOllamaModel picks the first model from /api/tags, preferring ones
// known to handle tool calling well.
func resolveOllamaModel(c cfg) (string, error) {
	c = effectiveCredential(c, false)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/api/tags", nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("could not list models at %s: %v — is `ollama serve` running? or set OMNI_MODEL explicitly", c.BaseURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &tags); err != nil || len(tags.Models) == 0 {
		return "", fmt.Errorf("could not read a model list from %s/api/tags — set OMNI_MODEL explicitly (e.g. qwen3:32b)", c.BaseURL)
	}
	// prefer tool-capable families when present
	for _, m := range tags.Models {
		n := strings.ToLower(m.Name)
		for _, family := range []string{"qwen", "llama3", "mistral", "hermes", "firefunction"} {
			if strings.Contains(n, family) {
				return m.Name, nil
			}
		}
	}
	return tags.Models[0].Name, nil
}

// sessionIDArg validates a user-supplied session id and returns its path.
func sessionIDArg(dir, id string) (string, error) {
	id = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(id), ".jsonl"))
	if id == "" {
		return "", fmt.Errorf("session id required")
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid session id: %q", id)
	}
	path := filepath.Join(dir, id+".jsonl")
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("no such session: %s (run `omni sessions`)", id)
	}
	return path, nil
}

// ---- omni run ----

func runCmd(args []string) error {
	c := loadConfig()
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	steps := fs.Int("steps", c.maxSteps, "step budget for this turn")
	verbose := fs.Bool("v", c.showReasoning, "print reasoning and tool results live")
	resume := fs.String("resume", "", "resume a saved session by id")
	forkAt := fs.Int("fork-at", -1, "with -resume: fork from message N (0-based) of that session into a new session, then continue there")
	auto := fs.Bool("auto-approve", false, "run approval-required tools without asking (deny-list still applies)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	task := strings.Join(fs.Args(), " ")
	if task == "" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("could not read the task from stdin: %v", err)
		}
		task = strings.TrimSpace(string(data))
	}
	if task == "" {
		return fmt.Errorf("no task given — pass it as an argument or pipe it via stdin")
	}

	model, err := resolveModel(c)
	if err != nil {
		return err
	}
	c.Model = model

	workDir, err := os.Getwd()
	if err != nil {
		workDir = "."
	}

	var sess *session.Session
	if *resume == "" {
		sess, err = session.Create(c.sessionsDir)
	} else {
		var path string
		if path, err = sessionIDArg(c.sessionsDir, *resume); err == nil {
			sess, err = session.Load(path)
		}
	}
	if err != nil {
		return err
	}
	defer sess.Close()

	if *forkAt >= 0 && *resume != "" {
		forked, ferr := session.ForkFrom(sess, c.sessionsDir, *forkAt)
		if ferr != nil {
			return fmt.Errorf("fork failed: %v", ferr)
		}
		sess.Close()
		sess = forked
		fmt.Printf("▸ forked from %s at message %d into %s\n", *resume, *forkAt, sess.ID)
	}

	eng, err := newEngineFor(c, workDir, *steps)
	if err != nil {
		return err
	}
	if *auto {
		eng.SetAutoApprove()
	} // else: headless default-deny (guidance explains the options)
	eng.L = &cliListener{w: os.Stdout, verbose: *verbose}

	fmt.Printf("▸ model   %s @ %s\n▸ session %s\n▸ task    %.120s\n\n", model, c.BaseURL, sess.ID, task)
	start := time.Now()
	runErr := eng.Run(context.Background(), sess, task)

	fmt.Printf("\n▸ session %s (%d msgs) — %s elapsed", sess.ID, len(sess.Messages), time.Since(start).Round(time.Millisecond))
	if sess.TotalIn+sess.TotalOut > 0 {
		fmt.Printf(" — tokens in/out: %d/%d", sess.TotalIn, sess.TotalOut)
	}
	if u := eng.LastUsage(); u.TokPerSec > 0 {
		fmt.Printf(" — %.1f tok/s · ctx %s%s", u.TokPerSec, formatTokens(u.ContextTokens), windowSuffix(u.WindowTokens))
	}
	fmt.Println()

	switch {
	case runErr == nil:
		return nil
	case errors.Is(runErr, engine.ErrTurnBudget):
		fmt.Fprintln(os.Stderr, "notice: the turn token budget ran out; partial output is saved — raise engine.max_turn_tokens to continue further")
		return nil
	case errors.Is(runErr, engine.ErrMaxSteps):
		fmt.Fprintf(os.Stderr, "notice: the step budget ran out; resume with: omni run -resume %s \"continue\"\n", sess.ID)
		return nil
	default:
		return runErr
	}
}

// ---- omni sessions ----

func sessionsCmd(args []string) error {
	c := loadConfig()
	fs := flag.NewFlagSet("sessions", flag.ExitOnError)
	grep := fs.String("grep", "", "only sessions whose transcript contains all terms (case-insensitive)")
	view := fs.String("view", "", "pretty-print one session's transcript by id")
	tail := fs.Int("tail", 0, "with -view: show only the last N messages")
	pruneDays := fs.Int("prune", 0, "delete transcripts older than N days (except board-linked sessions); requires -yes")
	yes := fs.Bool("yes", false, "with -prune: actually delete (default is a dry run)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pruneDays > 0 {
		return sessionsPrune(c, *pruneDays, *yes)
	}
	if *view != "" {
		path, err := sessionIDArg(c.sessionsDir, *view)
		if err != nil {
			return err
		}
		sess, err := session.Load(path)
		if err != nil {
			return err
		}
		defer sess.Close()
		fmt.Print(session.View(sess, session.ViewOptions{Tail: *tail}))
		return nil
	}
	var infos []session.Info
	var err error
	if *grep != "" {
		terms := strings.Fields(*grep)
		infos, err = session.Search(c.sessionsDir, terms)
	} else {
		infos, err = session.List(c.sessionsDir)
	}
	if err != nil {
		return err
	}
	if len(infos) == 0 {
		if *grep != "" {
			fmt.Println("no sessions match:", *grep)
		} else {
			fmt.Println("no sessions yet — run `omni run \"...\"` or `omni chat`")
		}
		return nil
	}
	for _, in := range infos {
		fmt.Printf("%s  %s  %6s  in/out %5d/%-5d  %s\n",
			in.ID, in.Modified.Format("2006-01-02 15:04"), formatBytes(int(in.SizeBytes)),
			in.TotalIn, in.TotalOut, in.FirstTask)
	}
	return nil
}

// ---- omni models ----

func modelsCmd(args []string) error {
	c := loadConfig()
	c = effectiveCredential(c, false)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/models", nil)
	key := c.APIKey
	if key == "" {
		key = "dummy"
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("could not reach %s: %v", c.BaseURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var list struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
			OwnedBy       string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return fmt.Errorf("unexpected response from %s/models: %v", c.BaseURL, err)
	}
	for _, m := range list.Data {
		ctxLen := ""
		if m.ContextLength > 0 {
			ctxLen = fmt.Sprintf("  ctx %d", m.ContextLength)
		}
		owner := ""
		if m.OwnedBy != "" {
			owner = "  (" + m.OwnedBy + ")"
		}
		fmt.Printf("%s%s%s\n", m.ID, ctxLen, owner)
	}
	return nil
}
