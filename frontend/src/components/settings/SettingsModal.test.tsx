// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Spies created via vi.hoisted so they exist before vi.mock factories run.
// Only the functions the mounted components actually call are mocked; the
// rest of the module surface stays absent per the project's partial-mock
// convention (see ModelConfigDialog.test).
const mocks = vi.hoisted(() => ({
  getConfig: vi.fn(),
  getLogLevel: vi.fn(),
  hasDefaultModel: vi.fn(),
  updateLLMConfig: vi.fn(),
  loggerError: vi.fn(),
  listVectorIndexGPUs: vi.fn(),
  listFontFamilies: vi.fn(),
  getWebviewGpuPolicy: vi.fn(),
  setWebviewGpuPolicy: vi.fn(),
  getWebAccessInfo: vi.fn(),
  setWebAccessEnabled: vi.fn(),
  getTraySettings: vi.fn(),
  setMinimizeToTray: vi.fn(),
  getUpdateSettings: vi.fn(),
  getSecuritySettings: vi.fn(),
  updateSecuritySettings: vi.fn(async () => undefined),
  getModelProfiles: vi.fn(),
}))

// The close-flow tests deliberately trigger load/save failure paths whose
// diagnostics are logged at the source (api/config, useLLMConfig,
// useLLMConfigSave); intercept them here and assert the payloads in the
// tests that cause them (specs/domains/testing.md).
vi.mock('@/lib/logger', () => ({
  logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: mocks.loggerError },
}))

vi.mock('@/api/config', () => ({
  MASKED_API_KEY: '***configured***',
  getConfig: mocks.getConfig,
  getLogLevel: mocks.getLogLevel,
  hasDefaultModel: mocks.hasDefaultModel,
  updateLLMConfig: mocks.updateLLMConfig,
  // SecuritySettings (Security tab) reads the posture on mount; the
  // settings-search tests auto-switch onto that tab, so the read must
  // resolve instead of hitting the real Wails boundary.
  getSecuritySettings: mocks.getSecuritySettings,
  updateSecuritySettings: mocks.updateSecuritySettings,
  // ModelProfilesSettings (Model Profiles tab) loads the catalog on mount;
  // the settings-search tests auto-switch onto that tab too.
  getModelProfiles: mocks.getModelProfiles,
}))

// The Search tab's IndexingSettings embeds VectorIndexSettings, which
// probes the GPU list on mount (on Linux hosts). The General tab no longer
// mounts it — the Vector Index section moved to Search.
vi.mock('@/api/vector', () => ({
  listVectorIndexGPUs: mocks.listVectorIndexGPUs,
}))

// FontSettings (Appearance tab) enumerates the installed families on mount.
vi.mock('@/api/fonts', () => ({
  listFontFamilies: mocks.listFontFamilies,
}))

// WebviewGpuPolicySettings (General tab, Linux-only) probes the GPU policy on
// mount; on this machine's Linux test navigator it would otherwise hit the
// real Wails runtime boundary.
vi.mock('@/api/webview', () => ({
  getWebviewGpuPolicy: mocks.getWebviewGpuPolicy,
  setWebviewGpuPolicy: mocks.setWebviewGpuPolicy,
}))

// WebAccessSettings (General tab) reads the sidecar state on mount; without
// the mock it would hit the real Wails runtime boundary and log a transport
// error per render.
vi.mock('@/api/webAccess', () => ({
  getWebAccessInfo: mocks.getWebAccessInfo,
  setWebAccessEnabled: mocks.setWebAccessEnabled,
}))

// TraySettings (General tab, under the system notifications block) reads the
// persisted minimize-to-tray flag on mount; without the mock it would hit the
// real Wails runtime boundary and log an error per render.
vi.mock('@/api/tray', () => ({
  getTraySettings: mocks.getTraySettings,
  setMinimizeToTray: mocks.setMinimizeToTray,
}))

// UpdateSettings (About tab) reads the persisted update preferences on
// mount; without the mock it would hit the real Wails runtime boundary and
// log an error. The rest of the module surface stays real (the modal only
// mounts the read path).
vi.mock('@/api/updater', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/updater')>()
  return {
    ...actual,
    getUpdateSettings: mocks.getUpdateSettings,
  }
})

// isWebTransport branches (the Web Access and Tabs blocks hide in the web
// transport) read this mutable flag; every other runtime export stays real.
const runtimeState = vi.hoisted(() => ({ web: false }))

vi.mock('@/api/runtime', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/runtime')>()
  return {
    ...actual,
    isWebTransport: () => runtimeState.web,
  }
})

// isLinuxHost branches (the system-notification banner-lifetime control is
// Linux-only) read this mutable flag; isMacHost and every other platform
// export stay real. Pinned false so the suite is host-independent (jsdom
// seeds navigator.platform from the host, which would flip these branches on
// a Linux CI leg). The Webview GPU block does NOT read this probe anymore:
// its availability rides the webviewGpuStore (the backend RPC's
// linux||windows union), which the GPU tests seed directly.
const platformState = vi.hoisted(() => ({ linux: false }))

vi.mock('@/lib/platform', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/platform')>()
  return {
    ...actual,
    isLinuxHost: () => platformState.linux,
  }
})

// The Capabilities tab mounts CapabilitiesSettings (Subagents + Skills
// catalogs + capabilities modes) and, inside it, MCPSettings (status, tools,
// server configs). Only the functions those components actually call are
// mocked; the rest of each module stays absent per the partial-mock
// convention.
const capMocks = vi.hoisted(() => ({
  listAgents: vi.fn(),
  listSkills: vi.fn(),
  getCapabilityModes: vi.fn(),
  getMCPStatus: vi.fn(),
  getToolList: vi.fn(),
  getMCPServers: vi.fn(),
}))

vi.mock('@/api/agents', () => ({
  listAgents: capMocks.listAgents,
}))
vi.mock('@/api/skills', () => ({
  listSkills: capMocks.listSkills,
}))
vi.mock('@/api/capabilities', () => ({
  getCapabilityModes: capMocks.getCapabilityModes,
  updateCapabilityModes: vi.fn(async () => undefined),
  // MCPSettings also loads/saves the mcp.path_extensions list for the
  // Executable PATH block; an empty list keeps that block inert here.
  getMCPPathExtensions: vi.fn(async () => []),
  updateMCPPathExtensions: vi.fn(async () => undefined),
}))
vi.mock('@/api/mcp', () => ({
  getMCPStatus: capMocks.getMCPStatus,
  getToolList: capMocks.getToolList,
  getMCPServers: capMocks.getMCPServers,
  updateMCPServers: vi.fn(async () => undefined),
}))

import { SettingsModal } from './SettingsModal'
import { useSettingsStore } from '@/stores/settingsStore'
import { useUIStore } from '@/stores/uiStore'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useAutonomyStore } from '@/stores/autonomyStore'
import { useIndexingSettingsStore } from '@/stores/indexingSettingsStore'
import { useModelProfilesGateStore } from '@/stores/modelProfilesGateStore'
import { useWebviewGpuStore } from '@/stores/webviewGpuStore'

let container: HTMLDivElement
let root: Root

// The Dialog renders via a Radix Portal to document.body, so all queries
// target document.body rather than the local container.
function closeButton(): HTMLButtonElement {
  const btn = document.body.querySelector<HTMLButtonElement>('button[aria-label="Close"]')
  if (!btn) throw new Error('Close button not found')
  return btn
}

function bannerText(): string {
  return document.body.textContent ?? ''
}

function flush(): Promise<void> {
  // Flush pending microtasks (mocked promises) inside an act boundary.
  return act(async () => {})
}

