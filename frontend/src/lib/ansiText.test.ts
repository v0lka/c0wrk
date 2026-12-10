// Unit tests for lib/ansiText — the ANSI-stripped projection shared by the
// chat-search corpus (lib/chatSearch.ts counts it) and BashBody's >20-line
// branch (it renders it). Each escape class gets a positive and a negative
// case; see the module docstring for the class list and the residual
// ansi_up quirks the stripper deliberately does NOT mirror.
import { describe, expect, it } from 'vitest'
import { stripAnsiText } from './ansiText'

describe('stripAnsiText', () => {
  it('leaves plain text untouched', () => {
    expect(stripAnsiText('plain output\nline two')).toBe('plain output\nline two')
  })

  it('strips complete CSI sequences (SGR colors, cursor moves)', () => {
    expect(stripAnsiText('\x1b[31merror\x1b[0m: \x1b[1;32mok\x1b[m')).toBe('error: ok')
    expect(stripAnsiText('\x1b[2J\x1b[3;5Hpositioned')).toBe('positioned')
  })

  it('strips colon-parameter SGR forms whole (the CSI params range covers ":")', () => {
    expect(stripAnsiText('\x1b[38:2::255:0:0mcolored\x1b[39m text')).toBe('colored text')
  })

  it('strips OSC-8 hyperlink wrappers but keeps the link text', () => {
    // BEL-terminated wrappers (the common form)
    expect(stripAnsiText('\x1b]8;;https://example.com/a\x07link text\x1b]8;;\x07')).toBe('link text')
    // ST-terminated wrappers
    expect(stripAnsiText('\x1b]8;;file:///tmp/x\x1b\\doc.md\x1b]8;;\x1b\\')).toBe('doc.md')
    // params are dropped with the wrapper
    expect(stripAnsiText('\x1b]8;id=1;https://x\x07text\x1b]8;;\x07')).toBe('text')
  })

  it('strips complete OSC sequences whole (titles, notifications)', () => {
    expect(stripAnsiText('\x1b]0;window title\x07visible')).toBe('visible')
    expect(stripAnsiText('\x1b]2;shell\x1b\\rest')).toBe('rest')
    // an OSC right after other output, both survive correctly
    expect(stripAnsiText('a\x1b]0;t\x07b')).toBe('ab')
  })

  it('strips charset-designation two-byte forms', () => {
    expect(stripAnsiText('\x1b(Bls\x1b(B')).toBe('ls')
    expect(stripAnsiText('\x1b)0box\x1b#8draw')).toBe('boxdraw')
  })

  it('strips truncated escape tails the converter buffers as Incomplete', () => {
    // incomplete CSI (no final byte)
    expect(stripAnsiText('ok \x1b[38;5')).toBe('ok ')
    // incomplete CSI with intermediates
    expect(stripAnsiText('ok \x1b[38;2; ')).toBe('ok ')
    // unterminated OSC
    expect(stripAnsiText('ok \x1b]0;title cut')).toBe('ok ')
    // dangling lone ESC
    expect(stripAnsiText('ok \x1b')).toBe('ok ')
    // dangling ESC + one byte — a two-byte command cut right after its
    // introducer by a byte-cap truncation
    expect(stripAnsiText('ok \x1bD')).toBe('ok ')
    expect(stripAnsiText('ok \x1bM')).toBe('ok ')
    expect(stripAnsiText('ok \x1b7')).toBe('ok ')
    expect(stripAnsiText('ok \x1b(')).toBe('ok ')
  })

  it('keeps mid-stream two-byte ESC commands (end-anchored alternative cannot eat them)', () => {
    // The one-byte truncated-tail alternative is END-ANCHORED: mid-stream
    // these commands are complete data and NO pass touches them — the ESC
    // survives verbatim (pinned the same way by the mixed-stream test's
    // `\x1b7saved` tail; the ≤20-line branch's converter shows the stray
    // second byte, the documented divergence). Only the end-of-input form
    // is buffered as Incomplete by the converter and stripped here.
    expect(stripAnsiText('a\x1bDb')).toBe('a\x1bDb')
    expect(stripAnsiText('a\x1b7b')).toBe('a\x1b7b')
  })

  it('strips a malformed OSC that carries an embedded escape (complete pass cannot match it)', () => {
    // The OSC payload stops at the embedded CSI opener, so the complete
    // pattern never matches; after the CSI pass consumes the embedded
    // sequence the leftover pass removes opener + payload + BEL whole —
    // the converter displays none of these bytes either.
    expect(stripAnsiText('a\x1b]0;ab\x1b[31mcd\x07b')).toBe('ab')
    // ST-terminated variant
    expect(stripAnsiText('a\x1b]0;t\x1b[31mb\x1b\\c')).toBe('ac')
  })

  it('strips an OSC terminated by a bare trailing ESC (the tail pass would strand the payload)', () => {
    // The dangling-lone-ESC alternative of the tail pass would consume only
    // the final ESC and leave `]0;title` behind; the leftover pass runs
    // first and removes opener + payload, then the tail removes the ESC.
    expect(stripAnsiText('x\x1b]0;title\x1b')).toBe('x')
  })

  it('strips a mixed real-world stream in one pass', () => {
    const stream =
      '\x1b]0;term\x07' +
      '\x1b[32m✓\x1b[0m build \x1b]8;;https://ci/run/7\x07#7\x1b]8;;\x07 ' +
      '\x1b[38:2::0:255:0mpassed\x1b[39m\n' +
      '\x1b7saved'
    expect(stripAnsiText(stream)).toBe('✓ build #7 passed\n\x1b7saved')
  })
})
