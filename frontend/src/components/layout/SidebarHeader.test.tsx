// @vitest-environment jsdom
//
// SidebarHeader — the Settings gear lives here in BOTH tab-bar modes: it is
// unconditional (the same single entry point it has always been), whether the
// workspace tab bar is enabled or not.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// The radar indicator drags its own store/api subtree — not under test here.
vi.mock('./ActiveSessionsIndicator', () => ({ ActiveSessionsIndicator: () => null }))

// The CODE-toggle target resolution is under test: capture the switch calls.
const { switchProjectMock } = vi.hoisted(() => ({
  switchProjectMock: vi.fn<(id: string) => Promise<void>>().mockResolvedValue(undefined),
}))
vi.mock('@/hooks/useProjectSwitchState', () => ({
  useProjectSwitchState: () => switchProjectMock,
}))

import { SidebarHeader } from './SidebarHeader'
import { useUIStore } from '@/stores/uiStore'
import { useSettingsStore } from '@/stores/settingsStore'
import { useProjectStore } from '@/stores/projectStore'
import { useKeyboardHelpStore } from '@/stores/keyboardHelpStore'
import type { ProjectInfo } from '@/types/models'

let container: HTMLDivElement
let root: Root

function renderHeader(): void {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(<SidebarHeader onToggleCollapse={() => {}} collapsed={false} />)
  })
}

function gear(): HTMLButtonElement | null {
  return container.querySelector<HTMLButtonElement>('button[aria-label="Settings"]')
}

function help(): HTMLButtonElement | null {
  return container.querySelector<HTMLButtonElement>('button[aria-label="Keyboard shortcuts (F1)"]')
}

beforeEach(() => {
  useUIStore.setState({ tabsEnabled: false })
  useSettingsStore.setState({ open: false, activeTab: 'general' })
  useProjectStore.setState({
    projects: null,
    activeProjectId: null,
    lastRealProjectId: null,
    createDialogOpen: false,
  })
  useKeyboardHelpStore.setState({ open: false })
  switchProjectMock.mockClear().mockResolvedValue(undefined)
})

afterEach(() => {
  act(() => {
    root?.unmount()
  })
  container?.remove()
  document.body.innerHTML = ''
})

describe('SidebarHeader settings gear', () => {
  it("renders the gear with the tab bar off (today's UI)", () => {
    renderHeader()
    expect(gear()).not.toBeNull()
  })

  it('renders the gear with the tab bar on too (the header keeps its entry point)', () => {
    act(() => {
      useUIStore.setState({ tabsEnabled: true })
    })
    renderHeader()
    // The rest of the header is untouched — collapse and mode toggles stay.
    expect(container.querySelector('button[aria-label="Collapse sidebar"]')).not.toBeNull()
    expect(gear()).not.toBeNull()
  })

  it('opens Settings on the default tab', () => {
    renderHeader()
    act(() => {
      gear()?.click()
    })
    const settings = useSettingsStore.getState()
    expect(settings.open).toBe(true)
    expect(settings.activeTab).toBe('general')
  })
})

describe('SidebarHeader keyboard-help button', () => {
  it('renders the circled-question help button to the LEFT of the Settings gear', () => {
    renderHeader()
    const helpButton = help()
    const gearButton = gear()
    expect(helpButton).not.toBeNull()
    expect(gearButton).not.toBeNull()
    // DOM order = visual order in the header row: help first, gear after.
    expect(
      helpButton!.compareDocumentPosition(gearButton!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).not.toBe(0)
  })

  it('carries the F1 tooltip', () => {
    renderHeader()
    expect(help()?.title).toBe('Keyboard shortcuts (F1)')
  })

  it('opens the keyboard-shortcuts modal', () => {
    renderHeader()
    expect(useKeyboardHelpStore.getState().open).toBe(false)
    act(() => {
      help()?.click()
    })
    expect(useKeyboardHelpStore.getState().open).toBe(true)
  })
})

describe('SidebarHeader CODE toggle — archived projects are never targets (ADR-169 D5)', () => {
  function makeProject(overrides: Partial<ProjectInfo> & { id: string }): ProjectInfo {
    return {
      name: `Project ${overrides.id}`,
      workspace_path: '/tmp',
      is_external: false,
      is_no_project: false,
      archived: false,
      created_at: '2026-01-01T00:00:00Z',
      last_active_at: '2026-01-01T00:00:00Z',
      ...overrides,
    }
  }

  function codeButton(): HTMLButtonElement | undefined {
    return Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('CODE'),
    )
  }

  it('switches to the last real project when it is still live', async () => {
    const np = makeProject({ id: 'np', is_no_project: true })
    const p1 = makeProject({ id: 'p1', last_active_at: '2026-02-01T00:00:00Z' })
    useProjectStore.setState({ projects: [np, p1], activeProjectId: 'np', lastRealProjectId: 'p1' })
    renderHeader()

    await act(async () => {
      codeButton()?.click()
    })

    expect(switchProjectMock).toHaveBeenCalledTimes(1)
    expect(switchProjectMock).toHaveBeenCalledWith('p1')
  })

  it('an archived lastRealProjectId falls back to the most recently active LIVE real project', async () => {
    const np = makeProject({ id: 'np', is_no_project: true })
    // p1 is the more recently active one, but it is ARCHIVED — never a target.
    const p1 = makeProject({ id: 'p1', archived: true, last_active_at: '2026-03-01T00:00:00Z' })
    const p2 = makeProject({ id: 'p2', last_active_at: '2026-02-01T00:00:00Z' })
    useProjectStore.setState({ projects: [np, p1, p2], activeProjectId: 'np', lastRealProjectId: 'p1' })
    renderHeader()

    await act(async () => {
      codeButton()?.click()
    })

    // The backend refuses a switch into an archived project (typed
    // ErrProjectArchived + toast) — without the fallback the user would be
    // stranded in CHAT with nothing but the toast.
    expect(switchProjectMock).toHaveBeenCalledTimes(1)
    expect(switchProjectMock).toHaveBeenCalledWith('p2')
  })

  it('with every real project archived, the CODE toggle opens the create-project dialog and switches nowhere', async () => {
    const np = makeProject({ id: 'np', is_no_project: true })
    const p1 = makeProject({ id: 'p1', archived: true })
    useProjectStore.setState({ projects: [np, p1], activeProjectId: 'np', lastRealProjectId: 'p1' })
    renderHeader()

    await act(async () => {
      codeButton()?.click()
    })

    // The startup picker's null case: no live real project to land on, so
    // CODE onboards into project creation instead of a refused switch.
    expect(useProjectStore.getState().createDialogOpen).toBe(true)
    expect(switchProjectMock).not.toHaveBeenCalled()
  })
})
