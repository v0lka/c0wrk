package desktop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/csp"
)

// This file pins the artifact route's serving contract (ADR-154,
// specs/domains/answer-presentation.md): the deterministic fragment-plus-
// wrapper composition, the 200/404/405 responses with their headers, the
// bridge and theme seams, and the drift pin between the wrapper's built-in
// palettes and frontend/src/index.css.

// artifactTestFragment is the injected fragment source serving one fixed
// row: the "probe" answer id.
func artifactTestFragment(_ context.Context, answerID string) (string, bool) {
	if answerID == "probe-task" {
		return `<p class="x">probe fragment</p>`, true
	}
	return "", false
}

// getArtifact issues one GET against the route and returns the recorder.
func getArtifact(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestArtifactRoute_ServesExistingArtifact pins the happy path: an existing
// artifact answers 200 with text/html + charset, nosniff, the bridge, and
// exactly one verbatim fragment occurrence between our body tags.
func TestArtifactRoute_ServesExistingArtifact(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)

	rec := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want %q", ct, "text/html; charset=utf-8")
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	body := rec.Body.String()
	if strings.Count(body, `<p class="x">probe fragment</p>`) != 1 {
		t.Errorf("fragment must appear exactly once in the document, got %d", strings.Count(body, `probe fragment`))
	}
	// The wrapper's own markers: the bridge and our body tags around the fragment.
	for _, want := range []string{
		"window.parent.postMessage",
		"<body>\n<p class=\"x\">probe fragment</p>\n</body>",
		`<meta charset="utf-8">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("document missing %q", want)
		}
	}
}

// TestArtifactRoute_CSPMetaDuplicate pins the in-document CSP duplicate: the
// wrapper carries the artifact policy (not the global one) as a meta, before
// any style or script — the coverage path for webviews where scheme-response
// headers do not reach the CSP machinery.
func TestArtifactRoute_CSPMetaDuplicate(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	body := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task").Body.String()

	meta := "<meta http-equiv=\"Content-Security-Policy\" content=\"" + csp.ArtifactPolicy() + "\">"
	if !strings.Contains(body, meta) {
		t.Errorf("document missing the CSP meta duplicate %q", meta)
	}
	metaIdx := strings.Index(body, meta)
	if styleIdx := strings.Index(body, "<style>"); styleIdx >= 0 && styleIdx < metaIdx {
		t.Error("the CSP meta must precede the wrapper's <style>")
	}
	for _, script := range []string{artifactBridgeScript} {
		if scriptIdx := strings.Index(body, script); scriptIdx >= 0 && scriptIdx < metaIdx {
			t.Error("the CSP meta must precede the wrapper's scripts")
		}
	}
}

// TestArtifactRoute_UnknownIDAndShapes_404 pins the not-found contract: an
// unknown answer id, the empty id, nested paths, path-shaped or non-slug ids,
// and paths outside the route prefix all answer 404.
func TestArtifactRoute_UnknownIDAndShapes_404(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	for _, target := range []string{
		csp.ArtifactRoutePrefix + "no-such-task",
		csp.ArtifactRoutePrefix,               // empty id
		csp.ArtifactRoutePrefix + "a/b",       // nested
		csp.ArtifactRoutePrefix + "a%2Fb",     // decoded slash
		csp.ArtifactRoutePrefix + "task..1",   // path-shaped id
		csp.ArtifactRoutePrefix + "task%20id", // decoded space (non-slug)
		"/somewhere-else",
		"/c0wrk-artifactx/task-1",
	} {
		if rec := getArtifact(t, handler, target); rec.Code != http.StatusNotFound {
			t.Errorf("GET %q = %d, want 404", target, rec.Code)
		}
	}
}

// TestArtifactRoute_NonGET_405 pins the method gate: Wails forwards every
// non-GET request to the Handler, and the artifact document is GET-only.
func TestArtifactRoute_NonGET_405(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	for _, method := range []string{http.MethodPost, http.MethodHead, http.MethodPut} {
		req := httptest.NewRequestWithContext(context.Background(), method, csp.ArtifactRoutePrefix+"probe-task", strings.NewReader("x"))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d, want 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
			t.Errorf("%s Allow = %q, want GET", method, allow)
		}
	}
}

// TestArtifactRoute_FragmentNotFound_404 pins the fail-open fragment seam:
// the fragment source returning found=false (a declined row, an unknown
// task, a store failure) answers 404, never 500.
func TestArtifactRoute_FragmentNotFound_404(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	if rec := getArtifact(t, handler, csp.ArtifactRoutePrefix+"declined-task"); rec.Code != http.StatusNotFound {
		t.Errorf("declined task = %d, want 404", rec.Code)
	}
	// A panicking fragment source must not take the asset server down — the
	// seam is backend-owned; here it just demonstrates the route never
	// fabricates a document when found=false is returned.
	notFound := ArtifactFragmentFunc(func(context.Context, string) (string, bool) { return "", false })
	if rec := getArtifact(t, ArtifactRoute(notFound, "", nil), csp.ArtifactRoutePrefix+"anything"); rec.Code != http.StatusNotFound {
		t.Errorf("not-found seam = %d, want 404", rec.Code)
	}
}

// TestArtifactRoute_ThemeResolution pins the theme seam end to end: the
// built-in dark default (absent/unknown theme), the built-in light palette,
// and a custom theme read from the themes directory — sanitized and inlined
// AFTER the base palette so its declarations win the cascade.
func TestArtifactRoute_ThemeResolution(t *testing.T) {
	themesDir := t.TempDir()
	const customCSS = "/* c0wrk-theme: Probe | dark */\n:root { --color-background: #2e3440; --color-foreground: #d8dee9; }\n"
	if err := os.WriteFile(filepath.Join(themesDir, "probe-theme.css"), []byte(customCSS), 0o644); err != nil {
		t.Fatalf("write probe theme: %v", err)
	}

	handler := ArtifactRoute(artifactTestFragment, themesDir, nil)

	dark := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task").Body.String()
	if !strings.Contains(dark, "--color-background:#282c34") {
		t.Error("default (no theme) must inline the built-in dark base palette")
	}
	if strings.Contains(dark, "--color-background:#fafafa") {
		t.Error("default (no theme) must not inline the light palette")
	}
	if !strings.Contains(dark, "color-scheme:dark") {
		t.Error("the dark base must set color-scheme:dark")
	}

	unknown := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task?theme=no-such-theme").Body.String()
	if !strings.Contains(unknown, "--color-background:#282c34") {
		t.Error("an unknown theme must fail soft to the dark base palette")
	}

	light := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task?theme=default-light").Body.String()
	if !strings.Contains(light, "--color-background:#fafafa") || !strings.Contains(light, "color-scheme:light") {
		t.Error("theme=default-light must inline the light base palette")
	}
	if strings.Contains(light, "--color-background:#282c34") {
		t.Error("theme=default-light must not inline the dark base palette")
	}

	custom := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task?theme=probe-theme").Body.String()
	if !strings.Contains(custom, "--color-background: #2e3440") {
		t.Error("a custom theme must inline its sanitized :root block")
	}
	if baseIdx, customIdx := strings.Index(custom, "--color-background:#282c34"), strings.Index(custom, "--color-background: #2e3440"); baseIdx > customIdx {
		t.Error("the custom theme block must follow the base palette (cascade override)")
	}
	// The semantic aliases resolve through the --color-* vocabulary.
	if !strings.Contains(custom, "--canvas:var(--color-background)") {
		t.Error("the wrapper must define the --canvas alias")
	}
}

// TestArtifactRoute_DeterministicComposition pins the determinism contract:
// identical inputs compose byte-identical documents — the wrapper is our
// fixed code and the fragment rides verbatim.
func TestArtifactRoute_DeterministicComposition(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	first := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task").Body.String()
	second := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task").Body.String()
	if first != second {
		t.Error("identical requests must compose byte-identical documents")
	}
	// No zoom compensation exists (ADR-156): a legacy ?zoom= query is ignored
	// and the document stays identical.
	zoomed := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task?zoom=125").Body.String()
	if zoomed != first {
		t.Error("the zoom query parameter must not change the composed document (no in-frame zoom)")
	}
	// The utility kit rides the fixed head verbatim: exactly once, inside the
	// wrapper's single <style>, closing the cascade (palette → theme →
	// aliases → base → kit) before the wrapper scripts.
	if n := strings.Count(first, artifactUtilityCSS); n != 1 {
		t.Fatalf("the utility kit must appear exactly once in the document, got %d", n)
	}
	aliasIdx := strings.Index(first, artifactAliasCSS)
	baseIdx := strings.Index(first, artifactBaseCSS)
	kitIdx := strings.Index(first, artifactUtilityCSS)
	styleEndIdx := strings.Index(first, "</style>")
	scriptIdx := strings.Index(first, artifactBridgeScript)
	if aliasIdx < 0 || baseIdx < 0 || kitIdx < 0 || styleEndIdx < 0 || scriptIdx < 0 {
		t.Fatalf("style cascade markers missing: alias=%d base=%d kit=%d styleEnd=%d script=%d", aliasIdx, baseIdx, kitIdx, styleEndIdx, scriptIdx)
	}
	if aliasIdx >= baseIdx || baseIdx >= kitIdx || kitIdx >= styleEndIdx || styleEndIdx >= scriptIdx {
		t.Errorf("style cascade out of order: alias=%d base=%d kit=%d styleEnd=%d script=%d", aliasIdx, baseIdx, kitIdx, styleEndIdx, scriptIdx)
	}
}

// TestArtifactRoute_WrapperScriptContracts pins the fixed wrapper script's
// observable contract: the bridge's clamped height protocol and parent
// posting. There is NO zoom bootstrap — the app-level CSS zoom propagates
// into the iframe on both engines (a second in-frame zoom double-applied it
// and inflated the artifact's text).
func TestArtifactRoute_WrapperScriptContracts(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	body := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task").Body.String()

	if strings.Contains(body, "document.documentElement.style.zoom") {
		t.Error("wrapper must not apply a second zoom (the app-level zoom already crosses the iframe boundary)")
	}
	for _, want := range []string{
		"{ v: 1, type: 'height', px: height }",
		"Math.max(MIN_HEIGHT, Math.min(MAX_HEIGHT, Math.ceil(height)))",
		"var MIN_HEIGHT = 64, MAX_HEIGHT = 2000", // the protocol's clamp
		"window.parent.postMessage",
		"MutationObserver",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("wrapper script missing %q", want)
		}
	}
}

// TestArtifactRoute_HeightMeasuredFromContentBoxes pins the bridge's height
// source: the reported height must come from the content boxes (CSS px),
// never directly from documentElement.scrollHeight. The app-wide UI scale is
// a CSS `zoom` on the app's <html> that WebKit propagates into the frame as
// an inherited zoom, which makes the root's clientHeight — and therefore
// scrollHeight's viewport floor — zoom-scaled while the parent applies the
// reported value as an unzoomed CSS iframe height. A scrollHeight-derived
// value is floored by that viewport, so at UI scale > 100% every resize cycle
// multiplies the reported height by the zoom factor until the 2000 px clamp
// (empty screens below the artifact).
func TestArtifactRoute_HeightMeasuredFromContentBoxes(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	body := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task").Body.String()

	if strings.Contains(body, "var height = root.scrollHeight") {
		t.Error("bridge must not report the viewport-floored documentElement.scrollHeight directly")
	}
	for _, want := range []string{
		"var height = root.offsetHeight",
		"body.offsetHeight",
		"body.scrollHeight",
		"body.getBoundingClientRect().height",
		"root.scrollHeight > root.clientHeight",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("bridge height measurement missing %q", want)
		}
	}
}

func TestArtifactRoute_ResponsiveLayout(t *testing.T) {
	handler := ArtifactRoute(artifactTestFragment, "", nil)
	body := getArtifact(t, handler, csp.ArtifactRoutePrefix+"probe-task").Body.String()
	for _, want := range []string{
		`<meta name="viewport" content="width=device-width, initial-scale=1">`,
		`max-width:var(--artifact-visible-width,100%)`,
		`viewport.scale === 1 ? Math.floor(viewport.width) : 0`,
		`width > 0 && width < root.clientWidth`,
		`root.style.setProperty('--artifact-visible-width', width + 'px')`,
		`root.style.removeProperty('--artifact-visible-width')`,
		`viewport.addEventListener('resize', schedule)`,
		`body{margin:0;padding:clamp(10px,4%,24px);overflow-wrap:anywhere;`,
		`.grid{grid-template-columns:minmax(0,1fr)!important}`,
		`.glance{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,105px),1fr));`,
		`.glance .stat .label{display:block;`,
		`.glance .stat .val{display:block;`,
		`table{display:block;max-width:100%;overflow-x:auto}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("wrapper missing responsive layout rule %q", want)
		}
	}
}

