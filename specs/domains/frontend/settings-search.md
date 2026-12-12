# Settings-Window Search

## Role

The search box above the Settings modal's tab navigation that narrows the whole dialog — the nav triggers and the content blocks — to the settings surfaces whose title or description the query reaches, via a static corpus of settings units matched by a pure client-side core whose filters intersect with, and never override, every functional visibility gate.

## Key Files

- `frontend/src/lib/settingsSearch.ts` — the pure matching core. `SettingsSearchUnit` (`id` / `tab` / `title` / `description` / optional `gates`) and `SettingsSearchFlags` (`experimentalEnabled`, `webTransport`, `autonomyModeSilent`, `indexingEnabled`, `linuxHost`, `modelProfilesEnabled`) are plain data; `searchUnits` is the matcher, `matchedTabs` the tab projection. No React or store imports, so the semantics stay testable and consumable from any layer.
- `frontend/src/components/settings/search/settingsSearchUnits.ts` — the static corpus: `SETTINGS_SEARCH_UNITS` (54 units declared tab-by-tab in the modal's nav order), `SETTINGS_SEARCH_TAB_IDS` (the eight tab ids), the named `*_UNIT` constants the simple blocks render their visible text from, and `DESCRIPTION_LESS_UNIT_IDS`.
- `frontend/src/components/settings/SettingsModal.tsx` — owns the search state: the `query`, the locally re-derived `matchedIds`/`matchedTabList` for the nav row (the modal sits above its own provider), the reset-on-close effect, the tab auto-switch, the empty-state branch, the `SettingsSearchProvider` mount, and the per-unit content gates at every block call site.
- `frontend/src/components/settings/search/SettingsSearchContext.tsx` — `SettingsSearchProvider` + `useSettingsSearch`: re-derives the matched set once per (query, units, flags) change and exposes `query`, `matchedIds`, `matchesUnit`, `isSearching` to everything the Tabs area renders; outside the provider the hook resolves a hoisted no-search default.
- `frontend/src/components/settings/search/SettingsSearchInput.tsx` — the search box: pinned `w-44` (lines up with the tab triggers below it instead of dictating the nav column width), leading Search glyph, trailing clear button that exists only while the query is non-empty.
- `frontend/src/components/settings/search/SettingsSearchEmptyState.tsx` — the no-results message that replaces the content column.
- `frontend/src/components/settings/search/HighlightedText.tsx` — the label highlighter: query occurrences become `bg-highlight/25` marks.
- `frontend/src/components/settings/SettingHint.tsx` — the "?" hint affordance whose full-explanation texts are deliberately outside the corpus.
- `frontend/src/lib/settingsSearch.test.ts`, `frontend/src/components/settings/search/settingsSearchUnits.test.ts` — the matching-core tests and the corpus sanity battery (unique ids, tab coverage, only real tab ids, tab-by-tab nav order, non-empty titles, the description-less list pinned in both directions, known gate flags only, and the gate wiring proven through the matching core).

## Behavior

### The corpus — the single source of search strings

One unit per titled settings surface: a block heading, a toggle card, a settings row, or a provider accordion — 54 units over the modal's eight tabs (General, Appearance, LLM, Model Profiles, Search, Capabilities, Security, About), declared tab-by-tab in the modal's nav order. The order is load-bearing: `matchedTabs` projects the result's tab order from each tab's first appearance, so the corpus must stay grouped by tab.

Fields: `id` (a `tab:slug` identifier), `tab` (a real `SETTINGS_SEARCH_TAB_IDS` value), `title` (the block heading — a match field), `description` (a one-line summary of what the block configures — a match field), and optional `gates`.

The corpus is the single source of the title and description strings: the simple General/Appearance/About blocks import their named `*_UNIT` constant and render its `title` — and, for single-toggle blocks, its `description` — as their own visible text, so the visible text IS the corpus string and the two can never drift apart. Blocks whose prose the corpus joins into one description (Sidebar Research & Specs, Fonts, the Autonomy mode digest, the Silent-mode policies digest, the Web Search Provider option list) join their visible row captions verbatim, and the unit's comment documents the join.

Blocks that render no explanatory prose of their own (a bare heading, picker, or accordion label — log level, webview GPU acceleration, theme, the provider accordions, the capabilities sections, the About updates rows) carry an empty `description` by design; `DESCRIPTION_LESS_UNIT_IDS` enumerates them, and the sanity test pins the list in both directions — an empty description cannot appear silently, and the list cannot name a unit that carries prose.

Hint texts are not corpus material: the full explanations revealed by the `SettingHint` "?" affordance stay outside the match fields — only the always-visible one-line digest is searched.

### Matching

Case-insensitive substring matching over `title` and `description`. The query is trimmed; a query that is empty after trimming reaches every available unit (search mode is off). There is no stemming, no fuzzy matching, and no word-boundary logic — a multi-word query must appear as a contiguous substring of one field. The highlighter's scan is likewise plain substring work: left to right, non-overlapping (in `aaa` the needle `aa` matches once).

### Availability gates

A unit's `gates` declare required flag values; the unit is searchable only while every given flag equals its required value (absent keys impose no requirement). Six flags exist: `experimentalEnabled` (Session Statistics, Web Access, Embedded LLM, Service models), `webTransport` (Web Access and Tabs pin `false` — desktop-window controls whose RPCs are unreachable from a browser tab), `autonomyModeSilent` (the Silent-mode policies card, live only while `security.autonomy_mode` is `silent`), `indexingEnabled` (the submodule / .gitignore / .aiignore rows and the Vector Index block, which live under the Indexing master switch), `linuxHost` (the Webview GPU acceleration block — its component returns null off Linux, so the search offers it only on a Linux host), and `modelProfilesEnabled` (the Active profile picker, which renders only while the Model Profiles master switch is on; the master-switch card itself renders in every master-switch branch — gate-off and gate-on alike — and stays ungated, while the section's loading and load-failed branches render their message wholesale). A gated-out unit can never match, whatever the query, so the search never offers a block the modal would not render. Each gated unit's corpus comment names the modal render guard it mirrors.