beforeEach(() => {
  vi.clearAllMocks()
  // General-tab children call getConfig (ConfigWarningBanner, ProxySettings)
  // and getLogLevel (LogLevelSelector); a minimal-but-VALID llm section keeps
  // them quiet and leaves the default model unset (slow close path). The
  // auto-retry bound is REQUIRED (useLLMConfig fails the load without it).
  mocks.getConfig.mockResolvedValue({ loaded: true, llm: { auto_retry_max_seconds: 3600 } })
  mocks.getLogLevel.mockResolvedValue('info')
  mocks.hasDefaultModel.mockResolvedValue(true)
  mocks.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: ['auto', 'cpu', 'cuda', 'openvino'] })
  mocks.listFontFamilies.mockResolvedValue([])
  mocks.getWebviewGpuPolicy.mockResolvedValue({
    setting: 'auto',
    running: 'on-demand',
    running_source: 'auto',
    fallback: null,
    restart_required: false,
    linux_only: true,
    available: true,
    binary_only: false,
  })
  // WebAccessSettings reads the sidecar state on mount; null = sidecar
  // unavailable, which the section renders as its quiet off state.
  mocks.getWebAccessInfo.mockResolvedValue(null)
  mocks.setWebAccessEnabled.mockResolvedValue(undefined)
  // TraySettings reads the persisted flag on mount; the quiet default is a
  // plain off (the fresh-install state).
  mocks.getTraySettings.mockResolvedValue({ minimize_to_tray: false })
  mocks.setMinimizeToTray.mockResolvedValue({ minimize_to_tray: false })
  // UpdateSettings (About tab) reads the preferences on mount; a valid,
  // operator-enabled shape keeps the block quiet.
  mocks.getUpdateSettings.mockResolvedValue({
    auto_check: true,
    skipped_version: '',
    current_version: 'v0.0.0-test',
    operator_enabled: true,
  })
  // SecuritySettings (Security tab) reads the posture and the tool list on
  // mount; the settings-search tests auto-switch onto that tab, so both
  // resolve a quiet standard posture by default.
  mocks.getSecuritySettings.mockResolvedValue({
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
  })
  capMocks.getToolList.mockResolvedValue([])
  // ModelProfilesSettings (Model Profiles tab) loads the catalog on mount;
  // the search tests auto-switch onto that tab, so a valid gate-on catalog
  // with one predefined profile keeps it quiet and renderable.
  mocks.getModelProfiles.mockImplementation(() =>
    Promise.resolve(
      structuredClone({
        enabled: true,
        profiles: [
          {
            id: 'generic',
            name: 'Generic (model-agnostic)',
            kind: 'predefined',
            values: {
              essential_tools: { enabled: false, always_present: ['finish', 'read_file'], compact_descriptions: false, wait_tools: true },
              system_prompt: { lite: false, few_shot: false, reasoning_scaffold: false },
              sampling: { enabled: false, temperature: 0, top_p: 0, top_k: 0, repetition_penalty: 0, presence_penalty: 0, reasoning_effort: '' },
              loop_hardening: { enabled: false, repeat_nudge_threshold: 3, parse_error_abort_threshold: 3, fruitless_nudge_threshold: 3, fruitless_abort_threshold: 4, same_tool_repeat_nudge_threshold: 5 },
              context: { enabled: false, compaction: { keep_last: 6, block_size: 5, trigger_percent: 80 }, tool_output_keep_last_n: 2, output_token_reserve: 8192 },
            },
          },
        ],
        active_id: 'generic',
        suggested_profile_id: null,
        builtin_tools: [],
        tool_groups: [],
        protected_tools: [],
        warnings: [],
      }),
    ),
  )
  runtimeState.web = false
  platformState.linux = false
  // The webview GPU store is the availability source for the GPU block and
  // its search unit: every test starts from the pre-hydration zero state and
  // the GPU tests seed it directly (the default RPC payload below matches
  // what a mount refresh would publish).
  useWebviewGpuStore.setState({ info: null, loaded: false })
  useSettingsStore.setState({ open: false, activeTab: 'general' })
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

