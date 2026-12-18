package ipc

import (
	stdctx "context"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestReviewRawTCPRequiresTokenAtInitialize(t *testing.T) {
	run := func(t *testing.T, sendToken string) (*Client, net.Conn) {
		t.Helper()
		serverConn, clientConn := net.Pipe()
		h := &fakeHandler{}
		go NewServer(serverConn, h).RequireToken("secret-token").Serve(stdctx.Background(), serverConn)
		c := NewClient(clientConn, NewReader(clientConn))
		t.Cleanup(func() { clientConn.Close(); serverConn.Close() })
		return c, clientConn
	}
	// Unauthenticated initialize is refused and the connection closes.
	c, _ := run(t, "")
	if _, rpcErr := c.Call(MethodInitialize, InitializeParams{Protocol: ProtocolVersion, Client: "t"}); rpcErr == nil {
		t.Fatal("initialize without token must be rejected on raw TCP")
	}
	// Correct token completes the handshake and unlocks normal RPCs.
	c2, _ := run(t, "secret-token")
	if _, rpcErr := c2.Call(MethodInitialize, InitializeParams{Protocol: ProtocolVersion, Client: "t", Token: "secret-token"}); rpcErr != nil {
		t.Fatalf("valid token rejected: %v", rpcErr)
	}
}

type stalledSSEWriter struct {
	started chan struct{}
	unblock chan struct{}
	once    sync.Once
}

func (w *stalledSSEWriter) Header() http.Header         { return http.Header{} }
func (w *stalledSSEWriter) WriteHeader(statusCode int)  {}
func (w *stalledSSEWriter) Flush()                      {}
func (w *stalledSSEWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.unblock
	return len(p), nil
}

func TestReviewSSEEmitterNeverBlocksProducersOnStalledSubscriber(t *testing.T) {
	w := &stalledSSEWriter{started: make(chan struct{}), unblock: make(chan struct{})}
	conn := &sseConn{w: w, flusher: w}
	em := newSSEEmitter(conn)
	em.Emit("stream.delta", map[string]string{"text": "first"})
	select {
	case <-w.started:
	case <-time.After(time.Second):
		t.Fatal("writer never attempted first frame")
	}
	// Writer is now blocked inside Write. Flooding must return immediately
	// (overflow disconnects) rather than blocking the caller/turn.
	start := time.Now()
	for i := 0; i < sseQueueSize*2; i++ {
		em.Emit("stream.delta", map[string]string{"text": "burst"})
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Emit blocked on stalled subscriber for %s", elapsed)
	}
	select {
	case <-em.done:
	default:
		t.Fatal("overflow should close the stalled emitter")
	}
	close(w.unblock)
	em.shutdown()
}

var _ io.Writer = (*stalledSSEWriter)(nil)