The gates cover every functional render guard backed by either an app-wide, startup-hydrated store fact or a pure local platform/transport probe — the modal's flag reads are local and cannot fail. The render guards that key on dialog-local mutable state (config loaded per tab through `getConfig`; no startup-hydrated store carries it, and lifting one in is a structural change beyond the search's scope) have no such source; they form the documented exception class — a render-side intersection only, the `matchesUnit` call stays beside the guard, and the gate vocabulary deliberately does not model them. The class is closed: the four families below are every dialog-local guard that can keep a matched unit's whole block from rendering, and each entry names what the query lands on instead. Guards that hide only sub-content — the web-access null-info sub-rows, the system-notification banner control, the search-provider notices — never blank a matched block (its heading and primary control stay rendered), so they are plain functional gates, not exception-class members; and a section still loading, or one whose load failed loudly (the LLM auto-retry-bound check, the Model Profiles unavailable branch — both its load-failed form and the defensive no-effective-profile form, the latter unreachable against the backend's always-present predefined catalog), renders that loading or loud branch wholesale — the per-unit gates apply to the loaded form.

- The proxy detail rows' `config.enabled`: the proxy state is dialog-local draft (the shared draft store carries the *effective* flag and is null until the General tab publishes, so no non-failing flag source exists). The three rows stay ungated, with the block's heading and master toggle still reachable by their own names ('proxy') whatever the proxy state.
- The web-search provider rows: the API-key row renders only for key-bearing providers and the instance-URL row only for SearXNG — conditions on the selected provider. Both rows stay ungated, with the section heading still visible under the Search tab's block-level any-match gate and provider-name queries ('searxng', 'duckduckgo') still reaching the picker (its unit's description lists every provider name) — so a row hidden by the current provider is one provider switch away, never a blank tab.
- The compatible-provider groups' empty-set guard: `CompatibleProviderGroup` renders nothing while a transport has no providers (a heading over an empty list is noise). A transport query on such a machine — a fresh install is the realistic state — lands on the Add-compatible-provider button, which carries no corpus unit and is therefore never filtered: it is the creation affordance for exactly the searched section, so the matched tab never renders blank; the heading itself appears as soon as the first provider of that transport exists. The two units stay ungated.
- The fixed-provider forms' record guards: the legacy-Kimi filter suppresses the fixed Kimi accordion while a pre-rename compatible Kimi record owns the name — that record's accordion then lives under its compatible group, which a transport query or the empty query reaches, and the fixed unit's own name query lands on the same Add button, one heading away. The `!config` null guard is defensive only: the backend always serializes the three fixed providers (value fields, no omitempty), and the no-LLM branch seeds placeholder records for all of them, so the guard can only fire against a payload that has already failed the loud auto-retry-bound load check that replaces the forms entirely. The three provider units stay ungated.

