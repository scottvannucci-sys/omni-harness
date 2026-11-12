package tools

// WebFetch (v1.1): read-only web retrieval so "look something up on the
// web" never needs an approved command. GET only, text/JSON only, capped —
// reading is safe; posting is not this tool's job.

import (
	stdctx "context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"omni-harness/internal/provider"
)

const webFetchMaxBytes = 512 << 10

// WebFetch fetches a URL and returns its text content.
type WebFetch struct{}

func NewWebFetch() WebFetch { return WebFetch{} }

func (WebFetch) PermLevel() Permission { return PermReadOnly }

type webFetchArgs struct {
	URL string `json:"url"`
}

func (WebFetch) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "web_fetch",
		Description: "Fetch a web page or API endpoint (HTTP GET) and return its text content, truncated if huge. " +
			"Read-only: text/JSON responses only, no forms, no logins, no downloads of binaries. " +
			"Use this for web lookups instead of run_command with curl — it needs no approval.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "url": {"type": "string", "description": "Absolute http(s) URL to fetch"}
  },
  "required": ["url"]
}`),
	}
}

func (WebFetch) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
	var a webFetchArgs
	if err := unmarshalArgs(raw, &a); err != nil {
		return "", err
	}
	if a.URL == "" {
		return "", fmt.Errorf(`web_fetch requires "url" — an absolute http(s) URL`)
	}
	if !strings.HasPrefix(a.URL, "http://") && !strings.HasPrefix(a.URL, "https://") {
		return "", fmt.Errorf("web_fetch: %q is not an http(s) URL — only http and https are supported", a.URL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", fmt.Errorf("web_fetch: bad URL: %v — check the address", err)
	}
	req.Header.Set("User-Agent", "omni-harness/1.1 (web_fetch)")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("web_fetch: could not reach %s: %v — check the address, or that the network is reachable", a.URL, err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		lt := strings.ToLower(ct)
		if !strings.Contains(lt, "text/") && !strings.Contains(lt, "json") && !strings.Contains(lt, "xml") && !strings.Contains(lt, "html") {
			return "", fmt.Errorf("web_fetch: %s serves %q — binary and media content are not supported; fetch a text/HTML page instead", a.URL, ct)
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxBytes+1))
	if err != nil {
		return "", fmt.Errorf("web_fetch: reading the response failed: %v", err)
	}
	truncated := len(body) > webFetchMaxBytes
	if truncated {
		body = body[:webFetchMaxBytes]
	}
	text := string(body)
	if truncated {
		text += fmt.Sprintf("\n[truncated at %d bytes — fetch a more specific URL for the rest]", webFetchMaxBytes)
	}
	status := resp.StatusCode
	prefix := ""
	if status >= 400 {
		prefix = fmt.Sprintf("[HTTP %d — the page returned an error status; content below if any]\n", status)
	}
	return fmt.Sprintf("%s[HTTP %d] %s", prefix, status, text), nil
}
