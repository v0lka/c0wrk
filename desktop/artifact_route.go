package desktop

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/core/csp"
)

// The deterministic artifact route (ADR-154, amended by ADR-156): the Wails
// asset server falls back to assetserver.Options.Handler for GET requests
// that miss the embedded static tree, and this file is that handler — it
// serves /c0wrk-artifact/<answer_id> as OUR fixed wrapper document with the
// lint-verified presentation fragment inserted verbatim. Composition model:
// no string surgery over untrusted HTML — the wrapper head is entirely our
// code (charset meta, viewport meta, CSP meta duplicate, the active theme's
// CSS variables, the utility CSS kit, the postMessage bridge), and the
// fragment is appended unchanged between our <body> tags.
//
// W1 (ADR-119): every top-level symbol here exists solely as the
// assetserver.Options.Handler value wired in main.go — the Wails asset-server
// serving surface, the CSPMiddleware seam's sibling. The fragment lookup and
// theme resolution live behind the injected function seams so the route stays
// testable without a Wails app (backend.AnswerArtifactFragmentLookup and
// backend.ArtifactThemeCSS are the production implementations).
//
// See specs/domains/answer-presentation.md (Artifact Serving Model).

// ArtifactFragmentFunc serves the lint-verified HTML fragment of one answer's
// presentation row. found=false covers every no-artifact outcome — an unknown
// answer id, a declined row, an empty fragment, or a store failure — the
// route answers 404 and never 500 (the subsystem is fail-open end to end).
type ArtifactFragmentFunc func(ctx context.Context, answerID string) (fragment string, found bool)

// artifactAnswerIDMaxRunes caps the answer id length: answer ids are slug-like
// ([A-Za-z0-9_-]); anything path-shaped (dots, slashes, percent escapes
// already decoded by net/http) or oversized is an unknown id → 404. The id
// is only ever a SQLite lookup key, never a filesystem path. The zoom scale
// is NOT a parameter at all (ADR-156): the app-level CSS zoom propagates
// into the iframe on both engines, so the document is identical at every
// scale — the ?zoom= of older links is simply ignored (the document does
// not read it).
const artifactAnswerIDMaxRunes = 128

// ArtifactRoute builds the /c0wrk-artifact/<answer_id> handler for
// assetserver.Options.Handler. fragment serves the presentation rows;
// themesDir (~/.c0wrk/themes) resolves the active custom theme's CSS; log
// receives the route's rare failure diagnostics.
func ArtifactRoute(fragment ArtifactFragmentFunc, themesDir string, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	if fragment == nil {
		fragment = func(context.Context, string) (string, bool) { return "", false }
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Wails' asset server forwards every non-GET request here; the
		// artifact document is a GET-only surface.
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "artifact route serves GET only", http.StatusMethodNotAllowed)
			return
		}
		answerID, ok := artifactAnswerIDFromPath(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		html, found := fragment(r.Context(), answerID)
		if !found {
			http.NotFound(w, r)
			return
		}
		themeCSS, kind := backend.ArtifactThemeCSS(themesDir, r.URL.Query().Get("theme"))
		doc := composeArtifactDocument(html, themeCSS, kind)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Regeneration atomically replaces the row; a cached wrapper must
		// never outlive its fragment.
		w.Header().Set("Cache-Control", "no-store")
		if _, err := io.WriteString(w, doc); err != nil {
			log.Debug("artifact route: failed to write the document", "answer_id", answerID, "error", err)
		}
	})
}

// artifactAnswerIDFromPath extracts the answer id from
// /c0wrk-artifact/<answer_id>: exactly one non-empty segment under the route
// prefix (csp.ArtifactRoutePrefix — the same constant that selects the
// artifact CSP), matching the conservative slug charset, within the length
// cap. Anything else is not a route we serve.
func artifactAnswerIDFromPath(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, csp.ArtifactRoutePrefix)
	if !ok || rest == "" || strings.ContainsRune(rest, '/') {
		return "", false
	}
	if len([]rune(rest)) > artifactAnswerIDMaxRunes {
		return "", false
	}
	for _, r := range rest {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return "", false
		}
	}
	return rest, true
}