### Nav filtering and tab auto-switch

The nav column stacks the search box over the tab triggers. A tab trigger renders only while the query reaches at least one of that tab's units (the `matchedTabs` output, deduplicated in declaration order); an empty query reaches all eight tabs. While a query narrows the nav and the active tab is filtered out, the active tab moves to the first tab the query still reaches; a query that reaches nothing leaves the active tab alone — the empty state replaces the content column instead.

### Content filtering — intersection with functional gates

Each content block gates on its unit at its render site: `matchesUnit('<id>')` for single-unit blocks, and an any-match over a unit list (`matchesAny`, or a `UNITS.some(matchesUnit)`) for composite surfaces — the HTTP Proxy family, the UI-scale + Fonts pair, the About updates block, and the Search tab's two blocks.

The search filter INTERSECTS with functional visibility; it never replaces it. Functional gates — the modal's `experimentalEnabled` render guards (Session Statistics, Web Access, Embedded LLM, Service models), the `!isWebTransport()` transport checks (Tabs, Web Access), the silent-mode card's `autonomy_mode === 'silent'`, the indexing rows' `policy.enabled`, the web-access null-info guards, the Model Profiles picker's master-switch branch (`resp.enabled` gates the picker, the variant sections and the CRUD actions), the Webview GPU block's `isLinuxHost()` null-render (inside the component, not at the call site), and the dialog-local guards (the documented exception class, enumerated exhaustively in Availability gates — the proxy detail rows, the web-search provider rows, the compatible-provider groups' empty-set guard and the fixed-provider forms' record guards) — stay in place beside (or inside) the block a `matchesUnit` call gates. A row a functional gate hides stays hidden under any query, and a query match can never force a functionally hidden block to render. The render-side guards are deliberate even though the corpus units gated on them carry the same requirement (`experimentalEnabled`, `autonomyModeSilent`, `indexingEnabled`, `linuxHost`, `modelProfilesEnabled`): the render guard keeps the section hidden if a stale match ever slips through — the flag stores re-sync only on a confirmed save or authoritative read, so the two can disagree transiently — and the guard's comment says so.

Surfaces without a corpus unit are never filtered: the add-provider form, provider notices and save-error rows, the Model Profiles variant sections, the indexing exclude-globs editor, the About brand block. Errors and status feedback are never hidden by the search.

### Highlighting

