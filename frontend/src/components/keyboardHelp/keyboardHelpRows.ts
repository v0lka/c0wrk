// keyboardHelpRows — the row data behind the F1 keyboard-shortcuts help
// modal, the single source of the rendered copy. Curation policy,
// platform-column contract, and the tabs-section visibility gate:
// specs/domains/frontend/keyboard-help.md.
//
// A row spells its chords in one of two shapes: `mac`/`win` pairs when the
// platforms spell the chord differently, or `shared` for chords no platform
// or layout alters (named keys, mouse-modifier gestures) — rendered as one
// cell spanning both platform columns.

export interface KeyboardHelpRow {
  /** Stable id — asserted by the render tests, never shown. */
  id: string
  /** What the shortcut does — the row's action column. */
  action: string
  /** Chords identical on every platform (one spanning cell). */
  shared?: readonly string[]
  /** macOS chords, glyph form. Present unless `shared` carries the row. */
  mac?: readonly string[]
  /** Windows/Linux chords. Present unless `shared` carries the row. */
  win?: readonly string[]
  /** Clarification rendered under the chords. */
  note?: string
}

export interface KeyboardHelpSection {
  id: string
  title: string
  rows: readonly KeyboardHelpRow[]
}

/** The id of the section the modal renders only while the tabs flag is on. */
export const TABS_SECTION_ID = 'tabs'

export const KEYBOARD_HELP_SECTIONS: readonly KeyboardHelpSection[] = [
  {
    id: 'chat',
    title: 'Chat',
    rows: [
      {
        id: 'chat-find',
        action: 'Search the conversation',
        mac: ['⌘ F'],
        win: ['Ctrl F'],
        note: 'Not in the terminal or the file viewer — those own their own find.',
      },
      {
        id: 'chat-search-navigation',
        action: 'Search navigation',
        shared: ['Enter', 'Shift Enter', 'Esc'],
        note: 'Next match, previous match, and back to the chat — the query is kept.',
      },
      {
        id: 'chat-line-break',
        action: 'Add a line break without sending',
        mac: ['⌘ Enter'],
        win: ['Ctrl Enter'],
        note: 'Enter sends the message; Shift+Enter and Cmd/Ctrl+Enter only break the line.',
      },
    ],
  },
  {
    id: 'git',
    title: 'Git',
    rows: [
      {
        id: 'git-commit',
        action: 'Commit from the message field',
        mac: ['⌘ Enter'],
        win: ['Ctrl Enter'],
        note: 'In the commit message box Enter only adds a line break.',
      },
    ],
  },
  {
    id: TABS_SECTION_ID,
    title: 'Workspace tabs',
    rows: [
      {
        id: 'tabs-cycle',
        action: 'Switch workspace tab',
        mac: ['⌘⇧ ]', '⌘⇧ ['],
        win: ['Ctrl Tab', 'Ctrl Shift Tab'],
        note: 'Needs two or more tabs and wraps around. Ctrl+Tab and Ctrl+Shift+Tab also work on macOS; Windows and Linux also take Ctrl+PageDown / Ctrl+PageUp.',
      },
    ],
  },
  {
    id: 'interface',
    title: 'Interface',
    rows: [
      {
        id: 'ui-zoom',
        action: 'Zoom the interface',
        mac: ['⌘ +', '⌘ −'],
        win: ['Ctrl +', 'Ctrl −'],
        note: 'Ctrl/Cmd + mouse wheel zooms the same; the scale HUD that appears carries the reset button.',
      },
    ],
  },
  {
    id: 'panels',
    title: 'Panels',
    rows: [
      {
        id: 'panel-resize',
        action: 'Resize panels',
        shared: ['Tab, then arrow keys'],
        note: 'Focus a divider with Tab, then ↑/↓ resizes the chat input panel and ←/→ the sidebar and file viewer; Shift widens the step to 50px (10px plain); in the CHAT-mode sidebar Home/End jump to the extremes.',
      },
    ],
  },
  {
    id: 'mouse',
    title: 'Shift + click',
    rows: [
      {
        id: 'mouse-save-message',
        action: 'Save a message as a file',
        shared: ['Shift + click'],
        note: "While Shift is held, a message's Copy button becomes Save — the message downloads as a .md file.",
      },
      {
        id: 'mouse-new-session',
        action: 'Run an action in a new session',
        shared: ['Shift + click'],
        note: 'Research, Specs, and Papers action buttons dispatch their prompt to a separate session instead of the current one.',
      },
    ],
  },
]
