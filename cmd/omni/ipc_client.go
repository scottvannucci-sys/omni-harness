package main

// omni ipc-client — a scriptable protocol client for debugging the wire and
// driving live verification. In-process (no server process) when no -socket
// is given; otherwise connects to a running `omni serve --socket <path>`.

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"omni-harness/internal/ipc"
)

func runIPCClient(socket, tcpAddr, script string) error {
	if strings.TrimSpace(script) == "" {
		return fmt.Errorf("no script given — try -script \"init; new; submit=say hi\"")
	}

	var client *ipc.Client
	var closer io.Closer
	var authToken string
	switch {
	case tcpAddr != "":
		tok, terr := loadOrCreateToken()
		if terr != nil {
			return fmt.Errorf("could not read the omni TCP token: %v", terr)
		}
		authToken = tok
		conn, err := net.Dial("tcp", tcpAddr)
		if err != nil {
			return fmt.Errorf("could not connect to %s: %v", tcpAddr, err)
		}
		client = ipc.NewClient(conn, ipc.NewReader(conn))
		closer = conn
	case socket != "":
		conn, err := net.Dial("unix", socket)
		if err != nil {
			return fmt.Errorf("could not connect to %s: %v", socket, err)
		}
		client = ipc.NewClient(conn, ipc.NewReader(conn))
		closer = conn
	default:
		// in-process: wire the real server over pipes
		c := loadConfig()
		m, err := resolveModel(c)
		if err != nil {
			return err
		}
		c.Model = m
		h, err := newServeHandler(c)
		if err != nil {
			return err
		}
		reqR, reqW := io.Pipe() // client writes → server reads
		resR, resW := io.Pipe() // server writes → client reads
		srv := ipc.NewServer(resW, h)
		go srv.Serve(stdctx.Background(), reqR)
		client = ipc.NewClient(reqW, ipc.NewReader(resR))
		closer = reqW
		_ = resR
	}
	if closer != nil {
		defer closer.Close()
	}

	// Notifications are printed by whichever step is consuming them
	// (waitTurnComplete / drain) — a single consumer keeps ordering sane.

	var sessionID string
	failed := false
	for _, raw := range strings.Split(script, ";") {
		step := strings.TrimSpace(raw)
		if step == "" {
			continue
		}
		cmd, arg := step, ""
		if i := strings.Index(step, "="); i >= 0 {
			cmd, arg = step[:i], strings.TrimSpace(step[i+1:])
		}
		switch cmd {
		case "init":
			res, rpcErr := client.Call(ipc.MethodInitialize, ipc.InitializeParams{Protocol: ipc.ProtocolVersion, Client: "ipc-client", Token: authToken})
			report(res, rpcErr, &failed)
		case "list":
			res, rpcErr := client.Call(ipc.MethodSessionList, map[string]any{})
			report(res, rpcErr, &failed)
		case "new":
			res, rpcErr := client.Call(ipc.MethodSessionNew, map[string]any{})
			sessionID = reportSession(res, rpcErr, &failed)
		case "resume":
			res, rpcErr := client.Call(ipc.MethodSessionResume, ipc.SessionResumeParams{SessionID: arg})
			sessionID = reportSession(res, rpcErr, &failed)
		case "submit":
			if sessionID == "" {
				fmt.Println("error: no open session — run new or resume first")
				failed = true
				continue
			}
			res, rpcErr := client.Call(ipc.MethodTurnSubmit, ipc.TurnSubmitParams{
				SessionID:      sessionID,
				Text:           arg,
				IdempotencyKey: fmt.Sprintf("cli-%d", time.Now().UnixNano()),
			})
			report(res, rpcErr, &failed)
			if rpcErr == nil {
				waitTurnComplete(client, 180*time.Second)
			}
		case "interrupt":
			res, rpcErr := client.Call(ipc.MethodTurnInterrupt, map[string]any{})
			report(res, rpcErr, &failed)
		case "approve":
			res, rpcErr := client.Call(ipc.MethodApprovalRespond, ipc.ApprovalRespondParams{Decision: arg})
			report(res, rpcErr, &failed)
		case "snapshot":
			if sessionID == "" {
				fmt.Println("error: no open session")
				failed = true
				continue
			}
			res, rpcErr := client.Call(ipc.MethodStateSnapshot, ipc.StateSnapshotParams{SessionID: sessionID})
			report(res, rpcErr, &failed)
		case "wait":
			var secs int
			fmt.Sscanf(arg, "%d", &secs)
			drain(client, time.Duration(secs)*time.Second)
		default:
			fmt.Printf("error: unknown script step %q\n", cmd)
			failed = true
		}
	}
	if failed {
		return fmt.Errorf("script completed with errors")
	}
	return nil
}