describe('SettingsModal close flow', () => {
  it('closes immediately without probing the backend when a default model is already loaded', async () => {
    // LLM tab mounts LLMSettings → useLLMConfig.loadConfig reports the
    // effective default via onDefaultModelChange, priming the fast path.
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'claude-3-opus',
        anthropic: { anthropic: { api_key: '', models: ['claude-3-opus'] } },
      },
    })
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })

    expect(mocks.hasDefaultModel).not.toHaveBeenCalled()
    expect(useSettingsStore.getState().open).toBe(false)
  })

  it('blocks close, shows the banner, and switches to the LLM tab when no default model is configured', async () => {
    mocks.hasDefaultModel.mockResolvedValue(false)
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(mocks.hasDefaultModel).toHaveBeenCalledTimes(1)
    expect(useSettingsStore.getState().open).toBe(true)
    expect(useSettingsStore.getState().activeTab).toBe('llm')
    expect(bannerText()).toContain('Default model is not configured.')
  })

  it('shows a spinner (disabled close button) while the check is in flight', async () => {
    let resolveCheck!: (v: boolean) => void
    mocks.hasDefaultModel.mockImplementation(
      () => new Promise<boolean>((res) => { resolveCheck = res }),
    )
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })

    // While the probe is pending the close button is disabled and the modal
    // stays open.
    expect(closeButton().disabled).toBe(true)
    expect(useSettingsStore.getState().open).toBe(true)

    await act(async () => {
      resolveCheck(false)
    })
    await flush()

    // Resolving "no default" unblocks the button but keeps the modal open.
    expect(closeButton().disabled).toBe(false)
    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('Default model is not configured.')
  })

  it('blocks close when the loaded LLM draft reports no default while the probe confirms one (a held deletion must not be discarded)', async () => {
    // The LLM tab has loaded ('loaded' state) and its draft default is empty
    // — the user deleted the owning provider — while the persisted config
    // still has one: closing would silently discard the deletion, so the
    // gate blocks even though the probe confirms a default.
    mocks.hasDefaultModel.mockResolvedValue(true)
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(mocks.hasDefaultModel).toHaveBeenCalledTimes(1)
    expect(useSettingsStore.getState().open).toBe(true)
    expect(useSettingsStore.getState().activeTab).toBe('llm')
    // The honest held-change message, not "not configured": the probe just
    // confirmed a default IS configured.
    expect(bannerText()).toContain('unset or no longer valid')
    expect(bannerText()).toContain('click Close again to discard unsaved changes')
    expect(bannerText()).not.toContain('Default model is not configured.')

    // The second close is the explicit discard: the deletion is dropped
    // knowingly (it could never persist without a valid default anyway) and
    // the dialog closes instead of trapping the app behind the veto.
    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(useSettingsStore.getState().open).toBe(false)
  })

  it('re-arms the held-change gate after the remedy unlocks the close: a NEW held change warns on its first close instead of silently discarding', async () => {
    // The stale-arm regression: a blocked close arms the gate arms' discard
    // flag, and the remedy (picking a valid default) unlocks the close. The
    // arm must reset with the unlock — otherwise the FIRST close of a later
    // held-change episode (the user disables the NEW model-owner) silently
    // discards instead of warning first.
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'claude-3-opus',
        anthropic: {
          anthropic: { api_key: '', models: ['claude-3-opus'] },
          work: { api_key: '', models: ['claude-3-haiku'] },
        },
      },
    })
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // Episode 1: delete the default-owning instance — the draft holds an
    // unsaved deletion (the gate cancels the persist), so the first close
    // blocks and arms the explicit discard. Deleting a default owner is a
    // two-click confirm: the first click arms the X, the second deletes.
    const deletes = () => document.body.querySelectorAll<HTMLSpanElement>('span[title="Delete provider"]')
    const confirmDeletes = () => document.body.querySelectorAll<HTMLSpanElement>('span[title="Click again to confirm deletion"]')
    expect(deletes().length).toBe(2)
    await act(async () => {
      deletes()[0]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()
    expect(deletes().length).toBe(1)
    expect(confirmDeletes().length).toBe(1)
    await act(async () => {
      confirmDeletes()[0]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('unset or no longer valid')
    expect(bannerText()).toContain('click Close again to discard unsaved changes')

    // The remedy: pick the surviving model from the Default model picker.
    // This unlocks the close and must disarm the stale arm.
    const pickerTrigger = document.body.querySelector<HTMLButtonElement>('button[aria-label="Default model"]')
    expect(pickerTrigger).not.toBeNull()
    await act(async () => {
      // Radix's DropdownMenuTrigger toggles on `pointerdown`, not `click`.
      // The act flush renders the portaled menu synchronously — no timer.
      pickerTrigger!.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    })
    const pickerItems = Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]'))
    const haiku = pickerItems.find((i) => i.textContent?.includes('claude-3-haiku'))
    expect(haiku).toBeDefined()
    await act(async () => {
      haiku!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()
    expect(bannerText()).not.toContain('unset or no longer valid')

    // Episode 2: a fresh held change — delete the NEW model-owner (now a
    // two-click confirm too, since it owns the default). The first close
    // must warn again (block + arm), not silently discard.
    expect(deletes().length).toBe(1)
    await act(async () => {
      deletes()[0]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()
    expect(deletes().length).toBe(0)
    expect(confirmDeletes().length).toBe(1)
    await act(async () => {
      confirmDeletes()[0]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('unset or no longer valid')
    expect(bannerText()).toContain('click Close again to discard unsaved changes')

    // The re-armed explicit discard still closes on the second attempt.
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(false)
  })

  it('blocks close with the no-default message when the loaded draft and the backend both lack a default', async () => {
    // Both-empty cell: the LLM tab loaded, its draft default is empty, and
    // the probe confirms nothing is configured — blocking is right, but the
    // honest cause is "no default", not a held change.
    mocks.hasDefaultModel.mockResolvedValue(false)
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('Default model is not configured.')
    expect(bannerText()).toContain('click Close again to skip onboarding')
    expect(bannerText()).not.toContain('discard the unsaved default-model change')

    // The second close is the explicit skip-onboarding discard: nothing is
    // configured anywhere, so closing loses nothing and must not trap the
    // app behind the modal veto.
    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(useSettingsStore.getState().open).toBe(false)
  })

  it('closes after the probe confirms a default model is configured (the LLM tab was never visited)', async () => {
    // The draft default is unknown — the LLM tab never mounted — so the
    // probe's verdict rules: a persisted default allows the close.
    mocks.hasDefaultModel.mockResolvedValue(true)
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(mocks.hasDefaultModel).toHaveBeenCalledTimes(1)
    expect(useSettingsStore.getState().open).toBe(false)
    expect(bannerText()).not.toContain('Default model is not configured.')
  })

  it('fails open when the LLM config load failed (the draft default is unknown, not empty)', async () => {
    // The probe is not even consulted: the LLM tab's failure state owns the
    // recovery ("reopen the settings dialog to retry"), which requires
    // closing to be possible.
    mocks.getConfig.mockRejectedValue(new Error('backend unavailable'))
    mocks.hasDefaultModel.mockResolvedValue(true)
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(mocks.hasDefaultModel).not.toHaveBeenCalled()
    expect(useSettingsStore.getState().open).toBe(false)
    // The deliberately-triggered load failure is logged at its source and
    // intercepted here.
    expect(mocks.loggerError).toHaveBeenCalledWith('Failed to load LLM config:', expect.any(Error))
  })

  it('warns once with a save-failed banner after a rejected structural save, then lets the second close discard', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'claude-3-opus',
        anthropic: {
          anthropic: { api_key: '', models: ['claude-3-opus'] },
          work: { api_key: '', models: ['claude-3-haiku'] },
        },
      },
    })
    mocks.updateLLMConfig.mockRejectedValue(new Error('invalid LLM configuration: rejected by the backend'))
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // Delete the non-owner instance 'work': one click (it does not own the
    // default), the immediate structural save is rejected, and the failure
    // surfaces to the close gate.
    const deletes = document.body.querySelectorAll<HTMLSpanElement>('span[title="Delete provider"]')
    expect(deletes.length).toBe(2)
    await act(async () => {
      deletes[1]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    // First close: blocked with the save-failed warning.
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('could not be saved')

    // Second close: the explicit discard goes through, cancels the retained
    // retry snapshot, and clears the persistent error banner — no retry of
    // the rejected payload is issued.
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(false)
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(bannerText()).not.toContain('Saving the LLM configuration failed:')
    // The deliberately-triggered save rejection is logged at its source and
    // intercepted here.
    expect(mocks.loggerError).toHaveBeenCalledWith('Failed to save LLM config:', expect.any(Error))
  })

  it('re-arms the save-failed warning for a second identical rejection', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'claude-3-opus',
        anthropic: {
          anthropic: { api_key: '', models: ['claude-3-opus'] },
          work: { api_key: '', models: ['claude-3-haiku'] },
          extra: { api_key: '', models: ['claude-3-haiku'] },
        },
      },
    })
    mocks.updateLLMConfig.mockRejectedValue(new Error('invalid LLM configuration: rejected by the backend'))
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // First rejection: delete the non-owner instance 'work' — an immediate
    // structural save (no debounce), rejected by the backend.
    let deletes = document.body.querySelectorAll<HTMLSpanElement>('span[title="Delete provider"]')
    expect(deletes.length).toBe(3)
    await act(async () => {
      deletes[1]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    // First close: blocked with the save-failed warning (first cycle).
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('could not be saved')

    // Second rejection with the IDENTICAL text: delete the remaining
    // non-owner instance 'extra' (the rejected delete stayed applied
    // locally). The count-keyed gate must re-arm the warning even without
    // an intervening successful save — identical messages still get their
    // own cycle because the gate counts rejections, not their text.
    deletes = document.body.querySelectorAll<HTMLSpanElement>('span[title="Delete provider"]')
    expect(deletes.length).toBe(2)
    await act(async () => {
      deletes[1]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    // Second close: re-armed — the warning is shown again for the new
    // rejection despite the identical message.
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('could not be saved')

    // Third close: the explicit discard goes through — cancels the retained
    // retry snapshot synchronously and clears the persistent error banner;
    // no retry of the rejected payloads is issued.
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(false)
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(2)
    const saveRejections = mocks.loggerError.mock.calls.filter((c) => c[0] === 'Failed to save LLM config:')
    expect(saveRejections).toHaveLength(2)
    expect(bannerText()).not.toContain('Saving the LLM configuration failed:')
    // The deliberately-triggered save rejections are logged at their source
    // and intercepted here.
    expect(mocks.loggerError).toHaveBeenCalledWith('Failed to save LLM config:', expect.any(Error))
  })

  it('warns on the first close of a fresh session carrying a stale save failure, and keeps the error visible while blocked', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'claude-3-opus',
        anthropic: {
          anthropic: { api_key: '', models: ['claude-3-opus'] },
          work: { api_key: '', models: ['claude-3-haiku'] },
        },
      },
    })
    mocks.updateLLMConfig.mockRejectedValue(new Error('invalid LLM configuration: rejected by the backend'))
    useSettingsStore.setState({ open: true, activeTab: 'llm' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // Session 1: queue a debounced edit (expand the 'work' accordion, commit
    // an API-key draft) and close inside the debounce window — the unmount
    // flush fires the save AFTER the dialog is already closed, and its
    // rejection must surface on the NEXT open.
    const header = document.body.querySelector<HTMLButtonElement>('button[title="work"]')
    expect(header).not.toBeNull()
    await act(async () => {
      header!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    const keyInput = document.body.querySelector<HTMLInputElement>('input[placeholder="Enter API key"]')
    expect(keyInput).not.toBeNull()
    const nativeInputValueSetter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')!.set!
    await act(async () => {
      nativeInputValueSetter.call(keyInput!, 'zz')
      keyInput!.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => {
      // The draft commits on blur — focus first so the blur event fires.
      keyInput!.focus()
      keyInput!.blur()
    })
    await act(async () => {
      closeButton().click()
    })
    // The dialog closed through the fast path (no failure was known yet);
    // the unmount-flush save lands afterwards and is rejected. Barrier on
    // the source-logged report — the two late host state updates it drives
    // stay inside this act boundary.
    await act(async () => {
      await flush()
      await vi.waitFor(() => {
        expect(mocks.loggerError).toHaveBeenCalledWith('Failed to save LLM config:', expect.any(Error))
      })
    })
    expect(useSettingsStore.getState().open).toBe(false)
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    // The deliberately-triggered flush rejection is logged at its source and
    // intercepted here.
    expect(mocks.loggerError).toHaveBeenCalledWith('Failed to save LLM config:', expect.any(Error))

    // Session 2: reopen — the stale failure is visible…
    await act(async () => {
      useSettingsStore.setState({ open: true, activeTab: 'general' })
    })
    await flush()
    expect(bannerText()).toContain('Saving the LLM configuration failed:')
    // …and the first close WARNS (the stale failure armed the gate) instead
    // of falling through the stale-error arm straight into a silent discard,
    // which would cancel a legitimate pending edit of THIS session.
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(true)
    expect(bannerText()).toContain('could not be saved')
    // The standing error stays on screen in the blocked state — the warn
    // banner says "review the error above".
    expect(bannerText()).toContain('Saving the LLM configuration failed:')
    // Only the second close discards. The discard arms the sync handle, so
    // the unmount flush after this close persists nothing (still 1 call).
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(false)
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
  })

  it('fails open: closes when the probe errors', async () => {
    mocks.hasDefaultModel.mockRejectedValue(new Error('backend unavailable'))
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(useSettingsStore.getState().open).toBe(false)
    expect(bannerText()).not.toContain('Default model is not configured.')
  })
})

describe('SettingsModal General tab: session statistics display toggle', () => {
  it('hides the Session Statistics block while the experimental switch is off', async () => {
    // The block is an experimental surface: with the master switch off (the
    // store default) it must not render anywhere on the General tab — not
    // even its border wrapper.
    useExperimentalStore.setState({ enabled: false, loaded: true })
    useUIStore.setState({ showSessionStats: false })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    expect(bannerText()).not.toContain('Show the per-run summary row')
    // The block's own header (a span whose exact text is "Session
    // Statistics") must be gone; matching the exact span rather than the
    // whole text body keeps the assertion independent of any description
    // prose (the Experimental Features hint names the block too, but hint
    // text lives in the un-opened tooltip, not the text body).
    const headers = Array.from(document.body.querySelectorAll('span'))
    expect(headers.find((s) => s.textContent === 'Session Statistics')).toBeUndefined()
  })

  it('shows the Session Statistics control, off by default, and toggling flips the uiStore flag', async () => {
    // Gate on: the block renders and the display toggle still drives only
    // the persisted uiStore flag that gates the ExecutionPanels stats row.
    useExperimentalStore.setState({ enabled: true, loaded: true })
    useUIStore.setState({ showSessionStats: false })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    expect(bannerText()).toContain('Session Statistics')
    expect(bannerText()).toContain('Hidden')

    // The Toggle renders an sr-only checkbox; flipping it must update the
    // persisted uiStore flag that gates the ExecutionPanels stats row.
    const headers = Array.from(document.body.querySelectorAll('span'))
    const statsHeader = headers.find((s) => s.textContent === 'Session Statistics')
    expect(statsHeader).toBeDefined()
    // The experimental-surface marker: the header row carries the flask glyph
    // next to the title (the block is gated on the master switch above). It
    // is a superscript annotation — small, raised, theme green — not a
    // block icon.
    const statsFlask = statsHeader!.parentElement!.querySelector('svg.lucide-flask-conical')
    expect(statsFlask).not.toBeNull()
    expect(statsFlask!.getAttribute('class')).toContain('text-success')
    expect(statsFlask!.getAttribute('class')).toContain('h-3 w-3')
    expect(statsFlask!.getAttribute('class')).toContain('self-start')
    // The master switch's own flask keeps the leading-icon slot and the
    // muted block-icon styling — only the trailing markers are superscript.
    const masterHeader = headers.find((s) => s.textContent === 'Experimental Features')
    expect(masterHeader).toBeDefined()
    const masterFlask = masterHeader!.parentElement!.querySelector('svg.lucide-flask-conical')
    expect(masterFlask).not.toBeNull()
    expect(masterHeader!.previousElementSibling).toBe(masterFlask)
    expect(masterFlask!.getAttribute('class')).toContain('h-4 w-4')
    expect(masterFlask!.getAttribute('class')).toContain('text-muted-foreground')
    expect(masterFlask!.getAttribute('class')).not.toContain('text-success')
    const scope = statsHeader!.closest('div.flex.flex-col')
    const statsToggle = scope!.querySelector<HTMLInputElement>('input[type="checkbox"]')
    expect(statsToggle).toBeDefined()
    expect(statsToggle!.checked).toBe(false)

    await act(async () => {
      statsToggle!.click()
    })
    expect(useUIStore.getState().showSessionStats).toBe(true)
  })
})

describe('SettingsModal General tab: answer presentation experimental marker', () => {
  it('hides the Answer Presentation block while the experimental switch is off', async () => {
    // The block is an experimental surface: with the master switch off it
    // must not render anywhere on the General tab, flask included.
    useExperimentalStore.setState({ enabled: false, loaded: true })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const headers = Array.from(document.body.querySelectorAll('span'))
    expect(headers.find((s) => s.textContent === 'Answer Presentation')).toBeUndefined()
  })

  it('marks the Answer Presentation title with the experimental flask superscript', async () => {
    // Gate on: the block renders (the own gate defaults off; the config
    // mock carries no answer_presentation block, which reads as off).
    useExperimentalStore.setState({ enabled: true, loaded: true })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const headers = Array.from(document.body.querySelectorAll('span'))
    const header = headers.find((s) => s.textContent === 'Answer Presentation')
    expect(header).toBeDefined()
    // The experimental-surface marker: the header row carries the flask glyph
    // next to the title (the block is gated on the master switch above). It
    // is a superscript annotation — small, raised, theme green — not a
    // block icon.
    const flask = header!.parentElement!.querySelector('svg.lucide-flask-conical')
    expect(flask).not.toBeNull()
    expect(flask!.getAttribute('class')).toContain('text-success')
    expect(flask!.getAttribute('class')).toContain('h-3 w-3')
    expect(flask!.getAttribute('class')).toContain('self-start')
    // The block's own leading icon stays the Presentation glyph — only the
    // trailing marker is the flask.
    expect(header!.previousElementSibling!.getAttribute('class')).toContain('h-4 w-4')
  })
})

describe('SettingsModal General tab: web access experimental gate', () => {
  it('hides the Web Access block entirely while the experimental switch is off', async () => {
    // The block is an experimental surface (as well as a desktop-only one):
    // with the master switch off (the store default) it must not render
    // anywhere on the General tab.
    useExperimentalStore.setState({ enabled: false, loaded: true })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // Match the exact header span rather than the whole text body: hint text
    // lives in the un-opened tooltip, but exact-span matching keeps the
    // assertion robust against any future description prose naming the block.
    const spans = Array.from(document.body.querySelectorAll('span'))
    expect(spans.some((s) => s.textContent === 'Web Access')).toBe(false)
    expect(document.body.querySelector('[data-testid="web-access-settings"]')).toBeNull()

    // With Web Access hidden, HTTP Proxy is the FINAL General section — and
    // the Vector Index section no longer lives here at all (it moved to the
    // Search tab with the rest of the indexing controls).
    const h3s = Array.from(document.body.querySelectorAll('h3'))
    const proxy = h3s.find((h) => h.textContent === 'HTTP Proxy')
    expect(proxy).toBeDefined()
    expect(h3s.find((h) => h.textContent === 'Vector Index')).toBeUndefined()
    const stack = proxy!.closest('div.space-y-6')
    expect(stack).not.toBeNull()
    expect(stack!.lastElementChild).toBe(proxy!.parentElement)
  })

  it('shows the Web Access block when the gate is on, and hides/shows it reactively without a remount', async () => {
    // Gate on: the block renders as before.
    useExperimentalStore.setState({ enabled: true, loaded: true })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const spans = Array.from(document.body.querySelectorAll('span'))
    const webAccessHeader = spans.find((s) => s.textContent === 'Web Access')
    expect(webAccessHeader).toBeDefined()
    // The experimental-surface marker: the header row carries the flask glyph
    // next to the title (the block is gated on the master switch). It is a
    // superscript annotation — small, raised, theme green — not a block icon.
    const webAccessFlask = webAccessHeader!.parentElement!.querySelector('svg.lucide-flask-conical')
    expect(webAccessFlask).not.toBeNull()
    expect(webAccessFlask!.getAttribute('class')).toContain('text-success')
    expect(webAccessFlask!.getAttribute('class')).toContain('h-3 w-3')
    expect(webAccessFlask!.getAttribute('class')).toContain('self-start')
    const section = document.body.querySelector('[data-testid="web-access-settings"]')
    expect(section).not.toBeNull()
    // The block sits directly in the tab's space-y-6 stack — no divider
    // wrapper between them.
    expect(section!.parentElement!.className).toContain('space-y-6')

    // Flipping the master switch reactively hides the block: the gate is read
    // from the store inside SettingsModal, so no remount or reload is
    // involved.
    act(() => {
      useExperimentalStore.setState({ enabled: false })
    })
    expect(document.body.querySelector('[data-testid="web-access-settings"]')).toBeNull()
    expect(
      Array.from(document.body.querySelectorAll('span')).some(
        (s) => s.textContent === 'Web Access',
      ),
    ).toBe(false)

    // And back on again, still without any reload in between.
    act(() => {
      useExperimentalStore.setState({ enabled: true })
    })
    expect(document.body.querySelector('[data-testid="web-access-settings"]')).not.toBeNull()
    // The flip-on REMOUNTS the gate-reading blocks (the answer-presentation
    // settings reads getConfig on mount); settle that microtask inside act —
    // the same boundary the initial mount's read settles through.
    await flush()
  })
})

describe('SettingsModal General tab: prompt suggestions gate', () => {
  it('places the Prompt Suggestions section directly after System Notifications', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const headers = Array.from(document.body.querySelectorAll('span'))
    const notificationsHeader = headers.find((s) => s.textContent === 'System Notifications')
    const suggestionsHeader = headers.find((s) => s.textContent === 'Prompt Suggestions')
    expect(notificationsHeader).toBeDefined()
    expect(suggestionsHeader).toBeDefined()
    // DOM order pins the placement contract: the gate reads immediately after
    // the system-notifications block, before Session Statistics.
    expect(
      notificationsHeader!.compareDocumentPosition(suggestionsHeader!) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    // General-tab sections sit as direct blocks in the tab's space-y-6
    // stack — the vertical rhythm alone separates them, with no divider
    // wrappers in between.
    const section = suggestionsHeader!.closest('div.flex.flex-col')
    expect(section).not.toBeNull()
    expect(section!.parentElement!.className).toContain('space-y-6')
  })

  it('places the Sidebar Research & Specs section directly after Prompt Suggestions', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const headers = Array.from(document.body.querySelectorAll('span'))
    const suggestionsHeader = headers.find((s) => s.textContent === 'Prompt Suggestions')
    const sidebarHeader = headers.find((s) => s.textContent === 'Sidebar Research & Specs')
    expect(suggestionsHeader).toBeDefined()
    expect(sidebarHeader).toBeDefined()
    // DOM order pins the placement contract: the sidebar-gate section reads
    // immediately after the prompt-suggestions gate, before Session
    // Statistics.
    expect(
      suggestionsHeader!.compareDocumentPosition(sidebarHeader!) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    // General-tab sections sit as direct blocks in the tab's space-y-6
    // stack — the vertical rhythm alone separates them, with no divider
    // wrappers in between.
    const section = sidebarHeader!.closest('div.flex.flex-col')
    expect(section).not.toBeNull()
    expect(section!.parentElement!.className).toContain('space-y-6')
  })
})

describe('SettingsModal General tab: diagnostics block', () => {
  it('renders the Diagnostics block right after Log Level, ungated', async () => {
    // The two observability controls group together: the block follows the
    // Log Level block inside the General stack, on every host/transport
    // (no experimental or platform gate — the RPC works in No Project too).
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const block = document.body.querySelector<HTMLElement>('[data-testid="diagnostics-settings"]')
    expect(block).not.toBeNull()
    expect(block!.textContent).toContain('Diagnostics')
    expect(block!.querySelector('button[data-testid="diagnostics-collect"]')).not.toBeNull()

    const stack = block!.closest('div.space-y-6')
    expect(stack).not.toBeNull()
    const children = Array.from(stack!.children)
    const logLevelIdx = children.findIndex((el) => el.textContent?.includes('Log Level'))
    expect(logLevelIdx).toBeGreaterThanOrEqual(0)
    expect(children.indexOf(block!)).toBe(logLevelIdx + 1)
  })
})

describe('SettingsModal Appearance tab', () => {
  /** Tab labels in the settings tab strip, in DOM order. */
  function tabLabels(): string[] {
    return Array.from(
      document.body.querySelectorAll<HTMLElement>('[data-slot="tabs-trigger"]'),
    ).map((t) => (t.textContent ?? '').trim())
  }

  it('sits directly after General in the tab strip', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const labels = tabLabels()
    expect(labels.indexOf('General')).toBe(0)
    expect(labels.indexOf('Appearance')).toBe(1)
  })

  it('renders Theme and UI Scale under Appearance, without Log Level', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'appearance' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    expect(bannerText()).toContain('Theme')
    expect(bannerText()).toContain('UI Scale')
    expect(bannerText()).not.toContain('Log Level')
  })

  it('stacks Theme and UI Scale as separate blocks, Theme first', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'appearance' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const spans = Array.from(document.body.querySelectorAll('span'))
    const themeHeader = spans.find((s) => s.textContent === 'Theme')
    const scaleHeader = spans.find((s) => s.textContent === 'UI Scale')
    expect(themeHeader).toBeDefined()
    expect(scaleHeader).toBeDefined()

    const themeBlock = themeHeader!.closest('div.flex.flex-col')
    const scaleBlock = scaleHeader!.closest('div.flex.flex-col')
    expect(themeBlock).not.toBeNull()
    expect(scaleBlock).not.toBeNull()

    // Theme sits at the top of the Appearance stack; UI Scale follows in its
    // own section below it. The Theme header must precede the UI Scale header
    // in DOM order, and the UI Scale section must live inside the same stack.
    const stack = themeBlock!.parentElement as HTMLElement
    expect(stack.className).toContain('space-y-6')
    expect(stack.contains(themeHeader!)).toBe(true)
    expect(stack.contains(scaleHeader!)).toBe(true)
    expect(
      themeHeader!.compareDocumentPosition(scaleHeader!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    // The UI Scale section groups with Fonts in a plain flex column that is
    // a direct child of the stack — separated from Theme by the vertical
    // rhythm alone, with no divider line above it.
    const scaleSection = scaleBlock!.parentElement as HTMLElement
    expect(scaleSection.className).toContain('flex flex-col')
    expect(scaleSection.className).not.toContain('border-t')
    expect(scaleSection.parentElement).toBe(stack)
    expect(scaleSection.textContent).toContain('Fonts')
  })

  it('keeps Log Level in General and no longer shows Theme or UI Scale there', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    expect(bannerText()).toContain('Log Level')
    expect(bannerText()).not.toContain('UI Scale')
    expect(bannerText()).not.toContain('Theme')
  })

  it('gives the active section a right-side gutter before the scrollbar', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const content = document.body.querySelector<HTMLElement>('[data-slot="tabs-content"]')
    expect(content).not.toBeNull()
    expect(content!.className).toContain('custom-scrollbar')
    expect(content!.className).toContain('pr-2')
  })
})

describe('SettingsModal Model Profiles tab (independent of the experimental switch)', () => {
  /** Tab labels in the settings tab strip, in DOM order. */
  function tabLabels(): string[] {
    return Array.from(
      document.body.querySelectorAll<HTMLElement>('[data-slot="tabs-trigger"]'),
    ).map((t) => (t.textContent ?? '').trim())
  }

  // ADR-044: the tab graduated out of the experimental gate. It must be
  // present whether the switch is off (the state that used to hide it) or on.
  it('always renders the Model Profiles tab, with the switch off and on', async () => {
    await act(async () => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
      useSettingsStore.setState({ open: true, activeTab: 'general' })
      root.render(<SettingsModal />)
    })
    await flush()

    expect(tabLabels()).toContain('Model Profiles')

    await act(async () => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    await flush()

    expect(tabLabels()).toContain('Model Profiles')
  })
})

describe('SettingsModal layout: vertical left nav and fixed height', () => {
  it('lays the section nav out vertically on the left', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const tabs = document.body.querySelector<HTMLElement>('[data-slot="tabs"]')
    expect(tabs).not.toBeNull()
    expect(tabs!.getAttribute('data-orientation')).toBe('vertical')

    const list = document.body.querySelector<HTMLElement>('[data-slot="tabs-list"]')
    expect(list).not.toBeNull()
    // A column, not the previous edge-to-edge horizontal strip.
    expect(list!.className).toContain('flex-col')
    expect(list!.className).not.toContain('justify-between')
    // Fixed-width column pinned to the left of the scrolling content.
    // w-44: sized for the caps labels at text-sm (14px) so the longest
    // entry ("Model Profiles") fits without wrapping or clipping.
    expect(list!.className).toContain('w-44')
    expect(list!.className).toContain('shrink-0')

    // Section labels stay visible in the sidebar (no sm-gated hiding).
    const labels = Array.from(
      document.body.querySelectorAll<HTMLElement>('[data-slot="tabs-trigger"] span'),
    ).map((s) => s.textContent)
    expect(labels).toContain('General')
    expect(labels).toContain('Model Profiles')
    labels.forEach((l) => expect(l).not.toBe(''))
  })

  it('styles the nav as a transparent caps index with a bold, color-swapped active entry', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const list = document.body.querySelector<HTMLElement>('[data-slot="tabs-list"]')
    expect(list).not.toBeNull()
    const listClasses = list!.className.split(/\s+/)
    // Transparent track (the filled `bg-muted` pill is gone) with a wider
    // vertical gap between the entries (was gap-1).
    expect(listClasses).toContain('bg-transparent')
    expect(listClasses).not.toContain('bg-muted')
    expect(listClasses).toContain('gap-3')
    expect(listClasses).not.toContain('gap-1')

    const triggers = Array.from(
      document.body.querySelectorAll<HTMLElement>('[data-slot="tabs-trigger"]'),
    )
    expect(triggers.length).toBeGreaterThan(0)
    for (const trigger of triggers) {
      const classes = trigger.className.split(/\s+/)
      // Caps labels.
      expect(classes).toContain('uppercase')
      // Active entry: bold, with no state-dependent background left.
      expect(classes).toContain('data-[state=active]:font-bold')
      expect(classes).toContain('data-[state=active]:bg-transparent')
      expect(classes).not.toContain('data-[state=active]:bg-background')
      // No frame around the entries. The shared trigger's 1px border is
      // removed by zeroing its WIDTH (`border-0`): the unlayered
      // `* { border-color }` rule in index.css outranks the layered
      // `border-transparent` utility, so a color-only override would leave
      // the frame painted in the theme border color.
      expect(classes).toContain('border-0')
      expect(classes).not.toContain('border')
      // ...while the dark hover highlight is deliberately retained.
      expect(classes).toContain('hover:bg-muted/50')
      // Colors swapped: inactive keeps the full-contrast foreground (the
      // former active color); active recedes to a muted tone (the former
      // inactive color).
      expect(classes).toContain('text-foreground')
      expect(classes).toContain('data-[state=active]:text-foreground/60')
      expect(classes).not.toContain('text-foreground/60')
      expect(classes).not.toContain('data-[state=active]:text-foreground')
    }
  })

  it('pins the dialog to a fixed height equal to its former maximum height', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const content = document.body.querySelector<HTMLElement>('[data-slot="dialog-content"]')
    expect(content).not.toBeNull()
    // Fixed height == the height the dialog could previously grow to (0.8 of
    // the zoom-corrected viewport), instead of a content-driven max-height.
    expect(content!.className).toContain('h-[calc(var(--ui-vh)*0.8)]')
    expect(content!.className).not.toContain('max-h-[calc(var(--ui-vh)*0.8)]')
  })
})

