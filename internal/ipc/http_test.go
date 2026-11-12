package ipc

import (
	"bufio"
	stdctx "context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// httptestSSEServer: a real HTTP server around HTTPTransport with a fake
// handler that streams notifications during turn.submit.
func httptestSSEServer(t *testing.T) *httptest.Server {
	t.Helper()
	h := &fakeHandler{turnStarted: make(chan struct{}), releaseTurn: make(chan struct{})}
	h.interruptHook = func() { close(h.releaseTurn) }
	tr := NewHTTPTransport(h)
	mux := http.NewServeMux()
	tr.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPRPCRequestResponse(t *testing.T) {
	srv := httptestSSEServer(t)

	// initialize over HTTP
	res := postRPC(t, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol":1,"client":"gui-test"}}`)
	if res.Error != nil {
		t.Fatalf("initialize failed: %v", res.Error)
	}
	if !strings.Contains(string(res.Result), `"server":"fake"`) {
		t.Fatalf("unexpected result: %s", res.Result)
	}

	// unknown method → JSON-RPC error object
	res = postRPC(t, srv.URL, `{"jsonrpc":"2.0","id":2,"method":"nope","params":{}}`)
	if res.Error == nil || res.Error.Code != CodeMethodNotFound {
		t.Fatalf("want method-not-found, got %+v", res.Error)
	}
}

func TestHTTPTurnSubmitAcceptedWithoutInlineNotifications(t *testing.T) {
	srv := httptestSSEServer(t)
	// contract: submit answers {accepted:true} immediately; turn
	// notifications stream via SSE, never inline (deterministic — the turn
	// goroutine emits through the handler's emitters, not this response)
	res := postRPC(t, srv.URL, `{"jsonrpc":"2.0","id":7,"method":"turn.submit","params":{"sessionId":"s1","text":"go","idempotencyKey":"k1"}}`)
	if !strings.Contains(res.All, `"accepted":true`) {
		t.Fatalf("submit not accepted: %s", res.All)
	}
	if strings.Contains(res.All, `"method":"turn.complete"`) {
		t.Fatalf("turn notifications must not leak into the POST response: %s", res.All)
	}
}

// postRPCAsync fires a request from a background goroutine; failures are
// reported via t.Errorf (t.Fatal is not safe off the test goroutine).
func postRPCAsync(t *testing.T, url, body string) {
	t.Helper()
	go func() {
		resp, err := http.Post(url+"/rpc", "application/json", strings.NewReader(body))
		if err != nil {
			t.Errorf("async POST failed: %v", err)
			return
		}
		resp.Body.Close()
	}()
}

func TestHTTPTurnStreamsViaSSE(t *testing.T) {
	srv := httptestSSEServer(t)

	// subscribe before submitting; the request context doubles as the test
	// deadline so a silent stream fails fast instead of blocking forever
	ctx, cancel := stdctx.WithTimeout(stdctx.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
	es, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Body.Close()
	reader := bufio.NewReader(es.Body)

	// drive the turn from a second "client"
	postRPCAsync(t, srv.URL, `{"jsonrpc":"2.0","id":3,"method":"turn.submit","params":{"sessionId":"s1","text":"go","idempotencyKey":"sse"}}`)

	// read SSE frames until turn.complete; assert the notification set.
	// The fake turn blocks until interrupted, so once the stream is live we
	// interrupt from a second client — the same move the GUI makes.
	want := map[string]bool{"tool.event": false, "stream.delta": false, "turn.complete": false}
	interrupted := false
	for {
		if anyTrue(want) {
			return
		}
		if want["tool.event"] && !interrupted {
			interrupted = true
			postRPCAsync(t, srv.URL, `{"jsonrpc":"2.0","id":4,"method":"turn.interrupt","params":{}}`)
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("SSE stream incomplete (context timeout or disconnect): %v — got %v", err, want)
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var f frameMsg
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &f) != nil {
			continue
		}
		if _, tracked := want[f.Method]; tracked {
			want[f.Method] = true
		}
	}
}

func anyTrue(m map[string]bool) bool {
	for _, v := range m {
		if !v {
			return false
		}
	}
	return true
}

type httpReply struct {
	Result json.RawMessage
	Error  *RPCError
	All    string // raw body
}

func postRPC(t *testing.T, url, body string) httpReply {
	t.Helper()
	resp, err := http.Post(url+"/rpc", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	reply := httpReply{All: string(raw)}
	var any map[string]json.RawMessage
	if json.Unmarshal([]byte(firstJSON(reply.All)), &any) == nil {
		reply.Result = any["result"]
		if any["error"] != nil {
			var e RPCError
			json.Unmarshal(any["error"], &e)
			reply.Error = &e
		}
	}
	return reply
}

// firstJSON returns the first complete JSON object in s (the response frame
// precedes any captured notifications).
func firstJSON(s string) string {
	depth := 0
	for i, ch := range s {
		switch ch {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[:i+1]
			}
		}
	}
	return s
}
