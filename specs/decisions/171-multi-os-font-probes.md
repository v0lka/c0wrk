# ADR-171: Multi-OS font probes — CoreText/GDI readers, the confined-cgo policy, the Consolas fallback, and the untagged Win32 layout

## Status

Accepted. Amends [ADR-078](./078-user-font-selection.md) decision 1 — the `!linux` stubs behind
both font probes narrow to `!linux && !darwin && !windows`: `readSystemFonts` and
`listFontFamilies` gained real macOS (CoreText) and Windows (GDI / user32 + registry) readers.
It also amends decision 3's parsing clause: the Pango parsing moved from the RPC into the Linux
reader, so every reader returns final family names and the RPC copies them onto the wire
verbatim. The wire contract, the RPC surface, the test seams and the frontend are untouched;
the Linux read mechanism — the `gsettings` exec, its compile-time argv, 3 s per key — stands
exactly as ADR-078 specified, the parse's move into `readSystemFonts` (the amendment above)
being the one Linux-side change; the rest of ADR-078's five decisions are unaffected.

## Context

ADR-078 shipped both font probes Linux-only: `readSystemFonts` (gsettings) and
`listFontFamilies` (fc-list) behind build tags with `!linux` stubs, so on macOS and Windows both
RPCs always answered the zero/empty response. The Settings → Appearance pickers still rendered
there — free text plus the `Default` sentinel is the deliberate every-OS floor — but the
`Use system` button stayed permanently disabled and the installed-family dropdowns stayed
empty: the affordance is purely data-driven, and with stubs behind it, it is a dead control on
two of the three desktops c0wrk ships. Closing that gap is backend reader work; the frontend
lights up by itself once the wire answers.

The Linux readers follow the desktop-probe pattern (bounded child process, compile-time argv,
error = "not available"). On macOS and Windows there is no equivalent authoritative CLI to exec
(rejected below), and the platform APIs are native: CoreText on macOS, GDI / user32 / the
registry on Windows. Feasibility was proven before the readers by build-tagged probe tests —
`backend/font_probe_windows_test.go` exercises GDI enumeration and
`SPI_GETNONCLIENTMETRICS` on the windows CI leg, and the untagged Win32 layout canary
(`backend/font_windows_probe_types_test.go`) was born in that probe.

Constraints the readers had to respect: the wire contract is frozen (a reader error is the
zero/empty response plus a Debug log, always a normal answer on the wire); the RPC signatures
(`backend/frontend_api_system.go`), the `readSystemFontsFn` / `listFontFamiliesFn` seams and
the frontend stay untouched; the Linux path stays byte-identical. The darwin desktop build
already links native frameworks (Wails, the tray — `desktop/tray_darwin.go`), so cgo is
available there; the established Windows integration pattern (`backend/session/clipboard_windows.go`)
is cgo-free syscall.

## Decision

**1. In-process native readers per OS — CoreText on macOS, GDI / user32 + registry on Windows.**
Both probes split the same way at compile time. Enumeration (`listFontFamilies`): macOS walks
the `CTFontCollectionCreateFromAvailableFonts` descriptor array (family names plus the
`kCTFontTraitMonoSpace` fixed-pitch trait); Windows drives `EnumFontFamiliesExW` over a screen
DC (`DEFAULT_CHARSET`, empty face name) with the `FIXED_PITCH` bit of `lfPitchAndFamily` as the
mono verdict. Both emit `fontEntry{name, fixedPitch}` records post-processed by the new untagged
`fontFamiliesFromEntries` (mono narrowing → newline-joined → the shared `parseFontFamilies`), so
alias splitting, case-insensitive keep-first dedupe, sorting and the never-nil contract are
identical to the Linux path by construction. Detection (`readSystemFonts`): macOS resolves both
families in one CoreText call — `CTFontCreateUIFontForLanguage` for `kCTFontUIFontSystem` (UI)
and `kCTFontUIFontUserFixedPitch` (mono), names via `CTFontCopyFamilyName`; Windows reads the UI
family from `SystemParametersInfoW(SPI_GETNONCLIENTMETRICS)` → `lfMessageFont.LfFaceName` and
the mono family from `HKCU\Console` `FaceName`. The macOS and Windows readers return FINAL
family names, so the RPC parser `parseGnomeFontName` passes them through unchanged (pinned by an
untagged pass-through table), and both families resolve together or not at all, mirroring the
Linux one-schema rule. Every new reader is an in-process system-framework / registry call: no
child process, no argv, nothing to bound with a timeout. The stub narrows to
`!linux && !darwin && !windows` — any platform beyond the three answers "unsupported on this
platform" (the `backend/storageprobe/statfs_other.go` precedent), which the RPC surfaces as the
zero/empty response.

