// ANSI escape stripping — the one projection shared by BOTH sides of the
// chat-search corpus contract for ANSI stdout (lib/chatSearch.ts counts the
// stripped text; BashBody renders the stripped text in BOTH of its branches).
//
// Why a shared module: bash_exec / posh_exec results arrive as raw terminal
// bytes with escape sequences. The ≤20-line branch renders through ansi_up
// (escape bytes are consumed by the converter, so the DOM text is the
// stripped text); before this module the >20-line branch rendered the RAW
// bytes, so a query matching across an escape-sequence boundary was counted
// by the stripped corpus yet had no markable text on screen (a dead match).
// Stripping on both sides keeps the counted corpus text equal to the
// displayed text in every branch.
//
// The stripper covers the escape classes a terminal session actually emits,
// one pass each (the second byte of every class is disjoint, so the passes
// never fight over the same sequence):
//
//  1. OSC-8 hyperlink wrappers (`\x1b]8;params;URI` … `\x1b]8;;`, each
//     closed by BEL or ST) — the URI is an ATTRIBUTE of the ansi_up render
//     (the <a> href), never DOM text, so only the wrappers are removed and
//     the link text survives.
//  2. Every other COMPLETE OSC (window title / notification sequences) —
//     removed whole, terminator included.
//  3. Complete CSI sequences (SGR colors, cursor moves) — the original pass.
//  4. Charset-designation two-byte forms (`\x1b(B`, `\x1b)0`, `\x1b#8`) —
//     ansi_up consumes the ESC + introducer + final byte for these too.
//  5. Malformed OSC leftovers — an OSC carrying an EMBEDDED escape (e.g.
//     `\x1b]0;ab\x1b[31mcd\x07`): the complete pass cannot match it and the
//     end-anchored tail pass only sees end-of-input forms, so opener +
//     payload + terminator would otherwise survive as raw bytes. The
//     converter swallows the run through its terminator (Incomplete-style)
//     and displays none of it; this pass removes it whole.
//  6. TRUNCATED escape tails — an incomplete CSI, an unterminated OSC, a
//     dangling lone ESC or a dangling ESC + one byte (a two-byte command cut
//     after its introducer: ESC D / ESC M / ESC 7) at end-of-input: the
//     converter buffers such a packet as Incomplete and never displays any
//     of it. The single-byte alternative is END-ANCHORED by construction —
//     the same two-byte commands MID-stream stay in place, where the
//     converter consumes the ESC and leaves the stray second byte visible.
//
// Residual ansi_up quirks (documented divergence, both benign for counts):
// the converter displays a few byte-level leftovers this stripper
// deliberately removes — a colon-parameter SGR leaves `[38:2::…m` visible in
// the ≤20-line branch, 2-byte ESC commands outside the designation class
// (ESC 7 / ESC 8 cursor save/restore) leave a stray `7`/`8` there MID-STREAM
// (their end-of-input form is stripped by the truncated-tail pass instead —
// the converter buffers it as Incomplete and shows nothing), and
// stripped OSC payloads leave a bare `0;title`-style fragment. The contract
// is the TERMINAL-VISIBLE text, not byte-parity with the converter's quirks:
// those fragments are converter artifacts, not content, so the corpus (and
// the >20-line branch) stays clean and the ≤20-line branch keeps its
// pre-existing cosmetics.
//
// Pure lib module: no React, no stores.

/** OSC-8 hyperlink wrappers — opener `\x1b]8;params;URI` and closer
 *  `\x1b]8;;`, each terminated by BEL (\x07) or ST (\x1b\\). The link TEXT
 *  between the wrappers is displayed text and must survive. */
// eslint-disable-next-line no-control-regex -- ESC/BEL are the bytes these patterns exist to strip; the subject is tool stdout, never a user-supplied pattern
const ANSI_OSC8_PATTERN = /\x1b\]8;[^\x07\x1b]*(?:\x1b\\|\x07)/g

/** Every other complete OSC sequence — dropped whole (the payload is a
 *  title/notification, never terminal content). */
