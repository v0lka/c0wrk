package backend

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/v0lka/c0wrk/core"
)

// Artifact-route serving support (ADR-154, the T4 wave): the deterministic
// /c0wrk-artifact/<answer_id> route lives in desktop/artifact_route.go (W1 —
// the assetserver.Options.Handler value); this file is the backend half
// behind its two injected seams — the fragment lookup over the
// answer_presentations table and the active theme's CSS-variable resolution.
// Both are package-level functions, NOT FrontendAPI methods: an exported
// method would auto-bind to the Wails renderer (the ImportThemesFromPaths
// pattern), and the desktop route is the only consumer.
// See specs/domains/answer-presentation.md (Artifact Serving Model).

// artifactThemeSlugRe is the theme-id shape accepted for a custom-theme
// lookup: the slug rules the theme importer produces (lowercase letters,
// digits, hyphens). The charset excludes every path-shaping character, so a
// hostile ?theme= parameter can never leave the themes directory.
var artifactThemeSlugRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// AnswerArtifactFragmentLookup returns the artifact route's fragment
// provider bound to f's session store: one bounded per-answer read
// (LoadAnswerPresentationByAnswerID — the route carries no session identity)
// that serves ONLY a generated row's lint-verified fragment. Every
// no-artifact outcome — the api or its store not yet initialized (the route
// can serve before Startup finishes), an unknown answer, a declined row, an
// empty fragment, or a store failure — is found=false: the route answers
// 404 and never 500 (the subsystem is fail-open end to end; a store failure
// is one Debug log).
func AnswerArtifactFragmentLookup(f *FrontendAPI) func(context.Context, string) (string, bool) {
	return func(ctx context.Context, answerID string) (string, bool) {
		if f == nil || f.store == nil {
			return "", false
		}
		readCtx, cancel := f.storeOpCtx()
		defer cancel()
		// The request's cancellation still applies on top of the store-op
		// bound; the route never waits past the webview's own load.
		// AfterFunc detaches cleanly when the request completes first.
		if ctx != nil {
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
		}
		rec, err := f.store.LoadAnswerPresentationByAnswerID(readCtx, answerID)
		if err != nil {
			f.log().Debug("artifact route: presentation read failed", "answer_id", answerID, "error", err)
			return "", false
		}
		if rec == nil || rec.Status != core.AnswerStatusGenerated || strings.TrimSpace(rec.HTML) == "" {
			return "", false
		}
		return rec.HTML, true
	}
}

// ArtifactThemeCSS resolves the CSS the artifact wrapper inlines as the
// active theme's variables. themeID arrives from the iframe src's ?theme=
// query parameter (the frontend knows the active theme; the route is the
// deterministic server side):
//
//   - "default-dark" or absent → ("", "dark"): no custom block, the wrapper's
//     built-in dark base palette applies;
//   - "default-light" → ("", "light");
//   - a custom theme slug → the re-sanitized :root block read from
//     <themesDir>/<slug>.css (the ListThemes re-sanitize-on-read discipline:
//     a hand-edited installed file that fails sanitization is never served),
//     plus the theme's dark/light kind for the base palette fallback;
//   - anything else — unknown slug, unreadable file, oversize content,
//     sanitization failure — fails soft to ("", "dark"): theming never fails
//     a route response.
//
// The sanitized output is additionally rejected when it contains '<': the
// main webview injects theme CSS via textContent (where '<' is inert), but
// the artifact wrapper COMPOSES a document string, and a '</style>' sequence
// inside a quoted CSS value would break out of the wrapper's <style>
// element. Sanitized custom-property values never legitimately carry '<'.
func ArtifactThemeCSS(themesDir, themeID string) (css, kind string) {
	themeID = strings.ToLower(strings.TrimSpace(themeID))
	switch themeID {
	case "", "default-dark":
		return "", "dark"
	case "default-light":
		return "", "light"
	}
	if !artifactThemeSlugRe.MatchString(themeID) {
		return "", "dark"
	}
	content, err := os.ReadFile(filepath.Join(themesDir, themeID+".css"))
	if err != nil {
		return "", "dark"
	}
	if len(content) > maxThemeCSSSize {
		return "", "dark"
	}
	sanitized, err := sanitizeThemeCSS(string(content))
	if err != nil {
		return "", "dark"
	}
	if strings.Contains(sanitized, "<") {
		return "", "dark"
	}
	_, kind = ParseThemeCSS(themeID+".css", string(content))
	if kind != themeTypeLight {
		kind = themeTypeDark
	}
	return sanitized, kind
}
