// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MCPSettings } from './MCPSettings'
import { getMCPServers, getMCPStatus, getToolList, updateMCPServers } from '@/api/mcp'
import { getCapabilityModes, getMCPPathExtensions, updateCapabilityModes, updateMCPPathExtensions } from '@/api/capabilities'
import { logger } from '@/lib/logger'
import type { CapabilityModes, MCPServerConfig } from '@/types/models'

vi.mock('@/api/mcp', () => ({
  getMCPServers: vi.fn(), getMCPStatus: vi.fn(), getToolList: vi.fn(), updateMCPServers: vi.fn(),
}))
vi.mock('@/api/capabilities', () => ({
  getCapabilityModes: vi.fn(), updateCapabilityModes: vi.fn(),
  getMCPPathExtensions: vi.fn(), updateMCPPathExtensions: vi.fn(),
}))
// Scoped logger spy: the deliberately exercised failure paths below DO log
// (the api wrapper and the component both report the failed load/save), and
// the tests assert those diagnostics instead of letting them leak to stderr.
vi.mock('@/lib/logger', () => ({ logger: { error: vi.fn(), warn: vi.fn() } }))
vi.mock('@/api/runtime', () => ({ subscribe: vi.fn(() => () => {}) }))

const config: MCPServerConfig = {
  transport: 'http', command: 'preserved', args: ['arg'], env: { KEY: '${ENV_VALUE}' },
  url: 'http://localhost:8080/mcp', headers: { Header: 'value' }, timeout: '30s', call_timeout: '2m',
}
let configs: Record<string, MCPServerConfig>
let caps: Record<string, CapabilityModes>
// The persisted mcp.path_extensions list the PATH editor loads and saves.
let pathExtensions: string[]
let container: HTMLDivElement
let root: Root

beforeEach(async () => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  configs = { srv: { ...config }, other: { ...config } }
  caps = { srv: { chat_mode: 'auto', code_mode: 'auto' }, other: { chat_mode: 'manual', code_mode: 'disabled' } }
  pathExtensions = []
  vi.mocked(getMCPServers).mockImplementation(async () => configs)
  vi.mocked(getMCPStatus).mockImplementation(async () => Object.entries(configs).map(([name, cfg]) => ({
    name, transport: cfg.transport, connected: true, starting: false, tool_count: 0, tools: [],
    chat_mode: caps[name]?.chat_mode ?? 'auto', code_mode: caps[name]?.code_mode ?? 'auto',
  })))
  vi.mocked(getToolList).mockResolvedValue([])
  vi.mocked(getCapabilityModes).mockImplementation(async () => ({ skills: {}, agents: {}, mcp: caps }))
  vi.mocked(updateMCPServers).mockImplementation(async (next) => { configs = next })
  vi.mocked(updateCapabilityModes).mockImplementation(async (_section, next) => { caps = next })
  vi.mocked(getMCPPathExtensions).mockImplementation(async () => pathExtensions)
  vi.mocked(updateMCPPathExtensions).mockImplementation(async (next) => { pathExtensions = next })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  await act(async () => { root.render(<MCPSettings />) })
  act(() => { container.querySelector<HTMLElement>('[data-slot="collapsible-trigger"]')!.click() })
})

afterEach(() => {
  act(() => { root.unmount() })
  container.remove()
  document.body.innerHTML = ''
  vi.resetAllMocks()
  vi.unstubAllGlobals()
})

function trigger(context: 'chat' | 'code', name = 'srv'): HTMLButtonElement {
  return container.querySelector<HTMLButtonElement>(`[aria-label="${name} ${context} mode"]`)!
}

async function chooseMode(context: 'chat' | 'code', mode: string) {
  await act(async () => { trigger(context).dispatchEvent(new MouseEvent('pointerdown', { bubbles: true })) })
  const item = Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]'))
    .find((el) => el.textContent === mode)
  expect(item).toBeDefined()
  await act(async () => { item!.click() })
}

// --- Executable PATH (mcp.path_extensions) helpers ---

function pathInput(): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('input[aria-label="New PATH directory"]')
  if (!input) throw new Error('PATH directory input not found')
  return input
}

