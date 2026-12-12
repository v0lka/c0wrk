// @vitest-environment jsdom
//
// The F1 keyboard-shortcuts help modal: closed → no dialog in the DOM; open
// → the curated sections render with the two platform columns; the
// Workspace-tabs section appears only while the effective tabs flag is on
// (with the tab bar hidden its cycling chords are inert — the modal never
// advertises dead keys).

import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { KeyboardHelpModal } from './KeyboardHelpModal'
import { useKeyboardHelpStore } from '@/stores/keyboardHelpStore'
import { useUIStore } from '@/stores/uiStore'

let container: HTMLDivElement
let root: Root

function render(): void {
  act(() => {
    root.render(<KeyboardHelpModal />)
  })
}

beforeEach(() => {
  useKeyboardHelpStore.setState({ open: false })
  // The content tests run with tabs on so every section is in scope; the
  // gating case flips the flag itself.
  useUIStore.setState({ tabsEnabled: true })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
})

describe('KeyboardHelpModal', () => {
  it('renders nothing while closed', () => {
    render()
    expect(document.querySelector('[data-testid="keyboard-help-modal"]')).toBeNull()
    expect(document.querySelector('[role="dialog"]')).toBeNull()
  })

  it('renders the curated sections with the platform columns when open', () => {
    useKeyboardHelpStore.setState({ open: true })
    render()

    const modal = document.querySelector('[data-testid="keyboard-help-modal"]')
    expect(modal).not.toBeNull()

    const text = modal?.textContent ?? ''
    // Platform column headers.
    expect(text).toContain('macOS')
    expect(text).toContain('Windows / Linux')
    // Every section title.
    for (const title of ['Chat', 'Git', 'Workspace tabs', 'Interface', 'Panels', 'Shift + click']) {
      expect(text).toContain(title)
    }
    // One anchor action per section.
    for (const action of [
      'Search the conversation',
      'Commit from the message field',
      'Switch workspace tab',
      'Zoom the interface',
      'Resize panels',
      'Save a message as a file',
      'Run an action in a new session',
    ]) {
      expect(text).toContain(action)
    }
    // The yield note and the footer lines.
    expect(text).toContain('Not in the terminal or the file viewer')
    expect(text).toContain('F1 opens and closes this help')
    expect(text).toContain('any keyboard layout')
  })

  it('hides the Workspace-tabs section while the effective tabs flag is off', () => {
    useKeyboardHelpStore.setState({ open: true })
    useUIStore.setState({ tabsEnabled: false })
    render()

    const text = document.querySelector('[data-testid="keyboard-help-modal"]')?.textContent ?? ''
    expect(text).not.toContain('Workspace tabs')
    expect(text).not.toContain('Switch workspace tab')
    // The other sections stay.
    expect(text).toContain('Search the conversation')
    expect(text).toContain('Zoom the interface')
  })

  it('documents the Cmd/Ctrl asymmetry it exists to explain', () => {
    useKeyboardHelpStore.setState({ open: true })
    render()

    const modal = document.querySelector('[data-testid="keyboard-help-modal"]')
    const cells = Array.from(modal?.querySelectorAll('td') ?? [])
    const cellText = cells.map((cell) => cell.textContent ?? '')
    // The chat line-break row: Cmd+Enter never sends, while the git row's
    // Cmd+Enter commits — both chord cells are present.
    expect(cellText.join('\n')).toContain('⌘ Enter')
    expect(cellText.join('\n')).toContain('Ctrl Enter')
    // The search chord and the tab-cycling pair render as kbd chips.
    expect(modal?.querySelectorAll('kbd').length).toBeGreaterThan(0)
  })
})
