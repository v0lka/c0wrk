# User Font Selection (UI + Monospace Families and Smoothing)

## Role

Defines the Appearance-tab **Fonts** settings: the user picks the app's UI (sans) and monospaced font families — typed freely, chosen from the session's system-font detection, or picked from the families installed on the host — plus a font-smoothing (anti-aliasing) mode for each scope, and the exact mechanism that carries the choices into the webview as `@theme` token overrides and `-webkit-font-smoothing` variables ([ADR-078](../../decisions/078-user-font-selection.md), [ADR-079](../../decisions/079-font-smoothing-selection.md)); the desktop's own configuration survives as *candidate discovery* feeding a `Use system` shortcut, not as a mode.

## Key Files

- `backend/frontend_api_system.go` — the `GetSystemFonts` RPC (`SystemFontsResponse{UIFamily, MonoFamily}`) and the `ListFontFamilies(monospace bool)` RPC (`FontFamiliesResponse{Available, Families}`); every "not detected / not available" outcome is the zero response plus a Debug log, never an error
- `backend/systemfont.go` — platform-neutral core: `parseGnomeFontName` (strips GVariant quoting, the trailing point size, trailing Pango style keywords; passes the macOS/Windows final family names through unchanged) and the untagged mono fallback resolution — `familyOrFallback` + the `windowsConsoleMonoFamily` constant ("Consolas", the documented console default)
- `backend/systemfont_linux.go` / `backend/systemfont_darwin.go` / `backend/systemfont_windows.go` / `backend/systemfont_other.go` — desktop detection readers: Linux reads `org.gnome.desktop.interface` `font-name` + `monospace-font-name` via `gsettings` (3 s per key); macOS resolves `kCTFontUIFontSystem` / `kCTFontUIFontUserFixedPitch` through CoreText (cgo, in-process, CF lifecycle closed inside the C helper); Windows reads the `SPI_GETNONCLIENTMETRICS` message font plus the `HKCU\Console` `FaceName` console face (Consolas fallback); `!linux && !darwin && !windows` stub
- `backend/fontlist.go` + `backend/fontlist_linux.go` / `backend/fontlist_darwin.go` / `backend/fontlist_windows.go` / `backend/fontlist_other.go` — installed-family enumeration per OS (fontconfig `fc-list`, CoreText, GDI `EnumFontFamiliesExW`) through the shared `parseFontFamilies` / `fontFamiliesFromEntries` post-processing (comma-alias split, case-insensitive keep-first dedupe, case-insensitive sort) — detailed in [../../domains/fonts.md](../../domains/fonts.md)
- `backend/frontend_api.go` — the `readSystemFontsFn` / `listFontFamiliesFn` test seams on `FrontendAPI` (nil in production → the platform readers run), mirroring `readProcessRSSFn`
- `frontend/src/api/fonts.ts` — RPC wrappers with boundary validation (`isSystemFontsResponse` / `isFontFamiliesResponse` type guards) and `sanitizeFontName` (strip quotes/control chars, `MAX_FONT_NAME_LENGTH` cap); "not detected" maps to `null` / `[]` without logging
- `frontend/src/hooks/useSystemFonts.ts` — App-root detector: fetch on mount, retry on `backend:ready`, latch on any definitive answer; feeds `setDetectedFonts` only
- `frontend/src/stores/fontStore.ts` — the store: persisted `uiFontFamily`/`monoFontFamily`/`uiFontSmoothing`/`monoFontSmoothing` + session `detectedUIFamily`/`detectedMonoFamily`, `applyFontsToDocument`, `normalizeFamily`, `smoothingToCss`, `removeOrphanSystemFontKey`; persistence under `c0wrk-fonts`
- `frontend/src/lib/fonts.ts` — `FONT_SANS_STACK` / `FONT_MONO_STACK` (mirrors of the index.css `@theme` stacks) and `composeFontFamily(family, stack)` (double-quoted family prepended to the stock stack)
- `frontend/src/main.tsx` — pre-paint `applyFontsToDocument` re-apply + the one-shot `removeOrphanSystemFontKey` retirement of the replaced store's key
- `frontend/src/App.tsx` — mounts `useSystemFonts()` once at the app root (works in every app phase)
- `frontend/src/components/settings/FontSettings.tsx` — the Appearance-tab block: four `StringCombobox`es (a family picker and a smoothing picker per scope, one 2×2 grid) + the `Use system` button
- `frontend/src/components/settings/SettingsModal.tsx` — mounts `FontSettings` on the Appearance tab
- `frontend/src/components/terminal/Terminal.tsx` — consumes the mono choice live (`composeFontFamily` into the xterm constructor at mount; `term.options.fontFamily` + re-fit on change)
- `frontend/src/lib/cmTheme.ts` / `frontend/src/lib/cmChatTheme.ts` — the CodeMirror themes resolve their content font through `var(--font-mono)` / `var(--font-sans)` (no baked stack)
- `frontend/src/components/fileViewer/CodeMirrorFileViewer.tsx`, `frontend/src/components/fileViewer/MiniCodeMirrorField.tsx`, `frontend/src/hooks/useChatEditor.ts` — CM hosts; reconfigure the theme compartment on the font choice to force a height re-measure
- `frontend/src/index.css` — the `@theme` block defining `--font-sans`/`--font-mono`, and the font-smoothing rules consuming the store's `--font-smoothing-*` variables (see [CSS delivery](#css-delivery-theme-token-override) and [Font smoothing](#font-smoothing-anti-aliasing))