**2. The cgo policy — confined, buffer-flat, and only where no flat ABI exists.** cgo enters
exactly where the platform API is an object model without a flat C ABI (CoreText /
CoreFoundation on macOS) and stays out where a flat ABI exists (GDI / user32 on Windows, served
by `windows.NewLazySystemDLL` + `syscall.NewCallback` — the clipboard_windows.go pattern).
Where cgo is used it is confined to one static C helper per probe file: the helper owns the
ENTIRE CoreFoundation Create/Copy lifecycle (the collection, the descriptor array, every copied
attribute, the resolved fonts, the copied family names — all released before returning) and
exchanges only flat malloc'd byte buffers with Go — NUL-separated UTF-8 names plus a
byte-per-name fixed-pitch flag array for enumeration, NUL-terminated names for detection —
released through a dedicated C free helper. Go holds a CF reference at no point. The known
gocritic cgo false positives (`dupImport` / `dupSubExpr`) are suppressed with pinpoint `nolint`
comments per the `desktop/tray_darwin.go` precedent.

**3. The Windows mono fallback — Consolas.** The `HKCU\Console` `FaceName` read resolves through
the untagged `familyOrFallback` to the untagged constant `windowsConsoleMonoFamily` =
"Consolas" — the documented console default — whenever the registry value is absent, empty or
unreadable, and a missing value is the normal never-customized case whose read errors are
deliberately swallowed. A Windows box without a user console-font choice still reports a real
mono family. The fallback operates inside the together-or-not-at-all rule: the mono side stays
resolved whenever the UI read succeeds, and a failing mechanism still takes the whole detection
down as the zero response.

**4. The untagged Win32 layout.** `LOGFONTW`, `NONCLIENTMETRICSW` and `lfFaceSize` live in the
untagged production file `backend/fontwin.go`, shared by the Windows readers and the probe /
canary tests (one declaration — no redeclaration on the windows build leg). The untagged layout
canary `backend/font_windows_probe_types_test.go` pins the structures' byte layout (sizes and
offsets) on every host: a syscall passing these structs by pointer (the GDI callback's
`LOGFONTW`, the metrics' `NONCLIENTMETRICSW`) is safe exactly while that layout holds, so a
layout regression fails every host's test run, not only the windows CI leg.

## Consequences

**Positive**

- The data-driven frontend affordance lights up on macOS and Windows with zero frontend and
  wire changes: detection populates `Use system`, enumeration populates both pickers'
  dropdowns, and the platform fixed-pitch bit narrows the mono picker exactly as fontconfig's
  `:mono` does on Linux.
- The new readers are in-process: no spawn cost, no timeout to tune, and argv-free by
  construction — nothing user- or model-controlled can ever reach a probe.
- One shared post-processing path over `fontEntry` records: the output contract (dedupe,
  sort, never-nil, mono ⊆ full) is identical across the three platforms, and its table tests
  run on every build target.
- cgo stays off the Windows and Linux builds entirely; the darwin cgo surface is two small
  static C helpers in files the darwin desktop build links native frameworks for anyway.
- Each platform's reader is pinned by a live native test on its own platform (hard assertions —
  Menlo / Helvetica on macOS, Consolas / Segoe UI on Windows, mono ⊆ full on both), plus
  untagged tables for everything shared.

**Negative**

- The darwin font files are cgo-bearing: compiling them requires the macOS toolchain with
  CoreText / CoreFoundation, so a non-darwin host cannot compile-check them (the macOS dev and
  CI legs own that). Package-level `GOOS=windows` vetting of `backend/` from a darwin host is
  blocked by the pre-existing `backend → core → onnxruntime` cgo dependency, so per-OS compile
  verification of the Windows readers rides on fragment-module copies until the CI legs run.
- The macOS UI detection surfaces the hidden dot-prefixed CoreText name (`.AppleSystemUIFont`):
  a webview that refuses hidden family names fails to resolve it, and the applied value degrades
  to the stock sans stack (`composeFontFamily` always prepends to the full stock stack) — the
  detection itself stays truthful. The spelling varies across macOS builds, so only
  non-emptiness is pinned by the live test.