/** Type into a controlled input via the native setter (the repo idiom). */
function typeInto(input: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
  if (!setter) throw new Error('native input setter not found')
  act(() => {
    setter.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

/** A button by its aria-label (icon buttons) or visible text (text buttons). */
function pathButton(label: string): HTMLButtonElement {
  const button = Array.from(container.querySelectorAll('button'))
    .find((el) => el.getAttribute('aria-label') === label || el.textContent?.trim() === label)
  if (!button) throw new Error(`button ${label} not found`)
  return button
}

/** The Save button by its stable test id — its visible text flips to
 *  "Saving…" mid-flight, so a text match would miss it exactly then. */
function saveButton(): HTMLButtonElement {
  const button = container.querySelector<HTMLButtonElement>('[data-testid="mcp-path-extensions-save"]')
  if (!button) throw new Error('Save button not found')
  return button
}

function resetButton(): HTMLButtonElement {
  const button = container.querySelector<HTMLButtonElement>('[data-testid="mcp-path-extensions-reset"]')
  if (!button) throw new Error('Reset button not found')
  return button
}

function pathChips(): string[] {
  return Array.from(container.querySelectorAll<HTMLElement>('[data-testid="mcp-path-extension"] code'))
    .map((el) => el.textContent ?? '')
}

async function addPath(value: string) {
  typeInto(pathInput(), value)
  await act(async () => { pathButton('Add PATH directory').click() })
}

/** Re-run the section's load (the header's Reload button) so a test's mock
 *  changes — made after beforeEach's initial render — reach the component. */
async function reloadSection() {
  const reload = Array.from(container.querySelectorAll('button'))
    .find((b) => b.getAttribute('title') === 'Reload servers')!
  await act(async () => { reload.click() })
}

describe('MCPSettings per-context capability modes', () => {
  it('persists a chat-mode change through the capabilities RPC, replacing the FULL mcp section', async () => {
    await chooseMode('chat', 'manual')
    expect(updateCapabilityModes).toHaveBeenCalledExactlyOnceWith('mcp', {
      srv: { chat_mode: 'manual', code_mode: 'auto' },
      other: { chat_mode: 'manual', code_mode: 'disabled' },
    })
    // The server config map is untouched by a mode change — the wire no
    // longer carries a per-server mode at all.
    expect(updateMCPServers).not.toHaveBeenCalled()
    expect(trigger('chat').textContent).toContain('manual')
    expect(trigger('code').textContent).toContain('auto')
  })

  it('persists a code-mode change independently of the chat context', async () => {
    await chooseMode('code', 'disabled')
    expect(updateCapabilityModes).toHaveBeenCalledExactlyOnceWith('mcp', {
      srv: { chat_mode: 'auto', code_mode: 'disabled' },
      other: { chat_mode: 'manual', code_mode: 'disabled' },
    })
    expect(trigger('chat').textContent).toContain('auto')
    expect(trigger('code').textContent).toContain('disabled')
  })

  it('does not save when reselecting the current mode', async () => {
    await chooseMode('chat', 'auto')
    expect(updateCapabilityModes).not.toHaveBeenCalled()
  })

  it('disables mutation controls during a pending save and recovers after completion', async () => {
    let complete!: () => void
    vi.mocked(updateCapabilityModes).mockImplementation((_section, next) => new Promise<void>((resolve) => {
      complete = () => { caps = next; resolve() }
    }))
    await chooseMode('chat', 'manual')
    expect(trigger('chat').disabled).toBe(true)
    expect(trigger('code').disabled).toBe(true)
    for (const label of ['Edit', 'Delete', 'Add Server']) {
      const button = Array.from(container.querySelectorAll('button')).find((el) => el.textContent?.trim() === label)!
      expect(button.disabled).toBe(true)
    }
    expect(document.querySelector('[role="menu"]')).toBeNull()
    await act(async () => { complete() })
    expect(trigger('chat').disabled).toBe(false)
    expect(trigger('chat').textContent).toContain('manual')
    expect(updateCapabilityModes).toHaveBeenCalledTimes(1)
  })

  it('shows a failed update and retains the previous mode, allowing retry', async () => {
    vi.mocked(updateCapabilityModes).mockRejectedValueOnce(new Error('Unable to save modes'))
    vi.mocked(logger.error).mockClear()
    await chooseMode('chat', 'manual')
    // The failed save surfaces in the banner; the component itself logs
    // nothing on this path (the api wrapper's diagnostic is mocked away).
    expect(vi.mocked(logger.error)).not.toHaveBeenCalled()
    expect(container.textContent).toContain('Unable to save modes')
    expect(trigger('chat').textContent).toContain('auto')
    expect(trigger('chat').disabled).toBe(false)
    await chooseMode('chat', 'manual')
    expect(container.textContent).not.toContain('Unable to save modes')
    expect(trigger('chat').textContent).toContain('manual')
  })

  it('keeps mode selectors disabled (and shows the error) when capabilities failed to load', async () => {
    // Reload with a failing capabilities load: the server list still renders
    // (status comes from GetMCPStatus), but the selectors must stay disabled
    // — updateCapabilityModes REPLACES the whole section, and writing from a
    // half-known map would reset every other server's modes.
    vi.mocked(getCapabilityModes).mockRejectedValue(new Error('caps down'))
    const reload = Array.from(container.querySelectorAll('button'))
      .find((b) => b.getAttribute('title') === 'Reload servers')!
    vi.mocked(logger.error).mockClear()
    await act(async () => { reload.click() })
    // The component reports the failed capabilities load exactly once —
    // intercepted by the scoped spy instead of leaking to stderr. (The api
    // wrapper's own diagnostic is mocked away with the module.)
    expect(vi.mocked(logger.error)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(logger.error)).toHaveBeenCalledWith('Failed to load capability modes:', expect.any(Error))
    expect(container.textContent).toContain('caps down')
    const chatTrigger = container.querySelector<HTMLButtonElement>('[aria-label="srv chat mode"]')
    expect(chatTrigger).not.toBeNull()
    expect(chatTrigger!.disabled).toBe(true)
    // A disabled trigger cannot open its menu, so nothing can be selected…
    await act(async () => { chatTrigger!.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true })) })
    expect(document.querySelector('[role="menu"]')).toBeNull()
    // …and nothing reaches the capabilities RPC.
    expect(updateCapabilityModes).not.toHaveBeenCalled()
  })
})