// composeArtifactDocument deterministically composes the artifact document:
// our fixed head (charset, the CSP meta duplicate, the theme's CSS variables,
// the postMessage bridge, the utility CSS kit) followed by the fragment
// verbatim inside our body tags. Same inputs → byte-identical document.
// No zoom compensation is composed in: the app-level CSS zoom on <html>
// propagates into the iframe (both Blink and WebKit raise the child frame's
// devicePixelRatio by the zoom factor), so the artifact renders at the same
// size as the UI chrome at every scale without a second bootstrap zoom.
//
// Untrusted input reaches the composition through exactly two channels, both
// pre-verified: themeCSS (backend.ArtifactThemeCSS output — the sanitizer's
// canonical custom-properties-only form, additionally rejected when it
// carries '<', which cannot break out of the <style> element) and the
// fragment (the lint-verified row content — inserted verbatim BY DESIGN; the
// artifact CSP and the sandboxed iframe are its containment). The kind picks
// the built-in base palette; the policy is a fixed constant: neither is
// interpolatable.
func composeArtifactDocument(fragment, themeCSS, kind string) string {
	palette := artifactDarkPaletteCSS
	if kind == "light" {
		palette = artifactLightPaletteCSS
	}

	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n<head>\n")
	b.WriteString(`<meta charset="utf-8">` + "\n")
	b.WriteString(`<meta name="viewport" content="width=device-width, initial-scale=1">` + "\n")
	b.WriteString(`<meta http-equiv="Content-Security-Policy" content="` + csp.ArtifactPolicy() + `">` + "\n")
	b.WriteString("<style>\n")
	b.WriteString(palette)
	b.WriteString("\n")
	if themeCSS != "" {
		b.WriteString(themeCSS)
		b.WriteString("\n")
	}
	b.WriteString(artifactAliasCSS)
	b.WriteString("\n")
	b.WriteString(artifactBaseCSS)
	b.WriteString("\n")
	b.WriteString(artifactUtilityCSS)
	b.WriteString("\n</style>\n")
	b.WriteString(`<script>` + "\n" + artifactBridgeScript + "\n</script>\n")
	b.WriteString("</head>\n<body>\n")
	b.WriteString(fragment)
	b.WriteString("\n</body>\n</html>\n")
	return b.String()
}

// artifactDarkPaletteCSS is the built-in dark base palette the wrapper
// inlines for the "dark" theme kind — the --color-* core token set of
// frontend/src/index.css's @theme block (One Dark), pinned against drift by
// TestArtifactPalettesMatchFrontendTokens. It defines the same --color-*
// vocabulary custom themes carry, so a custom theme's sanitized :root block
// (inlined after it) overrides exactly the tokens it declares.
const artifactDarkPaletteCSS = `:root{--color-background:#282c34;--color-foreground:#abb2bf;` +
	`--color-card:#252931;--color-card-foreground:#abb2bf;--color-popover:#252931;--color-popover-foreground:#abb2bf;` +
	`--color-primary:#abb2bf;--color-primary-foreground:#282c34;--color-accent:#abb2bf;--color-accent-foreground:#282c34;` +
	`--color-secondary:#1d2025;--color-secondary-foreground:#cccccc;--color-muted:#1d2025;--color-muted-foreground:#cccccc;` +
	`--color-destructive:#e06c75;--color-destructive-foreground:#282c34;--color-success:#98c379;--color-warning:#d19a66;` +
	`--color-info:#61afef;--color-highlight:#e5c07b;--color-border:#1d2025;--color-input:#1d2025;--color-ring:#abb2bf;` +
	`color-scheme:dark}`

// artifactLightPaletteCSS is the "light" counterpart — the
// :root[data-theme="light"] override block of frontend/src/index.css (One
// Light), drift-pinned by the same test.
const artifactLightPaletteCSS = `:root{--color-background:#fafafa;--color-foreground:#383a42;` +
	`--color-card:#ffffff;--color-card-foreground:#383a42;--color-popover:#ffffff;--color-popover-foreground:#383a42;` +
	`--color-primary:#4078f2;--color-primary-foreground:#ffffff;--color-accent:#526fff;--color-accent-foreground:#ffffff;` +
	`--color-secondary:#e5e5e6;--color-secondary-foreground:#696c77;--color-muted:#ededed;--color-muted-foreground:#696c77;` +
	`--color-destructive:#e45649;--color-destructive-foreground:#ffffff;--color-success:#50a14f;--color-warning:#c18401;` +
	`--color-info:#0184bc;--color-highlight:#986801;--color-border:#e5e5e6;--color-input:#e5e5e6;--color-ring:#383a42;` +
	`color-scheme:light}`