// eslint-disable-next-line no-control-regex -- ESC/BEL are the bytes these patterns exist to strip; the subject is tool stdout, never a user-supplied pattern
const ANSI_OSC_PATTERN = /\x1b\][^\x07\x1b]*(?:\x1b\\|\x07)/g

/** ANSI CSI escape sequences (SGR colors, cursor moves) — the same stripping
 *  class the ansi_up converter applies before its text reaches the DOM. */
// eslint-disable-next-line no-control-regex -- ESC is the byte this pattern exists to strip; the subject is tool stdout, never a user-supplied pattern
const ANSI_CSI_PATTERN = /\x1b\[[0-?]*[ -/]*[@-~]/g

/** Charset designations — ESC ( F / ESC ) F / ESC * F / ESC + F / ESC # F
 *  (font selection, DEC line attributes); the final byte spans the printable
 *  ASCII range. */
// eslint-disable-next-line no-control-regex -- ESC/BEL are the bytes these patterns exist to strip; the subject is tool stdout, never a user-supplied pattern
const ANSI_CHARSET_PATTERN = /\x1b[#()*+][\x30-\x7e]/g

/** Malformed OSC leftovers: an OSC whose payload contains an EMBEDDED escape
 *  (e.g. `\x1b]0;ab\x1b[31mcd\x07`) can never match the complete pattern —
 *  its payload class stops at the embedded ESC, so the terminator the class
 *  ends on is no longer adjacent — and an end-anchored truncated tail only
 *  sees the ones at end-of-input. The converter swallows the whole run
 *  through its BEL/ST terminator and displays none of it; this pass strips
 *  opener + payload + terminator the same way, running AFTER the complete
 *  OSC/CSI/charset passes (which consume the embedded escape first, leaving
 *  a contiguous leftover this pattern then matches whole) and BEFORE the
 *  truncated-tail pass (whose dangling-lone-ESC alternative would otherwise
 *  eat only the final ESC and strand a `]0;title` fragment). The optional
 *  terminator covers the ST-terminated and unterminated forms alike. */
// eslint-disable-next-line no-control-regex -- ESC/BEL are the bytes these patterns exist to strip; the subject is tool stdout, never a user-supplied pattern
const ANSI_OSC_LEFTOVER_PATTERN = /\x1b\][^\x07\x1b]*(?:\x1b\\|\x07)?/g

/** Truncated escape tails at end-of-input: an incomplete CSI (params and/or
 *  intermediates, no final byte), an unterminated OSC, a dangling lone ESC,
 *  or a dangling ESC + one byte — a two-byte command (ESC D / ESC M / ESC 7)
 *  cut right after its introducer by a byte-cap truncation. ansi_up buffers
 *  all of these as Incomplete at end-of-input and displays none of them, so
 *  stripping is display-parity. The one-byte alternative is END-ANCHORED by
 *  construction: the same two-byte commands MID-stream are complete data
 *  there (the converter consumes the ESC and leaves the stray second byte
 *  visible — see the residual-quirks note), so they must survive. */
// eslint-disable-next-line no-control-regex -- ESC is the byte this pattern exists to strip; the subject is tool stdout, never a user-supplied pattern
const ANSI_TRUNCATED_TAIL_PATTERN = /\x1b(?:\[[0-?]*[ -/]*$|\][^\x07\x1b]*$|.$|$)/g

/** The terminal-visible text of `text`: every escape-sequence class above
 *  removed (see the module docstring for the classes and the residual
 *  ansi_up quirks). */
export function stripAnsiText(text: string): string {
  return text
    .replace(ANSI_OSC8_PATTERN, '')
    .replace(ANSI_OSC_PATTERN, '')
    .replace(ANSI_CSI_PATTERN, '')
    .replace(ANSI_CHARSET_PATTERN, '')
    .replace(ANSI_OSC_LEFTOVER_PATTERN, '')
    .replace(ANSI_TRUNCATED_TAIL_PATTERN, '')
}
