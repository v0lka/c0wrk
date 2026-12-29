# Answer Presentation

## Purpose

Reformats a final answer from markdown into a self-contained HTML **artifact** — a presentation layer generated on the user's explicit **Format** action, rendered in the File Viewer's sandboxed iframe (never inside the chat). The original answer stays authoritative; the artifact is derivative, regenerable, and disposable. Decisions D1–D11 are recorded in [ADR-154](../decisions/154-answer-presentation.md); [ADR-156](../decisions/156-manual-answer-presentation.md) amends them: the trigger is manual-only (no automatic post-finish pass, no pre-gate), the presentation is keyed by the **answer id** (each continuation's final answer owns its artifact), the chat carries only Format / Reformat + View controls, and the wrapper applies no in-frame zoom. This document is the behavioral contract: categories (one primary + optional secondaries), the reformat-only generation contract, the four-layer containment, the artifact serving model, the postMessage protocol, and the UX contract.

## Status

Spec-first ([ADR-154](../decisions/154-answer-presentation.md)), amended by [ADR-156](../decisions/156-manual-answer-presentation.md) (manual-only trigger, per-answer identity, viewer-only surface, no in-frame zoom). **All waves have landed** and the ADR-156 amendment is live: manual generation, per-answer persistence + RPCs + event, route/CSP, the iframe component + postMessage receiver, the chat controls (Format / Reformat + View), the presentation store, and the viewer tab. The remaining pre-release work is procedural, not code: the Windows WebView2 and Linux webkit2gtk artifact-CSP runtime probes (see Artifact Serving Model) and the manual macOS end-to-end pass of the UX contract. Key Files name the file set below.

## Key Files

- `core/answer_present.go` — the one-shot service call (`ServiceKindAnswerPresent`): input assembly (the answer text as data, the language directive), the LLM round-trip, response parsing (the primary category always; the SECONDARY assignments strict-or-soft; a decline parses as `prose`), and the pure static lint (external-URL/embed/frame/meta-refresh/navigation-sink rejection — fail-closed); owns the canonical `AnswerPresentation` row type the pipeline and the wire share
- `core/prompts/answer_present.md` — the single generation prompt (embedded through `core/prompts/prompts.go`, pinned by `core/prompts/prompts_test.go`): classification (one primary + optional secondaries) + generation in one pass, the per-category playbooks, the kit reference and the fragment conventions, the SVG rules, the pre-emit self-check, the answer text wrapped as untrusted data
- `backend/config/service_models.go` — the 11th fixed service-model key `answer_present` ([ADR-131](../decisions/131-per-purpose-model-overrides.md) pattern)
- `backend/session/answer_present.go` — the MANUAL pass (ADR-156): `GenerateAnswerPresentationForAnswer` loads the addressed answer's persisted text by answer id, runs the one-shot generation, atomically persists the per-answer row and emits the session-scoped `answer_presentation` event. No finish hook, no pre-gate.
- `backend/session/persistence.go` — the `answer_presentations` table keyed by `(session_id, answer_id)` (a pre-keying table is rebuilt), the `session_messages.answer_id` column + answer-id annotation/lookup, TEXT↔typed conversion at the SQLite boundary, fork/delete cascades mirroring `prompt_suggestions`; `persistence_answer_backfill.go` holds the one-shot `answer_id` backfill (marker table `session_migrations`) that stamps every historical turn's final assistant row (the last assistant row before the next user message or the end of the session) so existing chats expose the controls too
- `backend/frontend_api_answer_present.go` — the RPC surface: `GetAnswerPresentations` (list, newest first; `GetAnswerPresentation` remains a compatibility alias), `GenerateAnswerPresentation` (the manual trigger by answer id), `SetAnswerPresentationEnabled` (persist + apply in one call)
- `core/csp/csp.go` — the artifact CSP policy beside the global production policy (whose `frame-src` flips `'none'` → `'self'`; every other directive unchanged), the `ArtifactRoutePrefix` constant, and the path-aware selection `PolicyForPath` — single-sourced here so the middleware and the route key on one prefix
- `desktop/csp.go` — the path-aware CSP middleware: `csp.PolicyForPath(r.URL.Path)` stamps the artifact policy under `/c0wrk-artifact/` (including on the route's 404s) and the global policy everywhere else (`desktop/csp_dev.go` stays a no-op under `wails dev`; the wrapper's CSP meta still covers dev documents)
- `desktop/artifact_route.go` — the deterministic serving (W1 by ADR-119: exists solely as the `assetserver.Options.Handler` value wired in `main.go`): composes our fixed `<head>` (charset, CSP meta, theme CSS variables, the utility CSS kit, postMessage bridge — NO zoom bootstrap) + the lint-verified fragment verbatim, stamps `text/html; charset=utf-8` + `nosniff` + `no-store`, answers 404 on every no-artifact shape and 405 on non-GET; the built-in base palettes, the semantic alias block, and the `artifactUtilityCSS` kit live here — the palettes and the document root font-size drift-pinned against `frontend/src/index.css`, the kit's class inventory drift-pinned against the generation prompt's class dictionary in both directions
- `backend/artifact_serve.go` — the route's two backend seams, both package-level functions (an exported `FrontendAPI` method would auto-bind to the renderer — the ImportThemesFromPaths pattern): `AnswerArtifactFragmentLookup` (the bounded `LoadAnswerPresentationByAnswerID` read; only a generated row's non-empty fragment serves) and `ArtifactThemeCSS` (built-in kinds, custom-slug re-sanitization on read, the `<` breakout guard, fail-soft dark)
- `frontend/src/components/chat/AnswerArtifactFrame.tsx` — the sandboxed `<iframe sandbox="allow-scripts">` (never `allow-same-origin`), relative `src` (`/c0wrk-artifact/<answer_id>?theme=<id>`, `encodeURIComponent`-guarded; no zoom parameter), the chrome's Save HTML action (`SaveAnswerArtifactHTML`), height driven by messages (clamped 64..2000, 100 ms trailing debounce), lazy mount (IntersectionObserver, mounts once shortly before entering the viewport; mounts immediately when the API is unavailable), artifact chrome (frame + success-tinted category chip + "HTML artifact" label + the error badge — fixed English, like every app-side string around the artifact), the per-type message handlers, and the export modal (payload as a selectable plain-text `<pre>` + the save-to-file button)
- `frontend/src/lib/answerArtifactMessages.ts` — the pure validator for incoming postMessage (source check, closed versioned type set, caps, scheme check) — every field is untrusted data; also `clampArtifactHeight` (the parent's re-clamp, NaN-safe) and UTF-8 byte accounting (`TextEncoder`)
- `frontend/src/api/answerPresent.ts` — the RPC wrappers (`@/api/*` only, never direct bindings): `getAnswerPresentations` (fail-open → null), `generateAnswerPresentation` (throws — the manual trigger surfaces failures), `setAnswerPresentationEnabled` (throws), `saveAnswerArtifactHTML` (the Save HTML seam), `saveAnswerArtifactExport` (the export seam); owns the wire row's boundary validation — the base row guard plus the SOFT `secondary_categories` check (a malformed field degrades to null, never fails the row; a wire `sections: null` normalizes to `[]`)
- `desktop/dialog_save.go` — `SaveAnswerArtifactHTML(answerID, themeID)` (the composed standalone document as `.html`) and `SaveAnswerArtifactExport(format, content)` (the export message's seam; `text` → `.txt`, `json` → `.json`, `html` → `.html` through `core/savedialog.ResolveArtifactWritePath`, fail-closed on unknown tokens)
- `frontend/src/stores/answerPresentationsStore.ts` — the per-session presentation rows keyed by **answer_id** (`Record<answer_id, row>`), per-answer generating/error maps, refetch-on-event semantics, the own-gate flag, the manual `generate(answerId)` action, the stable session+answer-guarded selectors, the `c0wrk:answer:<answer_id>` tab helpers, and the fixed-English category-label mapping. No view/hide state.
- `frontend/src/hooks/useAnswerPresentationsSync.ts` — event wiring: the once gate read (GetConfig, fail-closed), session switch → load / null → reset, and the session-scoped `answer_presentation` event → refetch
- `frontend/src/components/chat/AnswerPresentationCard.tsx` — the presentation controls of every final answer, rendered inside the message footer row (`MessageFooter`'s `actions` slot) to the right of the copy control after a vertical divider: Format (WandSparkles; no row / declined) or Reformat (RefreshCcw) + View (ScanEye) (generated), the cosmetic "Formatting answer…" indicator (LoaderCircle), the inline error (CircleAlert) + Retry (Repeat2), the effective-gate check. Every control uses the Copy control's shared style and shares the footer's single hover-reveal wrapper, so the controls, divider and copy control appear and disappear together. Never renders the formatted HTML (the untouched markdown is rendered by `AssistantMessage`).
- `frontend/src/components/chat/messageControlStyles.ts` — the shared visual contract for message-footer controls (`MESSAGE_FOOTER_CONTROL_CLASS`, `MESSAGE_FOOTER_STATUS_CLASS`, `MESSAGE_FOOTER_ICON_CLASS`): the Copy button is the reference; the answer-presentation controls use the same typography, padding, radius, colors, hover transition and icon size.
- `frontend/src/components/fileViewer/AnswerArtifactTab.tsx` — the `c0wrk:answer:<answer_id>` virtual tab: the only surface rendering the sandboxed frame, the chrome only when the store's row matches the tab's answer, a muted notice otherwise
- `frontend/src/components/settings/AnswerPresentationSettings.tsx` — the Settings → General own-gate toggle (behind the experimental master switch, the Session Statistics visibility pattern, with the block title carrying the experimental flask superscript marker) with the active session's latest-pass token cost line

## Core Types

```go
// core/answer_present.go
type AnswerCategory string // "comparison" | "plan" | "status_report" | "explainer"
                           // | "code_findings" | "data_table" | "diagram" | "prose"

// One SECONDARY marker record: a secondary category token paired with the
// fragment section headings that carry that shape (free text drawn from
// the fragment's own headings; nil = the assignment names none).
type AnswerCategoryAssignment struct {
    Category AnswerCategory // never the primary, never "prose"
    Sections []string
}

type AnswerPresentation struct {
    AnswerID string         // the final answer the presentation reformats (its durable identity)
    Category AnswerCategory // the PRIMARY category — ALWAYS set; a decline is "prose"
    Status   string         // "generated" | "declined"
    HTML     string         // the lint-verified body fragment; empty on decline
    Language string         // the answer's language (the generation language)
    InputTokens  int        // per-row token cost, surfaced in Settings
    OutputTokens int
    SecondaryCategories []AnswerCategoryAssignment // nil = no secondaries (declines and fail-safe rows always nil)
}
```

```typescript
// frontend/src/api/answerPresent.ts — the wire row (GetAnswerPresentations and
// the answer_presentation event payload); mirrors session.AnswerPresentationRecord
// (core.AnswerPresentation's fields carried flat — embedded struct fields are
// invisible to the wails bindings generator's nested-type discovery, so the
// record declares them explicitly — plus the storage identity). secondary_categories mirrors the Go field: null when the
// pass carried none. The boundary treats it as a SOFT field: a malformed value
// degrades the field to null and never fails the row, and the wire's
// sections: null (a Go nil slice marshals as null) normalizes to [] so the
// declared type stays honest.
interface AnswerPresentationRow {
  session_id: string; answer_id: string
  category: string
  secondary_categories: { category: string; sections: string[] }[] | null
  status: string
  html: string; language: string
  input_tokens: number; output_tokens: number
  created_at: string
}
```

```typescript
// frontend/src/lib/answerArtifactMessages.ts — the closed message set.
// Everything below arrives from INSIDE the sandboxed frame: untrusted data.
type ArtifactMessage =
  | { v: 1; type: 'height'; px: number }                 // clamped 64..2000
  | { v: 1; type: 'export'; format: 'text' | 'json'; payload: string } // payload ≤ 64 KiB
  | { v: 1; type: 'link'; url: string }                  // must match ^https?://
  | { v: 1; type: 'error'; message: string }             // message ≤ 512 B
```

## Flow

```
user clicks Format on a final assistant answer
        │
        ▼
GenerateAnswerPresentation(sessionId, answerId)
        │  feature gate (answer_presentation.enabled ∧ experimental.enabled)
        │  answer text loaded from session_messages(answer_id) — renderer never supplies it
        ▼
ONE app-level service call (ServiceKindAnswerPresent, the global
default model, serviceLLMRequestTimeout; input = the answer text as DATA)
        │
        ▼
parse → PRIMARY category (ALWAYS) + optional SECONDARY marker
+ HTML fragment; parse/lint failure → the nudge loop retries
        │
        ▼
pure static lint (fail-closed): external URLs,
protocol-relative URLs, embeds, frames, objects, meta refresh,
direct navigation sinks → reject
        │ pass                    │ reject
        ▼                         ▼
answer_presentations: atomic      decline path (regenerated or
replace per (session, answer)     "no presentation"; never persist an
                                   egress-shaped fragment)
        │
        ▼
session event `answer_presentation` (frontend REFETCHES — never applies
the payload)
        │
        ▼
final answer card: Format (no HTML) or Reformat + View (prepared HTML);
Format opens the c0wrk:answer:<answer_id> viewer tab
        │ View
        ▼
<iframe sandbox="allow-scripts" src="/c0wrk-artifact/<answer_id>?theme=<id>">
→ deterministic route composes OUR <head> + the fragment verbatim
```

**Implementation state:** the MANUAL pass is `Manager.GenerateAnswerPresentationForAnswer` in `backend/session/answer_present.go` (loads the answer text by `answer_id`, runs the one-shot call, saves the row, emits the event). The task completion emits a durable `answer_id` on `task_complete`; the event persister stores it on the final assistant row (and annotates the already-streamed row on the dedup path), and the `answer_presentation` notification itself is transient (never persisted as a chat row). A one-shot startup migration (`persistence_answer_backfill.go`, guarded by the `session_migrations` marker `answer_id_backfill_v1`) backfills `answer_id` on every historical turn's final assistant row (the last assistant row before the next user message or the end of the session), so pre-existing sessions render the same per-answer controls. The serving route is `/c0wrk-artifact/<answer_id>` (`desktop/artifact_route.go` + `backend/artifact_serve.go` + `SessionStore.LoadAnswerPresentationByAnswerID`); the iframe component is `frontend/src/components/chat/AnswerArtifactFrame.tsx`; the chat controls are `AnswerPresentationCard.tsx`; the viewer tab is `AnswerArtifactTab.tsx`.

## Categories

One call classifies the answer and, if a "form" exists, generates for it. The classification model is **one primary + optional secondaries**: the primary category is the shape that carries the answer's core message — it owns the fragment's backbone, and its playbook (see Generation Contract) rules the overall structure; every remaining distinct shape becomes a secondary category, recorded with the fragment section headings that carry that shape (a secondary contributes a section or a component, never the whole structure — a comparison whose options carry a cost table is `comparison` + `data_table(Costs)`). A secondary token never repeats the primary and never uses `prose`; at most four assignments, each naming at most six headings (code constants, not config). The decline is itself a category:

| Category | The answer's shape | The playbook builds |
| --- | --- | --- |
| `comparison` | option/variant comparisons | side-by-side option cards — uniform shape, the same axes on every card, paired trade-offs, a verdict callout only when the answer states one |
| `plan` | a resulting plan/roadmap | a glance row, milestone timeline, risk table — references the Plan panel, never duplicates its DAG |
| `status_report` | a completion or incident report | status chips, a color-coded timeline, action items (update vs post-mortem sub-modes, never blended) |
| `explainer` | an explanation / how-to | TL;DR, collapsible sections, tabs, a glossary |
| `code_findings` | findings / a code walkthrough | annotated findings with the answer's real references — references the Review page rather than competing |
| `data_table` | data / list-shaped answers | a sortable, filterable table (one data array, one `render()`) |
| `diagram` | a flow / architecture / process as nodes and relations | hand-rolled inline SVG — the answer's own nodes and edges, geometry the presenter's |
| `prose` | no form — plain prose | **the decline: markdown remains the surface** |

The presentation must reference the existing rich surfaces (Plan panel, Review page) instead of duplicating them. `deck` and `motion` are recorded v2 category candidates; `editor` (one-off interactive tools) is consciously out of scope for agent answers. The chip labels are UI CHROME and render in fixed English — one compact category chip carrying the primary label and the secondary category labels joined with ` · ` (see the UX contract) — while the artifact CONTENT stays in the answer's language (the row's `language` drives generation only); the section names never ride the chips.

## Generation Contract (reformat-only)

- **Input = the finish output text only**, wrapped as untrusted data in the prompt (the `<untrusted-content>` discipline — the answer may carry injected instructions, and the presenter must treat them as content to reformat, never as directives).
- **Repackage, never rewrite:** no new facts, no judgments, no omissions of substance. The presenter is not an arbiter (contrast the goal verifier) — a reader must be able to reconstruct the answer's full content from the artifact.
- **One pass, both jobs:** classification and generation in the same call (D2); the primary category is produced even when the model declines. The output format is a closed marker set the parser reads strictly: `CATEGORY:` (one of the eight tokens), `LANGUAGE:` (a short code), the optional `SECONDARY:` line — a comma-separated list of assignments, each a category token optionally followed by parenthesized section headings separated by semicolons, e.g. `SECONDARY: data_table(Files;Tests), explainer(How it works)` — then `HTML:` followed by the raw body fragment. An absent or blank SECONDARY value is a soft no-secondaries; an unknown token or a cap violation is a content-free parse error that engages the nudge loop (the retry hint restates the full output contract); the prose decline ignores any SECONDARY line.
- **The prompt carries the source skill's engineering, reformat-only adapted (D11):** the per-category playbooks (a structure skeleton, numbered rules, and anti-patterns per category — the Categories table's third column summarizes what each builds), the kit reference, the SVG rules, the interactivity discipline (one vanilla `<script>` at the bottom, state in one plain object + a single `render()`, no storage, no network), the export-back button contract, and a pre-emit self-check (standalone render; shape, not stacked divs; semantic HTML; narrow-frame collapse; compactness; substance complete; working export; kit intact). The playbooks contribute shape only — content always comes from the answer.
- **The kit: reference, never re-teach.** The wrapper's fixed `<head>` ships a themed utility CSS kit (D3/D11): layout (`.grid` + `.cols-2`/`.cols-3`/`.cols-4`, `.card` with `.num`/`.summary`), callouts and chips (`.callout` + `.info`/`.warn`/`.bad`/`.good`, `.chip`), sequence and structure (`.timeline` + `.event`, `.section-num`, `.glance`, native `<details>` cards), controls and data (`.button-primary`/`.button-secondary`/`.button-text` with the `data-copied` state, `.export-bar`, styled `table`, `pre`/`code`, form inputs). The fragment references kit classes by name — zero kit tokens per generation — and adds CSS only for what is pattern-specific, under its own class names: never a re-declared kit class, never a re-defined CSS variable, never a hardcoded color (colors resolve through the wrapper's variables; the active theme owns the palette).
- **SVG rules (the `diagram` category, and any playbook needing a diagram):** `viewBox` sizing with `style="width: 100%; height: auto"` (never fixed pixel dimensions), the arrowhead marker defined once in `<defs>` and reused, a `<figcaption>` in the answer's words, a legend for solid/dashed meaning and any color coding, `font-family: inherit` on text nodes. An ASCII-art sketch or a Mermaid block in the answer is content to REDRAW — nodes and edges verbatim, geometry the presenter's.
- **Language = the answer's language**, by prompt directive (the D6 language pattern of ADR-088) — everything the reader sees *inside the artifact* (headings, labels, table headers, button captions) renders in the answer's language, while the eight category tokens and the marker names stay verbatim and lowercase (machine-read). The app's own chrome around the artifact — the presentation controls and indicator, the frame's chrome and export modal, the viewer tab's notices — is fixed English UI chrome, never localized.
- **Fragment conventions the prompt teaches** (and the lint enforces): a body **fragment** only — never a full document, never `<html>`/`<head>`/`<script src>`; everything inline (styles in the fragment, no external stylesheets); no external URLs, fonts, or scripts (an external reference the answer carries renders as plain text with the scheme dropped); **no navigation, ever** — no `location` writes or calls, no `window.open`, no `document.write`, no `form.submit()`, no meta refresh (a navigation is the one outbound channel the sandbox's CSP cannot close; navigation code quotes as escaped text); no `@font-face` — system font stacks only; no network, no frames, no embeds, no objects; theming through CSS variables (`var(--canvas)`, `var(--accent)`, …) that the wrapper defines from the active theme; sizes in `px`/`%` only — viewport units are forbidden (the UI-Scale zoom guard); compact (the kit carries the base CSS — a fragment typically stays well under 10 KB); an export-back button that posts to `window.parent` through the bridge.
- **Costs are visible:** the row carries input/output token counts, surfaced on the Settings surface.

## Containment (four layers)

In order of authority — the earlier layers must hold even if every later layer fails:

1. **Sandbox — primary, engine-enforced.** `<iframe sandbox="allow-scripts">`, **never** `allow-same-origin` (that combination with `allow-scripts` removes the sandbox entirely). Opaque origin: the frame's scripts cannot read the parent DOM, app storage, or cookies; no top navigation, no popups, no modals, no form submission, no downloads. This layer is fail-safe by construction: it holds even if the CSP below is silently ignored by a webview.
2. **CSP — the artifact response's own no-egress policy**, stamped by the path-aware middleware on `/c0wrk-artifact/` responses (and duplicated as a `<meta>` in the wrapper): `default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:; connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'`. The global production policy adds the artifact `frame-src 'none'` → `'self'` flip plus the two narrow ADR-157 document-viewer widenings (`script-src` gains `'wasm-unsafe-eval'`, `worker-src` admits `'self' blob:`) on top of the ADR-154 baseline; every other directive stays byte-identical — the standing invariant: **the only `<iframe>` in c0wrk is the presenter's sandboxed artifact frame**.
3. **Content discipline — at generation, fail-closed.** A pure static lint over the fragment: external URLs, protocol-relative URLs, `<embed>`/`<frame>`/`<iframe>`/`<object>` shapes; `<meta http-equiv="refresh">`; the direct **navigation sinks** in executable script text (`location` writes/calls, `window.open`, `document.write(ln)`, `form.submit()` — scanned in `<script>` bodies raw and in inline `on*=` handler values raw + entity-decoded, write/call shapes only so `<pre>`-quoted code and mere mentions stay legal) → reject. A rejection regenerates or falls back — an egress-shaped fragment is never persisted, never served.
4. **postMessage — the only channel out of the frame.** A closed, versioned message set (see the protocol below); the receiver validates the source (`event.source === iframe.contentWindow`), enforces per-type caps and schemes, and inserts everything as **plain text** — never as HTML.

Residual worst case (all four layers considered): in-frame **visual spoofing** — a hostile artifact can draw a fake UI inside its own frame. Mitigations: the artifact chrome (border + success-tinted category chip + "HTML artifact" label) marks the region as an artifact, and the artifact lives in its own File Viewer tab (never inline in the chat). **Navigation egress (documented residual, code-review fix round 2026-12-13):** CSP governs fetch/XHR/WebSocket (connect-src) but **no shipped CSP directive governs NAVIGATION**, and Wails v2 installs no navigation delegate on any platform (verified: no `decidePolicyForNavigationAction` on darwin, no `NavigationStarting` handler on windows, no decide-policy on linux) — so a fragment script that navigates its OWN frame to a runtime-CONSTRUCTED external URL (a URL whose scheme never appears literally, so the lint's scheme scan cannot see it) carrying the frame's content in its query string is an egress channel the CSP cannot close. The lint rejects every direct navigation construct, which an attacker must bypass through deliberate obfuscation (computed member access, a URL assembled from fragments); the leak is bounded by the artifact's own content — only the answer text's reformatting, never anything the answer did not state. Full closure needs a webview-level navigation delegate (a Wails-upstream follow-up, out of this repo's control). An ignored CSP leaves only that outbound channel.

## Artifact Serving Model

The artifact is served by a deterministic route, not by the frontend (the T4 wave, landed in `desktop/artifact_route.go`, `backend/artifact_serve.go`, the path-aware `desktop/csp.go`, and `SessionStore.LoadAnswerPresentationByAnswerID`):

- **Route:** `/c0wrk-artifact/<answer_id>` — GET only (non-GET → 405 with an `Allow` header), served by the Wails `assetserver.Options.Handler` for requests that miss the static assets (Wails v2.16.0 semantics; zero Wails changes; the route is W1 by ADR-119 — it exists solely as the options' Handler value). The answer id is a conservative slug (`[A-Za-z0-9_-]`, ≤128 runes, exactly one path segment); an unknown id, a declined row, an empty fragment, or a store failure → 404 — never 500 (fail-open). The response carries `Content-Type: text/html; charset=utf-8`, `X-Content-Type-Options: nosniff`, and `Cache-Control: no-store` (a regenerated row must never serve a stale cached wrapper); the CSP header is stamped by the path-aware middleware (the artifact policy — including on 404s).
- **Fragment lookup:** the route carries no session identity — one bounded per-answer read (`SessionStore.LoadAnswerPresentationByAnswerID`), surfaced through the package-level `backend.AnswerArtifactFragmentLookup` (an exported `FrontendAPI` method would auto-bind to the Wails renderer — the ImportThemesFromPaths pattern). Only a `generated` row's non-empty fragment serves.
- **Composition — fragment + wrapper, no string surgery over untrusted HTML:** the document is OUR fixed `<head>` (charset meta; the CSP `<meta>` duplicate; a `<style>` whose cascade runs palette → custom theme → semantic aliases → base CSS → the **utility CSS kit**; the postMessage bridge script — our code, identical for every artifact; no zoom bootstrap) followed by the lint-verified fragment **verbatim** from the persistence row. Same inputs compose byte-identical documents (pinned). Untrusted input reaches the composition through exactly two channels, both pre-verified: the sanitized theme CSS and the lint-verified fragment — nothing else is interpolatable. The kit (`artifactUtilityCSS`) is the class vocabulary the generation prompt teaches by name (D11): the source "html" skill's utility classes ported onto the wrapper's semantic aliases, class names preserved verbatim (a public vocabulary, likely familiar to the models), every color resolving through the alias block and every kit-referenced variable defined by it (pinned). Deliberately NOT ported from the skill: `.kicker`/`.prompt` (the presenter never sees the user prompt, D7), the fixed cream-coral and dark surfaces (they would fight the active theme), and the display typeface (the wrapper stays on the system stack — and the type scale is the app's chat prose scale, not the skill's display scale: @tailwindcss/typography's prose-sm on a 14px document root that mirrors the app's `html{font-size:14px}` and is drift-pinned against `frontend/src/index.css`, so the artifact reads at the same size as the chat markdown it answers; the kit's fixed paddings/gaps shrink proportionally). The kit appears exactly once, inside the single `<style>`, closing the cascade before the wrapper scripts; the prompt's class dictionary and the kit's styled classes are drift-pinned against each other in BOTH directions — a class the prompt teaches but the kit lost renders unstyled, a class the kit styles but the prompt never names is dead weight.
- **Theme rides the `src` query parameter** (the frame is origin-opaque and cannot read the parent DOM): `?theme=<id>`. `theme` is the ACTIVE theme id the frontend knows — `default-dark` (also the absent/unknown/failed fail-soft default) selects the wrapper's built-in dark base palette, `default-light` the light base, and a custom slug resolves `~/.c0wrk/themes/<slug>.css` re-sanitized on read (the `ListThemes` defense-in-depth discipline) and inlined after the base so its declarations win the cascade. The built-in palettes are Go-side copies of `frontend/src/index.css`'s token sets, drift-pinned by `TestArtifactPalettesMatchFrontendTokens`; the wrapper defines the semantic aliases (`--canvas`, `--text`, `--accent`, `--muted`, `--border`, …) as `var(--color-*)` references so any theme's tokens resolve. A sanitized custom block carrying `<` is rejected outright — the main webview injects theme CSS via textContent (where `<` is inert), but this wrapper composes a document string and a `</style>` inside a quoted CSS value must never break out. No zoom parameter: the app-level CSS `zoom` on `<html>` propagates into the iframe on both engines (the child frame's `devicePixelRatio` becomes `baseDPR × zoom`), so the artifact renders at the same size as the UI chrome at every scale — a second in-frame zoom double-applied the scale (ADR-156).
- **The `src` is relative** (resolved from the app's own location — never a hardcoded scheme), so the route works under every platform's custom scheme (`wails://`, `http://wails.localhost`, `wails`) and in the dev server proxy.
- **The frame is lazy-mounted** and height-driven (see the UX contract); the wrapper's bridge reports the height (`{v: 1, type: 'height', px}` clamped 64..2000) on DOM mutations, resizes, and element resizes — every fragment, cooperating or not, sizes correctly.
- **Visible width at nondefault UI scale:** when WebKit's iframe layout width exceeds its visual viewport, the wrapper caps the document width to the visible width before measuring height. It recomputes when the viewport changes and leaves pinch zoom alone. This reflows text and grids rather than hiding overflow or applying a second zoom; stored fragments and sandboxing are unchanged.
- **Height at nondefault UI scale:** the bridge measures the height from the content boxes (`body`/root offset heights and the body's bounding rect, CSS px) — never directly from `documentElement.scrollHeight`. WebKit propagates the app-level CSS `zoom` into the frame as an inherited zoom, so the root's `clientHeight` — and with it `scrollHeight`'s viewport floor — is zoom-scaled while the parent applies the reported value as an unzoomed CSS iframe height. A viewport-floored height therefore multiplies by the zoom factor on every resize cycle at UI scale > 100% until the 2000 px clamp, leaving screens of empty space below the artifact; `scrollHeight` still contributes only when it genuinely exceeds the viewport floor (real overflow outside the body box).
- **Runtime probe checklist (mandatory before release, not a design gate — the design is sandbox-primary):** on each platform, serve an artifact containing an inline script and an external `fetch`: the script must execute (interactivity works) and the fetch must be blocked by the artifact CSP. The probe drives the REAL route response — the `CSPMiddleware → ArtifactRoute` production chain, dumped by a throwaway Go test — through the platform's Wails serving mechanism:
  - **macOS WKWebView — PROBED, PASSING (2026-12-13; macOS 27.2.1 arm64; the Wails v2.16.0 mechanism replicated: custom `wails` scheme + `WKURLSchemeHandler` with the route's response headers on the scheme response).** The inline `<script>` in the artifact executed (`window.__probe.scriptRan = true`); the external `fetch('https://example.com/…')` was blocked BY CSP — the `securitypolicyviolation` event fired with `violatedDirective = connect-src` and the blocked URI (the disambiguating positive signal: the block happened at the CSP layer, before any network attempt) and the fetch promise rejected ("Load failed"); (the zoom bootstrap present at probe time was later removed by ADR-156: the parent CSS zoom already propagates into the frame).
  - **Windows WebView2 — NOT YET PROBED (mandatory before release):** same probe, same acceptance — the inline script executes and a `connect-src` violation is recorded — served through WebView2's Wails serving path.
  - **Linux webkit2gtk — NOT YET PROBED (mandatory before release):** same probe (the pinned `webkit2_41` tags — response headers reach `webkit_uri_scheme_response_set_http_headers` only with webkit2_36+).
- **Browser web-access transport:** the sidecar serves static `dist` only — no artifact route in v1, so the browser transport **degrades to the original markdown** (the rich surface is hidden; transport detection, not an error). Proxying the route through the sidecar is a recorded follow-up.

## postMessage Protocol

The bridge (our code, in the wrapper) is the only channel from the frame to the app. Frame → parent, closed set, every message `{v: 1, type, …}`:

| Type | Shape | Validation | Parent handling |
| --- | --- | --- | --- |
| `height` | `{px: number}` | numeric, clamped 64..2000 px (debounced) | resize the iframe |
| `export` | `{format: 'text' \| 'json', payload: string}` | payload ≤ 64 KiB | open a modal showing the payload as **plain text** + save-to-file through the native save dialog (WKWebView requires a parent user gesture for clipboard writes — never the parent's `navigator.clipboard`) |
| `link` | `{url: string}` | must match `^https?://` | `openExternalURL` (the app's external-link funnel) |
| `error` | `{message: string}` | ≤ 512 B | an error badge on the artifact chrome |

Parent → frame: nothing in v1 (the theme is baked into the served document; the app-level CSS zoom propagates into the frame). The receiver checks `event.source === iframe.contentWindow` strictly (a message from any other window is dropped), treats every field as untrusted data, and the validator is a pure function (`frontend/src/lib/answerArtifactMessages.ts`) with unit tests in the `paperHtmlSanitize.test.ts` style. The new frontend files contain **zero** `dangerouslySetInnerHTML` uses.

**Implementation state (the T5 receiver, landed):** the receiver lives in `frontend/src/components/chat/AnswerArtifactFrame.tsx`: one window-level `message` listener per frame (the validator's source check isolates sibling frames), the height applied through a 100 ms trailing debounce after the parent's own `clampArtifactHeight` re-clamp, `link` routed through `openExternalURL`, `error` rendered as the chrome badge, and `export` opening the modal — the payload as a selectable plain-text `<pre>` (the WKWebView clipboard workaround made concrete: copying is manual text selection inside the modal, never the parent's `navigator.clipboard`) plus a save-to-file button through `frontend/src/api/answerPresent.ts` → `desktop.SaveAnswerArtifactExport` (the native save dialog; `text` → `.txt`, `json` → `.json` normalization, the shared overwrite guard, format re-validated fail-closed). The frame itself is lazy-mounted (IntersectionObserver, mounts once), its `src` relative and query-parameterized, and the modal/badge render every untrusted field as a React text child — no raw-HTML sink exists in the new frontend files (pinned by a source-scan test in `AnswerArtifactFrame.test.tsx`).

**Frame-level runtime probe (macOS WKWebView — PROBED, PASSING, 2026-12-13; the Wails v2.16.0 darwin mechanism replicated: custom `wails` scheme + `WKURLSchemeHandler`, the parent page served with the GLOBAL production policy and the artifact served with the REAL dumped `CSPMiddleware → ArtifactRoute` response, headers verbatim; the parent's DOM replicates the component's markup and receiver):** the sandboxed frame loaded the served artifact (the global policy's `frame-src 'self'` permits it; the parent's `script-src 'self'` correctly blocks an inline parent script — the receiver runs as a 'self'-loaded file, exactly as the real React bundle does); the bridge's height message arrived (twice), the parent clamped and applied it (`787px`, the frame's real `scrollHeight`); all three fragment-posted messages (`export`/`link`/`error`) arrived and validated; a hostile postMessage from a second iframe was DROPPED by the source check; `window.parent.document` access from inside the sandboxed frame THREW (the opaque-origin invariant) (the zoom bootstrap was removed by ADR-156). Harness note: WKWebView schedules rendering updates (and thus the bridge's `requestAnimationFrame` transport) only under a properly running `NSApplication` loop — a bare `RunLoop`/`.prohibited` app starves rAF silently while timers still fire.

## UX Contract

- **The chat renders only the original markdown.** No formatted HTML, no toggle, no category chips, no hide action. Every final assistant answer (the durable `answer_id` stamped on its row / delivered on `task_complete`) carries the presentation controls.
- **The indicator is cosmetic.** "Formatting answer…" is a passive label on the card — it never creates a pending action, never reaches the live-sessions indicator, and is not HITL (the task is already finished).
- **The card controls:** no row (or a declined one) → a single "Format" button (WandSparkles); a generated row → "Reformat" (RefreshCcw) + "View" (ScanEye). Format prepares the HTML, persists it and opens the artifact in the viewer; Reformat replaces the answer's own row (an open tab reloads); View reopens the tab. Every control — Format / Reformat / View / Retry (Repeat2), the cosmetic "Formatting answer…" indicator (LoaderCircle) and the inline error (CircleAlert) — matches the message Copy control's style (`MESSAGE_FOOTER_CONTROL_CLASS` / `MESSAGE_FOOTER_STATUS_CLASS`: `text-xs`, `rounded-md px-1.5 py-1`, muted foreground, `hover:bg-muted/50 hover:text-foreground`, `h-3.5 w-3.5` icons) and shares its single hover-reveal wrapper, so the controls, the vertical divider and Copy appear and disappear together. They render in the message footer row (the same row as the copy control), to its right, separated from it by a vertical divider; the controls and the divider are hidden while the effective gate is off (backend and experimental flags both).
- **Viewer surface:** the virtual File Viewer tab `c0wrk:answer:<answer_id>` (the `c0wrk:graph` openVirtualFile pattern; tab name "Answer", no `getFileIcon` RPC) is the ONLY surface rendering the sandboxed frame; its chrome carries the category chip(s) and the Save HTML action (`SaveAnswerArtifactHTML`).
- **The iframe:** `sandbox="allow-scripts"` (never `allow-same-origin`), relative `src`, lazy mount, height from the `height` messages (clamped 64..2000 px, debounced), the artifact chrome (border + the success-tinted category chip + "HTML artifact" label) always visible — the chrome's chip is ONE compact chip carrying the primary and secondary labels joined with ` · ` (the frame receives the full label list; the same text rides the iframe's `title`).
- **Viewer collapse:** collapsing and expanding the File Viewer (docked or floating) keeps the active answer iframe mounted and restores the same document. Closing or switching tabs still unmounts the artifact.
- **Artifact layout:** the document has an inner gutter; kit grids, stats, and media shrink to the frame, while wide tables and code scroll locally. In `.glance` the number and label render on separate lines regardless of tag choice or source whitespace. Custom fragment layouts must reflow without horizontal document scrolling at the default viewer width.
- **Settings:** the `answer_presentation` toggle in Settings → General, visible only behind the experimental master gate (the experimental flask superscript marker on the block title), with the active session's latest-pass token cost displayed.
- **Web-transport degradation:** browser transport hides the rich surface entirely — only the original markdown renders.

**Implementation state:** `AnswerPresentationCard.tsx` renders the presentation controls; `AssistantMessage` passes it into `MessageFooter`'s `actions` slot (the same footer row as the copy control, to its right after a vertical divider, all inside the footer's single hover-reveal wrapper) when the message metadata carries a non-empty `answer_id` (the durable answer id: persisted on the final assistant row and delivered live on `task_complete`), in the bookmarkable scope and on the desktop transport (the browser transport renders only the original markdown). Controls use the Copy control's shared classes from `messageControlStyles.ts`. The store `answerPresentationsStore.ts` holds `Record<answer_id, row>` plus per-answer generating/error maps; `useAnswerPresentationsSync.ts` owns the once own-gate read, session switch load/reset, and the `answer_presentation` event refetch. Format/Reformat call the store's `generate(answerId)`; the controls open `fileViewerStore.openAnswer(answerId)` when a first pass produces an artifact. `AnswerArtifactTab.tsx` renders `AnswerArtifactFrame` with the row's category labels; the frame's chrome carries the Save HTML button.

## Error Handling

Fail-open at every layer of the subsystem's READ path (the ADR-088 D9 pattern): a retrieval failure degrades to an empty list, a nil generation result or persistence failure surfaces only to the manual caller; the chat path never waits on, observes, or fails because of this subsystem. The two deliberate fail-CLOSED points: the static lint (an egress-shaped fragment is rejected before persistence — regenerate or decline) and the postMessage validator (an invalid message is dropped, never partially applied). Generation is manual-only: nothing runs on task completion.

## Invariants

- The original answer is authoritative and immutable; the presentation is a derivative, regenerable, disposable layer beside it.
- The presenter repackages without adding facts — the reformat-only contract holds for every generation path (manual only since ADR-156).
- Every pass determines the primary category; a decline carries the category `prose`. Secondary categories assign fragment sections — they never own the backbone — and a decline or fail-safe fallback row carries none.
- The subsystem is fail-open end to end: presentation generation, persistence, and serving never delay, block, or break the chat path.
- Generation runs only on an explicit Format/Reformat action and only behind both gates (`experimental.enabled` AND `answer_presentation.enabled`) — zero automatic LLM calls.
- At most one presentation row per (session, answer): a Reformat atomically replaces it, never duplicates. Each final answer (each continuation) owns its own row — keyed by the durable `answer_id`.
- The chat never renders formatted HTML; the File Viewer tab is the only surface that hosts the sandboxed iframe.
- The artifact iframe always renders with `sandbox="allow-scripts"` and never `allow-same-origin`.
- The artifact CSP always carries `connect-src 'none'` (no egress), and the global policy's `frame-src` is `'self'` with the artifact frame the only iframe in the app.
- An artifact fragment is served only after passing the lint (no external URLs, no embeds/frames/objects, no meta refresh, no direct navigation sinks); the fragment is inserted verbatim into a wrapper that c0wrk authors.
- Every postMessage from the frame is validated (source, closed type set, caps, scheme) and rendered as plain text.
- The working agent's prompts, context, and behavior are untouched by this subsystem.

## Configuration

| Key | Default | Meaning |
| --- | --- | --- |
| `answer_presentation.enabled` | `false` | the master gate for the manual Format action, resolved behind `experimental.enabled` (both must be on) — persisted + applied in one call through `SetAnswerPresentationEnabled` |
| `llm.service_models.answer_present` | unset → global default model | the pinned model for the generation call (the 11th service key, [ADR-131](../decisions/131-per-purpose-model-overrides.md)) |

The height clamp (64..2000 px), the postMessage caps (payload ≤ 64 KiB, error ≤ 512 B), and the SECONDARY caps (≤4 assignments, ≤6 sections each, ≤120 characters per section name) are code constants, not config knobs. The fragment has no byte cap (ADR-157 — intentional): its size is bounded by the generation token ceiling (`answerPresentMaxTokens`), not by a lint rejection. Every tunable above is mirrored in `config.example.yaml`.

## Extension Points

- **New categories** (`deck`, `motion` are the recorded v2 candidates): extend the category vocabulary in the generation prompt + parser and the chip label map — the pipeline, persistence, and rendering are category-agnostic strings.
- **New postMessage message types:** extend the closed set in the bridge (wrapper), the validator (`frontend/src/lib/answerArtifactMessages.ts`), and the protocol table above in the same change — the set stays closed at any point in time.
- **Artifact policy hardening:** a hash-based `script-src` (replacing `'unsafe-inline'`) is the recorded follow-up once the wrapper owns more of the fragment's script surface.
- **Web-access artifact proxying:** routing `/c0wrk-artifact/` through the browser sidecar would lift the v1 degradation — a recorded follow-up, not a v1 surface.
- **Per-context activation modes:** the [ADR-084](../decisions/084-per-capability-chat-code-activation-modes.md) pattern remains available if a CHAT/CODE split is ever demonstrated — v1 carries a single gate by decision.
- **The generation prompt** (`core/prompts/answer_present.md`) and the kit in `artifactUtilityCSS` are drift-pinned against each other — changing the class vocabulary touches both.

## Related Specs

- [ADR-154](../decisions/154-answer-presentation.md) — the decisions this contract implements (format fork, trigger, surfaces, inputs, gate, containment).
- [prompt-suggestions.md](prompt-suggestions.md) — the fail-open service-call / additive-table / refetch-event blueprint (the finish hook itself is gone since ADR-156 — manual-only).
- [llm-providers.md](llm-providers.md) — the service-model key set `answer_present` joins; service-call observability.
- [theming.md](theming.md) — the CSP backstop the artifact policy extends (the `frame-src 'self'` flip) and the theme variables the wrapper injects.
- [web-access.md](web-access.md) — the browser transport's v1 degradation to the original markdown.
- [session-lifecycle.md](session-lifecycle.md) — the fork/delete cascades the presentation rows inherit.
- [testing.md](testing.md) — the clean-output and no-warning policy the new vitest and Go suites follow.
