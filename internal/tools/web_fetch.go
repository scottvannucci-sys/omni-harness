package tools

// WebFetch (v1.1): read-only public-web retrieval so "look something up on
// the web" never needs an approved command. GET only, text/JSON only, capped.
//
// SSRF hardening (v1.1.x): the tool is auto-approved, so its destination is
// constrained to public internet addresses. Hostnames are resolved before
// dialing, every resolved address must be public, and the connection is made
// to the validated literal IP (pinning defeats DNS rebinding). The same
// dial-time check runs on every redirect hop. Loopback, RFC1918/ULA, CGNAT,
// link-local (including cloud metadata), multicast, documentation/reserved,
// 6to4/Teredo and NAT64 ranges are refused.

import (
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"omni-harness/internal/provider"
)

const webFetchMaxBytes = 512 << 10

// WebFetch fetches a URL and returns its text content. client is nil for the
// production zero value (which uses the hardened client); tests in this
// package may inject a client to serve local fixtures.
type WebFetch struct{ client *http.Client }

func NewWebFetch() WebFetch { return WebFetch{client: newWebFetchClient()} }

func (WebFetch) PermLevel() Permission { return PermReadOnly }

type webFetchArgs struct {
	URL string `json:"url"`
}

func (WebFetch) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "web_fetch",
		Description: "Fetch a public web page or API endpoint (HTTP GET) and return its text content, truncated if huge. " +
			"Read-only: text/JSON responses only, no forms, no logins, no downloads of binaries. " +
			"Public internet destinations only — loopback, private/LAN, link-local/metadata, and reserved addresses are refused. " +
			"Use this for web lookups instead of run_command with curl — it needs no approval.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "url": {"type": "string", "description": "Absolute public http(s) URL to fetch"}
  },
  "required": ["url"]
}`),
	}
}

// webFetchBlockedError marks a destination-policy refusal (as opposed to a
// transient network failure) so Exec can return clear guidance.
type webFetchBlockedError struct{ msg string }

func (e *webFetchBlockedError) Error() string { return e.msg }

func blockedDestination(format string, args ...any) error {
	return &webFetchBlockedError{msg: fmt.Sprintf(format, args...)}
}

// nonPublicPrefixes supplements net.IP's loopback/private/link-local checks
// with special-purpose ranges that are not public unicast destinations.
var nonPublicPrefixes = mustWebFetchPrefixes(
	"0.0.0.0/8",       // "this" network
	"100.64.0.0/10",   // carrier-grade NAT / shared address space
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // TEST-NET-1
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // TEST-NET-2
	"203.0.113.0/24",  // TEST-NET-3
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved + broadcast
	"::/96",           // IPv4-compatible IPv6 / unspecified / loopback
	"64:ff9b::/96",    // NAT64 well-known prefix
	"64:ff9b:1::/48",  // NAT64 local-use
	"100::/64",        // discard-only
	"2001::/32",       // Teredo
	"2001:10::/28",    // ORCHID
	"2001:db8::/32",   // documentation
	"2002::/16",       // 6to4
	"fc00::/7",        // unique local (ULA)
	"fe80::/10",       // link-local
	"ff00::/8",        // multicast
)

func mustWebFetchPrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, s := range cidrs {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// isPublicWebIP reports whether ip is a public unicast destination suitable
// for an auto-approved outbound fetch.
func isPublicWebIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// dialPublicWeb resolves host and connects only to validated public literal
// IPs. Looking up once and dialing the vetted IP closes the DNS-rebinding gap
// between a pre-check and the actual connection.
func dialPublicWeb(ctx stdctx.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, &webFetchBlockedError{msg: fmt.Sprintf("invalid destination %q: %v", addr, err)}
	}
	host = strings.TrimSuffix(host, ".")
	resolver := net.DefaultResolver
	ips, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		// Preserve a normal transport-style error; Exec will report it as unreachable.
		return nil, fmt.Errorf("could not resolve %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("could not resolve %q: no addresses returned", host)
	}
	public := make([]net.IPAddr, 0, len(ips))
	for _, ip := range ips {
		if !isPublicWebIP(ip.IP) {
			return nil, blockedDestination("destination %q resolves to %s, which is not a public internet address — web_fetch refuses loopback, private/LAN, link-local/metadata and reserved ranges; use an explicitly approved command or a dedicated local tool for internal resources", host, ip.String())
		}
		public = append(public, ip)
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ip := range public {
		// Dial the literal, already-validated IP. No second DNS lookup occurs.
		conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no reachable public address for %q", host)
	}
	return nil, lastErr
}

// validateWebFetchRedirect enforces scheme policy and caps hops. Destination
// IP validation for every hop is performed by dialPublicWeb when the client
// connects. HTTPS→HTTP downgrades are refused.
func validateWebFetchRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return blockedDestination("too many redirects (limit 10)")
	}
	if req.URL == nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return blockedDestination("redirect to unsupported URL scheme — only http and https are allowed")
	}
	if req.URL.Hostname() == "" {
		return blockedDestination("redirect target has no hostname")
	}
	if len(via) > 0 {
		prev := via[len(via)-1].URL
		if prev != nil && prev.Scheme == "https" && req.URL.Scheme == "http" {
			return blockedDestination("refusing HTTPS-to-HTTP redirect downgrade to %s", req.URL.Hostname())
		}
	}
	return nil
}

func newWebFetchClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// ProxyFromEnvironment would make DialContext validate the proxy rather
	// than the target, and some proxies would happily fetch internal URLs.
	transport.Proxy = nil
	transport.DialContext = dialPublicWeb
	transport.DialTLSContext = nil
	transport.ResponseHeaderTimeout = 15 * time.Second
	return &http.Client{
		Timeout:       30 * time.Second,
		Transport:     transport,
		CheckRedirect: validateWebFetchRedirect,
	}
}

func (t WebFetch) Exec(ctx stdctx.Context, raw json.RawMessage) (string, error) {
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
	parsed, err := url.Parse(a.URL)
	if err != nil || parsed.Hostname() == "" {
		return "", fmt.Errorf("web_fetch: bad URL: %v — include a hostname, e.g. https://example.com/page", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", fmt.Errorf("web_fetch: bad URL: %v — check the address", err)
	}
	req.Header.Set("User-Agent", "omni-harness/1.1 (web_fetch)")
	client := t.client
	if client == nil {
		client = newWebFetchClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		var blocked *webFetchBlockedError
		if errors.As(err, &blocked) {
			return "", fmt.Errorf("web_fetch: %v", blocked)
		}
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
