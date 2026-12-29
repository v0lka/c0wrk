package desktop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/csp"
)

// TestCSPMiddleware_StampsHeader guards the production contract: every
// response carries the strict Content-Security-Policy that blocks any fetch
// an injected stylesheet might attempt. The test compiles the !dev variant
// (the package's default build) — csp_dev.go is excluded here.
func TestCSPMiddleware_StampsHeader(t *testing.T) {
	handler := CSPMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", http.NoBody)
	handler.ServeHTTP(rec, req)

	policy := rec.Header().Get("Content-Security-Policy")
	if policy == "" {
		t.Fatal("expected Content-Security-Policy header on the response")
	}
	// The directives that close the theme-CSS exfiltration channel.
	for _, want := range []string{
		"default-src 'none'",
		"img-src 'self' data: https: http:",
		"connect-src 'self'",
		"script-src 'self' 'wasm-unsafe-eval'",
	} {
		if !containsDirective(policy, want) {
			t.Errorf("CSP missing %q: %s", want, policy)
		}
	}
}

// TestCSPMiddleware_PathAware pins the ADR-154 path-aware stamping: responses
// under the artifact route prefix carry the artifact policy (including on
// 404s — the prefix, not the status, selects the policy), every other path
// the global production policy.
func TestCSPMiddleware_PathAware(t *testing.T) {
	handler := CSPMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/c0wrk-artifact/no-such-task" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		path     string
		artifact bool
	}{
		{"/", false},
		{"/index.html", false},
		{"/assets/index-abc123.js", false},
		{csp.ArtifactRoutePrefix + "task-1", true},
		{csp.ArtifactRoutePrefix + "no-such-task", true},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, http.NoBody)
		handler.ServeHTTP(rec, req)
		got := rec.Header().Get("Content-Security-Policy")
		want := csp.Policy()
		if tc.artifact {
			want = csp.ArtifactPolicy()
		}
		if got != want {
			t.Errorf("path %q: CSP = %q, want the %s policy", tc.path, got, map[bool]string{true: "artifact", false: "global"}[tc.artifact])
		}
	}
}

// containsDirective checks that a full directive (including its source list)
// appears in the policy.
func containsDirective(policy, directive string) bool {
	for _, part := range strings.Split(policy, ";") {
		if strings.TrimSpace(part) == directive {
			return true
		}
	}
	return false
}
