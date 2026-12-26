# Fonts

## Purpose

Enumerates the font families installed on the host system and exposes them to the frontend as the `ListFontFamilies` RPC — the installed-family option source of the Settings → Appearance font pickers. The call takes a `monospace` flag: `false` lists every installed family (the interface picker's options), `true` narrows to the families the platform tags as fixed-pitch — fontconfig's `:mono` pattern on Linux, CoreText's `kCTFontTraitMonoSpace` trait on macOS, GDI's `FIXED_PITCH` bit on Windows — the monospace picker's options. The enumeration is a per-OS reader (fontconfig's `fc-list` on Linux, CoreText on macOS, GDI's `EnumFontFamiliesExW` on Windows); every other platform, and any system where the reader is unusable, reports "unavailable" instead of failing.

## Key Files

- `backend/fontlist.go` — platform-neutral core: `parseFontFamilies` converts a raw newline-separated family listing into the deduplicated, case-insensitively sorted family list (comma-split aliases, trim, case-insensitive dedupe keeping the FIRST spelling, case-insensitive sort; never returns nil), and `fontFamiliesFromEntries` post-processes raw `fontEntry{name, fixedPitch}` records (the darwin/windows readers' output) through the same parser after applying the monospace narrowing; never returns nil
- `backend/fontlist_linux.go` — Linux reader `listFontFamilies`: `exec.LookPath("fc-list")` + `fc-list [:mono] --format '%{family}\n'` (the optional leading `:mono` pattern is the `monospace` flag) under a 5 s timeout (`fontListTimeout`, generous because a first run may rebuild the fontconfig cache); argv is compile-time constants
- `backend/fontlist_darwin.go` — macOS reader `listFontFamilies`: CoreText through cgo — the `c0wrkFontCollect` C helper walks the `CTFontCollectionCreateFromAvailableFonts` descriptor array (`kCTFontFamilyNameAttribute` + the traits' `kCTFontSymbolicTrait & kCTFontTraitMonoSpace`), releases every CF Create/Copy-rule reference before returning, and hands Go flat buffers (NUL-separated UTF-8 names, byte-per-name fixed-pitch flags) that `coreTextFontEntries` converts to `fontEntry` records; in-process, no child process
- `backend/fontlist_windows.go` — Windows reader `listFontFamilies`: GDI through syscalls — a screen DC plus `EnumFontFamiliesExW` with DEFAULT_CHARSET and an empty face name drive a single reused `syscall.NewCallback` (the process-wide slot budget is ~2000) appending `fontEntry` records (face name + the `FIXED_PITCH` bit of `lfPitchAndFamily`); the vertical-writing variants DEFAULT_CHARSET also enumerates — face names with a leading `@` (`@MS Gothic`, a GDI artifact of CJK families' vertical forms, not a family the webview can resolve) — are skipped inside the callback, so no `@`-prefixed name ever reaches the post-processing or the pickers (pinned by the live windows test); a mutex serializes the enumeration and the sink copy-out; the DC is always released; in-process, no child process
- `backend/fontwin.go` — untagged Win32 structures (`LOGFONTW`, `NONCLIENTMETRICSW`, `lfFaceSize`) shared by the Windows reader, the windows font probes and the untagged layout canary
- `backend/fontlist_other.go` — `!linux && !darwin && !windows` stub: `listFontFamilies` always returns `errFontListUnavailable`
- `backend/frontend_api_system.go` — the `ListFontFamilies(monospace bool)` RPC (`FontFamiliesResponse{Available, Families}`) and its seam dispatch; every "unavailable" outcome is the zero response, never an error
- `backend/frontend_api.go` — the `listFontFamiliesFn` test seam field on `FrontendAPI` (nil in production → the platform reader runs), mirroring `readSystemFontsFn`
- `backend/fontlist_test.go` — parser table (aliases / duplicates / empty output / sorting), RPC tests through the stubbed seam, live-read test (skips only when the platform reader itself errors)
- `backend/fontlist_entries_test.go` — untagged post-processing table (narrowing / mixed-pitch families / dedupe / sorting / never-nil) plus the mono-subset invariant over synthetic records
- `backend/fontlist_darwin_test.go` — live CoreText test (hard assertions — the system framework is always present): non-empty, the stock Menlo/Helvetica families present, mono ⊆ full
- `backend/fontlist_windows_test.go` — live GDI test on the windows CI leg (hard assertions): non-empty, the stock Consolas/Segoe UI families present, mono ⊆ full
- `backend/font_windows_probe_types_test.go` — untagged layout canary for the `fontwin.go` structures (sizeof/offsets pinned on every host)
- `backend/font_probe_windows_test.go` — T0.2 feasibility probes (windows CI leg): GDI enumeration and SPI_GETNONCLIENTMETRICS

## Core Types

```go
// backend/fontlist.go
type fontEntry struct {
    name       string // family name as the platform reports it
    fixedPitch bool   // the platform's monospace verdict for the face
}

// backend/frontend_api_system.go
type FontFamiliesResponse struct {
    Available bool     `json:"available"` // enumeration mechanism usable
    Families  []string `json:"families"`  // sorted, deduplicated; empty when !Available
}
```

## Flow

```
frontend (font picker)
   │  ListFontFamilies(monospace)
   ▼
FrontendAPI.ListFontFamilies ──seam──► listFontFamiliesFn (tests) / listFontFamilies (prod)
                                          │ linux:   fc-list [:mono] --format '%{family}\n' (5 s bound)
                                          │ darwin:  CoreText collection descriptors (cgo, in-process)
                                          │ windows: GDI EnumFontFamiliesExW (syscall, in-process)
                                          │ other:   errFontListUnavailable
                                          ▼
                     linux ─────────────► parseFontFamilies(raw fc-list output)
                     darwin/windows ────► fontFamiliesFromEntries(fontEntry records:
                                          name + platform fixed-pitch verdict)
                                          │ both paths share the parser contract:
                                          │ split ',' aliases → trim → dedupe (case-insensitive,
                                          │ keep-first) → sort (case-insensitive)
                                          ▼
                         FontFamiliesResponse{Available: true, Families: [...]}
                                     err → the zero response {Available: false} + Debug log
```

## Invariants

- `ListFontFamilies` never fails to the renderer: every reader error (unsupported platform, fc-list missing, probe failure, timeout) is the zero response `{available: false, families: []}` plus a Debug log.
- `Available` describes the MECHANISM, not the result: a successful listing on a fontless system is `Available=true` with an empty list.
- `Families` is never nil on the wire — a successful response always carries a real (possibly empty) slice, serialized as `[]`.
- Family names are deduplicated case-insensitively with the first spelling kept, and sorted case-insensitively; after the dedup no two names collide under the sort comparison, so the output order is deterministic.
- Nothing user- or model-controlled ever reaches a probe argv — the Linux command and arguments are compile-time constants; the darwin and Windows readers are in-process framework/API reads with no argv at all.
- `monospace=true` narrows the listing to the platform's fixed-pitch families (fontconfig's `:mono` on Linux, `kCTFontTraitMonoSpace` on macOS, `FIXED_PITCH` on Windows): the narrowed list is a subset of the full listing — the monospace picker is a filtered view of the same installed-family space (each platform's live test pins the subset invariant, and the untagged entry test pins it over synthetic records).
- The Linux probe is bounded: `fontListTimeout` (5 s) caps the child process, so a wedged fontconfig cache rebuild can never hang the RPC; the darwin and Windows readers are in-process system-framework calls — no child process exists to bound.
- The parser and the entry post-processing (`parseFontFamilies`, `fontFamiliesFromEntries`) are platform-neutral pure string/record work, so their tests run on every build target.
- The Win32 structures the Windows reader passes by pointer stay byte-layout-pinned by the untagged canary (`fontwin.go` + `font_windows_probe_types_test.go`): a layout regression fails every host's test run, not only the windows CI leg.
- The CoreText reader's CoreFoundation lifecycle closes inside the C helper: every Create/Copy-rule reference (the collection, the descriptor array, every copied attribute) is released before the call returns, so Go never holds a CF reference.
- The Windows enumeration reuses one process-wide callback (`syscall.NewCallback` slots are capped at ~2000) and serializes concurrent enumerations behind a mutex, so repeated RPCs can never exhaust the slot budget or interleave two listings' entries.

## Configuration

None — the subsystem has no config.yaml surface. The Linux probe binary (`fc-list`) is discovered from `PATH` at call time; its absence is the normal `Available=false` outcome, not an installation error. The darwin and Windows readers call system frameworks directly — no external binary exists.

## Extension Points

- **Another platform reader**: add a build-tagged `listFontFamilies` following the existing readers — `backend/fontlist_linux.go` (exec'd probe: compile-time argv, bounded timeout, error = "unavailable") or `backend/fontlist_darwin.go` / `backend/fontlist_windows.go` (in-process enumeration emitting `fontEntry` records through `fontFamiliesFromEntries`); the RPC, seam and parser stay untouched. Grow the `fontlist_other.go` stub's negation tag with the new platform.
- **Another picker consumer**: the enumeration is already wired end to end — `listFontFamilies(monospace)` in `frontend/src/api/fonts.ts` (type-guarded; `available: false` resolves to `[]`) feeds the interface and monospace comboboxes of `frontend/src/components/settings/FontSettings.tsx` over `frontend/src/stores/fontStore.ts`. A new consumer calls the same wrapper; the backend surface is complete and read-only.

## Related Specs

- [domains/frontend/fonts.md](frontend/fonts.md) — the user font-selection feature built on this enumeration (`ListFontFamilies` as the picker's data source) plus the sibling desktop-font detection RPC (`GetSystemFonts`): reads per-OS what the desktop configured (Linux gsettings, macOS CoreText, Windows user32 metrics + console registry); different question (what the DE configured) than this spec (what is installed)
- [contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the RPC surface `ListFontFamilies` is cataloged in (System section)