func report(res json.RawMessage, rpcErr *ipc.RPCError, failed *bool) {
	if rpcErr != nil {
		fmt.Printf("error: %s\n", rpcErr.Message)
		*failed = true
		return
	}
	fmt.Printf("ok: %s\n", string(res))
}

func reportSession(res json.RawMessage, rpcErr *ipc.RPCError, failed *bool) string {
	if rpcErr != nil {
		fmt.Printf("error: %s\n", rpcErr.Message)
		*failed = true
		return ""
	}
	var out struct {
		SessionID string `json:"sessionId"`
		Snapshot  *struct {
			Messages []json.RawMessage `json:"messages"`
		} `json:"snapshot"`
	}
	if json.Unmarshal(res, &out) != nil {
		fmt.Printf("ok: %s\n", string(res))
		return ""
	}
	if out.Snapshot != nil {
		fmt.Printf("ok: session %s (%d messages in history)\n", out.SessionID, len(out.Snapshot.Messages))
	} else {
		fmt.Printf("ok: session %s\n", out.SessionID)
	}
	return out.SessionID
}

func printNotification(f ipc.Frame) {
	switch f.Method {
	case ipc.NotifyStreamDelta:
		var p struct {
			Text string `json:"text"`
		}
		json.Unmarshal(f.Params, &p)
		fmt.Print(p.Text)
	case ipc.NotifyStreamReasoning:
		// silent in the debug client; visible via snapshot/tool events
	case ipc.NotifyToolEvent:
		var p struct {
			Phase         string `json:"phase"`
			Name          string `json:"name"`
			ArgsPreview   string `json:"argsPreview"`
			ResultPreview string `json:"resultPreview"`
			DurationMS    int64  `json:"durationMs"`
		}
		json.Unmarshal(f.Params, &p)
		if p.Phase == "start" {
			fmt.Printf("\n▸ %s %s\n", p.Name, p.ArgsPreview)
		} else {
			preview := p.ResultPreview
			if len(preview) > 120 {
				preview = preview[:120] + "…"
			}
			fmt.Printf("  ✓ %s (%dms) %s\n", p.Name, p.DurationMS, preview)
		}
	case ipc.NotifyCompacted:
		var p struct {
			Evicted int `json:"evicted"`
			Kept    int `json:"kept"`
		}
		json.Unmarshal(f.Params, &p)
		fmt.Printf("\n▸ compacted: %d evicted, %d kept\n", p.Evicted, p.Kept)
	case ipc.NotifyUsage:
		var p struct {
			ContextTokens int     `json:"contextTokens"`
			WindowTokens  int     `json:"windowTokens"`
			OutTokens     int     `json:"outTokens"`
			TokPerSec     float64 `json:"tokPerSec"`
		}
		json.Unmarshal(f.Params, &p)
		win := ""
		if p.WindowTokens > 0 {
			win = fmt.Sprintf("/%d", p.WindowTokens)
		}
		fmt.Printf("\n▸ [usage] %.1f tok/s · ctx %d%s · %d out\n", p.TokPerSec, p.ContextTokens, win, p.OutTokens)
	case ipc.NotifyTurnComplete:
		var o ipc.TurnOutcome
		json.Unmarshal(f.Params, &o)
		fmt.Printf("\n▸ turn %s (%d/%d tokens, %dms)\n", o.Reason, o.TokensIn, o.TokensOut, o.DurationMS)
	case ipc.NotifyApprovalRequest:
		var p struct {
			Tool    string `json:"tool"`
			Summary string `json:"summary"`
			Status  string `json:"status"`
		}
		json.Unmarshal(f.Params, &p)
		if p.Status == "pending" {
			fmt.Println("\n▸ approval still pending (respond with approve=<allow_once|allow_session|deny>)")
		} else {
			fmt.Printf("\n▸ approval requested: %s %s\n  (respond from another client: ipc-client -tcp <addr> -script \"approve=allow_once\")\n", p.Tool, p.Summary)
		}
	}
}

func waitTurnComplete(client *ipc.Client, timeout time.Duration) {
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-client.Notifs:
			if !ok {
				return
			}
			printNotification(f)
			if f.Method == ipc.NotifyTurnComplete {
				return
			}
		case <-deadline:
			fmt.Println("error: timed out waiting for turn.complete")
			return
		}
	}
}

// drain prints notifications for d (used to watch a live stream, e.g. after
// reconnecting to a turn another client started).
func drain(client *ipc.Client, d time.Duration) {
	deadline := time.After(d)
	for {
		select {
		case f, ok := <-client.Notifs:
			if !ok {
				return
			}
			printNotification(f)
		case <-deadline:
			return
		}
	}
}
