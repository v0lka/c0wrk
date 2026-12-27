// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Mock the API layer: the component must not touch real Wails bindings.
const updateSecuritySettingsMock = vi.fn()
vi.mock('@/api/config', () => ({
  getSecuritySettings: vi.fn().mockResolvedValue({
    groups: {
      local_read: { policy: 'allow' },
      remote_read: { policy: 'allow' },
      local_write: { policy: 'user_confirm' },
      execute: { policy: 'user_confirm', blocklist: ['rm\\s+-rf\\s+/'] },
      local_mcp: { policy: 'user_confirm' },
      remote_mcp: { policy: 'user_confirm' },
      remote_write: { policy: 'user_confirm' },
    },
    auto_approve_workspace_writes: false,
    autonomy_mode: 'standard',
    judge_available: false,
  }),
  updateSecuritySettings: (...args: unknown[]) => updateSecuritySettingsMock(...args),
  getShellExecSettings: vi.fn().mockResolvedValue({
    bash_exec: { command: [], shell: '' },
    posh_exec: { command: [], shell: '' },
  }),
  updateShellExecSettings: vi.fn().mockResolvedValue(undefined),
}))

// Failure-path tests (backend rejections on load/save) intentionally make
// SecuritySettings' logger.error fire; mock the logger so the expected
// errors don't pollute vitest output.
vi.mock('@/lib/logger', () => ({
  logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}))

vi.mock('@/api/mcp', () => ({
  getToolList: vi.fn().mockResolvedValue([
    { name: 'read_file', description: 'Reads a file', source: 'core', group: 'local_read', policy: 'allow' },
    { name: 'bash_exec', description: 'Runs a shell command', source: 'core', group: 'execute', policy: 'user_confirm' },
    { name: 'query_graph', description: 'MCP tool', source: 'mcp:memory', group: 'local_mcp', policy: 'user_confirm' },
  ]),
}))

// The Trusted/Hardened repos dialogs (rendered by SecuritySettings) talk to
// the git-config-risk API; mocked so the button tests never touch Wails.
vi.mock('@/api/gitConfigRisk', () => ({
  getTrustedGitRepos: vi.fn().mockResolvedValue(['/Users/dev/repo-a']),
  removeTrustedGitRepo: vi.fn().mockResolvedValue(undefined),
  getHardenGitRepos: vi.fn().mockResolvedValue(['/srv/hardened-repo']),
  removeHardenGitRepo: vi.fn().mockResolvedValue(undefined),
}))

import { SecuritySettings } from './SecuritySettings'
import { getSecuritySettings } from '@/api/config'
import type { SecuritySettingsResponse, SilentModeSettings } from '@/types/models'
import { SettingsSearchProvider } from './search/SettingsSearchContext'
import { SETTINGS_SEARCH_UNITS } from './search/settingsSearchUnits'
import type { SettingsSearchFlags } from '@/lib/settingsSearch'

// Radix dropdown-menu popper positioning (autoUpdate) observes elements with
// ResizeObserver, which jsdom does not provide.
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

let container: HTMLDivElement
let root: Root
let previousRoot: Root | null = null

beforeEach(() => {
  updateSecuritySettingsMock.mockReset()
  // Unmount the previous render BEFORE wiping document.body: the dialog tests
  // portal Radix layers into body, and detaching those nodes out from under a
  // live React root leaves Radix's layer stack holding stale references (a
  // later removeChild then throws "node to be removed is not a child").
  if (previousRoot) {
    act(() => {
      previousRoot?.unmount()
    })
    previousRoot = null
  }
  container = document.createElement('div')
  document.body.replaceChildren(container)
  root = createRoot(container)
  previousRoot = root
})

const render = () =>
  act(async () => {
    await root.render(<SecuritySettings />)
  })

// The policy dropdowns are custom comboboxes built on the Radix
// dropdown-menu primitives (button trigger + portaled menu), not native
// <select>, so their colors are themable on Windows too. The trigger carries
// the aria-label; picking a value happens through the menu portaled to
// document.body.
const selects = () =>
  Array.from(container.querySelectorAll<HTMLButtonElement>('button[aria-haspopup="menu"]')).filter(
    // The shell-execution card carries its own shell-select menus; the
    // group/silent-mode assertions below count only SecuritySettings' own
    // dropdowns, so anything inside that card stays out of scope.
    (b) => !b.closest('[data-testid="shell-exec-card"]'),
  )

