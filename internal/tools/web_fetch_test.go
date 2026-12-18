package tools

import (
	stdctx "context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ---- web_fetch ----

func TestWebFetchText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<html><body>omni fetch probe OK</body></html>"))
	}))
	defer srv.Close()

	out, err := (WebFetch{client: srv.Client()}).Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv.URL+`/page"}`))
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
	if _, err := (WebFetch{client: srv.Client()}).Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv.URL+`"}`)); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("binary guard failed: %v", err)
	}
	// unreachable host → guidance (injected permissive client so this tests
	// transport errors separately from the production SSRF refusal below)
	permissive := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	_, err := (WebFetch{client: permissive}).Exec(stdctx.Background(), json.RawMessage(`{"url":"http://127.0.0.1:1/nope"}`))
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
	out, err := (WebFetch{client: srv.Client()}).Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv.URL+`"}`))
	if err != nil || !strings.Contains(out, "truncated") {
		t.Fatalf("cap marker missing: %v %q", err, out[:100])
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer srv2.Close()
	out, err = (WebFetch{client: srv2.Client()}).Exec(stdctx.Background(), json.RawMessage(`{"url":"`+srv2.URL+`"}`))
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
		`dir $(Remove-Item -Recurse -Force .\important)`,    // PowerShell subexpression
		`cat (Remove-Item -Recurse -Force .\important)`,     // PowerShell expression argument
		`dir % { Remove-Item -Recurse -Force .\important }`, // ForEach-Object script block
		`cat <(Remove-Item -Recurse -Force ./important)`,    // POSIX process substitution
		"git branch -D main",                                // deletes a branch
		"git branch new-feature",                            // creates a branch
		"git tag release-v9",                                // creates a tag
		"git remote remove origin",                          // mutates repository config
		"git remote set-url origin x",                       // mutates repository config
		"git diff --output=outside.txt",
		"git diff --ext-diff", // launches external diff helper
		"rg --pre evil.exe pattern .",
		"rg --pre=evil.exe pattern .",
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

func TestBuiltinReadOnlyGitListsStayAllowed(t *testing.T) {
	for _, c := range []string{"git branch", "git branch -a", "git branch --show-current", "git branch --list feature/*", "git remote -v", "git remote get-url origin", "git tag", "git tag --list 'v1.*'", "git status --short", "git diff --stat", "git log --oneline"} {
		if !MatchBuiltinReadOnly(c) {
			t.Errorf("safe read-only git form must stay pre-approved: %q", c)
		}
	}
}

func TestUserAllowListNeverAutoApprovesShellChaining(t *testing.T) {
	a, err := NewAllowList([]string{`go (test|build|vet)`})
	if err != nil {
		t.Fatal(err)
	}
	if !a.Match("go test ./...") {
		t.Fatal("plain allow-listed command should match")
	}
	for _, c := range []string{"go test ./...; Remove-Item -Recurse -Force .", "go test $(Remove-Item x)", "go test | Set-Content x"} {
		if a.Match(c) {
			t.Errorf("allow-list must not pre-approve chained/expanded command: %q", c)
		}
	}
}