## Behavior

### Detection RPC contract

`GetSystemFonts() SystemFontsResponse` on `*backend.FrontendAPI` (wire shape `{ui_family: string, mono_family: string}`):

- An **empty string is "not detected"** — there is no availability flag. Every undetectable-desktop outcome (unsupported-platform stub, no `gsettings` in PATH, schema absent on KDE/bare WM, reader error) is the zero response `{ui_family: "", mono_family: ""}`; unavailability is a normal answer, not an RPC failure.
- **Linux** execs `gsettings get org.gnome.desktop.interface <font-name|monospace-font-name>` (compile-time constant argv) under a 3 s per-key timeout, so a wedged settings daemon can never hang the RPC. Both keys live in one schema — a missing binary/schema takes both down together.
- **macOS** resolves both families in one in-process CoreText call: `CTFontCreateUIFontForLanguage` for `kCTFontUIFontSystem` (the system interface font) and `kCTFontUIFontUserFixedPitch` (the fixed-pitch default, Menlo), family names via `CTFontCopyFamilyName`. The whole CoreFoundation Create/Copy lifecycle (the fonts, the copied family names) closes inside the C helper — Go never holds a CF reference. The system-ui family surfaces as the hidden dot-prefixed CoreText name (`.AppleSystemUIFont`; the spelling varies across macOS builds, so only non-emptiness is pinned by the live test).
- **Windows** reads the UI family from the non-client metrics — `SystemParametersInfoW(SPI_GETNONCLIENTMETRICS)` → `lfMessageFont.LfFaceName`, the face Windows itself uses for UI text (Segoe UI on a default box) — and the mono family from the per-user console face `HKCU\Console` `FaceName` (the face conhost and Windows Terminal seed their defaults from), in-process, no argv at all. An absent, empty or unreadable console value falls back to the documented console default `windowsConsoleMonoFamily` ("Consolas") through the untagged `familyOrFallback` resolution, so the mono family is always resolved on a working box.
- The values are read once per app launch, on every supported platform. On Linux each raw Pango description (`'Noto Sans 11'`, `'DejaVu Sans Mono Bold 10'`) is parsed **independently** by `parseGnomeFontName`: strips single or double GVariant quoting, then trailing size tokens (plain decimal, at most one dot — `strconv.ParseFloat` is avoided so `1e3`/`+11` are never over-stripped), then Pango style keywords (`Bold`/`Italic`/`Oblique`/`Light`/`Regular`/`Medium`/`Heavy`/`Thin`, only while a family token remains below). On macOS and Windows the readers return **final family names**, which carry no Pango size/style suffix — the same parser passes them through unchanged, so the reader output and the wire families are identical by construction. An empty survivor empties **only its own family** — the other family still crosses the wire.
- On macOS and Windows both families resolve together or not at all — a failing mechanism takes the whole detection down, mirroring the one-schema Linux rule; the Windows mono fallback is the one stay-resolved value inside that rule (it keeps the mono side populated whenever the UI read succeeds).
- A reader error is logged at Debug only (nil-guarded logger). A desktop-side font change is picked up on the next launch — there is no live propagation into a running webview; the UI says so.
- **Risk — `.AppleSystemUIFont` degradation**: the macOS UI detection offers the hidden dot-prefixed system family; a webview that refuses hidden family names in CSS font stacks fails to resolve it, and the applied value degrades to the stock sans stack — `composeFontFamily` always prepends the family to the full stock stack, so the fallback is the default typeface, never a bare serif. The detection stays truthful: it reports exactly what CoreText resolved.
- **Risk — Consolas fallback**: on a Windows box whose registry carries no console face AND where Consolas itself is absent (e.g. a stripped-down Server Core), the mono detection offers a family nothing resolves; the same stack fallback absorbs it. The fallback trades that rare cosmetic miss for a never-empty mono family.