const findSelect = (ariaLabel: string) =>
  selects().find((s) => s.getAttribute('aria-label') === ariaLabel)

/** Open the combobox with `ariaLabel` and click its `optionLabel` option. */
async function pickOption(ariaLabel: string, optionLabel: string): Promise<void> {
  const trigger = findSelect(ariaLabel)
  if (!trigger) throw new Error(`${ariaLabel} dropdown not found`)
  // Radix's DropdownMenuTrigger toggles on `pointerdown`, not `click`; the
  // awaited act also lets Radix install its document-level listeners.
  await act(async () => {
    trigger.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    await new Promise((r) => setTimeout(r, 10))
  })
  const option = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]'))
    .find((o) => o.textContent?.includes(optionLabel))
  if (!option) throw new Error(`Option "${optionLabel}" not found in ${ariaLabel} menu`)
  await act(async () => {
    option.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
}

/** The segmented control's button for one autonomy mode. */
const autonomyButton = (mode: string) =>
  container.querySelector<HTMLButtonElement>(`button[data-testid="autonomy-mode-${mode}"]`)

/** Switch the autonomy mode through the segmented control (a save fires). */
async function switchMode(mode: string): Promise<void> {
  const button = autonomyButton(mode)
  if (!button) throw new Error(`autonomy mode segment "${mode}" not found`)
  await act(async () => {
    button.click()
  })
}

/** The payload of the most recent UpdateSecuritySettings call. */
const lastPayload = () => {
  const calls = updateSecuritySettingsMock.mock.calls
  return calls[calls.length - 1]![0] as {
    autonomy_mode: string
    silent_mode: unknown
    groups: Record<string, unknown>
  }
}

describe('SecuritySettings — group schema', () => {
  it('renders exactly seven group policy dropdowns', async () => {
    await render()
    // 7 group dropdowns — the reserved system group is never rendered.
    // selects() scopes to the "… policy" aria-label so unrelated menu buttons
    // in the tab (the shell-execution card's shell selects) stay out of scope.
    expect(selects()).toHaveLength(7)
    const labels = selects().map((s) => s.getAttribute('aria-label'))
    expect(labels).toContain('Execute policy')
    expect(labels).toContain('Remote Write policy')
    expect(labels.filter((l) => l?.startsWith('System'))).toHaveLength(0)
  })

  it('lists tools under their group and marks the tool-less remote_write group', async () => {
    await render()
    const text = container.textContent ?? ''
    expect(text).toContain('read_file')
    expect(text).toContain('bash_exec')
    expect(text).toContain('mcp:memory')
    expect(text).toContain('No tools currently map to this group.')
  })

  it('changing a group policy saves the full seven-group schema only', async () => {
    await render()
    await pickOption('Execute policy', 'Deny')

    expect(updateSecuritySettingsMock).toHaveBeenCalledTimes(1)
    const payload = updateSecuritySettingsMock.mock.calls[0]![0] as {
      groups: Record<string, { policy: string; blocklist?: string[] }>
      default_policy?: unknown
      tool_policies?: unknown
      auto_approve_workspace_writes: boolean
      autonomy_mode: string
    }
    // Exactly the seven groups, no legacy per-tool keys.
    expect(Object.keys(payload.groups).sort()).toEqual(
      ['execute', 'local_mcp', 'local_read', 'local_write', 'remote_mcp', 'remote_read', 'remote_write'],
    )
    expect(payload.groups['execute']!.policy).toBe('deny')
    expect(payload.groups['execute']!.blocklist).toEqual(['rm\\s+-rf\\s+/'])
    expect(payload.groups['local_read']!.policy).toBe('allow')
    expect(payload.default_policy).toBeUndefined()
    expect(payload.tool_policies).toBeUndefined()
    expect(payload.auto_approve_workspace_writes).toBe(false)
    expect(payload.autonomy_mode).toBe('standard')
  })

  it('de-verboses each setting description to one sentence trailing the "?" affordance', async () => {
    await render()
    const text = container.textContent ?? ''

    // The paragraph carrying `snippet` (its textContent is the one-line
    // digest — the affordance button renders no text) and its trailing "?"
    // affordance (the Radix tooltip is not opened here; SettingHint.test.tsx
    // owns the hover plumbing).
    const hintAfter = (snippet: string): Element | null => {
      const p = Array.from(container.querySelectorAll('p')).find((el) =>
        (el.textContent ?? '').includes(snippet),
      )
      return p?.querySelector('button[data-testid="setting-hint"]') ?? null
    }

    // Trusted repositories: the one-line digest is visible, the
    // removal/drift semantics ride the affordance.
    expect(text).toContain('Repositories whose git-config warning you dismissed with “Trust this repo”')
    expect(text).not.toContain('Removing an entry re-enables the warning.')
    expect(hintAfter('Repositories whose git-config warning')).not.toBeNull()
    // Hardened repositories.
    expect(text).toContain('Repositories you marked “Harden” on the git-config warning')
    expect(text).not.toContain('never become raw-git eligible')
    expect(hintAfter('Repositories you marked “Harden”')).not.toBeNull()
    // Auto-approve workspace writes.
    expect(text).toContain('File write tools skip confirmation inside the session roots')
    expect(text).not.toContain('write_file, edit_file, delete_file, delete_directory, create_directory')
    expect(hintAfter('File write tools skip confirmation')).not.toBeNull()
    // The policy footer keeps only its first sentence inline.
    expect(text).toContain('Policies apply to entire groups, not individual tools')
    expect(text).not.toContain('requires manual approval per call')
    expect(hintAfter('Policies apply to entire groups')).not.toBeNull()
  })

  it('a failed save surfaces the backend error and reverts the UI to the enforced settings', async () => {
    updateSecuritySettingsMock.mockRejectedValueOnce(
      new Error('security group "execute" blocklist pattern "(" does not compile'),
    )
    await render()

    const execSelect = findSelect('Execute policy')
    if (!execSelect) throw new Error('Execute policy dropdown not found')
    // getSecuritySettings has already run once for the initial load; count
    // from here so the assertion is independent of earlier tests.
    // vi.mocked() exposes the mock's call log while keeping the API type.
    const callsBefore = vi.mocked(getSecuritySettings).mock.calls.length

    await pickOption('Execute policy', 'Deny')

    // The backend rejection message is visible to the user...
    const text = container.textContent ?? ''
    expect(text).toContain('blocklist pattern "(" does not compile')
    // ...and the displayed policy re-syncs with the enforced state
    // (execute stays user_confirm from getSecuritySettings, not the
    // optimistic 'deny' that was never persisted). The combobox trigger
    // shows the effective option's label.
    expect(execSelect.textContent).toContain('User Confirm')
    expect(getSecuritySettings).toHaveBeenCalledTimes(callsBefore + 1) // rollback re-fetch
  })

  it('a Wails string rejection (not an Error) still surfaces the backend message', async () => {
    // Wails v2 rejects RPC failures with the Go error text as a plain string.
    updateSecuritySettingsMock.mockRejectedValueOnce(
      'security groups payload is missing: local_read, remote_mcp',
    )
    await render()

    await pickOption('Execute policy', 'Deny')

    const text = container.textContent ?? ''
    expect(text).toContain('missing: local_read, remote_mcp')
  })

  it('a failed initial load renders no editable controls (fail-closed) and retries into the settings', async () => {
    // The initial load fails: local group state would be empty, and any save
    // from it would replace every live policy with defaults. The component
    // must therefore not render the editable surface at all.
    vi.mocked(getSecuritySettings).mockRejectedValueOnce(new Error('config not initialized'))
    await render()

    expect(selects()).toHaveLength(0)
    const text = container.textContent ?? ''
    expect(text).toContain('Failed to load security settings: config not initialized')
    expect(text).toContain('Editing is disabled')
    expect(updateSecuritySettingsMock).not.toHaveBeenCalled()

    // Retry re-loads; the default mock resolves, so the editable surface
    // appears with the enforced policies.
    const retry = container.querySelector('button[type="button"]')
    if (!retry) throw new Error('Retry button not found')
    await act(async () => {
      retry.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })

    expect(selects()).toHaveLength(7)
    const execSelect = findSelect('Execute policy')
    // The combobox trigger shows the enforced policy's option label.
    expect(execSelect?.textContent).toContain('User Confirm')
  })

  it('opens the trusted repositories dialog from the Trusted repos button', async () => {
    await render()

    const btn = container.querySelector<HTMLButtonElement>('[data-testid="trusted-repos-open"]')
    expect(btn).not.toBeNull()
    await act(async () => {
      btn?.click()
    })

    // Radix portals the dialog content to document.body.
    const dlg = document.querySelector('[data-testid="trusted-repos-dialog"]')
    expect(dlg?.textContent).toContain('/Users/dev/repo-a')
  })

  it('opens the hardened repositories dialog from the Hardened repos button', async () => {
    await render()

    const btn = container.querySelector<HTMLButtonElement>('[data-testid="harden-repos-open"]')
    expect(btn).not.toBeNull()
    await act(async () => {
      btn?.click()
    })

    // Radix portals the dialog content to document.body.
    const dlg = document.querySelector('[data-testid="harden-repos-dialog"]')
    expect(dlg?.textContent).toContain('/srv/hardened-repo')
  })
})

describe('SecuritySettings — autonomy mode', () => {
  it('renders the segmented control with the three modes, standard checked by default', async () => {
    await render()

    expect(autonomyButton('standard')).not.toBeNull()
    expect(autonomyButton('assisted')).not.toBeNull()
    expect(autonomyButton('silent')).not.toBeNull()
    expect(autonomyButton('standard')?.getAttribute('aria-checked')).toBe('true')
    expect(autonomyButton('assisted')?.getAttribute('aria-checked')).toBe('false')

    // The selected mode's one-line digest is shown and states the terminal
    // difference honestly; the full explanation rides the trailing "?"
    // affordance (the Radix tooltip itself is covered by SettingHint.test.tsx
    // and is NOT opened here).
    const description = container.querySelector('[data-testid="autonomy-mode-description"]')
    expect(description?.textContent).toContain('Every gated decision waits for you')
    expect(description?.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })

  it('has no Smart Approve control anywhere (the flag is gone, not just unchecked)', async () => {
    await render()
    expect(container.textContent ?? '').not.toContain('Smart Approve')
    // Only the seven group dropdowns — no autonomy-era leftover toggle.
    expect(selects()).toHaveLength(7)
  })

  it('switching the mode persists it through UpdateSecuritySettings (Set round-trip)', async () => {
    await render()

    await switchMode('assisted')
    expect(lastPayload().autonomy_mode).toBe('assisted')
    expect(autonomyButton('assisted')?.getAttribute('aria-checked')).toBe('true')

    await switchMode('silent')
    expect(lastPayload().autonomy_mode).toBe('silent')

    await switchMode('standard')
    expect(lastPayload().autonomy_mode).toBe('standard')
  })

  it('restores the enforced mode from GetSecuritySettings (Get round-trip)', async () => {
    vi.mocked(getSecuritySettings).mockResolvedValueOnce(
      securityResponse({
        autonomy_mode: 'silent',
        silent_mode: {
          tool_confirm: { mode: 'judge' },
          user_confirm: { mode: 'deny' },
          step_limit: { mode: 'auto' },
          ask_user: { mode: 'enable' },
        },
      }),
    )
    await render()

    expect(autonomyButton('silent')?.getAttribute('aria-checked')).toBe('true')
    // The silent policy card is visible and carries the enforced sub-policy.
    expect(container.querySelector('[data-testid="silent-mode-card"]')).not.toBeNull()
    expect(findSelect('Ask user mode')?.textContent).toContain('Enable')
  })

  it('in standard and assisted the policy card is hidden', async () => {
    await render()
    expect(container.querySelector('[data-testid="silent-mode-card"]')).toBeNull()
    expect(container.querySelector('[data-testid="silent-mode-warning"]')).toBeNull()
    expect(container.querySelector('[data-testid="silent-mode-subpolicies"]')).toBeNull()
    // Only the seven group dropdowns.
    expect(selects()).toHaveLength(7)

    await switchMode('assisted')
    expect(container.querySelector('[data-testid="silent-mode-card"]')).toBeNull()
    expect(selects()).toHaveLength(7)
  })

  it('switching to silent persists the mode and reveals the four sub-policy editors', async () => {
    await render()
    await switchMode('silent')

    // 7 group dropdowns + 4 silent-mode sub-policy dropdowns.
    expect(selects()).toHaveLength(11)
    expect(findSelect('Tool confirmations mode')).toBeTruthy()
    expect(findSelect('User confirmations mode')).toBeTruthy()
    expect(findSelect('Step limit mode')).toBeTruthy()
    expect(findSelect('Ask user mode')).toBeTruthy()

    // The autonomy warning states the risk inside the policy card.
    const warning = container.querySelector('[data-testid="silent-mode-warning"]')
    expect(warning?.textContent).toContain('Autonomy warning')

    // Each sub-policy's visible text is the one-line digest (the verbose
    // lib copy no longer renders inline) and trails the "?" affordance; the
    // full mode semantics live in its tooltip (not opened here — hover
    // plumbing is SettingHint.test.tsx's domain).
    const subpolicies = container.querySelector('[data-testid="silent-mode-subpolicies"]')
    expect(subpolicies?.textContent).toContain('How a tool-confirmation card resolves')
    expect(subpolicies?.textContent).toContain('How a fail-closed judge CONFIRM resolves')
    expect(subpolicies?.textContent).toContain('How step-limit exhaustion resolves')
    expect(subpolicies?.textContent).toContain('Whether the ask_user tool stays available')
    expect(subpolicies?.textContent).not.toContain('Refines only the judge terminal')
    expect(subpolicies?.querySelectorAll('button[data-testid="setting-hint"]')).toHaveLength(4)

    expect(lastPayload().autonomy_mode).toBe('silent')
    expect(lastPayload().silent_mode).toEqual({
      tool_confirm: { mode: 'judge' },
      user_confirm: { mode: 'deny' },
      step_limit: { mode: 'auto' },
      ask_user: { mode: 'disable' },
    })
  })

  it('echoes silent_mode back on an unrelated save so it is never reset', async () => {
    await render()
    await pickOption('Execute policy', 'Deny')

    expect(lastPayload().autonomy_mode).toBe('standard')
    expect(lastPayload().silent_mode).toEqual({
      tool_confirm: { mode: 'judge' },
      user_confirm: { mode: 'deny' },
      step_limit: { mode: 'auto' },
      ask_user: { mode: 'disable' },
    })
  })

  it('changing a sub-policy persists the new mode', async () => {
    await render()
    await switchMode('silent')

    await pickOption('Ask user mode', 'Enable')

    expect(lastPayload().autonomy_mode).toBe('silent')
    expect(lastPayload().silent_mode).toEqual({
      tool_confirm: { mode: 'judge' },
      user_confirm: { mode: 'deny' },
      step_limit: { mode: 'auto' },
      ask_user: { mode: 'enable' },
    })
  })

  it('assisted without a judge warns about the degraded behavior without blocking the control', async () => {
    // Default mock: judge_available false, mode standard.
    await render()

    expect(container.querySelector('[data-testid="autonomy-judge-warning"]')).toBeNull()

    await switchMode('assisted')

    const warning = container.querySelector('[data-testid="autonomy-judge-warning"]')
    expect(warning?.textContent).toContain('Judge unavailable')
    expect(warning?.textContent).toContain('degrades to a confirmation card')
    // Non-blocking: every mode stays selectable.
    expect(autonomyButton('silent')?.disabled).toBe(false)
    expect(autonomyButton('standard')?.disabled).toBe(false)
  })

  it('assisted with a configured judge shows no warning', async () => {
    vi.mocked(getSecuritySettings).mockResolvedValueOnce(
      securityResponse({ autonomy_mode: 'assisted', judge_available: true }),
    )
    await render()

    expect(autonomyButton('assisted')?.getAttribute('aria-checked')).toBe('true')
    expect(container.querySelector('[data-testid="autonomy-judge-warning"]')).toBeNull()
  })
})

describe('SecuritySettings — silent mode judge gating', () => {
  /** Open the combobox menu; returns its rendered (portaled) menu items. */
  const openMenu = async (ariaLabel: string) => {
    const trigger = findSelect(ariaLabel)
    if (!trigger) throw new Error(`${ariaLabel} dropdown not found`)
    await act(async () => {
      trigger.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
      await new Promise((r) => setTimeout(r, 10))
    })
    return Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]'))
  }

  const menuItem = (items: HTMLElement[], label: string) => {
    const item = items.find((o) => o.textContent?.includes(label))
    if (!item) throw new Error(`Option "${label}" not found`)
    return item
  }

  it('warns (without blocking) for the selected judge-dependent modes while the judge is unavailable', async () => {
    // Judge unavailable, silent mode with the judge-dependent defaults
    // (step_limit: auto selected; tool_confirm starts on a fixed mode) — the
    // stored judge-dependent posture must be called out, and picking another
    // judge-dependent mode must stay possible (warning, not a block).
    vi.mocked(getSecuritySettings).mockResolvedValueOnce(
      securityResponse({
        autonomy_mode: 'silent',
        silent_mode: {
          tool_confirm: { mode: 'deny' },
          user_confirm: { mode: 'deny' },
          step_limit: { mode: 'auto' },
          ask_user: { mode: 'disable' },
        },
      }),
    )
    await render()

    const warning = container.querySelector('[data-testid="silent-mode-judge-warning"]')
    expect(warning?.textContent).toContain('Judge unavailable')
    expect(warning?.textContent).toContain('Step limit (Auto (judge decides))')
    expect(warning?.textContent).not.toContain('Tool confirmations')

    // The judge-dependent options are NOT disabled — and actually picking one
    // saves it (fail-closed is the documented behavior of the mode, so the
    // posture remains the operator's decision).
    const stepItems = await openMenu('Step limit mode')
    expect(menuItem(stepItems, 'Auto (judge decides)').matches('[data-disabled]')).toBe(false)
    await pickOption('Tool confirmations mode', 'Judge')
    expect(lastPayload().silent_mode).toMatchObject({ tool_confirm: { mode: 'judge' } })

    // With the now-selected judge-dependent tool_confirm the warning names it too.
    const updated = container.querySelector('[data-testid="silent-mode-judge-warning"]')
    expect(updated?.textContent).toContain('Tool confirmations (Judge)')
  })

  it('keeps the judge-dependent modes available when the judge is configured', async () => {
    vi.mocked(getSecuritySettings).mockResolvedValueOnce(
      securityResponse({
        autonomy_mode: 'silent',
        judge_available: true,
      }),
    )
    await render()

    expect(container.querySelector('[data-testid="silent-mode-judge-warning"]')).toBeNull()
    const toolItems = await openMenu('Tool confirmations mode')
    expect(menuItem(toolItems, 'Judge').matches('[data-disabled]')).toBe(false)
    const stepItems = await openMenu('Step limit mode')
    expect(menuItem(stepItems, 'Auto (judge decides)').matches('[data-disabled]')).toBe(false)
  })

  it('does not warn for a judge-independent posture without a judge', async () => {
    vi.mocked(getSecuritySettings).mockResolvedValueOnce(
      securityResponse({
        autonomy_mode: 'silent',
        silent_mode: {
          tool_confirm: { mode: 'deny' },
          user_confirm: { mode: 'deny' },
          step_limit: { mode: 'stop' },
          ask_user: { mode: 'disable' },
        },
      }),
    )
    await render()

    expect(container.querySelector('[data-testid="silent-mode-subpolicies"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="silent-mode-judge-warning"]')).toBeNull()

    // The fixed modes stay selectable without a judge.
    await pickOption('Tool confirmations mode', 'Allow')
    expect(lastPayload().silent_mode).toMatchObject({ tool_confirm: { mode: 'allow' } })
  })
})

describe('SecuritySettings — user confirmations gating', () => {
  /** A silent posture whose user_confirm value is the given mode. */
  const silentWithUserConfirm = (mode: string) =>
    securityResponse({
      autonomy_mode: 'silent',
      silent_mode: {
        tool_confirm: { mode: 'judge' },
        user_confirm: { mode },
        step_limit: { mode: 'auto' },
        ask_user: { mode: 'disable' },
      },
    })

  it('selecting Confirm opens the modal and issues NO save until it is confirmed', async () => {
    await render()
    await switchMode('silent')
    updateSecuritySettingsMock.mockClear()

    await pickOption('User confirmations mode', 'Confirm (unsafe)')

    // No RPC yet: the selection is gated behind the danger dialog.
    expect(updateSecuritySettingsMock).not.toHaveBeenCalled()
    // The danger dialog is open (Radix portals it to document.body)...
    expect(document.querySelector('[data-testid="user-confirm-danger-dialog"]')).not.toBeNull()
    // ...and the dropdown still shows the stored value (the gate reverted it).
    expect(findSelect('User confirmations mode')?.textContent).toContain('Deny')
  })

  it('cancelling the modal reverts the dropdown and saves nothing', async () => {
    await render()
    await switchMode('silent')
    updateSecuritySettingsMock.mockClear()

    await pickOption('User confirmations mode', 'Confirm (unsafe)')
    const cancel = document.querySelector<HTMLButtonElement>('[data-testid="user-confirm-danger-cancel"]')
    expect(cancel).not.toBeNull()
    await act(async () => {
      cancel?.click()
    })

    expect(updateSecuritySettingsMock).not.toHaveBeenCalled()
    expect(document.querySelector('[data-testid="user-confirm-danger-dialog"]')).toBeNull()
    expect(findSelect('User confirmations mode')?.textContent).toContain('Deny')
    expect(container.querySelector('[data-testid="silent-mode-user-confirm-warning"]')).toBeNull()
  })

  it('confirming the modal persists user_confirm = confirm and shows the persistent note', async () => {
    await render()
    await switchMode('silent')
    updateSecuritySettingsMock.mockClear()

    await pickOption('User confirmations mode', 'Confirm (unsafe)')
    const confirm = document.querySelector<HTMLButtonElement>('[data-testid="user-confirm-danger-confirm"]')
    expect(confirm).not.toBeNull()
    await act(async () => {
      confirm?.click()
    })

    expect(updateSecuritySettingsMock).toHaveBeenCalledTimes(1)
    expect(lastPayload().silent_mode).toEqual({
      tool_confirm: { mode: 'judge' },
      user_confirm: { mode: 'confirm' },
      step_limit: { mode: 'auto' },
      ask_user: { mode: 'disable' },
    })
    // The persistent danger note renders while the stored value is confirm.
    expect(
      container.querySelector('[data-testid="silent-mode-user-confirm-warning"]')?.textContent,
    ).toContain('Unattended confirm is on')
  })

  it('renders the persistent danger note for a stored confirm without opening the dialog', async () => {
    vi.mocked(getSecuritySettings).mockResolvedValueOnce(silentWithUserConfirm('confirm'))
    await render()

    expect(
      container.querySelector('[data-testid="silent-mode-user-confirm-warning"]')?.textContent,
    ).toContain('Unattended confirm is on')
    expect(document.querySelector('[data-testid="user-confirm-danger-dialog"]')).toBeNull()
    expect(findSelect('User confirmations mode')?.textContent).toContain('Confirm (unsafe)')
  })

  it('echoes user_confirm on every save so it is never reset to a default', async () => {
    await render()
    await switchMode('silent')
    updateSecuritySettingsMock.mockClear()

    // A non-gated value saves immediately and carries user_confirm alongside
    // every other sub-policy.
    await pickOption('User confirmations mode', 'Escalate (prompt)')

    expect(updateSecuritySettingsMock).toHaveBeenCalledTimes(1)
    expect(lastPayload().silent_mode).toEqual({
      tool_confirm: { mode: 'judge' },
      user_confirm: { mode: 'escalate' },
      step_limit: { mode: 'auto' },
      ask_user: { mode: 'disable' },
    })
  })
})

describe('SecuritySettings settings search', () => {
  // The modal's provider flags: the silent-mode-policies unit is gated on
  // autonomyModeSilent, mirroring the card's own render guard, so each
  // test's flags follow its mocked autonomy mode.
  const STANDARD_FLAGS: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }
  const SILENT_FLAGS: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }

  /** Render the tab inside the settings search provider, as the modal does. */
  const renderInSearch = (query: string, flags: SettingsSearchFlags = STANDARD_FLAGS) =>
    act(async () => {
      await root.render(
        <SettingsSearchProvider query={query} units={SETTINGS_SEARCH_UNITS} flags={flags}>
          <SecuritySettings />
        </SettingsSearchProvider>,
      )
    })

  it('"silent" leaves only the Silent mode card (the autonomy mode is Silent)', async () => {
    vi.mocked(getSecuritySettings).mockResolvedValueOnce(
      securityResponse({ autonomy_mode: 'silent' }),
    )
    await renderInSearch('silent', SILENT_FLAGS)

    // The silent-mode sub-policy card survives…
    expect(container.querySelector('[data-testid="silent-mode-subpolicies"]')).not.toBeNull()
    // …while every other card is filtered out: the two repository cards, the
    // auto-approve toggle, the autonomy-mode control, the seven group cards,
    // and the shell-execution override.
    const text = container.textContent ?? ''
    expect(text).not.toContain('Trusted repositories')
    expect(text).not.toContain('Hardened repositories')
    expect(text).not.toContain('Auto-approve writes in workspace')
    expect(container.querySelector('[data-testid="autonomy-mode-card"]')).toBeNull()
    expect(text).not.toContain('Local Read')
    expect(text).not.toContain('Remote Write')
    expect(container.querySelector('[data-testid="shell-exec-card"]')).toBeNull()
  })

  it('"silent" in standard mode reaches no unit, so nothing renders', async () => {
    // The default mock reports the standard autonomy mode; the corpus gate
    // and the card's render guard agree, so the query matches no unit at
    // all and every block is filtered out — the modal's "No settings match"
    // empty state replaces the tab instead of a blank Security tab.
    await renderInSearch('silent')

    const text = container.textContent ?? ''
    expect(container.querySelector('[data-testid="silent-mode-subpolicies"]')).toBeNull()
    expect(text).not.toContain('Trusted repositories')
    expect(text).not.toContain('Auto-approve writes in workspace')
    expect(container.querySelector('[data-testid="autonomy-mode-card"]')).toBeNull()
    expect(text).not.toContain('Local Read')
    expect(text).not.toContain('Remote Write')
    expect(container.querySelector('[data-testid="shell-exec-card"]')).toBeNull()
  })

  it('"shell" keeps the Execute group card together with the Shell execution override that follows it', async () => {
    await renderInSearch('shell')

    // The query reaches the execute unit ("Shell command execution") and the
    // shell-execution unit, and nothing else.
    const text = container.textContent ?? ''
    expect(text).toContain('Execute')
    expect(container.querySelector('[data-testid="shell-exec-card"]')).not.toBeNull()
    expect(text).not.toContain('Local Read')
    expect(text).not.toContain('Remote Write')
    expect(text).not.toContain('Trusted repositories')
    expect(container.querySelector('[data-testid="autonomy-mode-card"]')).toBeNull()
  })

  it('an empty query renders the original full tab', async () => {
    await renderInSearch('')

    const text = container.textContent ?? ''
    expect(text).toContain('Trusted repositories')
    expect(text).toContain('Hardened repositories')
    expect(text).toContain('Auto-approve writes in workspace')
    expect(container.querySelector('[data-testid="autonomy-mode-card"]')).not.toBeNull()
    expect(text).toContain('Local Read')
    expect(text).toContain('Remote Write')
    expect(container.querySelector('[data-testid="shell-exec-card"]')).not.toBeNull()
    // The silent-mode card stays functionally hidden: the autonomy mode is
    // standard in the default mock, and search does not replace that.
    expect(container.querySelector('[data-testid="silent-mode-subpolicies"]')).toBeNull()
  })
})

/** A full security-settings response for one-shot overrides of the default
 *  load mock (the default reports judge_available: false, standard mode). */
function securityResponse(over: {
  autonomy_mode?: SecuritySettingsResponse['autonomy_mode']
  judge_available?: boolean
  silent_mode?: SilentModeSettings
} = {}): SecuritySettingsResponse {
  return {
    groups: {
      local_read: { policy: 'allow' },
      remote_read: { policy: 'allow' },
      local_write: { policy: 'user_confirm' },
      execute: { policy: 'user_confirm' },
      local_mcp: { policy: 'user_confirm' },
      remote_mcp: { policy: 'user_confirm' },
      remote_write: { policy: 'user_confirm' },
    },
    auto_approve_workspace_writes: false,
    autonomy_mode: 'standard',
    judge_available: false,
    ...over,
  }
}
