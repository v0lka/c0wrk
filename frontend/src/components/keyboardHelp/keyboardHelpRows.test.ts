// Structural contract of the F1 help row data: ids unique, actions present,
// every row carries chords in exactly one shape (shared, or both mac and
// win non-empty), notes are non-empty strings, and the curated catalog keeps
// its anchors — the modal is only as honest as this data.

import { describe, it, expect } from 'vitest'
import { KEYBOARD_HELP_SECTIONS, TABS_SECTION_ID, type KeyboardHelpRow } from './keyboardHelpRows'

const rows: KeyboardHelpRow[] = KEYBOARD_HELP_SECTIONS.flatMap((section) =>
  section.rows.map((row) => row),
)

describe('keyboardHelpRows', () => {
  it('section ids are unique and non-empty', () => {
    const ids = KEYBOARD_HELP_SECTIONS.map((section) => section.id)
    expect(ids.length).toBeGreaterThan(0)
    expect(new Set(ids).size).toBe(ids.length)
    for (const id of ids) expect(id.length).toBeGreaterThan(0)
  })

  it('row ids are unique across the whole catalog', () => {
    const ids = rows.map((row) => row.id)
    expect(ids.length).toBeGreaterThan(0)
    expect(new Set(ids).size).toBe(ids.length)
  })

  it('every row carries an action and chords in exactly one shape', () => {
    for (const row of rows) {
      expect(row.action.length).toBeGreaterThan(0)
      if (row.shared !== undefined) {
        // The shared shape owns the row: platform cells are absent.
        expect(row.mac).toBeUndefined()
        expect(row.win).toBeUndefined()
        expect(row.shared.length).toBeGreaterThan(0)
      } else {
        expect(row.mac).toBeDefined()
        expect(row.win).toBeDefined()
        expect(row.mac?.length).toBeGreaterThan(0)
        expect(row.win?.length).toBeGreaterThan(0)
      }
      if (row.note !== undefined) expect(row.note.length).toBeGreaterThan(0)
    }
  })

  it('keeps the curated anchor rows (the catalog the modal promises)', () => {
    const ids = new Set(rows.map((row) => row.id))
    for (const id of [
      'chat-find',
      'chat-search-navigation',
      'chat-line-break',
      'git-commit',
      'tabs-cycle',
      'ui-zoom',
      'panel-resize',
      'mouse-save-message',
      'mouse-new-session',
    ]) {
      expect(ids.has(id)).toBe(true)
    }
  })

  it('the tabs section carries its fixed id (the modal gates on it)', () => {
    expect(KEYBOARD_HELP_SECTIONS.some((section) => section.id === TABS_SECTION_ID)).toBe(true)
  })
})