### Installed-family enumeration

`ListFontFamilies(monospace bool) FontFamiliesResponse` (wire shape `{available: boolean, families: string[]}`): `monospace=false` enumerates every installed family (the interface picker's data source), `monospace=true` narrows the listing to the families the platform tags as fixed-pitch — fontconfig's `:mono` pattern on Linux, CoreText's `kCTFontTraitMonoSpace` trait on macOS, GDI's `FIXED_PITCH` bit on Windows — and the narrowed list is always a subset of the full listing. `available` describes the **mechanism**, not the result — a successful enumeration on a fontless system is `available: true` with `[]`; every reader error (unsupported-platform stub, missing binary, probe failure/timeout) is `{available: false, families: []}`. Aliases are split on commas, trimmed, deduplicated case-insensitively keeping the first spelling, sorted case-insensitively; `families` is never `null`. The full per-OS pipeline is specified in [../../domains/fonts.md](../../domains/fonts.md).

### Frontend boundary

`frontend/src/api/fonts.ts` is the only path to the RPCs (components never import `wailsjs` directly):

- Type guards validate the wire; malformed data raises `TypeError` (nothing half-shaped enters stores).
- `sanitizeFontName` strips the shared unsafe character set (`stripUnsafeFontNameChars` in `lib/fonts.ts`: double quotes, backslashes, control characters) and caps at `MAX_FONT_NAME_LENGTH` (100) — the raw values come from OS font metadata and must be safe to embed into CSS font stacks and combobox options; entries that sanitize to nothing are dropped. The store (`normalizeFamily`) and typed input (`normalizeTyped`) run the same helper, so all three boundaries normalize identically by construction.
- `getSystemFonts` maps an empty wire family to `null`; `listFontFamilies(monospace)` forwards the flag verbatim and maps `available=false` to `[]` — both without logging (normal outcomes). Backend/runtime errors are logged via `logger.error` and re-thrown.

### Detection wiring

`useSystemFonts` (mounted once in `App.tsx`) fetches on mount and retries on the global `backend:ready` event — the mount request can arrive before the backend is ready (splash phase). A failure never latches (the one-shot `backend:ready` emission is never consumed by a doomed attempt); a `backend:ready` arriving while a fetch is in flight is remembered and replayed once it settles; **any** successful answer latches for the effect's lifetime — a `null` detection (empty wire values) is definitive, retrying it cannot change the outcome. Success feeds `fontStore.setDetectedFonts(ui, mono)` — one atomic `set`, one store notification — and **never touches `<html>`**: what renders is decided solely by the persisted chosen families, so a late detection cannot repaint text.

### Store and persistence

`fontStore` (persistence under `c0wrk-fonts`, `version: 2`, identity `migrate` — v2 appended the smoothing fields, so a v1 payload shallow-merges over the `''` defaults and no value migration runs):

- `uiFontFamily` / `monoFontFamily: string | null`, `uiFontSmoothing` / `monoFontSmoothing: FontSmoothingSetting` (`''` = Not set) — the user's choices; the **only persisted fields** (`partialize`). `null` = c0wrk's default stack, left untouched on `<html>`; `''` = the webview's own smoothing, no property written.
- `detectedUIFamily` / `detectedMonoFamily: string | null` — the session detections; never persisted (a stale detection would survive a system-side font change) and never applied by themselves — they are candidates the settings offer.
- Every family action calls `applyFontsToDocument` **before** `set` — the effect on `<html>` is immediate; there is no apply/save step anywhere in the UI.
- `normalizeFamily` canonicalizes before storage: the shared unsafe character set stripped (`stripUnsafeFontNameChars` in `lib/fonts.ts` — double quotes, backslashes, control characters; the value is interpolated into a double-quoted CSS token, and untrusted input must never carry any of them), trimmed, empty → back to `null`.
- `main.tsx` re-applies both choices pre-paint (before React renders) for FOUC-free startup, and calls `removeOrphanSystemFontKey` once: the replaced follow-system-font store's boolean payload under `c0wrk-follow-system-font` has no successor in the chosen-family model, so the key is retired, not migrated.

### CSS delivery (`@theme` token override)

`applyFontsToDocument(overrides: FontOverrides)` writes the inline custom properties `--font-sans` / `--font-mono` on `document.documentElement` — the **exact `@theme` token names** of `frontend/src/index.css` (`--font-sans` feeds the Tailwind `font-sans` utility and the preflight `html` base; `--font-mono` feeds `font-mono`). An inline declaration on `<html>` beats the `:root` theme rule for the same element in the cascade, so **no `index.css` change is involved**. Each value is `composeFontFamily(family, stack)`: the family as one double-quoted CSS token (multi-word names stay one token) prepended to the stock stack — a missing user font degrades to the stock stack, never to a bare serif default. A `null` family `removeProperty`s the override and the stock stack returns byte-identical. The icon font (`--font-icon`, SauceCodePro NF) is outside the mechanism. No-op without `document`; idempotent.

Only the family is carried — never a size or weight: c0wrk owns its type scale (14px base + the UI Scale setting, see [ui-scale.md](ui-scale.md)) and applies weight/slant through CSS.

### Font smoothing (anti-aliasing)

Each scope carries a smoothing knob over the non-standard `-webkit-font-smoothing` property — the only CSS-level anti-aliasing lever a webview exposes; a webview that ignores it renders the knob as a no-op, never a breakage. `FontSmoothingSetting` is `''` (Not set — the webview default stands, nothing is written), `none` (aliased edges), `grayscale`, or `subpixel`; `smoothingToCss` is the single mapping onto the CSS values (`none` / `antialiased` / `subpixel-antialiased`), and unrecognized persisted values collapse to Not set.

- `applyFontsToDocument` writes the modes as the inline custom properties `--font-smoothing-sans` / `--font-smoothing-mono` on `<html>` — removed for Not set — always together with the two family properties: the four-property set is written or removed on every call, so a partial apply can never reset an untouched knob.
- index.css consumes them: a `:root` rule carries `-webkit-font-smoothing: var(--font-smoothing-sans, auto)` document-wide, and a monospace-surface rule list — `code`, `pre`, `.xterm`, `.cm-viewer-container` — overrides with `var(--font-smoothing-mono, auto)`. The chat autocomplete tooltip is a sans (UI-font) surface: it has no rule of its own and inherits the `:root` sans mode. The `:root` selector is deliberate: the type-scale guard brace-matches the **first** top-level `html {` to exempt the root font-size, and an earlier `html {` would swallow that exemption. An absent variable resolves to the `auto` fallback, which is exactly Not set.
- The scopes are independent: the mono mode reaches only the monospace surfaces — inline code and code blocks (preflight/prose mono), the CodeMirror viewer and mini fields, the terminal's DOM-rendered text; the chat input (`.cm-chat-container`, a sans surface) and its body-level autocomplete tooltip follow only the sans knob.
- The terminal renders through xterm's DOM renderer (no canvas/webgl addon is mounted), so the mono knob reaches its text. Smoothing changes glyph rendering only, never advance widths — no re-fit or re-measure accompanies a smoothing change.

### Settings UI

`FontSettings` renders on the Appearance tab: a "Fonts" header, a **`Use system`** outline button, four `StringCombobox`es in one 2×2 grid — *Interface font* / *Monospace font* on the first row, *Interface smoothing* / *Monospace smoothing* directly under them — over `fontStore`, plus a muted caption. Mechanics:

- The family comboboxes are **free-text**: offer order is `Default` (the `null` sentinel, mapped back before it reaches the store), then the session-detected family, the current custom value (always present so the choice stays visible/re-pickable), then the installed families. Typed input is normalized like the store (`normalizeTyped` — the shared `stripUnsafeFontNameChars` + trim) so a nothing-left input reverts inside the combobox instead of round-tripping a value the store would collapse to `null`.
- The `Default` name is **reserved by the sentinel**: a real installed or detected family literally named `Default` is filtered from every offer source — the bare string IS the committed value, so offering it would silently reset the stack instead of applying the family. The sentinel wins the word; the (vanishingly rare) real carrier stays unoffered, and typed input keeps the one documented meaning ("reset").
- The bundled Nerd Font webfont needs **no picker entry**: the `SauceCodePro NF` family leads the mono stack itself (`--font-mono` / the `FONT_MONO_STACK` mirror), so every monospace surface — the terminal, code blocks, the CodeMirror viewer — resolves Nerd Font glyphs (starship, eza, git status decorations) by default, uniform app-wide. A picked family composes in FRONT of that stack: it renders the text, and the leading NF entry only catches the glyphs it lacks (per-glyph fallback). The webfont is invisible to the platform enumerators (fontconfig, CoreText, GDI — it is a CSS `@font-face`, not an installed font), so enumeration never offers it, and neither picker does.
- The smoothing comboboxes are **select-only** (`StringCombobox` `editable: false` — a read-only input whose dropdown is the sole input; even a synthetic/autofill `input` event is ignored in this mode): the options are exactly `Not set`, `None (aliased)`, `Grayscale`, `Subpixel (LCD)` — labels mapped to/from the store's `FontSmoothingSetting` inside the component, since free text is meaningless for an enum.
- Each smoothing option label is styled with its own `-webkit-font-smoothing` value through `itemStyle` — the same previews-itself contract as the font pickers; `Not set` carries no style, because it stands for "nothing written".
- The two pickers enumerate independently and fail-soft: the interface combobox loads every installed family (`listFontFamilies(false)`), the monospace combobox loads only the platform-fixed-pitch families (`listFontFamilies(true)`) — a mono-only failure must not empty the interface list. A detection or current value outside the enumeration is still offered.
- **Preview**: every option label — and the current value in the closed field — renders in its own typeface, through `StringCombobox`'s `itemStyle`/`inputStyle` hooks fed by `composeFontFamily`: `Default` previews the stock stack it stands for; a family name is prepended to its picker's stock stack (sans for the interface picker, mono for the monospace picker, so a missing family degrades within its picker's context). No raw `fontFamily` literal appears in component code — the call form the type-scale guard requires.
- The block **always renders** — choosing a family works on every OS; where detection/enumeration come up empty the dropdown simply offers Default (+ current) and typed input carries the rest.
- `Use system` applies what was detected — both families when the desktop reported both, the one it did otherwise — and stays disabled until at least one family is detected (it has nothing to do without a detection).
- The caption lists what was found (`interface: X, monospace: Y`) or reports `System fonts not detected on this desktop.`; a second muted line states that desktop-side font changes apply after restarting c0wrk.
- `listFontFamilies` runs twice per mount (once per flag); a failure (already logged at the api boundary) degrades that picker to the reduced option set — the block keeps working, nothing is surfaced.

### Terminal consumption

`Terminal.tsx` subscribes to `monoFontFamily` (primitive, referentially stable) and derives the xterm font with the same `composeFontFamily` — bare `FONT_MONO_STACK` with `null`, `"Family", <stack>` with a choice. The constructor reads a render-phase ref (a font switch never restarts the session); a live effect assigns only `term.options.fontFamily` and the fit is re-scheduled, because the new family changes cell metrics while the container box is unchanged.

The terminal's chain carries the Nerd Font family **by default**: `FONT_MONO_STACK` leads with the bundled `SauceCodePro NF` (the `--font-icon` `@font-face` document family, invisible to the platform enumerators), so a default-install terminal resolves Nerd Font glyphs (starship, eza, git status decorations) — and the same leading entry keeps every other monospace surface (code blocks, the CodeMirror viewer) uniform with it. A picked family composes in front of that stack, so it renders the text while the NF entry only catches the glyphs it lacks (per-glyph fallback); the default (`null`) is exactly `FONT_MONO_STACK`.

### CodeMirror consumption

All CodeMirror surfaces read the font from the CSS custom properties, not from a baked stack: `createOneDarkCMTheme` styles `.cm-content` with `font-family: var(--font-mono)` (the file viewer's code/markdown-source view and every `MiniCodeMirrorField` — plan fields and other editable mini-fields), and `createChatEditorTheme` styles the chat input's `.cm-scroller` with `font-family: var(--font-sans)`. The fonts therefore ride the same cascade as every other DOM element — the inline override on `<html>` moves them the moment the store commits, with no per-surface plumbing and no theme rebuild.

The chat input's autocomplete tooltip (the `/` mention and `@` file suggestions) is UI chrome for the same editor — and the one surface where a global stylesheet rule cannot win. `@codemirror/autocomplete`'s baseTheme styles the same elements with editor-scoped selectors (`.ͼbase .cm-tooltip.cm-tooltip-autocomplete > ul`, specificity (0,3,1)+) that beat anything in index.css; a global rule there is dead code and the hints silently render in CM's own literal `monospace` family, ignoring both picks. The tooltip's surface rules therefore live in `createChatEditorTheme` (`cmChatTheme.ts`): CodeMirror mirrors the chat editor's theme class onto the tooltip's body-level wrapper (tooltips({parent})), so theme entries tie baseTheme on specificity and win on mount order — the same channel that overrides the base `.cm-scroller` font. The list carries `font-family: var(--font-sans)`, `font-size: var(--text-xs)` and a 480px cap (both the `/` and `@` lists open upward over the chat history); the container rides the popover skin with the shared shadow-md elevation; rows carry the popover colors, a pointer-hover tint (`muted/50`) that leaves the keyboard-selected row stronger, and the 30% popover-foreground description tint for the three description-carrying kinds; matched-text/detail accents follow. index.css keeps only the uncontested accents: the item labels' weight/color, the `/-mention` markdown-pane host (`.cm-mention-tooltip-host`), the custom-scrollbar look for the tooltip list, and the nerd-font item icons on `--font-icon`. The live cascade winner — theme over baseTheme — is asserted by `frontend/src/test/cmTooltipCascade.test.ts`, which resolves (specificity, document order) over every rule matching the mounted tooltip; `cmChatTheme.test.ts` pins the mounted rule text.

Because CodeMirror measures line heights lazily, each host still reconfigures its theme compartment when its choice changes (`CodeMirrorFileViewer`/`MiniCodeMirrorField` key the reconfigure on `monoFontFamily`, `useChatEditor` on `uiFontFamily`): the reconfigure forces a redraw so the new metrics are measured before they are used. The theme factories take no font parameter — the reconfigure exists purely as a measurement flush, and the var carries the value.

The xterm terminal stays the one literal-stack consumer: it measures glyphs on canvas, where `var()` does not resolve (see above).

## Boundaries

- **Families only.** No point size, no style tokens cross the boundary — in either direction.
- **Smoothing is best-effort by nature.** `-webkit-font-smoothing` is the only in-app lever; a webview that defers to the OS/fontconfig rendering configuration renders the knob as a no-op. c0wrk never writes fontconfig, gsettings, or webview configuration.
- **Detection/enumeration are per-OS readers; the feature is not.** Linux (GNOME gsettings, fontconfig), macOS (CoreText) and Windows (user32 metrics, console registry, GDI) implement the readers; every other platform reports "not detected / unavailable" while the settings remain fully usable (typed + Default).
- **Restart to pick up desktop changes.** Detection is read once per launch; the UI says so.
- **Legacy key retired, not migrated.** A `c0wrk-follow-system-font` user returns to the default typeface — a boolean maps to no family ([ADR-078](../../decisions/078-user-font-selection.md)).
- **No live repaint from detection.** Detections are stored candidates only; `<html>` moves exclusively through the chosen-family actions.

## Error Handling

- **Probe unavailable/error (backend)** → zero/empty response + Debug log (nil-guarded); the UI degrades (no detections → `Use system` disabled; no enumeration → reduced dropdown). Never an RPC error, never user-visible noise.
- **Unparsable gsettings value** → that family's wire field is empty; the other family is unaffected. (Linux-only: the macOS/Windows readers return final family names that always parse.)
- **Malformed wire data (frontend)** → `TypeError` from the type guards; nothing half-shaped enters stores.
- **Unsanitary font name** → the shared `stripUnsafeFontNameChars` (quotes, backslashes, control characters) strips it at all three boundaries (api/fonts, store, typed input) and `MAX_FONT_NAME_LENGTH` caps it; empty survivors are dropped.
- **Unrecognized persisted smoothing** → collapsed to Not set on the next apply; nothing arbitrary ever reaches a CSS value.
- **RPC/runtime failure** → logged at the `api/fonts` boundary and re-thrown; `useSystemFonts` keeps the `backend:ready` retry path armed (no latch on failure) and the document keeps whatever it already had; the settings dropdown degrades to Default + current.
- **No DOM** → `applyFontsToDocument` is a no-op; **storage failure** → `removeOrphanSystemFontKey` swallows (privacy modes — cleanup is best-effort).

## Invariants

- The chosen families live only in `fontStore`; their sole projection onto the document is the inline `--font-sans`/`--font-mono` pair on `<html>`, written by `applyFontsToDocument` (idempotent, no-op without a document, applied before every `set`).
- The persisted payload contains exactly `{uiFontFamily, monoFontFamily, uiFontSmoothing, monoFontSmoothing}` under `c0wrk-fonts` v2; detections are session state and are never persisted.
- Every `applyFontsToDocument` call writes or removes the family and smoothing properties as one four-property set — a partial apply never resets an untouched knob.
- `GetSystemFonts` and `ListFontFamilies` never fail to the renderer: unavailability is the zero/empty response plus a Debug log.
- The macOS detection's CoreFoundation lifecycle closes inside the C helper — every Create/Copy reference (the resolved fonts, the copied family names) is released before the call returns, so Go never holds a CF reference (the same rule the CoreText enumeration reader follows).
- The Windows mono resolution always lands on a family: the `HKCU\Console` `FaceName` value or the `windowsConsoleMonoFamily` fallback — an empty or failed registry read by itself never yields an empty mono field.
- The macOS and Windows readers return final family names, and `parseGnomeFontName` passes them through unchanged (pinned by the untagged pass-through table), so the wire families equal the reader output by construction.
- On macOS and Windows both detection families resolve together or not at all — a reader error is always the whole-detection zero response, never a partial one.
- Nothing user- or model-controlled reaches a detection probe: the Linux argv is compile-time constants under a 3 s per-key bound; the macOS and Windows readers are in-process framework/registry calls with no argv at all.
- A stored family never contains `"`, `\` or a control character and is non-empty (`normalizeFamily` runs the shared `stripUnsafeFontNameChars`); an applied value always leads with one double-quoted family followed by the stock stack, or the property is absent.
- `null` (or no choice) ⇒ no inline `--font-sans`/`--font-mono` on `<html>` ⇒ rendered fonts byte-identical to a build without the feature; `''` smoothing ⇒ no `--font-smoothing-*` on `<html>` ⇒ rendering identical to a build without the feature. The mono knob's sole projection is the monospace-surface rule list — sans surfaces are unreachable from it.
- Detection never repaints: only `setUIFontFamily`/`setMonoFontFamily` (and `Use system` through them) move the document.
- The monospace picker offers exactly the platform's fixed-pitch families (`fc-list :mono` / CoreText `kCTFontTraitMonoSpace` / GDI `FIXED_PITCH`); the interface picker offers every installed family; the two enumerations are independent — one failing never empties the other. The bundled Nerd Font family is never offered (it leads the mono stack unconditionally). The `Default` string is reserved by the reset sentinel: a real family of that name is filtered from every offer source.
- Every font preview (dropdown labels and the closed field's value) goes through `composeFontFamily` via `StringCombobox`'s `itemStyle`/`inputStyle`; no component carries a raw `fontFamily` literal (pinned by the type-scale guard's shape rule and the FontSettings/StringCombobox tests).
- No CodeMirror theme bakes a literal font stack — `.cm-content`/`.cm-scroller` carry the `--font-*` vars (pinned by `cmTheme.test.ts` / `cmChatTheme.test.ts` against the mounted stylesheet), and the CM hosts reconfigure on the font choice (pinned by the MiniCodeMirrorField wiring test).
- The `--font-icon` token (`SauceCodePro NF` for file-tree icons) and the type scale (14px base + UI Scale) are never written by the font mechanism in any state. The same icon family LEADS the stock `--font-mono` stack (the index.css `@theme` token and the `FONT_MONO_STACK` mirror, kept in sync): every monospace surface — the terminal included — resolves Nerd Font glyphs by default, and a user pick only composes in front of it, never displacing the glyph-fallback entry.

## Extension Points

- **Another desktop environment / platform detection** (e.g. KDE): add a build-tagged reader following `backend/systemfont_linux.go` (exec'd probe: argv as compile-time constants, bounded timeout, error = "unavailable") or `backend/systemfont_darwin.go` / `backend/systemfont_windows.go` (in-process framework/registry reads, final family names) behind the same `readSystemFonts` name — nothing else changes.
- **Another enumeration source**: implement `listFontFamilies` per platform behind the same seam (current readers: fontconfig, CoreText, GDI); the RPC, guards, and UI are source-agnostic.
- **New persisted fields** in `fontStore`: bump `version` and implement `migrate` (the store carries the convention comment).
- **Live desktop-font following** would need a new trigger around the existing fetch path — the read-once-per-launch contract and the restart caveat in the UI text change together.

## Related Specs

- [../../decisions/079-font-smoothing-selection.md](../../decisions/079-font-smoothing-selection.md) — the smoothing decision: the CSS lever, per-surface scoping, and the best-effort stance
- [../../decisions/078-user-font-selection.md](../../decisions/078-user-font-selection.md) — the five decisions this feature implements
- [../../domains/fonts.md](../../domains/fonts.md) — the installed-family enumeration pipeline behind `ListFontFamilies` (what is installed — different question from what the desktop configured)
- [stores.md](stores.md) — `fontStore` in the store catalog
- [ui-scale.md](ui-scale.md) — owns the type scale this feature deliberately does not touch (14px base + zoom)
- [README.md](README.md) — frontend architecture overview
- [../../contracts/desktop-frontend.md](../../contracts/desktop-frontend.md) — the `GetSystemFonts` / `ListFontFamilies` RPC surface (binding regenerated on the next `wails build`/`wails dev`)