describe('MCPSettings Executable PATH (mcp.path_extensions)', () => {
  it('renders one chip per persisted entry, in order, with Save disabled while the draft matches', async () => {
    pathExtensions = ['/opt/nvm/bin', '/usr/local/bin']
    await reloadSection()

    expect(pathChips()).toEqual(['/opt/nvm/bin', '/usr/local/bin'])
    expect(saveButton().disabled).toBe(true)
    expect(resetButton().disabled).toBe(true)
    expect(updateMCPPathExtensions).not.toHaveBeenCalled()
  })

  it('adds a directory (trimmed) and saves the FULL list in one call', async () => {
    pathExtensions = ['/opt/nvm/bin']
    await reloadSection()

    await addPath('  ~/.nvm/versions/node/v20/bin  ')
    expect(pathChips()).toEqual(['/opt/nvm/bin', '~/.nvm/versions/node/v20/bin'])
    expect(pathInput().value).toBe('')
    expect(saveButton().disabled).toBe(false)

    await act(async () => { saveButton().click() })

    expect(updateMCPPathExtensions).toHaveBeenCalledExactlyOnceWith(['/opt/nvm/bin', '~/.nvm/versions/node/v20/bin'])
    // A server-config save is a different write; the PATH edit must not touch it.
    expect(updateMCPServers).not.toHaveBeenCalled()
    // The successful save reloads the section: the chips re-render from the
    // persisted list and the editor is clean again.
    expect(pathChips()).toEqual(['/opt/nvm/bin', '~/.nvm/versions/node/v20/bin'])
    expect(saveButton().disabled).toBe(true)
  })

  it('removes a directory and saves the list without it', async () => {
    pathExtensions = ['/opt/nvm/bin', '/usr/local/bin']
    await reloadSection()

    await act(async () => { pathButton('Remove PATH directory /opt/nvm/bin').click() })
    expect(pathChips()).toEqual(['/usr/local/bin'])

    await act(async () => { saveButton().click() })
    expect(updateMCPPathExtensions).toHaveBeenCalledExactlyOnceWith(['/usr/local/bin'])
  })

  it('clearing every entry saves an empty list', async () => {
    pathExtensions = ['/opt/nvm/bin']
    await reloadSection()

    await act(async () => { pathButton('Remove PATH directory /opt/nvm/bin').click() })
    expect(pathChips()).toEqual([])
    await act(async () => { saveButton().click() })
    expect(updateMCPPathExtensions).toHaveBeenCalledExactlyOnceWith([])
  })

  it('rejects an entry carrying the PATH separator inline, without an RPC', async () => {
    await addPath('/opt/bin:/usr/bin')

    expect(pathChips()).toEqual([])
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('PATH separator')
    expect(pathInput().getAttribute('aria-invalid')).toBe('true')
    // Nothing to save: the draft never changed.
    expect(saveButton().disabled).toBe(true)
    expect(updateMCPPathExtensions).not.toHaveBeenCalled()
  })

  it('keeps Add disabled for a blank entry (nothing to add, nothing to validate)', async () => {
    typeInto(pathInput(), '   ')
    expect(pathButton('Add PATH directory').disabled).toBe(true)
    expect(container.querySelector('[role="alert"]')).toBeNull()
    expect(updateMCPPathExtensions).not.toHaveBeenCalled()
  })

  it('rejects a duplicate of an existing entry inline', async () => {
    pathExtensions = ['/opt/nvm/bin']
    await reloadSection()

    await addPath('/opt/nvm/bin')
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('already in the list')
    expect(pathChips()).toEqual(['/opt/nvm/bin'])
    expect(updateMCPPathExtensions).not.toHaveBeenCalled()
  })

  it('adds on Enter and resets a dirty draft back to the persisted list', async () => {
    pathExtensions = ['/opt/nvm/bin']
    await reloadSection()

    typeInto(pathInput(), '/new/bin')
    await act(async () => { pathInput().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })) })
    expect(pathChips()).toEqual(['/opt/nvm/bin', '/new/bin'])
    expect(resetButton().disabled).toBe(false)

    await act(async () => { resetButton().click() })
    expect(pathChips()).toEqual(['/opt/nvm/bin'])
    expect(saveButton().disabled).toBe(true)
    expect(updateMCPPathExtensions).not.toHaveBeenCalled()
  })

  it('shows a rejected save inline, keeps the draft, and allows a retry', async () => {
    vi.mocked(updateMCPPathExtensions).mockRejectedValueOnce(new Error('invalid MCP PATH extensions: mcp.path_extensions[1] duplicates mcp.path_extensions[0]'))
    await addPath('/new/bin')

    await act(async () => { saveButton().click() })
    expect(container.querySelector('[data-testid="mcp-path-extensions-error"]')?.textContent)
      .toContain('invalid MCP PATH extensions')
    // The draft survives the rejection so the user can fix and retry.
    expect(pathChips()).toEqual(['/new/bin'])
    expect(saveButton().disabled).toBe(false)

    await act(async () => { saveButton().click() })
    expect(updateMCPPathExtensions).toHaveBeenCalledTimes(2)
    expect(container.querySelector('[data-testid="mcp-path-extensions-error"]')).toBeNull()
  })

  it('disables the editor while its own save is in flight, and the server save with it', async () => {
    let complete!: () => void
    vi.mocked(updateMCPPathExtensions).mockImplementation((next) => new Promise<void>((resolve) => {
      complete = () => { pathExtensions = next; resolve() }
    }))
    await addPath('/new/bin')

    await act(async () => { saveButton().click() })
    expect(saveButton().textContent).toContain('Saving')
    expect(saveButton().disabled).toBe(true)
    expect(pathInput().disabled).toBe(true)
    const addServer = Array.from(container.querySelectorAll('button')).find((el) => el.textContent?.trim() === 'Add Server')!
    expect(addServer.disabled).toBe(true)

    await act(async () => { complete() })
    expect(updateMCPPathExtensions).toHaveBeenCalledTimes(1)
  })

  it('keeps the editor disabled (and logs once) when the list failed to load, without blanking the servers', async () => {
    vi.mocked(getMCPPathExtensions).mockRejectedValue(new Error('paths down'))
    vi.mocked(logger.error).mockClear()
    await reloadSection()

    expect(vi.mocked(logger.error)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(logger.error)).toHaveBeenCalledWith('Failed to load MCP PATH extensions:', expect.any(Error))
    expect(container.textContent).toContain('paths down')
    expect(container.textContent).toContain('Unavailable — the PATH extensions list could not be loaded.')
    expect(pathInput().disabled).toBe(true)
    expect(saveButton().disabled).toBe(true)
    // The server list is a different read; it must still render.
    expect(trigger('chat')).not.toBeNull()
    expect(updateMCPPathExtensions).not.toHaveBeenCalled()
  })
})
