//go:build !dev

package desktop

import (
	"net/http"

	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"github.com/v0lka/c0wrk/core/csp"
)

// CSPMiddleware returns the assetserver middleware that stamps the production
// CSP (core/csp) onto every response; see specs/domains/web-access.md.
// Since ADR-154 the stamping is path-aware: responses under the artifact
// route prefix (csp.ArtifactRoutePrefix) carry the artifact policy
// (csp.ArtifactPolicy — the route's own no-egress policy, including on its
// 404s), every other response the global production policy (whose frame-src
// is 'self' for the presenter's sandboxed artifact frame). The selection
// itself is single-sourced in core/csp.PolicyForPath.
func CSPMiddleware() assetserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", csp.PolicyForPath(r.URL.Path))
			next.ServeHTTP(w, r)
		})
	}
}
