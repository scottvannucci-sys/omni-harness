package main

// omni chat — the v0.1 streaming REPL: multi-turn conversation, tool event
// lines, and Ctrl-C as a soft interrupt (history kept, session resumable).

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"omni-harness/internal/engine"
	"omni-harness/internal/session"
)

func chatCmd(args []string) error {
	c := loadConfig()
	fs := flag.NewFlagSet("chat", flag.ExitOnError)
	verbose := fs.Bool("v", c.showReasoning, "show reasoning live")
	resumeID := fs.String("resume", "", "resume a saved session by id")
	steps := fs.Int("steps", c.maxSteps, "step budget per turn")
	if err := fs.Parse(args); err != nil {
		return err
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
	reader := bufio.NewReader(os.Stdin) // shared by the prompt loop and approvals
	history := newInputHistory(100)     // Up-arrow recall

	eng, err := newEngineFor(c, workDir, *steps)
	if err != nil {
		return err
	}
	eng.SetApprover(stdinApprover{reader: reader})
	eng.ClearGrants() // fresh session grants per chat invocation

	sess, err := openSession(c.sessionsDir, *resumeID)
	if err != nil {
		return err
	}
	defer sess.Close()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	fmt.Printf("omni chat — %s @ %s\nsession %s — /help for commands, Ctrl-C interrupts the current turn (twice at the prompt exits)\n\n",
		model, c.BaseURL, sess.ID)

	for {
		fmt.Print("you › ")
		lineCh := make(chan string, 1)
		errCh := make(chan error, 1)
		go func() {
			s, err := reader.ReadString('\n')
			if err != nil {
				errCh <- err
			} else {
				lineCh <- s
			}
		}()

		var line string
		select {
		case l := <-lineCh:
			line = strings.TrimSpace(l)
		case <-errCh:
			fmt.Println("\n⏹ stdin closed — session " + sess.ID + " saved")
			return nil
		case <-sigCh:
			fmt.Printf("\n⏹ (^C at prompt) bye — session %s saved\n", sess.ID)
			return nil
		}

		// multi-line input: a trailing backslash continues on the next line
		// (the backslash and newline are replaced by a real newline)
		for strings.HasSuffix(line, "\\") {
			line = line[:len(line)-1]
			fmt.Print("  … ")
			extra, rerr := reader.ReadString('\n')
			if rerr != nil {
				break
			}
			line += strings.TrimRight(extra, "\r\n")
		}

		if line == "" {
			continue
		}
		// history records submitted TASKS only — never slash commands or recalls
		if strings.HasPrefix(line, "/") {
			switch {
			case line == "/exit" || line == "/quit" || line == "/q":
				fmt.Printf("⏹ session %s saved\n", sess.ID)
				return nil
			case line == "/help":
				printChatHelp()
			case line == "/history":
				for i := len(history.items) - 1; i >= 0 && i >= len(history.items)-10; i-- {
					recall := i + 1
					fmt.Printf("  /h%d  %.100s\n", recall, history.items[i])
				}
				if len(history.items) == 0 {
					fmt.Println("  (no history yet)")
				}
			case strings.HasPrefix(line, "/h") || strings.HasPrefix(line, "/!"):
				// /h2 or /!2 — recall the 2nd-most-recent prompt into the input
				var n int
				if _, err := fmt.Sscanf(strings.TrimPrefix(strings.TrimPrefix(line, "/h"), "/!"), "%d", &n); err != nil || n <= 0 {
					fmt.Println("  usage: /h<recall-n> — see /history")
					continue
				}
				if s, ok := history.recall(n); ok {
					line = s
					fmt.Printf("  recalled: %.100s\n", line)
					history.add(line) // recalls re-enter history as tasks
					submitTurn(sess, eng, line, *verbose, sigCh)
					continue
				}
			case line == "/new":
				sess.Close()
				sess, err = session.Create(c.sessionsDir)
				if err != nil {
					return fmt.Errorf("could not create session: %v", err)
				}
				fmt.Println("▸ new session " + sess.ID)
			case line == "/sessions":
				printSessions(c.sessionsDir)
			case strings.HasPrefix(line, "/resume"):
				id := strings.TrimSpace(strings.TrimPrefix(line, "/resume"))
				if id == "" {
					fmt.Println("  usage: /resume <session-id> (see /sessions)")
					continue
				}
				ns, err := openSession(c.sessionsDir, id)
				if err != nil {
					fmt.Println("  " + err.Error())
					continue
				}
				sess.Close()
				sess = ns
				fmt.Println("▸ resumed session " + sess.ID)
			default:
				fmt.Println("  unknown command — /help lists commands")
			}
			continue
		}

		history.add(line)
		submitTurn(sess, eng, line, *verbose, sigCh)
	}
}

// submitTurn runs one interactive turn and prints the outcome lines.
func submitTurn(sess *session.Session, eng *engine.Engine, line string, verbose bool, sigCh chan os.Signal) {
	eng.L = &cliListener{w: os.Stdout, verbose: verbose}
	runErr := runTurnInteractive(eng, sess, line, sigCh)
	fmt.Println()
	if u := eng.LastUsage(); u.TokPerSec > 0 {
		fmt.Printf("▸ %s tok/s · ctx %s%s\n", formatRate(u.TokPerSec), formatTokens(u.ContextTokens), windowSuffix(u.WindowTokens))
	}
	switch {
	case runErr == nil:
	case errors.Is(runErr, engine.ErrTurnBudget):
		fmt.Println("▸ turn token budget reached — partial output kept; raise engine.max_turn_tokens for longer turns")
	case errors.Is(runErr, engine.ErrInterrupted):
		fmt.Println("⏹ interrupted — transcript kept, still in session " + sess.ID)
	case errors.Is(runErr, engine.ErrMaxSteps):
		fmt.Println("▸ step budget reached — ask a follow-up to continue")
	default:
		fmt.Println("▸ " + runErr.Error())
	}
}

// stdinApprover asks the human at the terminal. It honors ctx cancellation
// (interrupt while waiting); the abandoned line-reader goroutine may consume
// one later prompt line, which the REPL tolerates.
type stdinApprover struct{ reader *bufio.Reader }

func (s stdinApprover) RequestApproval(ctx context.Context, req engine.ApprovalRequest) (engine.Decision, error) {
	if req.Diff != "" {
		fmt.Printf("\n%s── %s will change ──%s\n", ansiDim, req.Path, ansiReset)
		for _, ln := range strings.Split(req.Diff, "\n") {
			fmt.Println(ansiDim + "  " + ln + ansiReset)
		}
	}
	fmt.Printf("\n▸ approval needed: %s %s\n  [y] allow once   [a] allow for this session   [n] decline — decide: ",
		req.Tool, req.Summary)
	lineCh := make(chan string, 1)
	go func() {
		line, err := s.reader.ReadString('\n')
		if err != nil {
			lineCh <- "n"
			return
		}
		lineCh <- strings.TrimSpace(line)
	}()
	select {
	case ans := <-lineCh:
		switch strings.ToLower(ans) {
		case "y", "yes", "":
			return engine.AllowOnce, nil
		case "a":
			return engine.AllowSession, nil
		default:
			return engine.Deny, nil
		}
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// runTurnInteractive runs one turn; the first Ctrl-C during it soft-cancels
// at the next tool boundary and waits for the engine to wind down cleanly.
func runTurnInteractive(eng *engine.Engine, sess *session.Session, line string, sigCh chan os.Signal) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx, sess, line) }()
	select {
	case err := <-done:
		return err
	case <-sigCh:
		fmt.Println("\n⏹ interrupting at the next tool boundary…")
		cancel()
		return <-done
	}
}

func printChatHelp() {
	fmt.Print(`  /exit, /quit, /q   leave chat (session is saved either way)
  /new               start a fresh session
  /sessions          list saved sessions
  /resume <id>       switch to a saved session
  /history           show recent prompts
  /h<N>              recall and run the Nth-most-recent prompt
  trailing \         continue the prompt on the next line (multi-line input)
  Ctrl-C             interrupt the current turn (history kept);
                     at the prompt, exits`)
}

func printSessions(dir string) {
	infos, err := session.List(dir)
	if err != nil {
		fmt.Println("  " + err.Error())
		return
	}
	if len(infos) == 0 {
		fmt.Println("  (no sessions yet)")
		return
	}
	for _, in := range infos {
		fmt.Printf("  %s  %s  %6s  %s\n", in.ID, in.Modified.Format("01-02 15:04"), formatBytes(int(in.SizeBytes)), in.FirstTask)
	}
}

// openSession creates a new session, or loads one when id is given.
func openSession(dir, id string) (*session.Session, error) {
	if id == "" {
		return session.Create(dir)
	}
	path := filepath.Join(dir, id+".jsonl")
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("no such session: %s (try /sessions)", id)
	}
	return session.Load(path)
}
