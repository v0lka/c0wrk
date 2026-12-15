// Package csp holds the production Content-Security-Policy applied to the
// webview's asset server — the webview-level backstop for theme sanitization
// (specs/domains/theming.md): even a future sanitization bypass cannot turn
// an injected stylesheet into a network request. The Wails assetserver
// middleware (desktop CSPMiddleware) stamps the policy onto every response;
// this package keeps the policy itself Wails-free so it stays testable and
// single-sourced. See specs/domains/web-access.md.
//
// Since ADR-154 the package also owns the artifact policy — the no-egress
// policy of the /c0wrk-artifact/ route's responses — and the path-aware
// selection between the two (PolicyForPath). The global policy's frame-src
// flipped 'none' → 'self' for exactly one iframe: the presenter's sandboxed
// artifact frame; the only other departures from the pre-ADR-154 baseline
// are the two narrow document-viewer widenings documented on productionCSP
// below (script-src 'wasm-unsafe-eval', worker-src 'self' blob:).
package csp

// productionCSP is the policy applied to every response in production
// builds. img-src is deliberately the one broad directive: the markdown and
// paper renderers pass remote image URLs through verbatim, and img-src grants
// no script or connect rights, so the exfiltration channel this CSP closes
// (connect-src 'self') stays closed. frame-src is 'self' (ADR-154): the one
// iframe it admits is the answer-presentation artifact frame, which is
// sandboxed and served under ArtifactPolicy.
//
// The Office/OpenDocument document viewer (OfficeFileViewer) widened two
// directives, both narrowly: script-src carries 'wasm-unsafe-eval' so the
// @silurus/ooxml Rust/WASM parser may compile its module without admitting
// JS eval(), and worker-src admits 'self' blob: because the library parses in
// a module Web Worker spawned from a Blob URL (its self-contained worker
// bundle). Neither grants network egress (connect-src stays 'self') or remote
// script execution (script-src stays same-origin + wasm-unsafe-eval only).
const productionCSP = "default-src 'none'; " +
	"script-src 'self' 'wasm-unsafe-eval'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: https: http:; " +
	"font-src 'self' data:; " +
	"connect-src 'self'; " +
	"worker-src 'self' blob:; " +
	"frame-src 'self'; " +
	"object-src 'none'; " +
	"base-uri 'none'; " +
	"form-action 'none'; " +
	"frame-ancestors 'none'"

// artifactCSP is the no-egress policy of the artifact route's responses
// (ADR-154, containment layer 2): the document is OUR wrapper plus a
// lint-verified fragment, and inline scripts are the fragment's whole point
// (interactive tables, tabs), so script-src/style-src admit 'unsafe-inline'
// and nothing else — while connect-src 'none' keeps every fetch-shaped
// channel (fetch, XHR, WebSocket, beacons) closed. img-src/font-src admit
// data: only. worker-src and frame-ancestors are absent on purpose:
// default-src 'none' already closes workers, and a <meta> CSP cannot carry
// frame-ancestors (the duplicate is inlined as a meta in the wrapper).
// SCOPE (code-review fix round 2026-12-13): no shipped CSP directive
// governs NAVIGATION and Wails installs no navigation delegate — a frame
// navigating ITSELF to a constructed external URL is the one outbound
// channel this policy cannot close; the static lint's navigation-sink
// rejection (core/answer_present.go) is the compensating control, and the
// bounded residual is documented in specs/domains/answer-presentation.md.
const artifactCSP = "default-src 'none'; " +
	"script-src 'unsafe-inline'; " +
	"style-src 'unsafe-inline'; " +
	"img-src data:; " +
	"font-src data:; " +
	"connect-src 'none'; " +
	"frame-src 'none'; " +
	"object-src 'none'; " +
	"base-uri 'none'; " +
	"form-action 'none'"

// ArtifactRoutePrefix is the asset-server path prefix that selects the
// artifact policy: every response served under /c0wrk-artifact/ (the
// deterministic artifact route, desktop/artifact_route.go) carries
// ArtifactPolicy instead of Policy. Exported because both the path-aware
// middleware (desktop/csp.go) and the route (desktop/artifact_route.go)
// key on it — single-sourced here with the selection itself.
const ArtifactRoutePrefix = "/c0wrk-artifact/"

// Policy returns the production Content-Security-Policy value for the
// asset-server middleware's Content-Security-Policy header.
func Policy() string {
	return productionCSP
}

// ArtifactPolicy returns the artifact route's no-egress policy for the
// /c0wrk-artifact/ responses (and the <meta http-equiv> duplicate the
// wrapper document carries, for webviews where scheme-response headers do
// not reach the CSP machinery).
func ArtifactPolicy() string {
	return artifactCSP
}

// PolicyForPath returns the policy a response at the given request path
// must carry: the artifact policy under ArtifactRoutePrefix, the global
// production policy everywhere else. Pure path-prefix matching — no
// normalization: the asset server already hands the middleware the decoded
// request path.
func PolicyForPath(path string) string {
	if len(path) >= len(ArtifactRoutePrefix) && path[:len(ArtifactRoutePrefix)] == ArtifactRoutePrefix {
		return artifactCSP
	}
	return productionCSP
}
