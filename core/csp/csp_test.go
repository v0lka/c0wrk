package csp

import (
	"strings"
	"testing"
)

// TestPolicy_Directives guards the production policy contract: the directives
// that close the theme-CSS exfiltration channel must stay present.
func TestPolicy_Directives(t *testing.T) {
	policy := Policy()
	if policy == "" {
		t.Fatal("expected a non-empty production CSP")
	}
	for _, want := range []string{
		"default-src 'none'",
		"img-src 'self' data: https: http:",
		"connect-src 'self'",
		"script-src 'self'",
	} {
		if !containsDirective(policy, want) {
			t.Errorf("CSP missing %q: %s", want, policy)
		}
	}
}

// TestPolicy_Exact pins the full production policy byte-for-byte. The only
// delta from the pre-ADR-154 policy is frame-src 'none' → 'self' (the
// presenter's sandboxed artifact frame is the app's single iframe); a
// byte-identical pin is what keeps every OTHER directive from drifting while
// the artifact surface evolves.
func TestPolicy_Exact(t *testing.T) {
	const want = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: https: http:; font-src 'self' data:; connect-src 'self'; " +
		"worker-src 'none'; frame-src 'self'; object-src 'none'; base-uri 'none'; " +
		"form-action 'none'; frame-ancestors 'none'"
	if got := Policy(); got != want {
		t.Errorf("Policy() =\n%s\nwant\n%s", got, want)
	}
}

// TestPolicy_FrameSrcFlipIsTheOnlyDelta proves the ADR-154 invariant against
// the archived pre-flip policy: the global policy changed ONLY its frame-src
// directive ('none' → 'self'); every other directive is byte-identical.
func TestPolicy_FrameSrcFlipIsTheOnlyDelta(t *testing.T) {
	// productionCSPBeforeArtifact is the pre-ADR-154 global policy, recorded
	// verbatim here as the diff baseline.
	const productionCSPBeforeArtifact = "default-src 'none'; script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; img-src 'self' data: https: http:; " +
		"font-src 'self' data:; connect-src 'self'; worker-src 'none'; frame-src 'none'; " +
		"object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

	before := splitDirectives(productionCSPBeforeArtifact)
	after := splitDirectives(Policy())
	if len(before) != len(after) {
		t.Fatalf("directive count changed: before %d, after %d (%s)", len(before), len(after), Policy())
	}
	deltas := 0
	for i := range before {
		if before[i] != after[i] {
			deltas++
			if before[i] != "frame-src 'none'" || after[i] != "frame-src 'self'" {
				t.Errorf("directive %d changed beyond the frame-src flip: %q → %q", i, before[i], after[i])
			}
		}
	}
	if deltas != 1 {
		t.Errorf("expected exactly one changed directive (frame-src), got %d", deltas)
	}
}

// TestArtifactPolicy_Exact pins the artifact route's no-egress policy
// byte-for-byte (ADR-154 containment layer 2). Any change here is a
// security-reviewed change, never an incidental one.
func TestArtifactPolicy_Exact(t *testing.T) {
	const want = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; " +
		"img-src data:; font-src data:; connect-src 'none'; frame-src 'none'; " +
		"object-src 'none'; base-uri 'none'; form-action 'none'"
	if got := ArtifactPolicy(); got != want {
		t.Errorf("ArtifactPolicy() =\n%s\nwant\n%s", got, want)
	}
}

// TestArtifactPolicy_NoEgress guards the headline property: no outbound
// channel directive admits anything — connect-src is 'none' (fetch/XHR/
// WebSocket/beacons), and every other fetch-shaped source list is data: or
// 'unsafe-inline' only.
func TestArtifactPolicy_NoEgress(t *testing.T) {
	policy := ArtifactPolicy()
	if !containsDirective(policy, "connect-src 'none'") {
		t.Errorf("artifact CSP missing connect-src 'none': %s", policy)
	}
	for _, forbidden := range []string{
		"connect-src 'self'",
		"connect-src https:",
		"script-src 'self'",
		"img-src https:",
		"style-src 'self'",
	} {
		if containsDirective(policy, forbidden) {
			t.Errorf("artifact CSP must not carry %q: %s", forbidden, policy)
		}
	}
}

// TestPolicyForPath pins the path-aware selection: the artifact policy under
// the route prefix (including nested and exactly-prefix paths), the global
// policy everywhere else.
func TestPolicyForPath(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{ArtifactRoutePrefix + "task-1", artifactCSP},
		{ArtifactRoutePrefix, artifactCSP},
		{"/", productionCSP},
		{"/c0wrk-artifact", productionCSP},       // no trailing slash: not the prefix
		{"/c0wrk-artifactx/task", productionCSP}, // sibling path, not under the prefix
		{"/index.html", productionCSP},
		{"/assets/index-abc123.js", productionCSP},
	}
	for _, tc := range cases {
		if got := PolicyForPath(tc.path); got != tc.want {
			t.Errorf("PolicyForPath(%q) picked the wrong policy", tc.path)
		}
	}
}

// containsDirective checks that a full directive (including its source list)
// appears in the policy.
func containsDirective(policy, directive string) bool {
	for _, part := range splitDirectives(policy) {
		if part == directive {
			return true
		}
	}
	return false
}

// splitDirectives splits a policy into its trimmed directives.
func splitDirectives(policy string) []string {
	parts := strings.Split(policy, ";")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