// artifactAliasCSS defines the semantic aliases the generation prompt teaches
// (--canvas, --accent, --text, --muted, --border and the palette's semantic
// neighbors) as var() references into the --color-* vocabulary: the aliases
// resolve to whichever values won the cascade — the built-in base, or the
// custom theme's overrides. Fixed our-code, identical for every artifact.
// --muted is the muted TEXT color (the muted background rides --muted-bg);
// --error aliases the destructive token, matching the app's chip vocabulary.
const artifactAliasCSS = `:root{--canvas:var(--color-background);--text:var(--color-foreground);` +
	`--accent:var(--color-accent);--accent-text:var(--color-accent-foreground);` +
	`--muted:var(--color-muted-foreground);--muted-bg:var(--color-muted);--border:var(--color-border);` +
	`--card:var(--color-card);--card-text:var(--color-card-foreground);--popover:var(--color-popover);` +
	`--primary:var(--color-primary);--primary-text:var(--color-primary-foreground);` +
	`--secondary:var(--color-secondary);--secondary-text:var(--color-secondary-foreground);` +
	`--success:var(--color-success);--warning:var(--color-warning);--error:var(--color-destructive);` +
	`--info:var(--color-info);--highlight:var(--color-highlight);--input:var(--color-input);--ring:var(--color-ring)}`