describe('SettingsModal appearance — Tabs block', () => {
  it('renders the Tabs switch at the bottom of the tab and toggles uiStore.tabsEnabled', async () => {
    useUIStore.setState({ tabsEnabled: false })
    useSettingsStore.setState({ open: true, activeTab: 'appearance' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    expect(bannerText()).toContain('Tabs')
    // Order lock-in: the Tabs section is the LAST block on the Appearance
    // tab — after the Theme section and the UI Scale + Fonts section — as a
    // direct child of the shared space-y-6 stack (no divider wrapper).
    const spans = Array.from(document.body.querySelectorAll('span'))
    const tabsHeader = spans.find((s) => s.textContent === 'Tabs')
    expect(tabsHeader).toBeDefined()
    const tabsBlock = tabsHeader!.closest('div.flex.flex-col')
    expect(tabsBlock).not.toBeNull()
    const appearanceStack = tabsBlock!.parentElement as HTMLElement
    expect(appearanceStack.className).toContain('space-y-6')
    expect(appearanceStack.lastElementChild).toBe(tabsBlock)
    const prevSection = tabsBlock!.previousElementSibling
    expect(prevSection?.textContent).toContain('UI Scale')
    expect(prevSection?.textContent).toContain('Fonts')

    // The Toggle's peer-switch checkbox is the appearance tab's only checkbox.
    const toggle = document.body.querySelector<HTMLInputElement>('input[type="checkbox"]')
    expect(toggle).not.toBeNull()
    expect(toggle!.checked).toBe(false)
    expect(useUIStore.getState().tabsEnabled).toBe(false)

    await act(async () => {
      toggle!.click()
    })
    expect(useUIStore.getState().tabsEnabled).toBe(true)

    await act(async () => {
      toggle!.click()
    })
    expect(useUIStore.getState().tabsEnabled).toBe(false)
  })
})

describe('SettingsModal Capabilities tab', () => {
  function primeCapabilitiesMocks() {
    capMocks.listAgents.mockResolvedValue([{ name: 'code-reviewer', description: 'Reviews code changes' }])
    capMocks.listSkills.mockResolvedValue([{ name: 'commit', description: 'Commit discipline skill' }])
    capMocks.getCapabilityModes.mockResolvedValue({ skills: {}, agents: {}, mcp: {} })
    capMocks.getMCPStatus.mockResolvedValue([])
    capMocks.getToolList.mockResolvedValue([])
    capMocks.getMCPServers.mockResolvedValue({})
  }

  it('renders the renamed Capabilities entry with the Component icon', async () => {
    primeCapabilitiesMocks()
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const trigger = Array.from(document.body.querySelectorAll<HTMLButtonElement>('[role="tab"]'))
      .find((el) => el.textContent?.includes('Capabilities'))
    expect(trigger).toBeDefined()
    // The lucide Component mark (svg.lucide-component), not the old Server.
    expect(trigger!.querySelector('svg.lucide-component')).not.toBeNull()
    expect(trigger!.textContent).not.toContain('MCP')
    // No stale 'mcp' tab remains in the nav.
    expect(Array.from(document.body.querySelectorAll('[role="tab"]')).some((el) => el.textContent?.trim() === 'MCP')).toBe(false)
  })

  it('mounts the three subsections in order: Subagents, MCP Servers, Skills', async () => {
    primeCapabilitiesMocks()
    useSettingsStore.setState({ open: true, activeTab: 'capabilities' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const titles = Array.from(document.body.querySelectorAll<HTMLElement>('span.text-sm.font-medium'))
      .map((el) => el.textContent)
      .filter((t): t is string => t === 'Subagents' || t === 'MCP Servers' || t === 'Skills')
    expect(titles).toEqual(['Subagents', 'MCP Servers', 'Skills'])
  })

  it('renders subagents and skills read-only: identity + two context selectors, no mutation buttons', async () => {
    primeCapabilitiesMocks()
    useSettingsStore.setState({ open: true, activeTab: 'capabilities' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // Catalog entries render with both per-context selectors each.
    for (const name of ['code-reviewer', 'commit']) {
      expect(document.body.querySelector(`[aria-label="${name} chat mode"]`)).not.toBeNull()
      expect(document.body.querySelector(`[aria-label="${name} code mode"]`)).not.toBeNull()
    }
    expect(document.body.textContent).toContain('Reviews code changes')
    expect(document.body.textContent).toContain('Commit discipline skill')

    // Read-only: the only Edit/Delete buttons on this tab live inside MCP
    // server cards — with no servers configured there are none at all.
    const buttonLabels = Array.from(document.body.querySelectorAll('button')).map((b) => b.textContent?.trim())
    expect(buttonLabels).not.toContain('Edit')
    expect(buttonLabels).not.toContain('Delete')
    // MCP management stays available in its own subsection.
    expect(buttonLabels).toContain('Add Server')
  })
})

describe('SettingsModal web transport', () => {
  beforeEach(() => {
    runtimeState.web = true
  })

  afterEach(() => {
    runtimeState.web = false
  })

  it('hides the Web Access block on the General tab (control RPCs are unreachable from a tab)', async () => {
    // Gate on: the block is an experimental surface too, so with the master
    // switch off it would be hidden anyway — setting it on isolates the
    // transport branch this test exists to pin.
    useExperimentalStore.setState({ enabled: true, loaded: true })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const spans = Array.from(document.body.querySelectorAll('span'))
    expect(spans.some((s) => s.textContent === 'Web Access')).toBe(false)
    expect(document.body.querySelector('[data-testid="web-access-settings"]')).toBeNull()
  })

  it('hides the Tabs block on the Appearance tab (the browser owns the tabs)', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'appearance' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const spans = Array.from(document.body.querySelectorAll('span'))
    expect(spans.some((s) => s.textContent === 'Tabs')).toBe(false)
  })
})

describe('SettingsModal settings search', () => {
  beforeEach(() => {
    // Deterministic gate state: with the master switch off the corpus's
    // experimental units are unreachable, so "no match" assertions hold
    // regardless of what an earlier describe left in the shared store.
    useExperimentalStore.setState({ enabled: false, loaded: true })
    // The same determinism for the three store-backed gates the modal reads
    // into the search flags: standard autonomy, indexing on and Model
    // Profiles off (the config default).
    useAutonomyStore.setState({ autonomy_mode: 'standard' })
    useIndexingSettingsStore.setState({ enabled: true })
    useModelProfilesGateStore.setState({ enabled: false })
  })

  afterEach(() => {
    // The modal is still mounted here (the file-level unmount runs after
    // the describe-level hooks), so the store flip must go through act or
    // the re-render it triggers logs an act() warning.
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
      useAutonomyStore.setState({ autonomy_mode: 'standard' })
      useIndexingSettingsStore.setState({ enabled: true })
      useModelProfilesGateStore.setState({ enabled: false })
    })
  })

  /** Tab labels in the settings tab strip, in DOM order. */
  function tabLabels(): string[] {
    return Array.from(
      document.body.querySelectorAll<HTMLElement>('[data-slot="tabs-trigger"]'),
    ).map((t) => (t.textContent ?? '').trim())
  }

  function searchInput(): HTMLInputElement {
    const input = document.body.querySelector<HTMLInputElement>('input[aria-label="Search settings"]')
    if (!input) throw new Error('Search input not found')
    return input
  }

  /**
   * Type into the settings search box. React tracks the previous value on
   * the DOM node, so the native setter has to be used or the synthetic
   * change event is suppressed as a no-op (the repo idiom, see
   * ProxySettings.test).
   */
  function typeSearch(value: string): Promise<void> {
    const nativeInputSetter = Object.getOwnPropertyDescriptor(
      window.HTMLInputElement.prototype,
      'value',
    )?.set
    if (!nativeInputSetter) throw new Error('native input setter not found')
    return act(async () => {
      nativeInputSetter.call(searchInput(), value)
      searchInput().dispatchEvent(new Event('input', { bubbles: true }))
    })
  }

  it('renders the search box above the section nav, with no clear button while the query is empty', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    const input = searchInput()
    expect(input.placeholder).toBe('Search settings')
    expect(input.value).toBe('')
    // The box sits above the nav column: the TabsList follows the input in
    // DOM order.
    const list = document.body.querySelector('[data-slot="tabs-list"]')
    expect(list).not.toBeNull()
    expect(
      input.compareDocumentPosition(list!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    // The clear button exists only for a non-empty query.
    expect(document.body.querySelector('button[aria-label="Clear search"]')).toBeNull()
  })

  it('typing "proxy" leaves only General in the nav and only the HTTP Proxy block in the content', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('proxy')

    expect(tabLabels()).toEqual(['General'])
    const h3s = Array.from(document.body.querySelectorAll('h3'))
    expect(h3s.find((h) => h.textContent === 'HTTP Proxy')).toBeDefined()
    // The block the query reached renders its controls…
    expect(bannerText()).toContain('Use proxy')
    // …while every other General block is filtered out of the content.
    expect(bannerText()).not.toContain('Experimental Features')
    expect(bannerText()).not.toContain('Log Level')
    expect(bannerText()).not.toContain('Sound Notifications')
    expect(bannerText()).not.toContain('System Notifications')
    expect(bannerText()).not.toContain('Prompt Suggestions')
    expect(bannerText()).not.toContain('Sidebar Research & Specs')
  })

  it('highlights the query occurrences in the matched heading', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('proxy')

    const proxyHeading = Array.from(document.body.querySelectorAll('h3'))
      .find((h) => h.textContent === 'HTTP Proxy')
    expect(proxyHeading).toBeDefined()
    const mark = proxyHeading!.querySelector('mark')
    expect(mark).not.toBeNull()
    expect(mark!.textContent).toBe('Proxy')
  })

  it('renders no highlight marks anywhere while the query is empty', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // Every block label renders exactly its corpus string as plain text, so
    // the dialog's visual text is identical to the pre-search UI.
    expect(document.body.querySelectorAll('mark')).toHaveLength(0)
    expect(bannerText()).toContain('Experimental Features')
    expect(bannerText()).toContain('Play a tone when a task finishes, needs your input, or fails')
  })

  it('highlights a match inside the Diagnostics description', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // 'goroutine' lives in the diagnostics unit's description only; the block
    // renders that corpus string through HighlightedText, so its <p> carries a
    // <mark> (the plain-string interpolation this replaces showed none).
    await typeSearch('goroutine')
    await flush()

    const block = document.body.querySelector<HTMLElement>('[data-testid="diagnostics-settings"]')
    expect(block).not.toBeNull()
    const description = block!.querySelector('p')
    expect(description).not.toBeNull()
    const mark = description!.querySelector('mark')
    expect(mark).not.toBeNull()
    expect(mark!.textContent).toBe('goroutine')
  })

  it('highlights matched titles and descriptions inside the content blocks', async () => {
    // The proxy block renders its inner rows only for an enabled proxy, so
    // the Bypass List row needs a config that actually turns it on.
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: { auto_retry_max_seconds: 3600 },
      proxy: { enabled: true, url: '', bypass_list: ['localhost'], tls_cert_dir: '' },
    })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // 'bypass' reaches the proxy-bypass-list unit: the block's row label
    // (the unit title) and its description both carry the query.
    await typeSearch('bypass')
    await flush()

    expect(tabLabels()).toEqual(['General'])
    // The proxy row captions are <label> elements (ProxySettings' field
    // rows), not spans.
    const bypassLabel = Array.from(document.body.querySelectorAll('label'))
      .find((l) => l.textContent === 'Bypass List')
    expect(bypassLabel).toBeDefined()
    expect(bypassLabel!.querySelector('mark')?.textContent).toBe('Bypass')

    const bypassDescription = Array.from(document.body.querySelectorAll('p'))
      .find((p) => p.textContent?.startsWith('Comma-separated hosts'))
    expect(bypassDescription).toBeDefined()
    expect(bypassDescription!.querySelector('mark')?.textContent).toBe('bypass')

    // 'tone' reaches the sound-notifications unit through its Toggle
    // description alone — the prose paragraph carries the mark.
    await typeSearch('tone')
    await flush()

    expect(tabLabels()).toEqual(['General'])
    const soundDescription = Array.from(document.body.querySelectorAll('p'))
      .find((p) => p.textContent?.includes('Play a'))
    expect(soundDescription).toBeDefined()
    expect(soundDescription!.querySelector('mark')?.textContent).toBe('tone')
  })

  it('highlights the query in every matched tab, not only the first', async () => {
    capMocks.listAgents.mockResolvedValue([])
    capMocks.listSkills.mockResolvedValue([])
    capMocks.getCapabilityModes.mockResolvedValue({ skills: {}, agents: {}, mcp: {} })
    capMocks.getMCPStatus.mockResolvedValue([])
    capMocks.getMCPServers.mockResolvedValue({})
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // 'skills' reaches TWO tabs: the General tab through the Sidebar
    // Research & Specs block's prose and the Capabilities tab through the
    // Skills catalog heading.
    await typeSearch('skills')
    await flush()

    expect(tabLabels()).toEqual(['General', 'Capabilities'])
    // The first matched tab's content carries its mark…
    const researchDescription = Array.from(document.body.querySelectorAll('p')).find((p) =>
      p.textContent?.includes('seeded'),
    )
    expect(researchDescription).toBeDefined()
    expect(researchDescription!.querySelector('mark')?.textContent).toBe('skills')

    // …and so must the second: activating its nav entry shows the Skills
    // heading with the same highlighted match. (The trigger activates on
    // mousedown, which jsdom's .click() does not synthesize, so the switch
    // goes through the store the trigger writes to.)
    await act(async () => {
      useSettingsStore.setState({ activeTab: 'capabilities' })
    })
    await flush()
    const skillsHeading = Array.from(
      document.body.querySelectorAll<HTMLElement>('span.text-sm.font-medium'),
    ).find((s) => s.textContent === 'Skills')
    expect(skillsHeading).toBeDefined()
    expect(skillsHeading!.querySelector('mark')?.textContent).toBe('Skills')
  })

  it("'model' highlights the LLM section label and the Model Profiles master card", async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // 'model' reaches the LLM tab (Default Model) and the Model Profiles tab
    // (the master card's label, a Toggle label).
    await typeSearch('model')
    await flush()

    expect(tabLabels()).toEqual(['LLM', 'Model Profiles'])
    const defaultModelLabel = Array.from(document.body.querySelectorAll<HTMLElement>('label')).find(
      (l) => l.textContent === 'Default Model',
    )
    expect(defaultModelLabel).toBeDefined()
    expect(defaultModelLabel!.querySelector('mark')?.textContent).toBe('Model')

    // The second matched tab's master card label highlights too (the switch
    // goes through the store; see the sibling test above).
    await act(async () => {
      useSettingsStore.setState({ activeTab: 'model-profiles' })
    })
    await flush()
    const masterLabel = Array.from(document.body.querySelectorAll<HTMLElement>('span')).find(
      (s) => s.textContent === 'Enable the Model Profiles profile',
    )
    expect(masterLabel).toBeDefined()
    expect(masterLabel!.querySelector('mark')?.textContent).toBe('Model')
  })

  it("'read' highlights the security group card's title and description", async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('read')
    await flush()

    expect(tabLabels()).toEqual(['Security'])
    const localReadTitle = Array.from(document.body.querySelectorAll<HTMLElement>('span')).find(
      (s) => s.textContent?.startsWith('Local Read'),
    )
    expect(localReadTitle).toBeDefined()
    expect(localReadTitle!.querySelector('mark')?.textContent).toBe('Read')
    const localReadDescription = Array.from(document.body.querySelectorAll<HTMLElement>('span')).find(
      (s) => s.textContent?.startsWith('Read-only access to local workspace files'),
    )
    expect(localReadDescription).toBeDefined()
    expect(localReadDescription!.querySelector('mark')?.textContent).toBe('Read')
  })

  it("'index' highlights the Search tab's Indexing heading and row labels", async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('index')
    await flush()

    expect(tabLabels()).toEqual(['Search'])
    const indexingHeading = Array.from(
      document.body.querySelectorAll<HTMLElement>('span.text-sm.font-medium'),
    ).find((s) => s.textContent === 'Indexing')
    expect(indexingHeading).toBeDefined()
    expect(indexingHeading!.querySelector('mark')?.textContent).toBe('Index')
    // The row's Toggle LABEL (its corpus title) highlights, not only the
    // description.
    const submodulesLabel = Array.from(document.body.querySelectorAll<HTMLElement>('span')).find(
      (s) => s.textContent === 'Index Git submodules',
    )
    expect(submodulesLabel).toBeDefined()
    expect(submodulesLabel!.querySelector('mark')?.textContent).toBe('Index')
  })

  it('highlights the Check automatically row on the About tab', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'about' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // 'check' reaches only the about:check-automatically unit: the brand
    // blocks carry no corpus units and stay unfiltered, while the row's
    // label highlights in place.
    await typeSearch('check')
    await flush()

    expect(tabLabels()).toEqual(['About'])
    expect(bannerText()).toContain('Updates')
    const checkRow = Array.from(document.body.querySelectorAll('span'))
      .find((s) => s.textContent === 'Check automatically')
    expect(checkRow).toBeDefined()
    expect(checkRow!.querySelector('mark')?.textContent).toBe('Check')
  })

  it('auto-switches to the first matched tab when the active tab is filtered out', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // "theme" reaches only the Appearance tab, so the selection moves off
    // the filtered-out General tab onto it.
    await typeSearch('theme')
    await flush()

    expect(useSettingsStore.getState().activeTab).toBe('appearance')
    expect(tabLabels()).toEqual(['Appearance'])
    expect(bannerText()).toContain('Theme')
  })

  it('shows the empty state and an empty nav when nothing matches, and the clear button resets the search', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('zzzzz')

    expect(tabLabels()).toEqual([])
    expect(bannerText()).toContain('No settings match')
    expect(bannerText()).toContain('zzzzz')
    // The content column is replaced wholesale: no block renders behind the
    // message.
    expect(bannerText()).not.toContain('Log Level')

    const clear = document.body.querySelector<HTMLButtonElement>('button[aria-label="Clear search"]')
    expect(clear).not.toBeNull()
    await act(async () => {
      clear!.click()
    })
    await flush()

    expect(searchInput().value).toBe('')
    expect(tabLabels().length).toBe(8)
  })

  it('clears the query when the modal closes and reopens', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('proxy')

    // The LLM tab was never visited (load state 'pending'), so the probe's
    // verdict rules — it resolves true (the beforeEach default) and the
    // close goes through.
    await act(async () => {
      closeButton().click()
    })
    await flush()
    expect(useSettingsStore.getState().open).toBe(false)

    await act(async () => {
      useSettingsStore.setState({ open: true })
    })
    await flush()

    expect(searchInput().value).toBe('')
    expect(tabLabels().length).toBe(8)
  })

  it('does not match the experimental Session Statistics unit while the master switch is off', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('statistics')

    // With the switch off the unit is unreachable, so the query finds
    // nothing at all.
    expect(tabLabels()).toEqual([])
    expect(bannerText()).toContain('No settings match')

    // Flipping the switch on makes the same query reach the General tab
    // and its Session Statistics block.
    await act(async () => {
      useExperimentalStore.setState({ enabled: true })
    })
    await flush()

    expect(tabLabels()).toEqual(['General'])
    expect(bannerText()).toContain('Session Statistics')
  })

  it('does not match the indexing rows while the indexing master switch is off', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      useIndexingSettingsStore.setState({ enabled: false, loaded: true })
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('gitignore')

    // With indexing off the rows cannot render (IndexingSettings keeps them
    // under the master switch), so the query finds nothing at all — the
    // empty state, not a blank Search tab.
    expect(tabLabels()).toEqual([])
    expect(bannerText()).toContain('No settings match')

    // Flipping the master switch on makes the same query reach the Search
    // tab and render the row: the mocked config carries no vector_index
    // block, so the resolved policy defaults to enabled.
    await act(async () => {
      useIndexingSettingsStore.setState({ enabled: true })
    })
    await flush()

    expect(tabLabels()).toEqual(['Search'])
    expect(bannerText()).toContain('Respect .gitignore')
  })

  it('does not match the Silent-mode policies unit outside silent mode', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('silent')

    // Standard autonomy mode: the card's render guard keeps it hidden, so
    // the query finds nothing at all.
    expect(tabLabels()).toEqual([])
    expect(bannerText()).toContain('No settings match')

    // Switching the posture to silent opens the gate and re-gates the live
    // search: the same query reaches the Security tab, whose loaded
    // (silent) settings render the card — a live block, not a dead end.
    mocks.getSecuritySettings.mockResolvedValueOnce({
      groups: {},
      auto_approve_workspace_writes: false,
      autonomy_mode: 'silent',
      judge_available: false,
    })
    await act(async () => {
      useAutonomyStore.setState({ autonomy_mode: 'silent' })
    })
    await flush()

    expect(tabLabels()).toEqual(['Security'])
    expect(bannerText()).toContain('Silent-mode policies')
  })

  it('does not match the webview GPU unit where the regulator is unavailable', async () => {
    // Availability rides the webviewGpuStore (the backend RPC's
    // linux||windows union) — not a host probe: seeding a macOS-shaped
    // answer (available=false) makes both the corpus gate and the render
    // gate hide the block.
    useWebviewGpuStore.setState({
      info: {
        setting: 'auto',
        running: 'on-demand',
        running_source: 'auto',
        fallback: null,
        restart_required: false,
        linux_only: false,
        available: false,
        binary_only: false,
      },
      loaded: true,
    })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('gpu')

    // WebviewGpuPolicySettings renders null where available=false, so the
    // query must find nothing at all — the empty state, not a General tab
    // whose every other block the query already filtered out.
    expect(tabLabels()).toEqual([])
    expect(bannerText()).toContain('No settings match')
  })

  it("'gpu' reaches the General tab and renders the GPU block when available", async () => {
    // Seed the store with an authoritative available=true answer (Linux or
    // Windows — the corpus gate and the render gate read the same source).
    useWebviewGpuStore.setState({
      info: {
        setting: 'auto',
        running: 'on-demand',
        running_source: 'auto',
        fallback: null,
        restart_required: false,
        linux_only: true,
        available: true,
        binary_only: false,
      },
      loaded: true,
    })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('gpu')

    expect(tabLabels()).toEqual(['General'])
    expect(document.body.querySelector('[data-testid="webview-gpu-policy-settings"]')).not.toBeNull()
  })

  it('does not match the Active profile unit while the Model Profiles master switch is off', async () => {
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('predefined')

    // With the master switch off (the default) ModelProfilesSettings renders
    // only the master card and a note — the picker the query describes is
    // absent, so the search must not offer it: the empty state, not a
    // Model Profiles tab with nothing but the gate-off note.
    expect(tabLabels()).toEqual([])
    expect(bannerText()).toContain('No settings match')

    // Flipping the gate store on re-gates the live search: the same query
    // reaches the Model Profiles tab, whose loaded (enabled) catalog
    // renders the picker — a live block, not a dead end.
    await act(async () => {
      useModelProfilesGateStore.setState({ enabled: true })
    })
    await flush()

    expect(tabLabels()).toEqual(['Model Profiles'])
    expect(bannerText()).toContain('Active profile')
  })

  it('close-block forces the visible llm tab and clears the query', async () => {
    mocks.hasDefaultModel.mockResolvedValue(false)
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    // The query moves the selection onto Appearance first, so the forced
    // switch has real work to do.
    await typeSearch('theme')
    expect(useSettingsStore.getState().activeTab).toBe('appearance')

    await act(async () => {
      closeButton().click()
    })
    await flush()

    expect(useSettingsStore.getState().open).toBe(true)
    expect(useSettingsStore.getState().activeTab).toBe('llm')
    expect(bannerText()).toContain('Default model is not configured.')
    // The query was cleared, so every tab — the forced llm entry included —
    // is visible in the nav again.
    expect(searchInput().value).toBe('')
    const labels = tabLabels()
    expect(labels).toContain('LLM')
    expect(labels.length).toBe(8)
  })
})

