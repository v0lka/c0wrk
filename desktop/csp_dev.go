//go:build dev

package desktop

import (
	"net/http"

	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

// CSPMiddleware is a no-op under the `dev` build tag: the dev asset server proxies
// the Vite/HMR pipeline the production CSP (csp.go) would break (specs/domains/theming.md).
// The path-aware artifact half is a no-op here too — the artifact route's
// responses still carry the artifact policy inline as a <meta> in the wrapper
// document (the CSP-meta duplicate), so a dev-mode artifact document stays
// no-egress at the document level even without the header.
func CSPMiddleware() assetserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
		})
	}
}