// TestArtifactPalettesMatchFrontendTokens pins the wrapper's built-in
// palettes against the frontend's design-token source of truth: every
// --color-* token the wrapper inlines must match the value declared in
// frontend/src/index.css (@theme for dark, :root[data-theme="light"] for
// light). The wrapper duplicates the values because the artifact frame
// cannot read the app's stylesheet (opaque origin + CSP), so this test is
// the drift guard for that duplication.
func TestArtifactPalettesMatchFrontendTokens(t *testing.T) {
	cssBytes, err := os.ReadFile(filepath.Join("..", "frontend", "src", "index.css"))
	if err != nil {
		t.Fatalf("read frontend design tokens: %v", err)
	}
	css := string(cssBytes)

	darkTokens := cssBlockTokens(t, css, "@theme {")
	lightTokens := cssBlockTokens(t, css, ":root[data-theme=\"light\"] {")

	for name, palette := range map[string]string{
		"dark":  artifactDarkPaletteCSS,
		"light": artifactLightPaletteCSS,
	} {
		frontend := darkTokens
		if name == "light" {
			frontend = lightTokens
		}
		for token, value := range paletteTokens(t, palette) {
			want, ok := frontend[token]
			if !ok {
				t.Errorf("%s palette token %s is not declared in frontend/src/index.css", name, token)
				continue
			}
			if want != value {
				t.Errorf("%s palette token %s = %s, frontend declares %s (drift!)", name, token, value, want)
			}
		}
	}
}