describe('SettingsModal settings search — inner rows of matched blocks', () => {
  beforeEach(() => {
    // Deterministic gate state, matching the sibling search describe: with
    // the master switch off the corpus's experimental units are unreachable.
    useExperimentalStore.setState({ enabled: false, loaded: true })
  })

  /** Tab labels in the settings tab strip, in DOM order. */
  function tabLabels(): string[] {
    return Array.from(
      document.body.querySelectorAll<HTMLElement>('[data-slot="tabs-trigger"]'),
    ).map((t) => (t.textContent ?? '').trim())
  }

  function searchInput(): HTMLInputElement {
    const input = document.body.querySelector<HTMLInputElement>('input[aria-label="Search settings"]')
    if (!input) throw new Error('Search input not found')
    return input
  }

  /**
   * Type into the settings search box. React tracks the previous value on
   * the DOM node, so the native setter has to be used or the synthetic
   * change event is suppressed as a no-op (the repo idiom, see
   * ProxySettings.test).
   */
  function typeSearch(value: string): Promise<void> {
    const nativeInputSetter = Object.getOwnPropertyDescriptor(
      window.HTMLInputElement.prototype,
      'value',
    )?.set
    if (!nativeInputSetter) throw new Error('native input setter not found')
    return act(async () => {
      nativeInputSetter.call(searchInput(), value)
      searchInput().dispatchEvent(new Event('input', { bubbles: true }))
    })
  }

  it('"bypass" leaves the HTTP Proxy header plus the Bypass List row only', async () => {
    // An enabled proxy, so the bypass row's functional visibility is on —
    // the search gate must intersect with it, not replace it.
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: { auto_retry_max_seconds: 3600 },
      proxy: {
        enabled: true,
        url: 'http://proxy.lan:3128',
        bypass_list: ['localhost'],
        tls_cert_dir: '',
      },
    })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    await typeSearch('bypass')
    await flush()

    expect(tabLabels()).toEqual(['General'])
    const h3s = Array.from(document.body.querySelectorAll('h3'))
    expect(h3s.find((h) => h.textContent === 'HTTP Proxy')).toBeDefined()
    const text = bannerText()
    expect(text).toContain('Bypass List')
    // The sibling rows are filtered out of the block the query reached.
    expect(text).not.toContain('Use proxy')
    expect(text).not.toContain('Proxy URL')
    expect(text).not.toContain('TLS Certificate Directory')
  })
})