- The Consolas fallback can offer a family the box lacks (a Server Core without Consolas): the
  same stack fallback absorbs it — a rare cosmetic miss traded for a never-empty mono family.
- The GDI enumeration carries process-global state: one reused `syscall.NewCallback`
  (the process-wide slot budget is ~2000, and the frontend calls the RPC on every settings
  open), a sink, and a mutex serializing concurrent enumerations — deliberate smallness that
  queues a concurrent second RPC behind the first.

## Alternatives Considered

- **DirectWrite through a hand-rolled COM vtable (Windows, cgo-free)** — rejected: DirectWrite
  is a COM API, so consuming it without cgo means hand-writing the `IDWriteFactory` vtable
  layout and calling convention in unsafe Go — a fragile re-implementation of what cgo does for
  free, with every interface method a manual offset. GDI's `EnumFontFamiliesExW` enumerates the
  same installed families (with the `FIXED_PITCH` bit) through a flat C ABI the syscall layer
  already serves; DirectWrite's extra metadata buys nothing the RPC consumes.
- **exec'ing an authoritative CLI per platform (the Linux pattern generalized)** — rejected: no
  authoritative CLI exists. macOS exposes no stable command for the system UI/mono pair
  (`system_profiler SPFontsDataType` is a slow full-font dump; `defaults` reads unrelated
  domains); Windows has no CLI for the message font, and PowerShell / registry round-trips mean
  spawning a heavyweight shell with locale- and quoting-fragile parsing. Bounded exec was a
  means to reach GNOME / fontconfig on Linux, not a goal in itself.
- **objc_msgSend raw syscalls on macOS (cgo-free Objective-C runtime)** — rejected: resolving
  CoreText through the ObjC runtime by hand — selectors, class lookups, ABI juggling through
  `unsafe` — is fragile across macOS versions and multiplies the unsafe-pointer surface (twice:
  enumeration and detection). A small static C helper with the whole object lifecycle in one
  reviewable place is strictly safer.
- **Keeping the `!linux` stubs (frontend-only affordance)** — rejected: it fails the goal. The
  pickers already render everywhere by design, but with stubs `Use system` stays permanently
  disabled and the dropdowns stay empty on macOS and Windows — a dead control on two of the
  three supported desktops; the affordance without readers is precisely the gap this decision
  closes.

## Related

- [078-user-font-selection.md](./078-user-font-selection.md) — the amended decision: the
  five sub-decisions of the user font-selection model; decision 1's stub clause is the amended
  part
- [../domains/fonts.md](../domains/fonts.md) — the installed-family enumeration pipeline spec
  (per-OS readers, shared post-processing, the CF-lifecycle and reused-callback invariants)
- [../domains/frontend/fonts.md](../domains/frontend/fonts.md) — the detection RPC contract
  (per-OS readers, the pass-through rule, the two documented risks) and the picker affordance
- [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the unchanged RPC
  surface both probes serve

## Amendment (decision 1's RPC-parser clause — the RPC copies the pair verbatim — 2026-12-26)

Decision 1's sentence "The macOS and Windows readers return FINAL family names, so the RPC
parser `parseGnomeFontName` passes them through unchanged (pinned by an untagged pass-through
table)" no longer describes the code. Since 2026-12-26 — the decision-3 amendment of
[ADR-078](./078-user-font-selection.md) recorded in this record's Status — the Pango parse runs
in the Linux reader: `readSystemFonts` calls `parseGnomeFontPair`, which runs the
per-description `parseGnomeFontName` on each key independently, so every reader returns final
family names and the RPC copies the pair onto the wire verbatim. The pin table is now the
untagged verbatim-copy table (`TestGetSystemFontsCopiesReaderFamiliesVerbatim`,
`backend/systemfont_fallback_test.go`), grown to include the trailing-decimal and
style-keyword forms a parser would silently rename. The together-or-not-at-all rule, the
in-process reader shape and everything else in Decision 1 stand unchanged.

## Historical Note (2026-12-26)

The Related entries above are decision-time pointers whose successor states are: "decision 1's
stub clause is the amended part" — the amended set now also carries decision 3's parsing
clause (the Status amendment above); "the pass-through rule" — the detection contract's rule is
now named the verbatim-copy rule ([domains/frontend/fonts.md](../domains/frontend/fonts.md)).