// TestArtifactRootFontSizeMatchesFrontend pins the wrapper's document root
// font-size against frontend/src/index.css's html rule. The artifact frame
// is a standalone document whose rem-based kit resolves against its OWN
// root, so a root drift (the wrapper pinning 14px while the app moves its
// html root elsewhere) rescales every rem in the frame while the chat prose
// stays put — the kit's prose-sm scale is only equal to the chat's at the
// same root, and this test is the guard for that duplication.
func TestArtifactRootFontSizeMatchesFrontend(t *testing.T) {
	cssBytes, err := os.ReadFile(filepath.Join("..", "frontend", "src", "index.css"))
	if err != nil {
		t.Fatalf("read frontend root styles: %v", err)
	}
	// Comments are stripped first: index.css's prose mentions `html {` inside
	// comments, and a naive first-match would parse the wrong block.
	noComments := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(cssBytes), "")
	want := firstHTMLRuleFontSize(t, noComments, "frontend/src/index.css")
	got := firstHTMLRuleFontSize(t, artifactBaseCSS, "artifactBaseCSS")
	if got != want {
		t.Errorf("artifact root font-size = %s, frontend html root declares %s (drift!)", got, want)
	}
}

// firstHTMLRuleFontSize extracts the font-size declaration of the first
// top-level `html { … }` rule — the root font-size carrier in both the app
// stylesheet and the artifact wrapper's base CSS. The declaration may end
// with either `;` (the app's formatted CSS) or `}` (the wrapper's minified
// form), so both terminate the value.
func firstHTMLRuleFontSize(t *testing.T, css, source string) string {
	t.Helper()
	loc := regexp.MustCompile(`(?s)\bhtml\s*\{`).FindStringIndex(css)
	if loc == nil {
		t.Fatalf("%s declares no top-level html rule", source)
	}
	rule := css[loc[1]:]
	end := strings.Index(rule, "}")
	if end < 0 {
		t.Fatalf("%s: the html rule is unterminated", source)
	}
	m := regexp.MustCompile(`font-size\s*:\s*([^;{}]+)[;}]`).FindStringSubmatch(rule[:end+1])
	if m == nil {
		t.Fatalf("%s: the html rule declares no font-size", source)
	}
	return strings.TrimSpace(m[1])
}

