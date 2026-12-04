# Chat Search (Find-in-Conversation)

## Role

In-transcript search for the ACTIVE session's chat: a query scans the same stabilized DisplayItem tree the transcript renders, the panel navigates matches with browser-find wraparound semantics, matching rows are annotated, and query occurrences inside rendered markdown are wrapped in visible `<mark>` elements. The input panel carries the controls as its third bottom-plate mode; all state is transient (never persisted).

## Key Files

- `frontend/src/lib/chatSearch.ts` — pure matcher + corpus builder (no React, no stores): `extractFields`, `buildSearchCorpus`, `runSearch`, the `SearchScope`/`SearchArea`/`SearchMatch`/`SearchError` types and the `MAX_QUERY_LENGTH`/`MAX_MATCHES` caps
- `frontend/src/stores/searchStore.ts` — the transient `useSearchStore`: parameters plus results/counts/activeIndex/error, `set`/`run`/`clear`/`step`, primitive-or-direct-reference selectors (see [stores.md](stores.md))
- `frontend/src/hooks/useSessionSearch.ts` — the coordination layer (WHEN to scan): immediate `runNow`, 300 ms trailing-debounced content re-runs, session-switch invalidation, run-signature skip; publishes `SessionSearchContext` (`runNow`/`step`) and the `SearchHighlightContext` value
- `frontend/src/components/chat/SearchPanel.tsx` — the controls + result readout: query field, Match case / Regular expression checkboxes, scope segments («Main thread only» / «All messages (incl. collapsed)»), Search button + Enter, counter (`N results` / `i of N`), prev/next, `role="alert"` error row; delegates to the coordination api when present, standalone store actions otherwise
- `frontend/src/components/chat/ChatArea.tsx` — the only production `useSessionSearch` mount; wraps the real transcript in `SessionSearchContext` + `SearchHighlightContext`
- `frontend/src/components/chat/SearchHighlightContext.ts` — the highlight bridge: `SearchRenderState` context, pure `searchHighlightTokenFor`, the `useMarkdownSearchHighlight` hook
- `frontend/src/lib/rehypeSearchMark.ts` — the rehype mark plugin + the opaque highlight token (`buildSearchHighlightToken`/`parseSearchHighlightToken`)
- `frontend/src/lib/markdownPlugins.ts` — the rehype pipeline and sanitize schema (`mark` + `data-search-mark` allowed; the search plugin strictly before `rehype-sanitize`)
- `frontend/src/lib/markdownCache.ts` — the parse-cache key appends the highlight token only when present (token-less renders keep the byte-identical pre-feature key)
- `frontend/src/components/chat/BookmarkableRow.tsx` — per-row `data-search-hit` / `data-search-active` annotations
- `frontend/src/components/chat/ChatScrollManager.tsx` — registers `scrollToMatch` (the bookmark reveal path: collapsed-block reveal + scroll + auto-scroll suppression)
- `frontend/src/components/chat/ScrollContext.tsx` — the `scrollToMatch` contract and the `useChatScrollToMatch` accessor (null outside the transcript's ScrollProvider)
- `frontend/src/components/chat/ChatEditorPane.tsx` — the input panel's absolutely-stacked plates (chat / terminal / search); the CodeMirror host stays mounted in every mode
- `frontend/src/components/chat/ChatInputToolbar.tsx` — the third SegmentedControl segment (Search mode)
- `frontend/src/stores/inputModeStore.ts` — `InputMode = 'chat' | 'terminal' | 'search'` (persisted under `c0wrk-input-mode`)
- `frontend/src/lib/tabSnapshot.ts` — `INPUT_MODE_VALUES` includes `'search'`, so a search-mode input snapshot captures/restores fail-closed-valid

## Behavior

### Corpus and areas

`buildSearchCorpus(items)` flattens the DisplayItem tree into ordered `SearchCorpusEntry`s — one per item, including text-free kinds (`step_finish`, `context_compaction` carry numbers only) so corpus order is exactly the flattened tree order. Each entry carries a stable `itemKey` (`itemKeyOf`: the item's `id`, else the backing message's `id`; duplicates get a `#2` suffix), the DisplayItem kind, an AREA, and the item's non-empty text fields — stable dotted ids mirroring the item shape (`'content'`, `'reasoning'`, `'title'`, `'result'`, `'items.0'`, `'thoughts.2.reasoning'`, `'hypotheses.0'`, …). Field extraction is an exhaustive switch over the DisplayItem union, so a future kind cannot compile without an explicit case.

Order = rendered stream order: per turn (a turn starts at a `user` item), the leading user messages, then `splitTurnWork`'s segments (work block first, pinned steps after — the same pure transform the transcript renders with), then the tail. Children of `plan_step`/`subagent` blocks follow their parent and are always `collapsed`.

AREA classification mirrors the real rendering contract:

| Area | Entries |
| ---- | ------- |
| `main` — always visible in the transcript | user messages, pinned plan_step/subagent headers, the turn's final answers (tail), unresolved action panels |
| `collapsed` — hidden inside a collapsible block | turn-work items (thoughts, thought_groups, tool cards, intermediate assistants, service, memory_read, reflection, step_finish, context_compaction, resolved panels), plan_step/subagent children |

`SearchScope` filters this classification: `'all'` (the default, the panel's «All messages (incl. collapsed)») searches every entry; `'main'` («Main thread only») restricts to always-visible entries (the type also admits `'collapsed'`; no panel surface offers it today). Because the classification reuses `splitTurnWork`, the scope can never drift from what the UI actually collapses.

### Matching

`runSearch(corpus, query, {caseSensitive, regex, scope})` never throws:

- Empty query → ok with zero matches (nothing to find, not an error).
- Query over `MAX_QUERY_LENGTH` (200) → typed `query_too_long`.
- Invalid regex → typed `invalid_regex` (the RegExp constructor message carried verbatim).
- Literal mode reuses the regex engine over an escaped query (correct case-insensitive index mapping, including multi-unit lowerings); case-insensitive unless `caseSensitive` is set.
- Zero-length regex matches are skipped and the scan advances one character — a pattern like `x*` can neither match between every character nor hang.
- Matches come back in corpus order (within an item: field order, then offset), capped at `MAX_MATCHES` (5000) — the cap also bounds pathological regex scans over very long tool results.
- `countsByItem` counts per itemKey over the returned (post-cap) matches only.

### The transient store and the coordination layer

`searchStore` is a dumb state holder. `set(patch)` updates query/flags/scope ONLY (it never searches); `run(items)` scans and replaces results/counts/error, resetting the active match to the first; `step(delta)` moves the active match (wraparound, no-op on zero matches); `clear()` resets everything.

WHEN the scan runs is `useSessionSearch`'s job — mounted once by ChatArea over the same stabilized `displayItems` the transcript renders:

- The Search button / Enter (`runNow`) scans immediately (browser-find semantics: the user asked for it, they get it now).
- New transcript content while a query is active re-runs the scan after a 300 ms TRAILING debounce; the timer callback reads the CURRENT store parameters, so a query typed mid-window is scanned with its latest value. An empty query never runs.
- Every executed run records a run-signature (items identity + the parameters at run time); a debounced run over an identical signature skips itself, so navigating to match 3 right after clicking Search is not yanked back to match 1 by a redundant re-scan.
- A session switch drops the previous conversation's results/counts/error/activeIndex AT ONCE (itemKeys may collide across sessions), keeps query + flags (the user's scratch input), and invalidates the signature so the debounce recomputes over the new corpus. The invalidation runs on mount too — results already in the store belong to a previous ChatArea lifetime or session, never to the session the mount is about to show.

ChatArea mounts the hook BEFORE its early returns (hooks are unconditional) and wraps the real transcript branch in both providers — `SessionSearchContext` (the api) and `SearchHighlightContext` (the render state). The placeholder branches (empty/sessionless transcript) mount neither; the SearchPanel covers them with its standalone fallback (one-shot corpus derivation through the same `groupMessages` + direct store actions — a zero-result no-op over an empty transcript either way, and it skips the grouping work entirely when the api is present).

### Match navigation

prev/next call `step(±1)` — wraparound `(((i + d) % n) + n) % n`, disabled at zero matches — and then reveal the newly active row through `scrollToMatch(itemKey)`: the same collapsed-block reveal path as bookmarks (`turnWorkOwners` → `collapsibleRegistry` expand → double-rAF re-scan → `scrollBlockStartIntoView` with `NAVIGATION_SUPPRESS_MS` auto-scroll suppression and stale-viewport abandonment). A match's `itemKey` IS the bookmark anchor space (`data-bookmark-id` — the identical `itemKeyOf` formula), so no second anchor scheme exists. The step+reveal pairing lives in SearchPanel, the component inside the transcript's ScrollProvider; outside it (placeholder branches) the scroll half is a no-op (`useChatScrollToMatch` resolves to null).

### Row and inline annotations

Two independent render contracts paint the matches:

- **Rows** (`BookmarkableRow`): a row whose item has ≥1 match carries `data-search-hit`; the row owning the currently navigated match additionally carries `data-search-active`. Both are read through per-row BOOLEAN selectors — primitive snapshots keep every row out of React's re-render path unless its own state flips. Styling is paint-only: a translucent primary band, extended by a negative inline margin + matching padding (no content reflow); the active rule comes later with equal specificity, so the active row keeps its hit band underneath and adds a stronger tint + 2px ring.
- **Inline markdown** (`rehypeSearchMark`): inside rendered markdown, every query occurrence in a hast TEXT node is split out and wrapped in `<mark data-search-mark="hit">`; the occurrence the navigation points at is wrapped in `<mark data-search-mark="active">`. The plugin's options mirror `runSearch` semantics exactly (escaped-literal regex, case-insensitive default, zero-length skip; invalid/empty/overlong query → silent no-op), a per-document `MAX_SEARCH_MARKS` (5000) mirrors `MAX_MATCHES`, and inserted marks are never re-scanned. The plugin MUST run before `rehype-sanitize` — `customSanitizeSchema` explicitly allows `mark` + `dataSearchMark`, and the before-sanitize order is pinned by tests. Highlight state travels as an opaque, deterministic TOKEN string: it keys the markdown parse cache and keeps prop comparators trivially value-stable.

Message components derive their token through `useMarkdownSearchHighlight(itemKey, fieldId)` — currently threaded into `AssistantMessage` (field `content`), `ThoughtBlock` (`content` + `reasoning`) and `ThoughtGroupBlock` (`thoughts.<i>` + `thoughts.<i>.reasoning`). Memoization contract: a context change re-renders every CONSUMER (React bypasses memo comparators for context updates), but a consumer whose document matches nothing derives the SAME null token before and after, so its memoized Markdown subtree bails out — only documents containing matches (or the newly/formerly active one) see a token change and re-parse.

### Regex-highlight limitations

The two match layers are independent by design: the corpus scans the RAW item text, while the mark pass re-matches the query over the RENDERED text nodes — aligned by occurrence RANK per document (the active match's rank within that document's results marks the rank-th rendered occurrence). Accepted consequences:

- A match that exists in the raw text but spans an element boundary in the rendered tree (across an inline code span, a link, a formatting boundary) is counted and navigable but cannot be wrapped in a single `<mark>` — marking is text-node-local. The layers agree on which text to mark only where raw text and rendered text nodes coincide (plain prose).
- Inline marks appear only in the markdown-rendered surfaces listed above. Plain-text fields (tool args/results, plan_step/subagent titles, service messages, …) match, count and navigate, but paint only the row annotations.
- Offsets belong to the FULL corpus text: a truncated preview (ThoughtBlock's collapsed reasoning) suppresses the token — an offset into a truncated preview would mis-mark; the expanded reasoning highlights normally.
- The streaming assistant bubble is never highlighted (its corpus text is still changing).
- Invalid/overlong/empty queries disable marking silently in the plugin; the panel's `role="alert"` error row is the single failure surface.

### Input-panel integration

The third `InputMode` value `'search'` stacks the SearchPanel plate in `ChatEditorPane` (absolutely-stacked like the terminal plate, under its own ErrorBoundary; the CodeMirror host stays mounted in every mode). Search is a READ-ONLY overlay — it never sends, so the toolbar's send/optimize cluster (gated on `mode === 'chat'`) stays hidden while it is active. Becoming visible hands focus to the query input. The mode persists under `c0wrk-input-mode`, and the workspace-tab `inputMode` snapshot slice validates it (`INPUT_MODE_VALUES` includes `'search'` — see [tabs.md](tabs.md)).

## Error Handling

Search failures are typed, not thrown: `runSearch` returns `{ ok: false, error }` with `invalid_regex` (the RegExp constructor message verbatim) or `query_too_long`; the store surfaces `error`, clears results/counts, and the panel renders it in a `role="alert"` error row — the only failure surface (the mark plugin degrades to a no-op on the same states). An empty query is not an error: ok with zero matches, the counter reads `0 results`, prev/next are disabled. Session switches never carry results across (see the coordination layer); a standalone panel over an empty/sessionless transcript is a zero-result no-op either way.

## Invariants

- **D1 — One corpus, one truth.** The search corpus derives from the SAME stabilized DisplayItem tree the transcript renders (ChatArea's `displayItems`), and the main/collapsed area classification reuses the same `splitTurnWork` transform the transcript renders with — a result or scope filter can never drift from what is on screen or hidden.
- **D2 — The store holds state, not policy.** `searchStore` never decides when to search (`set` patches parameters only); every WHEN decision lives in `useSessionSearch` and nowhere else.
- **D3 — Transient, per-session scratch.** The store is never persisted (no persist middleware, no localStorage key). A session switch drops results/counts/error/activeIndex immediately but keeps query + flags, and any results present at ChatArea mount are dropped as foreign.
- **D4 — The search never throws.** Every failure is a typed `SearchError` (`invalid_regex` / `query_too_long`) in the outcome; an empty query is ok with zero matches.
- **D5 — Bounded work.** `MAX_QUERY_LENGTH` (200) bounds regex compilation and scan input; `MAX_MATCHES` (5000) bounds returned matches and pathological scans; `MAX_SEARCH_MARKS` (5000) bounds marks per rendered document; zero-length regex matches advance the scan instead of looping.
- **D6 — Browser-find navigation.** `step` wraps around and no-ops on zero matches; navigation reveals the active row through the bookmark reveal path (collapsed blocks included); the run-signature skip keeps an explicit run's navigation stable inside the debounce window.
- **D7 — Highlighting mirrors the matcher.** The mark plugin's matching semantics equal `runSearch`'s (escaped literal, case-insensitive default, zero-length skip), it runs strictly before `rehype-sanitize`, the sanitize schema explicitly allows its output, and its state is a value-stable token that re-parses only documents whose highlight state changed — matchless documents keep bailing out of their memoized subtrees.
- **D8 — Render contracts stay primitive and paint-only.** Row annotations are data attributes driven by per-row boolean selectors (no fresh allocations — the React 19 `useSyncExternalStore` stability contract), the band styling reflows nothing, and the store's selectors return primitives or direct references only.

## Related Specs

- [rendering.md](rendering.md) - the display-item pipeline the corpus flattens, the auto-scroll/navigation contract `scrollToMatch` rides on, and the markdown pipeline that carries the mark plugin
- [stores.md](stores.md) - the `searchStore` catalog entry (transient) and the selector-stability convention
- [tabs.md](tabs.md) - the `inputMode` snapshot slice that validates `'search'`
- [loading-states.md](loading-states.md) - the placeholder branches that mount no search providers