// artifactUtilityCSS is the presentation kit the generation prompt teaches by
// NAME: the utility class vocabulary of the public "html" skill's base
// template, ported onto the wrapper's semantic aliases so the fragment
// references classes instead of teaching their CSS (zero kit tokens per
// generation). Class names are preserved verbatim — the skill is public, so
// its vocabulary is likely in the models' training data and familiar names
// produce better fragments. Every color resolves through the alias block
// (tinted surfaces are color-mix of aliases, which the frontend itself
// already relies on; an engine without color-mix degrades gracefully — the
// tinted backgrounds drop while borders and text keep their var() colors).
// Deliberately NOT ported from the skill: .kicker/.prompt (the presenter
// never sees the original user prompt, ADR-154 D7), .callout-coral/
// .surface-dark (fixed cream-coral and fixed-dark surfaces would fight the
// active theme), and the EB Garamond display face (the wrapper stays on the
// system stack). The type scale is NOT the skill's display scale either: it
// is the app's chat prose scale — @tailwindcss/typography's prose-sm (the
// `prose prose-sm` classes the chat markdown renders through) resolved on
// the 14px root pinned by artifactBaseCSS: body .875rem, h1 1.875rem, h2
// 1.25rem, h3 1.125rem, h4 1rem — because the artifact must read at the
// same size as the chat markdown it answers. Small-text and surface sizes
// ride em/proportional px so the whole kit shrinks with that scale, and the
// narrow-frame media query demotes each heading one prose-sm step (the
// skill's original narrow pattern: its narrow h1 equaled its wide h2).
// Layout rules follow the iframe width (specs/domains/answer-presentation.md).
const artifactUtilityCSS = `/* Typography — the app's chat prose scale (@tailwindcss/typography
   prose-sm on the 14px root): body .875rem, h1 1.875rem, h2 1.25rem,
   h3 1.125rem, h4 1rem. The artifact must read at the same size as the
   chat markdown it answers, so the rem values are the prose-sm rem values
   and every fixed padding/gap shrinks proportionally. */
body{font-size:.875rem;line-height:1.55;-webkit-font-smoothing:antialiased}
h1,h2,h3,h4{margin:0 0 .4em;line-height:1.15}
h1{font-size:1.875rem;line-height:1.05}
h2{font-size:1.25rem;margin-top:2.4em}
h3{font-size:1.125rem;margin-top:1.6em}
h4{font-size:1rem;font-weight:500}
p{margin:0 0 1em}
strong{font-weight:600}
a{color:var(--accent);text-decoration:none;border-bottom:1px solid color-mix(in srgb,var(--accent) 30%,transparent)}
a:hover{border-bottom-color:var(--accent)}
code,pre,kbd{font-family:ui-monospace,SFMono-Regular,"SF Mono",Menlo,Consolas,monospace;font-size:.9em}
code{background:var(--muted-bg);color:var(--text);padding:.1em .35em;border-radius:3px}
pre{background:var(--muted-bg);color:var(--text);border-radius:9px;padding:14px 15px;overflow-x:auto;line-height:1.55}
pre code{background:transparent;padding:0;color:inherit}
hr{border:0;border-top:1px solid var(--border);margin:2.4em 0}
/* Tables — uppercase th labels. */
table{width:100%;border-collapse:collapse;margin:1em 0}
figure{margin-inline:0}
img,svg,video,canvas{max-width:100%;height:auto}
th,td{text-align:left;padding:9px 10px;border-bottom:1px solid var(--border);vertical-align:top;font-size:.95em}
th{font-size:.72em;letter-spacing:.1em;text-transform:uppercase;color:var(--muted);font-weight:500}
/* Callouts — the leading strong is the label. */
.callout{padding:12px 15px;border-radius:0 6px 6px 0;margin:10px 0;border-left:2px solid;background:var(--card)}
.callout>strong:first-child{display:block;font-size:.68em;font-weight:600;letter-spacing:.12em;text-transform:uppercase;margin-bottom:3px}
.callout.info{background:color-mix(in srgb,var(--info) 12%,var(--canvas));border-color:var(--info)}
.callout.info>strong:first-child{color:var(--info)}
.callout.warn{background:color-mix(in srgb,var(--warning) 14%,var(--canvas));border-color:var(--warning)}
.callout.warn>strong:first-child{color:var(--warning)}
.callout.bad{background:color-mix(in srgb,var(--error) 12%,var(--canvas));border-color:var(--error)}
.callout.bad>strong:first-child{color:var(--error)}
.callout.good{background:color-mix(in srgb,var(--success) 12%,var(--canvas));border-color:var(--success)}
.callout.good>strong:first-child{color:var(--success)}
/* Chips — status tags, severity labels. */
.chip{display:inline-block;font-size:.7em;font-weight:600;letter-spacing:.08em;text-transform:uppercase;padding:2px 8px;border-radius:9999px;vertical-align:middle;background:var(--card);color:var(--muted)}
.chip.coral{background:var(--accent);color:var(--accent-text)}
.chip.info{background:color-mix(in srgb,var(--info) 18%,var(--canvas));color:var(--info)}
.chip.warn{background:color-mix(in srgb,var(--warning) 20%,var(--canvas));color:var(--warning)}
.chip.bad{background:color-mix(in srgb,var(--error) 16%,var(--canvas));color:var(--error)}
.chip.good{background:color-mix(in srgb,var(--success) 16%,var(--canvas));color:var(--success)}
/* Grids. */
.grid{display:grid;gap:18px}
.grid>*,.glance>*{min-width:0}
.grid.cols-2{grid-template-columns:repeat(auto-fit,minmax(min(100%,210px),1fr))}
.grid.cols-3{grid-template-columns:repeat(auto-fit,minmax(min(100%,180px),1fr))}
.grid.cols-4{grid-template-columns:repeat(auto-fit,minmax(min(100%,150px),1fr))}
/* Cards — bounded surfaces. */
.card{border:1px solid var(--border);border-radius:9px;padding:24px;background:var(--card);color:var(--card-text)}
.card .num{display:inline-block;font-size:.95em;color:var(--muted);margin-right:6px}
.card .summary{margin:.4em 0 1em;font-size:.95em}
/* Timeline — vertical sequence with dots. */
.timeline{position:relative;padding-left:24px;margin:1.4em 0}
.timeline::before{content:"";position:absolute;left:6px;top:0;bottom:0;width:2px;background:var(--border)}
.timeline .event{position:relative;padding:6px 0 12px}
.timeline .event::before{content:"";position:absolute;left:-24px;top:9px;width:9px;height:9px;border-radius:50%;background:var(--muted);border:2px solid var(--canvas);margin-left:2px}
.timeline .event.info::before{background:var(--info)}
.timeline .event.warn::before{background:var(--warning)}
.timeline .event.bad::before{background:var(--error)}
.timeline .event.good::before{background:var(--success)}
.timeline .event .when{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:.8em;color:var(--muted)}
/* Section numbering. */
.section-num{display:inline-block;background:var(--text);color:var(--canvas);font-size:.72em;font-weight:500;padding:2px 8px;border-radius:9999px;margin-right:9px;vertical-align:middle;letter-spacing:.05em}
/* At-a-glance stat row. */
.glance{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,105px),1fr));gap:12px;margin:2em 0;padding:18px;background:var(--card);border-radius:9px}
.glance .stat .label{display:block;font-size:.68em;letter-spacing:.12em;text-transform:uppercase;color:var(--muted);font-weight:500}
.glance .stat .val{display:block;font-size:1.7em;color:var(--card-text)}
.glance .stat :is(.val,.label)+:is(.val,.label){margin-top:4px}
/* Native details as collapsible cards. */
details{border:1px solid var(--border);border-radius:6px;padding:10px 14px;margin:9px 0;background:var(--canvas)}
details>summary{cursor:pointer;font-weight:500;color:var(--text);list-style:none}
details>summary::before{content:"›";display:inline-block;margin-right:8px;color:var(--muted);transition:transform .15s;font-weight:400}
details[open]>summary::before{transform:rotate(90deg)}
details>*:not(summary){margin-top:.6em}
/* Buttons — the skill's coral maps onto the accent alias. */
button{font:inherit;cursor:pointer}
.button-primary{appearance:none;border:0;background:var(--accent);color:var(--accent-text);font-weight:500;font-size:.92em;padding:9px 16px;border-radius:6px}
.button-primary:hover{background:color-mix(in srgb,var(--accent) 88%,var(--canvas))}
.button-primary[data-copied="1"]{background:var(--success)}
.button-secondary{appearance:none;border:1px solid var(--border);background:var(--canvas);color:var(--text);font-weight:500;font-size:.92em;padding:8px 15px;border-radius:6px}
.button-secondary:hover{border-color:var(--muted)}
.button-secondary[data-copied="1"]{background:color-mix(in srgb,var(--success) 14%,var(--canvas));border-color:var(--success);color:var(--success)}
.button-text{appearance:none;background:none;border:0;color:var(--accent);font-weight:500;padding:3px 0;border-bottom:1px solid color-mix(in srgb,var(--accent) 30%,transparent);border-radius:0}
.button-text:hover{border-bottom-color:var(--accent)}
/* Sticky export bar. */
.export-bar{position:sticky;bottom:0;margin:2.4em 0 0;padding:14px 18px;background:color-mix(in srgb,var(--canvas) 92%,transparent);backdrop-filter:blur(6px);border-top:1px solid var(--border);display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:12px}
/* Form primitives. */
input[type="text"],input[type="search"],input[type="number"],select,textarea{max-width:100%;font:inherit;background:var(--canvas);color:var(--text);border:1px solid var(--border);border-radius:6px;padding:8px 10px}
input:focus,select:focus,textarea:focus{outline:none;border-color:var(--accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--accent) 15%,transparent)}
/* Frame-width collapse — reacts to the iframe width, not the window. */
@media (max-width:720px){
.grid{grid-template-columns:minmax(0,1fr)!important}
table{display:block;max-width:100%;overflow-x:auto}
h1{font-size:1.25rem}
h2{font-size:1.125rem}
h3{font-size:1rem}
}`

