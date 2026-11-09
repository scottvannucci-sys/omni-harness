// Command omni is the headless entry point: `omni run` executes one task
// end-to-end; `omni models` lists what the endpoint serves. The serve/TUI
// split lands in v0.1/v0.3 (docs/ROADMAP.md).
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
	"strings"
	"time"

	"omni-harness/internal/engine"
	"omni-harness/internal/provider"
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
	case "models":
		err = modelsCmd(os.Args[2:])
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
	fmt.Print(`omni — a local-first agent harness (v0.0)

Usage:
  omni run "task"        Run one task with the agent and print the result
  omni run               Read the task from stdin (multi-line)
  omni run -v "task"     Also show reasoning and tool results live
  omni models            List models served at the endpoint

Configuration (environment variables):
  OMNI_BASE_URL    OpenAI-dialect endpoint (default http://192.168.50.206:8888/v1)
  OMNI_API_KEY     bearer token; any value works on most local servers (default "dummy")
  OMNI_MODEL       model id (default: first model reported by the endpoint)
  OMNI_MAX_STEPS   step budget per turn (default 25)
  OMNI_SESSIONS    transcript directory (default .omni/sessions)

Interrupting with Ctrl-C keeps the transcript written so far (resume lands in v0.1).
`)
}

// ---- config ----

type cfg struct {
	provider.OpenAIConfig
	maxSteps  int
	sessions  string
	maxOutput int
}

func cfgFromEnv() cfg {
	c := cfg{
		OpenAIConfig: provider.OpenAIConfig{
			BaseURL: envStr("OMNI_BASE_URL", "http://192.168.50.206:8888/v1"),
			APIKey:  envStr("OMNI_API_KEY", ""),
			Model:   envStr("OMNI_MODEL", ""),
		},
		maxSteps:  envInt("OMNI_MAX_STEPS", 25),
		sessions:  envStr("OMNI_SESSIONS", ".omni/sessions"),
		maxOutput: 16 << 10,
	}
	return c
}

func envStr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

// resolveModel fills in the model id from the endpoint when unset.
func resolveModel(c cfg) (string, error) {
	if c.Model != "" {
		return c.Model, nil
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

// ---- omni run ----

func runCmd(args []string) error {
	c := cfgFromEnv()
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	steps := fs.Int("steps", c.maxSteps, "step budget for this turn")
	verbose := fs.Bool("v", false, "print reasoning and tool results live")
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
	sess, err := session.Create(c.sessions)
	if err != nil {
		return fmt.Errorf("could not create session in %s: %v", c.sessions, err)
	}
	defer sess.Close()

	reg := tools.NewRegistry(tools.NewEnv(workDir, c.maxOutput))
	if err := reg.RegisterBuiltins(); err != nil {
		return err
	}

	eng := &engine.Engine{
		Provider: provider.NewOpenAI(c.OpenAIConfig),
		Tools:    reg,
		Cfg:      engine.Config{MaxSteps: *steps, MaxToolOutputBytes: c.maxOutput},
		L:        cliListener{w: os.Stdout, verbose: *verbose},
	}

	fmt.Printf("▸ model   %s @ %s\n▸ session %s\n▸ task    %.120s\n\n", model, c.BaseURL, sess.ID, task)
	start := time.Now()
	runErr := eng.Run(context.Background(), sess, task)

	fmt.Printf("\n▸ session %s (%d msgs) — %s elapsed", sess.ID, len(sess.Messages), time.Since(start).Round(time.Millisecond))
	if sess.TotalIn+sess.TotalOut > 0 {
		fmt.Printf(" — tokens in/out: %d/%d", sess.TotalIn, sess.TotalOut)
	}
	fmt.Println()

	switch {
	case runErr == nil:
		return nil
	case errors.Is(runErr, engine.ErrMaxSteps):
		fmt.Fprintln(os.Stderr, "notice: the step budget ran out; the transcript is saved and the session stays resumable")
		return nil
	default:
		return runErr
	}
}

// ---- stream rendering ----

// cliListener renders the stream for a terminal: content as-is, reasoning
// dimmed (with -v), tools as compact lines.
type cliListener struct {
	w       *os.File
	verbose bool
}

const (
	ansiDim   = "\x1b[2m"
	ansiReset = "\x1b[0m"
)

func (l cliListener) Delta(text string) { fmt.Fprint(l.w, text) }

func (l cliListener) Reasoning(text string) {
	if l.verbose {
		fmt.Fprint(l.w, ansiDim+text+ansiReset)
	}
}

func (l cliListener) ToolStart(call provider.ToolCall) {
	fmt.Fprintf(l.w, "\n▸ %s %s\n", call.Name, previewArgs(call.Args))
}

func (l cliListener) ToolResult(_ provider.ToolCall, result string, durMS int64) {
	fmt.Fprintf(l.w, "  ✓ %dms\n", durMS)
	if l.verbose {
		preview := strings.ReplaceAll(result, "\n", "\n    ")
		if len(preview) > 600 {
			preview = preview[:600] + " …"
		}
		fmt.Fprintf(l.w, "    %s\n", preview)
	}
}

func previewArgs(raw json.RawMessage) string {
	s := strings.Join(strings.Fields(string(raw)), " ")
	if len(s) > 140 {
		s = s[:140] + "…"
	}
	return s
}

// ---- omni models ----

func modelsCmd(args []string) error {
	c := cfgFromEnv()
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
			ID             string `json:"id"`
			ContextLength  int    `json:"context_length"`
			OwnedBy        string `json:"owned_by"`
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
