package tools

import (
	stdctx "context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ---- web_fetch ----

func TestWebFetchText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<html><body>omni fetch probe OK</body></html>"))
	}))
	defer srv.Close()

	out, err := NewWebFetch().Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv.URL+`/page"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[HTTP 200]") || !strings.Contains(out, "omni fetch probe OK") {
		t.Fatalf("fetch output wrong: %q", out)
	}
}

func TestWebFetchRefusals(t *testing.T) {
	// non-http(s) scheme
	if _, err := NewWebFetch().Exec(stdctx.Background(), json.RawMessage(`{"url":"ftp://x"}`)); err == nil || !strings.Contains(err.Error(), "http(s)") {
		t.Fatalf("scheme guard failed: %v", err)
	}
	// binary content-type
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte{0, 1, 2, 3})
	}))
	defer srv.Close()
	if _, err := NewWebFetch().Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv.URL+`"}`)); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("binary guard failed: %v", err)
	}
	// unreachable host → guidance
	_, err := NewWebFetch().Exec(stdctx.Background(), json.RawMessage(`{"url":"http://127.0.0.1:1/nope"}`))
	if err == nil || !strings.Contains(err.Error(), "could not reach") {
		t.Fatalf("network error must be guidance, got: %v", err)
	}
}

func TestWebFetchCapAndErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(strings.Repeat("x", webFetchMaxBytes+100)))
	}))
	defer srv.Close()
	out, err := NewWebFetch().Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv.URL+`"}`))
	if err != nil || !strings.Contains(out, "truncated") {
		t.Fatalf("cap marker missing: %v %q", err, out[:100])
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer srv2.Close()
	out, err = NewWebFetch().Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv2.URL+`"}`))
	if err != nil || !strings.Contains(out, "[HTTP 404") {
		t.Fatalf("error status must be surfaced in-band: %v %q", err, out)
	}
}

// ---- built-in read-only allow-list ----

func TestBuiltinReadOnlyMatching(t *testing.T) {
	allowed := []string{
		"dir", "dir /b", "ls -la", "Get-ChildItem .",
		"type notes.txt", "cat README.md", "Get-Content x.txt",
		"Select-String -Path a.txt -Pattern x", "grep -n foo a.go", "rg pattern",
		"git status", "git diff HEAD~1", "git log --oneline",
		"go version", "python --version",
		"whoami", "hostname",
	}
	for _, c := range allowed {
		if !MatchBuiltinReadOnly(c) {
			t.Errorf("should be pre-approved: %q", c)
		}
	}
	denied := []string{
		"dir > evil.txt",                // redirect smuggles a write
		"cat a.txt | Set-Content b.txt", // pipe chains into a mutation
		"type a.txt; del a.txt",         // chaining
		"dir && del b.txt",
		"curl http://example.com", // network is web_fetch's job, not auto-approved
		"Invoke-WebRequest http://x",
		"git push origin main", // git writes are not read-only
		"del a.txt",
		"rm -rf .",
		"go run ./cmd/x", // executing code is not read-only
		"python script.py",
	}
	for _, c := range denied {
		if MatchBuiltinReadOnly(c) {
			t.Errorf("must NOT be pre-approved: %q", c)
		}
	}
}