// artifactBaseCSS is the wrapper's document baseline: the document ROOT
// font-size — 14px, mirroring the app's html{font-size:14px} root. The frame
// is a standalone document: without this pin every rem in the kit resolves
// against the browser's 16px default and the artifact renders ~30% larger
// than the chat prose it answers (drift-pinned against frontend/src/index.css
// by TestArtifactRootFontSizeMatchesFrontend). Plus no browser default
// margins, the theme canvas/text colors, and the system font stack (the
// fragment conventions keep fonts system-level; the fragment's own styles
// override freely).
const artifactBaseCSS = `html{font-size:14px;max-width:var(--artifact-visible-width,100%)}` + "\n" +
	`*,*::before,*::after{box-sizing:border-box}` + "\n" +
	`body{margin:0;padding:clamp(10px,4%,24px);overflow-wrap:anywhere;background:var(--canvas);color:var(--text);font-family:system-ui,-apple-system,"Segoe UI",sans-serif}`

// artifactBridgeScript is the postMessage bridge — our code, identical for
// every artifact, the only script the wrapper itself runs. It reports the
// document's height to the parent (the fragment cannot be trusted to size
// itself, and non-cooperating fragments must still render correctly): the
// height message {v: 1, type: 'height', px} clamped to 64..2000 px (the
// protocol's clamp), batched through requestAnimationFrame, re-measured on
// DOM mutations, resizes, and element resizes. The parent validates the
// sender (event.source === iframe.contentWindow) and applies the clamp again
// — everything the frame sends is untrusted data. The fragment's own export
// button posts its messages directly (the generation prompt teaches the
// shape); the bridge never relays or interprets them.
//
// The height comes from the CONTENT boxes, never from
// documentElement.scrollHeight alone: the app-wide UI scale is a CSS `zoom`
// on the app's <html>, and WebKit propagates it into the frame as an
// inherited zoom, making the root element's clientHeight — and so
// scrollHeight's viewport floor — zoom-scaled while the parent applies the
// reported value as an unzoomed CSS iframe height. A value floored by that
// viewport therefore grows by the zoom factor on every resize cycle until the
// 2000 px clamp (at UI scale > 100% — e.g. 125% drove an 1184 px artifact
// step by step to the 2000 px clamp, leaving hundreds of pixels of empty
// canvas below it). body/root offset
// heights and the body's bounding rect are CSS-px and content-driven;
// scrollHeight still contributes when it genuinely exceeds the viewport floor
// (real overflow outside the body box).
const artifactBridgeScript = `(function () {
  'use strict';
  var MIN_HEIGHT = 64, MAX_HEIGHT = 2000;
  var queued = false;
  var viewport = window.visualViewport;
  var root = document.documentElement;
  function fitWidth() {
    // CSS zoom on the parent can make WebKit lay out the document wider
    // than it paints. Cap the layout without interfering with pinch zoom.
    var width = viewport && viewport.scale === 1 ? Math.floor(viewport.width) : 0;
    if (width > 0 && width < root.clientWidth) {
      root.style.setProperty('--artifact-visible-width', width + 'px');
    } else {
      root.style.removeProperty('--artifact-visible-width');
    }
  }
  function contentHeight() {
    // Content boxes are CSS-px and content-driven; the root's scrollHeight
    // carries a zoom-scaled viewport floor under WebKit's inherited zoom.
    var body = document.body;
    var height = root.offsetHeight;
    if (body) {
      height = Math.max(height, body.offsetHeight, body.scrollHeight,
        body.getBoundingClientRect().height);
    }
    if (root.scrollHeight > root.clientHeight) {
      height = Math.max(height, root.scrollHeight);
    }
    return height;
  }
  function post() {
    queued = false;
    fitWidth();
    var height = contentHeight();
    if (!isFinite(height) || height <= 0) { return; }
    height = Math.max(MIN_HEIGHT, Math.min(MAX_HEIGHT, Math.ceil(height)));
    try {
      window.parent.postMessage({ v: 1, type: 'height', px: height }, '*');
    } catch (e) { /* the parent validates the sender; delivery is best-effort */ }
  }
  function schedule() {
    if (queued) { return; }
    queued = true;
    if (window.requestAnimationFrame) {
      window.requestAnimationFrame(post);
    } else {
      window.setTimeout(post, 16);
    }
  }
  schedule();
  window.addEventListener('resize', schedule);
  if (viewport) { viewport.addEventListener('resize', schedule); }
  if (window.ResizeObserver) {
    new ResizeObserver(schedule).observe(root);
  }
  if (window.MutationObserver) {
    new MutationObserver(schedule).observe(document.documentElement, {
      childList: true, subtree: true, characterData: true
    });
  }
})();`