`HighlightedText` splits a rendered label around every case-insensitive occurrence of the trimmed query and wraps the matched slices in a `<mark>` on `bg-highlight/25` — a quarter-alpha wash of the theme's `highlight` semantic token — with `rounded-xs` and `text-inherit`, keeping the original casing of the matched text. Adoption is per label family, and every family that adopts it does so unconditionally: the tab trigger labels, the settings `Toggle` descriptions, the simple blocks' headings (the General/Appearance/About surfaces that render their unit's `title`), and the proxy detail rows', fonts grid's and update rows' titles and descriptions — labels that draw their text from a corpus string. Without a query — including outside `SettingsSearchProvider` — it renders plain text. The remaining headings — the security cards and autonomy digest, the capability sections, the LLM section labels, the provider accordion labels and compatible-group headings, the Indexing, Vector Index and Web Search Provider headings, the Model Profiles cards (whose master heading is a `Toggle` label) — render plain text under a query; the match still reaches their units through the corpus strings. The search filters and offers surfaces; it does not promise a visible mark on every one of them.

### Empty state

While the trimmed query is non-empty and reaches no unit, the content column is replaced by `SettingsSearchEmptyState` (`No settings match “{query}”.`), which carries the content column's own width classes so it occupies the space the filtered-out contents left. The nav list renders no tab triggers at the same time.

### Reset on close

The query is modal-local state, cleared on the open→closed transition: a fresh open always starts from an empty search box — the query dies with the dialog rather than surviving into the next open.

### Scope and portal exclusion

The provider mounts inside the dialog content wrapping only the Tabs row — nav plus content; `DialogHeader` and the config-warning banner above stay outside it. `useSettingsSearch` resolved outside the provider (a settings-style component hosted in a dialog portal, a preview host, a bare test render) yields the hoisted no-search default: no query, an empty matched set, `matchesUnit` always true, `isSearching` false — plain text, nothing filtered. The default is a hoisted literal so its identity stays stable: a default rebuilt per render would change identity and re-run consumer effects that list the hook's result in their deps. The search therefore never leaks past the Settings modal's Tabs area — no surface outside the provider is ever filtered or hidden by a query.

## Error Handling

None by construction. The search is a pure client-side computation over a static, module-level corpus — in-memory string matching with no RPCs, no async state, and no failure channel. A query that reaches nothing is the empty state, not an error; an empty query is "no search", not a reset. The only runtime inputs are the gating flags — `experimentalEnabled`, `autonomyModeSilent`, `indexingEnabled` and `modelProfilesEnabled` read reactively from their startup-hydrated stores (`ModelProfilesSettings` re-syncs the gate store on its authoritative reads — mount and reload — and a confirmed master-toggle save flows through `reload()`, so flipping a master switch or posture re-gates the search live) and `isWebTransport()` / `isLinuxHost()` sampled into the flags memo (both are stable for a window's lifetime — the transport and the host platform do not change under a running app) — and all are local reads that cannot fail. The corpus sanity test keeps the static data honest (ids unique, tabs covered, titles non-empty, the description-less list exact, gates limited to the known flags), so drift is caught at test time, not at runtime.

## Invariants

- The corpus is the single source of the settings titles and descriptions the search matches: blocks that render their unit's strings verbatim cannot drift from the search, and prose-joined units join visible captions verbatim with a comment documenting the join.
- The search never overrides a functional gate: every content condition keeps its functional visibility alongside `matchesUnit` — the filters intersect.
- A corpus unit's `gates` mirror the modal's render guards, so a unit that cannot render is never offered by any query — for guards backed by an app-wide runtime fact or a pure local platform/transport probe; the dialog-local render guards are the documented exception class, enumerated exhaustively with the reachable residual for each in Availability gates.
- Hint texts (the `SettingHint` full explanations) stay outside the corpus.
- Surfaces without a corpus unit are never filtered, and errors and status feedback are never hidden by the search.
- A query that is empty after trimming reaches every available unit: the nav shows every tab and no content is filtered.
- The query never survives the dialog — every fresh open starts from an empty search box.
- The search's scope is the provider subtree; outside it nothing is filtered or highlighted.
- Corpus units stay declared tab-by-tab in the modal's nav order — `matchedTabs` derives the tab order from first appearance.

## Related Specs

- [frontend/README.md](README.md) — the frontend architecture and the Settings modal's tabs and block inventory the corpus indexes
- [theming.md](../theming.md) — the `highlight` semantic design token whose quarter-alpha wash (`bg-highlight/25`) colors the matched slices, theme-aware by construction
- [button-tooltips.md](button-tooltips.md) — the tooltip/hover-channel conventions the settings window follows (the `SettingHint` affordance's no-title-under-a-Radix-trigger rule; the search box's icon-only clear button carrying its `title`)