// cssBlockTokens extracts the --color-* custom-property declarations of one
// CSS block (from its opening marker to the block's closing brace).
func cssBlockTokens(t *testing.T, css, marker string) map[string]string {
	t.Helper()
	start := strings.Index(css, marker)
	if start < 0 {
		t.Fatalf("marker %q not found in index.css", marker)
	}
	blockStart := start + len(marker)
	end := strings.Index(css[blockStart:], "}")
	if end < 0 {
		t.Fatalf("block for marker %q is unterminated", marker)
	}
	return paletteTokens(t, css[blockStart:blockStart+end])
}

// paletteTokens parses `--color-…: value;` declarations out of a CSS block.
func paletteTokens(t *testing.T, css string) map[string]string {
	t.Helper()
	re := regexp.MustCompile(`(--color-[a-z0-9-]+)\s*:\s*([^;{}]+);`)
	out := map[string]string{}
	for _, m := range re.FindAllStringSubmatch(css, -1) {
		out[m[1]] = strings.TrimSpace(m[2])
	}
	return out
}

// artifactUtilityClassDictionary is the class vocabulary the generation
// prompt names: the fragment references these classes instead of teaching
// their CSS. TestArtifactUtilityCSSClassInventory pins it against
// artifactUtilityCSS in BOTH directions — a class the prompt teaches but the
// kit lost renders unstyled, and a class the kit styles but the prompt never
// names is dead weight — so the two sides cannot drift apart silently.
var artifactUtilityClassDictionary = []string{
	// grid columns
	"grid", "cols-2", "cols-3", "cols-4",
	// card internals
	"card", "num", "summary",
	// callouts + their variants
	"callout", "info", "warn", "bad", "good",
	// chips + their variants
	"chip", "coral",
	// timeline, event + the when marker
	"timeline", "event", "when",
	// section numbering
	"section-num",
	// glance stats
	"glance", "stat", "label", "val",
	// buttons
	"button-primary", "button-secondary", "button-text",
	// the sticky export bar
	"export-bar",
}

