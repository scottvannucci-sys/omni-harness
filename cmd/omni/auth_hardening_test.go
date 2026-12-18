package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewTokenFileValidatedAndRotated(t *testing.T) {
	orig := httpTokenPathFn
	path := filepath.Join(t.TempDir(), "http-token")
	httpTokenPathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { httpTokenPathFn = orig })

	tok, err := loadOrCreateToken()
	if err != nil || !validOmniToken(tok) {
		t.Fatalf("generated token invalid: %q %v", tok, err)
	}
	again, _ := loadOrCreateToken()
	if again != tok {
		t.Fatal("persisted valid token was not reused")
	}
	// A weak planted/corrupt token file (old workspace-adoption attack) is rotated.
	if err := os.WriteFile(path, []byte("attacker-known"), 0o600); err != nil {
		t.Fatal(err)
	}
	rotated, err := loadOrCreateToken()
	if err != nil || rotated == "attacker-known" || !validOmniToken(rotated) {
		t.Fatalf("weak token was trusted instead of rotated: %q %v", rotated, err)
	}
}

func TestReviewAuthBootstrapCookieCSRFAndHeaders(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, tc := range []struct {
		name    string
		tls     bool
		handler http.Handler
	}{{"http", false, authMiddleware("tok", false, next)}, {"tls", true, authMiddleware("tok", true, next)}} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := "http"
			if tc.tls {
				scheme = "https"
			}
			sameOrigin := scheme + "://127.0.0.1:8460"
			// Query token only bootstraps GET /, sets a cookie, then strips it from the URL.
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8460/?token=tok", nil))
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
				t.Fatalf("bootstrap must redirect to clean URL: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
			}
			cookie := rec.Result().Cookies()[0]
			if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Secure != tc.tls {
				t.Fatalf("cookie flags wrong: %+v", cookie)
			}
			// Query token is not accepted on API endpoints.
			rec = httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8460/rpc?token=tok", nil))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("query token on /rpc must be rejected, got %d", rec.Code)
			}
			cookieReq := func(method, origin, csrf string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, "http://127.0.0.1:8460/rpc", strings.NewReader(`{}`))
				r.AddCookie(cookie)
				if origin != "" {
					r.Header.Set("Origin", origin)
				}
				if csrf != "" {
					r.Header.Set("X-Omni-CSRF", csrf)
				}
				rr := httptest.NewRecorder()
				tc.handler.ServeHTTP(rr, r)
				return rr
			}
			if rr := cookieReq(http.MethodGet, "", ""); rr.Code != http.StatusNoContent {
				t.Fatalf("cookie GET rejected: %d", rr.Code)
			}
			if rr := cookieReq(http.MethodPost, sameOrigin, ""); rr.Code != http.StatusForbidden {
				t.Fatalf("cookie POST without CSRF header must be 403, got %d", rr.Code)
			}
			if rr := cookieReq(http.MethodPost, "https://evil.example", "1"); rr.Code != http.StatusForbidden {
				t.Fatalf("cross-origin cookie POST must be 403, got %d", rr.Code)
			}
			if rr := cookieReq(http.MethodPost, sameOrigin, "1"); rr.Code != http.StatusNoContent {
				t.Fatalf("same-origin CSRF-header POST rejected: %d", rr.Code)
			}
			// Header auth is for CLI clients and does not require the browser CSRF header.
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8460/rpc", strings.NewReader(`{}`))
			r.Header.Set("X-Omni-Token", "tok")
			rr := httptest.NewRecorder()
			tc.handler.ServeHTTP(rr, r)
			if rr.Code != http.StatusNoContent {
				t.Fatalf("header-authenticated CLI POST rejected: %d", rr.Code)
			}
		})
	}
}

func TestReviewLoopbackListenAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8460": true, "[::1]:8460": true, "localhost:8460": true,
		":8460": false, "0.0.0.0:8460": false, "192.168.1.5:8460": false,
	} {
		got, err := isLoopbackListenAddr(addr)
		if err != nil || got != want {
			t.Errorf("isLoopbackListenAddr(%q)=%v,%v want %v", addr, got, err, want)
		}
	}
	if _, err := isLoopbackListenAddr("missing-port"); err == nil {
		t.Error("missing port should error")
	}
}
