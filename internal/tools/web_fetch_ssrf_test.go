package tools

import (
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWebFetchIPPolicy(t *testing.T) {
	public := []string{
		"8.8.8.8", "1.1.1.1", "93.184.216.34", "172.15.0.1", "172.32.0.1", "192.169.0.1",
		"2606:4700:4700::1111", "2001:4860:4860::8888", "::ffff:8.8.8.8",
	}
	for _, s := range public {
		if ip := net.ParseIP(s); ip == nil || !isPublicWebIP(ip) {
			t.Errorf("public destination incorrectly blocked: %s", s)
		}
	}
	blocked := []string{
		"127.0.0.1", "127.9.8.7", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.10",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "0.1.2.3", "192.0.2.1", "198.18.0.1",
		"198.51.100.3", "203.0.113.9", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::1", "::", "fc00::1", "fd12:3456::1", "fe80::1", "ff02::1", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "2002:0a00:0001::1", "2001:db8::1", "100::1",
	}
	for _, s := range blocked {
		if ip := net.ParseIP(s); ip == nil {
			t.Fatalf("bad test IP %q", s)
		} else if isPublicWebIP(ip) {
			t.Errorf("non-public destination incorrectly allowed: %s", s)
		}
	}
}

func TestWebFetchProductionClientRefusesLoopbackHost(t *testing.T) {
	var reached atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Store(true)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("internal secret"))
	}))
	defer srv.Close()

	for _, target := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		_, err := NewWebFetch().Exec(stdctx.Background(), json.RawMessage(`{"url":`+fmt.Sprintf("%q", target)+`}`))
		if err == nil {
			t.Fatalf("loopback fetch to %s unexpectedly succeeded", target)
		}
		if !strings.Contains(err.Error(), "not a public internet address") {
			t.Fatalf("loopback refusal should explain the destination policy, got: %v", err)
		}
	}
	if reached.Load() {
		t.Fatal("HTTP handler on loopback was reached despite SSRF guard")
	}
}

func TestWebFetchDialRefusesEveryNonPublicLiteral(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:80", "10.0.0.5:443", "[::1]:80", "169.254.169.254:80", "192.168.0.1:80"} {
		_, err := dialPublicWeb(stdctx.Background(), "tcp", addr)
		var blocked *webFetchBlockedError
		if !errors.As(err, &blocked) {
			t.Errorf("dial %s: got %v, want webFetchBlockedError", addr, err)
		}
	}
}

func TestWebFetchRedirectPolicy(t *testing.T) {
	mustReq := func(raw string) *http.Request {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	if err := validateWebFetchRedirect(mustReq("https://example.com/next"), []*http.Request{mustReq("https://example.com/")}); err != nil {
		t.Fatalf("normal https redirect rejected: %v", err)
	}
	cases := []struct {
		name string
		next string
		via  []*http.Request
	}{
		{"unsupported scheme", "ftp://example.com/x", []*http.Request{mustReq("https://example.com/")}},
		{"https downgrade", "http://example.com/x", []*http.Request{mustReq("https://example.com/")}},
		{"missing host", "https:///x", []*http.Request{mustReq("https://example.com/")}},
		{"too many hops", "https://example.com/next", func() []*http.Request {
			via := make([]*http.Request, 10)
			for i := range via {
				via[i] = mustReq("https://example.com/")
			}
			return via
		}()},
	}
	for _, tc := range cases {
		err := validateWebFetchRedirect(mustReq(tc.next), tc.via)
		var blocked *webFetchBlockedError
		if !errors.As(err, &blocked) {
			t.Errorf("%s: got %v, want webFetchBlockedError", tc.name, err)
		}
	}
}

func TestWebFetchClientHasNoProxyBypass(t *testing.T) {
	c := newWebFetchClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatal("hardened client must not use environment proxies, which would bypass destination validation")
	}
	if c.CheckRedirect == nil || c.Timeout <= 0 {
		t.Fatal("hardened client must enforce redirect policy and overall timeout")
	}
}