// TestArtifactUtilityCSSClassInventory pins the kit's class inventory to the
// prompt dictionary above.
func TestArtifactUtilityCSSClassInventory(t *testing.T) {
	// Comments are stripped first: prose may mention a class name without
	// being a selector.
	noComments := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(artifactUtilityCSS, "")
	found := map[string]bool{}
	for _, m := range regexp.MustCompile(`\.([a-zA-Z][a-zA-Z0-9-]*)`).FindAllStringSubmatch(noComments, -1) {
		found[m[1]] = true
	}
	dict := map[string]bool{}
	for _, class := range artifactUtilityClassDictionary {
		dict[class] = true
		if !found[class] {
			t.Errorf("the prompt dictionary class %q is missing from artifactUtilityCSS", class)
		}
	}
	for class := range found {
		if !dict[class] {
			t.Errorf("artifactUtilityCSS styles class %q which the prompt dictionary does not teach", class)
		}
	}
}

// TestArtifactUtilityCSSAliasesResolve pins that every CSS variable the kit
// references is defined by the alias block — a typo'd var() name is a silent
// broken style, not an error.
func TestArtifactUtilityCSSAliasesResolve(t *testing.T) {
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`(--[a-z0-9-]+)\s*:`).FindAllStringSubmatch(artifactAliasCSS, -1) {
		defined[m[1]] = true
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`var\((--[a-z0-9-]+)\)`).FindAllStringSubmatch(artifactUtilityCSS, -1) {
		seen[m[1]] = true
	}
	if len(seen) == 0 {
		t.Fatal("the kit references no CSS variables — the extraction is broken")
	}
	for name := range seen {
		if !defined[name] {
			t.Errorf("the kit references %s which the alias block does not define", name)
		}
	}
}