// A typed-instance-vs-compatible name conflict (hand-edited YAML) is NOT a
// save rejection: the backend persists it and reports the shadowing through
// configLoadErrors → config_errors. The Settings header surfaces it via the
// existing ConfigWarningBanner, so the operator learns why the record is
// invisible in the provider list.
describe('SettingsModal header: provider name conflict warning', () => {
  const SHADOW_WARNING =
    'llm.openai_compatible.chatgpt is shadowed by the typed instance of the same name and is hidden from the provider list; the record stays in the file until removed or renamed'

  function configWithShadowing() {
    return {
      loaded: true,
      config_errors: [SHADOW_WARNING],
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: '',
        anthropic: {},
        chatgpt: { chatgpt: { api_key: '', models: [] } },
        kimi: {},
        openai_compatible: {
          chatgpt: { api_key: '', base_url: 'http://localhost:1234', models: [] },
        },
        anthropic_compatible: {},
      },
    }
  }

  it('renders the typed-vs-compatible conflict warning in the header banner', async () => {
    mocks.getConfig.mockResolvedValue(configWithShadowing())
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    expect(bannerText()).toContain('Configuration warning')
    expect(bannerText()).toContain(SHADOW_WARNING)
  })

  it('renders no banner when the config carries no errors', async () => {
    const config = configWithShadowing()
    mocks.getConfig.mockResolvedValue({ ...config, config_errors: [] })
    useSettingsStore.setState({ open: true, activeTab: 'general' })
    act(() => {
      root.render(<SettingsModal />)
    })
    await flush()

    expect(bannerText()).not.toContain('Configuration warning')
    expect(bannerText()).not.toContain('shadowed by the typed instance')
  })
})
