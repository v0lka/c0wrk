// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Spies created via vi.hoisted so they exist before vi.mock factories run.
// Only the functions VectorIndexSettings actually calls are mocked.
const mocks = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateVectorIndexSettings: vi.fn(),
  listVectorIndexGPUs: vi.fn(),
}))

vi.mock('@/api/config', () => ({
  getConfig: mocks.getConfig,
  updateVectorIndexSettings: mocks.updateVectorIndexSettings,
}))

vi.mock('@/api/vector', () => ({
  listVectorIndexGPUs: mocks.listVectorIndexGPUs,
}))

// Failure-path tests make the component's logger.error fire; mock the logger
// so the expected errors don't pollute vitest output.
vi.mock('@/lib/logger', () => ({
  logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}))

import { VectorIndexSettings } from './VectorIndexSettings'
import { useVectorIndexStore } from '@/stores/vectorIndexStore'
import type { VectorIndexStatus } from '@/types/models'
import { withVirtualTimers } from '@/test/virtualTime'

// Radix dropdown-menu popper positioning observes elements with
// ResizeObserver, which jsdom does not provide.
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

const GPUS = [
  { index: 0, name: 'NVIDIA GeForce RTX 5060 Ti' },
  { index: 1, name: 'NVIDIA GeForce RTX 3090' },
]

/** The linux-shaped GPU-list payload the suite's default mock serves: two
 *  CUDA devices and the full linux selectable-provider ladder. */
const GPU_LIST = { devices: GPUS, supported_providers: ['auto', 'cpu', 'cuda', 'openvino'] as const }

/** A config payload with only what the component reads. */
function configPayload(over: Partial<{ execution_provider: string; device_id: number }> = {}) {
  return {
    loaded: true,
    llm: {},
    vector_index: {
      execution_provider: over.execution_provider ?? 'auto',
      device_id: over.device_id ?? 0,
    },
  }
}

function statusWith(over: Partial<VectorIndexStatus> = {}): VectorIndexStatus {
  return {
    state: 'ready',
    progress: 1,
    files_indexed: 10,
    total_files: 10,
    ...over,
  }
}

let container: HTMLDivElement
let root: Root

// The provider/device controls are data-driven (the GPU-list RPC carries
// `supported_providers`), so no navigator.platform pinning is needed: the
// "hardware-less host" describe below drives the gated branch purely through
// the mocked payload.

beforeEach(() => {
  vi.clearAllMocks()
  mocks.getConfig.mockResolvedValue(configPayload())
  mocks.updateVectorIndexSettings.mockResolvedValue(undefined)
  mocks.listVectorIndexGPUs.mockResolvedValue(GPU_LIST)
  useVectorIndexStore.getState().reset()
  container = document.createElement('div')
  document.body.replaceChildren(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
})

const render = () =>
  act(async () => {
    await root.render(<VectorIndexSettings />)
  })

/** Flush the mount-time loads plus any settled microtasks. */
const flush = () => act(async () => {})

/** The save debounce window: the change that arms it must run inside the
 *  SAME virtual-time window (pickOption/typeDevice's `settleMs`) so the timer
 *  is on the virtual clock; a bare advance sees no timer at all. */
const SAVE_DEBOUNCE_MS = 650

/** Let a virtual-time window elapse on its own (for paths that arm no save). */
const waitForSave = () => withVirtualTimers(() => {}, SAVE_DEBOUNCE_MS)

const text = () => container.textContent ?? ''

const menuTriggers = () =>
  Array.from(container.querySelectorAll<HTMLButtonElement>('button[aria-haspopup="menu"]'))

const findTrigger = (ariaLabel: string) =>
  menuTriggers().find((b) => b.getAttribute('aria-label') === ariaLabel)

/** Open the combobox with `ariaLabel` (the file's single real-timer wait,
 * kept here so new call sites reuse it instead of copying the pattern). */
async function openMenu(ariaLabel: string): Promise<void> {
  const trigger = findTrigger(ariaLabel)
  if (!trigger) throw new Error(`${ariaLabel} dropdown not found`)
  // Radix's DropdownMenuTrigger toggles on `pointerdown`, not `click`; the
  // awaited act also lets Radix install its document-level listeners.
  await withVirtualTimers(() => {
    trigger.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
  }, 10)
}

/** Find an option in the combobox menu `ariaLabel` has just opened. */
function findOption(ariaLabel: string, optionLabel: string): HTMLElement {
  const items = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]'))
  // Exact match first: "CPU" is a substring of "Auto (CUDA → CPU fallback)",
  // and clicking the already-selected option is a no-op by design.
  const option = items.find((o) => o.textContent?.trim() === optionLabel)
    ?? items.find((o) => o.textContent?.includes(optionLabel))
  if (!option) throw new Error(`Option "${optionLabel}" not found in ${ariaLabel} menu`)
  return option
}

/** Open the combobox with `ariaLabel` and click its `optionLabel` option.
 *  `settleMs` runs the click inside the same virtual-time window the save
 *  debounce it arms lives on, so the save lands deterministically (see
 *  src/test/virtualTime.ts) with no real 500 ms wait. */
async function pickOption(ariaLabel: string, optionLabel: string, settleMs = 0): Promise<void> {
  await openMenu(ariaLabel)
  const option = findOption(ariaLabel, optionLabel)
  await withVirtualTimers(() => {
    option.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  }, settleMs)
}

/** Type into the numeric device input via the native value setter.
 *  `settleMs` virtualizes the save debounce the input arms (see pickOption). */
async function typeDevice(value: string, settleMs = 0): Promise<void> {
  const input = container.querySelector<HTMLInputElement>('input[aria-label="Embedder GPU device"]')
  if (!input) throw new Error('device input not found')
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')!.set!
  await withVirtualTimers(() => {
    setter.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }, settleMs)
}

describe('VectorIndexSettings — render', () => {
  it('shows the saved provider in the combobox trigger', async () => {
    await render()
    await flush()

    const provider = findTrigger('Embedder execution provider')
    expect(provider).toBeDefined()
    expect(provider!.textContent).toContain('Auto')
  })

  it('keeps the loading gate closed until the config hydrate settles (hardware host)', async () => {
    // The list RPC resolves to a hardware ladder, but the config hydrate is
    // still in flight: the gate must stay closed — no default-valued
    // controls, no muted "no hardware provider" note, no restart hint off
    // DEFAULT_CONFIG — until the saved pair arrives. Closing on the list RPC
    // alone is the regression this pins (the section would flash defaults
    // and honestly lie "no hardware provider" while the list-RPC payload is
    // already a hardware ladder).
    mocks.getConfig.mockImplementation(() => new Promise(() => {}))
    await render()
    await flush()

    expect(mocks.getConfig).toHaveBeenCalled()
    expect(text()).toContain('Loading vector index settings')
    expect(findTrigger('Embedder execution provider')).toBeUndefined()
    expect(container.querySelector('[data-testid="vector-controls-unavailable"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-restart-hint"]')).toBeNull()
  })

  it('renders the GPU dropdown with driver-reported names once the probe settles', async () => {
    await render()
    await flush()

    // Probe resolved with 2 GPUs → device control is the named dropdown.
    const device = findTrigger('Embedder GPU device')
    expect(device).toBeDefined()
    expect(device!.textContent).toContain('NVIDIA GeForce RTX 5060 Ti')

    // Open it: the options list every GPU with its ONNX index.
    await openMenu('Embedder GPU device')
    const items = Array.from(document.body.querySelectorAll('[role="menuitem"]'))
      .map((o) => o.textContent ?? '')
    expect(items.some((t) => t.includes('0') && t.includes('NVIDIA GeForce RTX 5060 Ti'))).toBe(true)
    expect(items.some((t) => t.includes('1') && t.includes('NVIDIA GeForce RTX 3090'))).toBe(true)
  })

  it('tags provider-scoped entries in the dropdown (Intel/OpenVINO)', async () => {
    // A hybrid enumeration: the Intel entry carries the openvino provider,
    // and the picker must label the provider scope — under openvino the
    // index is always 0, so an untagged "0 — Intel…" would read as the
    // same device as "0 — NVIDIA…" on hybrid machines.
    mocks.listVectorIndexGPUs.mockResolvedValue({
      devices: [
        { index: 0, name: 'NVIDIA GeForce RTX 5060 Ti', provider: 'cuda' },
        { index: 0, name: 'Intel(R) Graphics (ARL)', provider: 'openvino' },
      ],
      supported_providers: GPU_LIST.supported_providers,
    })
    await render()
    await flush()

    const device = findTrigger('Embedder GPU device')
    expect(device).toBeDefined()
    await openMenu('Embedder GPU device')
    const items = Array.from(document.body.querySelectorAll('[role="menuitem"]'))
      .map((o) => o.textContent ?? '')
    expect(items.some((t) => t.includes('Intel(R) Graphics (ARL)') && t.includes('(OPENVINO)'))).toBe(true)
    expect(items.some((t) => t.includes('NVIDIA GeForce RTX 5060 Ti') && t.includes('(CUDA)'))).toBe(true)
  })

  it('falls back to a numeric input when the driver reports no GPUs', async () => {
    mocks.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: GPU_LIST.supported_providers })
    await render()
    await flush()

    const input = container.querySelector<HTMLInputElement>('input[aria-label="Embedder GPU device"]')
    expect(input).not.toBeNull()
    expect(input!.value).toBe('0')
    expect(text()).toContain('No GPUs reported')
    // No named dropdown is rendered in this mode.
    expect(findTrigger('Embedder GPU device')).toBeUndefined()
  })

  it('shows a probe-failure warning next to the numeric fallback', async () => {
    // The degradation is data-derived: the failing probe keeps the controls
    // configurable only through the hardware rung the RUNNING embedder
    // reports (status.execution_provider) — here cuda, so the numeric
    // fallback input exists. A host with no hardware rung on file renders
    // muted instead (see the degradation describe below).
    useVectorIndexStore.setState({
      status: statusWith({ requested_execution_provider: 'auto', execution_provider: 'cuda' }),
    })
    mocks.listVectorIndexGPUs.mockRejectedValue(new Error('driver down'))
    await render()
    await flush()

    expect(text()).toContain('GPU probe failed — hardware was detected, but the driver probe could not enumerate any GPU.')
    expect(
      container.querySelector<HTMLInputElement>('input[aria-label="Embedder GPU device"]'),
    ).not.toBeNull()
  })
})

describe('VectorIndexSettings — save flow', () => {
  it('changing the provider saves the full settings pair after the debounce', async () => {
    await render()
    await flush()

    await openMenu('Embedder execution provider')
    const option = findOption('Embedder execution provider', 'CPU')
    await withVirtualTimers(() => {
      option.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      // Still inside the debounce window: nothing has been saved yet.
      expect(mocks.updateVectorIndexSettings).not.toHaveBeenCalled()
    }, SAVE_DEBOUNCE_MS)

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledTimes(1)
    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'cpu',
      device_id: 0,
    })
  })

  it('re-reading the config on remount reflects the persisted provider (reopen)', async () => {
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'cuda', device_id: 1 }))
    await render()
    await flush()

    const provider = findTrigger('Embedder execution provider')
    expect(provider!.textContent).toContain('CUDA')
    // Saved device 1 is selected by value in the dropdown.
    const device = findTrigger('Embedder GPU device')
    expect(device!.textContent).toContain('NVIDIA GeForce RTX 3090')
  })

  it('picking another GPU from the dropdown persists its index', async () => {
    await render()
    await flush()

    await pickOption('Embedder GPU device', 'NVIDIA GeForce RTX 3090', SAVE_DEBOUNCE_MS)

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'auto',
      device_id: 1,
    })
  })

  it('typing a valid numeric device id persists it', async () => {
    mocks.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: GPU_LIST.supported_providers })
    await render()
    await flush()

    await typeDevice('2', SAVE_DEBOUNCE_MS)

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'auto',
      device_id: 2,
    })
  })

  it('rejects invalid device input without saving', async () => {
    mocks.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: GPU_LIST.supported_providers })
    await render()
    await flush()

    await typeDevice('-1')
    expect(text()).toContain('Device id must be a whole number ≥ 0.')

    await typeDevice('1.5')
    expect(text()).toContain('Device id must be a whole number ≥ 0.')

    await typeDevice('')
    expect(text()).toContain('Device id must be a whole number ≥ 0.')

    await waitForSave()
    expect(mocks.updateVectorIndexSettings).not.toHaveBeenCalled()
  })

  // Regression (finding 24): correcting an invalid entry back to the value
  // that is ALREADY persisted must clear the "invalid device id" alert — the
  // equality early-return used to leave the stale error on screen.
  it('clears the invalid-device alert when the persisted value is re-entered', async () => {
    mocks.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: GPU_LIST.supported_providers })
    await render()
    await flush()

    // The persisted device id is the default 0; make the input invalid...
    await typeDevice('')
    expect(text()).toContain('Device id must be a whole number ≥ 0.')

    // ...then type the already-persisted value back in.
    await typeDevice('0')
    expect(text()).not.toContain('Device id must be a whole number ≥ 0.')

    // No save fires for the unchanged persisted value.
    await waitForSave()
    expect(mocks.updateVectorIndexSettings).not.toHaveBeenCalled()
  })

  it('disables the device control while the provider is CPU', async () => {
    await render()
    await flush()

    await pickOption('Embedder execution provider', 'CPU')

    const device = findTrigger('Embedder GPU device')
    expect(device!.disabled).toBe(true)
  })

  it('normalizes the device id to 0 when switching the provider to OpenVINO', async () => {
    // The OpenVINO plugin surface accepts device 0 only; a CUDA config with
    // device 1 must persist as openvino/0 so the embedder-creation path
    // never sees a device id it would reject.
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'cuda', device_id: 1 }))
    await render()
    await flush()

    await pickOption('Embedder execution provider', 'OpenVINO (Intel GPU)', SAVE_DEBOUNCE_MS)

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'openvino',
      device_id: 0,
    })
  })

  it('pins the device control under OpenVINO with the device-0 note', async () => {
    await render()
    await flush()

    await pickOption('Embedder execution provider', 'OpenVINO (Intel GPU)')
    await flush()

    const device = findTrigger('Embedder GPU device')
    expect(device).toBeDefined()
    expect(device!.disabled).toBe(true)
    expect(text()).toContain('OpenVINO always runs on device 0')
    expect(text()).not.toContain('CPU ignores it')
  })

  it('flushes a pending debounced save on unmount', async () => {
    await render()
    await flush()

    await pickOption('Embedder execution provider', 'CPU')
    // Unmount inside the 500ms window: the pending save must still fire.
    act(() => {
      root.unmount()
    })

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledTimes(1)
    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'cpu',
      device_id: 0,
    })
  })

  it('surfaces a backend save failure', async () => {
    mocks.updateVectorIndexSettings.mockRejectedValue(new Error('yaml write failed'))
    await render()
    await flush()

    await pickOption('Embedder execution provider', 'CPU', SAVE_DEBOUNCE_MS)

    expect(text()).toContain('Failed to save vector index settings')
  })
})

describe('VectorIndexSettings — laconic descriptions with hover hints', () => {
  it('shows the provider one-line digest with the hint affordance', async () => {
    await render()
    await flush()

    // Auto is the saved provider: its digest renders under the combobox
    // trailed by the "?" affordance, and the verbose fallback contract
    // lives in the hover tooltip (Radix mounts it only when opened).
    const digest = [...container.querySelectorAll('p')].find((p) =>
      p.textContent?.includes('Tries hardware acceleration first'),
    )
    expect(digest).toBeDefined()
    expect(digest!.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
    expect(text()).not.toContain('never a hard failure')

    // The digest is provider-scoped: picking CPU swaps it.
    await pickOption('Embedder execution provider', 'CPU')
    expect(text()).toContain('Always runs the embedder on CPU')
  })

  it('de-verboses the GPU-dropdown note into one sentence plus the hint affordance', async () => {
    await render()
    await flush()

    // Two driver-reported GPUs → the named-dropdown state: the note is one
    // sentence, and the ONNX-device-id semantics moved behind the affordance.
    // Vendor-neutral: the DirectML source enumerates any DX12 adapter (AMD
    // included), so the note names no vendors.
    const note = [...container.querySelectorAll('p')].find((p) =>
      p.textContent?.includes('Driver-reported GPUs'),
    )
    expect(note).toBeDefined()
    expect(note!.textContent).toBe('Driver-reported GPUs')
    expect(note!.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
    expect(text()).not.toContain('scoped to the execution provider')
  })
})

describe('VectorIndexSettings — diagnostics', () => {
  it('renders requested → effective with the fallback reason on a CUDA→CPU fallback', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'cuda',
        execution_provider: 'cpu',
        provider_fallback_reason: 'CUDA error: no kernel image available',
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.textContent).toContain('CUDA')
    expect(provider!.textContent).toContain('→')
    expect(provider!.textContent).toContain('CPU')

    const reason = container.querySelector('[data-testid="vector-fallback-reason"]')
    expect(reason).not.toBeNull()
    expect(reason!.textContent).toContain('no kernel image available')
    // No CUDA badge when the effective provider is CPU.
    expect(container.querySelector('[data-testid="vector-cuda-verified-badge"]')).toBeNull()
  })

  it('treats Auto resolving to CUDA as a success — no fallback UI', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'auto',
        execution_provider: 'cuda',
        cuda_verified: true,
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.textContent).toContain('Auto')
    expect(provider!.textContent).toContain('→')
    expect(provider!.textContent).toContain('CUDA')

    // Auto winning with CUDA is the best outcome, not a fallback: no
    // warning block, no info note, no "unknown reason" anywhere.
    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-auto-cpu-note"]')).toBeNull()
    expect(text()).not.toContain('Fell back')
    expect(text()).not.toContain('unknown reason')
  })

  it('shows the expected-degradation info note (not a warning) for Auto → CPU', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'auto',
        execution_provider: 'cpu',
        // No provider_fallback_reason on this path: the concrete cause is
        // WARN-logged at startup only, never part of the status payload.
      }),
    })
    await render()
    await flush()

    const note = container.querySelector('[data-testid="vector-auto-cpu-note"]')
    expect(note).not.toBeNull()
    expect(note!.textContent).toContain('Auto resolved to the CPU provider')
    expect(note!.textContent).toContain('not an error')

    // The info note replaces the warning-styled fallback block entirely.
    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
    expect(text()).not.toContain('Fell back')
    expect(text()).not.toContain('unknown reason')
    // No CUDA badge on a CPU embedder.

    // The init-time degradation is the expected, legitimate path: the
    // effective-provider text stays the calm info color (only a runtime
    // slide — a non-empty reason — escalates it to warning).
    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.lastElementChild!.className).toContain('text-info')
    expect(provider!.lastElementChild!.className).not.toContain('text-warning')
  })

  it('renders the runtime-slide warning for Auto → CPU when a reason marks the slide', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'auto',
        execution_provider: 'cpu',
        // A non-empty reason on the auto→cpu pair is the runtime-slide
        // marker: the hardware provider won at init and
        // died under load — the opposite of the expected init-time
        // degradation the info note describes.
        provider_fallback_reason: 'CUDA failure: ONNXRuntimeError (simulated GPU death)',
      }),
    })
    await render()
    await flush()

    const note = container.querySelector('[data-testid="vector-runtime-slide-note"]')
    expect(note).not.toBeNull()
    expect(note!.textContent).toContain('slid to the CPU at runtime')
    expect(note!.textContent).toContain('simulated GPU death')
    expect(note!.textContent).toContain('Restart the app')

    // The runtime slide is a FAILURE: the effective-provider text joins the
    // explicit-provider fallbacks in the warning color (classifyOutcome's
    // doc promises this — pin it, or the color can silently regress to the
    // init-time info shade).
    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.lastElementChild!.className).toContain('text-warning')
    expect(provider!.lastElementChild!.className).not.toContain('text-info')

    // The expected-degradation info note must NOT render for a runtime
    // slide, and neither does the explicit-fallback block.
    expect(container.querySelector('[data-testid="vector-auto-cpu-note"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
    expect(text()).not.toContain('Fell back')
    expect(text()).not.toContain('expected Auto behavior')
  })

  it('renders the cuda_verified badge with the driver-probe verdict', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'cuda',
        execution_provider: 'cuda',
        cuda_verified: true,
      }),
    })
    await render()
    await flush()

    const badge = container.querySelector('[data-testid="vector-cuda-verified-badge"]')
    expect(badge).not.toBeNull()
    expect(badge!.textContent).toContain('CUDA verified')
    // Honored request → no fallback reason block.
    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
  })

  it('renders an unverified badge when the probe cannot confirm CUDA', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'cuda',
        execution_provider: 'cuda',
        cuda_verified: false,
      }),
    })
    await render()
    await flush()

    const badge = container.querySelector('[data-testid="vector-cuda-verified-badge"]')
    expect(badge).not.toBeNull()
    expect(badge!.textContent).toContain('CUDA not verified by driver probe')
  })

  it('renders the fallback reason on an OpenVINO→CPU fallback (mirrors the CUDA case)', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'openvino',
        execution_provider: 'cpu',
        provider_fallback_reason: 'OpenVINO execution provider plugin not found',
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.textContent).toContain('OpenVINO')
    expect(provider!.textContent).toContain('CPU')

    const reason = container.querySelector('[data-testid="vector-fallback-reason"]')
    expect(reason).not.toBeNull()
    expect(reason!.textContent).toContain('OpenVINO execution provider plugin not found')
    // No device badge on a CPU embedder.
    expect(container.querySelector('[data-testid="vector-ov-device-badge"]')).toBeNull()
  })

  it('renders the fallback reason on a CoreML→CPU fallback (the macOS twin)', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'coreml',
        execution_provider: 'cpu',
        provider_fallback_reason: 'CoreML execution provider could not come up',
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    // "CoreML", not the raw wire string — the provider label is mapped.
    expect(provider!.textContent).toContain('CoreML')
    expect(provider!.textContent).toContain('CPU')

    // An explicit coreml→CPU fallback is a warning outcome with the reason
    // callout, mirroring the CUDA/OpenVINO twins — never a green "honored".
    const reason = container.querySelector('[data-testid="vector-fallback-reason"]')
    expect(reason).not.toBeNull()
    expect(reason!.textContent).toContain('CoreML execution provider could not come up')
    expect(container.querySelector('[data-testid="vector-auto-cpu-note"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-cuda-verified-badge"]')).toBeNull()
  })

  it('renders the DirectML display label for a DirectML embedder (not the raw wire token)', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'directml',
        execution_provider: 'directml',
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    // "DirectML", not the raw lowercase wire string — the provider label is
    // mapped like every other provider's.
    expect(provider!.textContent).toContain('DirectML')
    expect(provider!.textContent).not.toContain('directml')
    // A honored non-CPU effective provider: no fallback callout, no auto→cpu
    // note, no CUDA badge.
    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-auto-cpu-note"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-cuda-verified-badge"]')).toBeNull()
  })

  it('treats an explicit CPU request carried through verbatim (cpu→cpu) as honored — no warning', async () => {
    // backend/vector_launcher.go carries "execution_provider: cpu" verbatim
    // for an explicit CPU request (only the empty value folds to auto), so
    // the cpu→cpu pair is a first-class honored outcome — never a fallback.
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'cpu',
        execution_provider: 'cpu',
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.textContent).toContain('CPU')
    expect(provider!.textContent).toContain('→')

    // The pair classifies honored: the effective-provider text is the
    // success color, and none of the fallback/failure UI renders — not the
    // "Fell back to CPU: unknown reason" callout, not either auto→cpu note.
    expect(provider!.lastElementChild!.className).toContain('text-success')
    expect(provider!.lastElementChild!.className).not.toContain('text-warning')
    expect(provider!.lastElementChild!.className).not.toContain('text-info')
    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-auto-cpu-note"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-runtime-slide-note"]')).toBeNull()
    expect(text()).not.toContain('Fell back')
    expect(text()).not.toContain('unknown reason')
  })

  it('treats Auto resolving to OpenVINO as a success — no fallback UI', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'auto',
        execution_provider: 'openvino',
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.textContent).toContain('Auto')
    expect(provider!.textContent).toContain('OpenVINO')

    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-auto-cpu-note"]')).toBeNull()
    expect(text()).not.toContain('Fell back')
    expect(text()).not.toContain('unknown reason')
  })

  it('treats Auto resolving to CoreML as a success — no fallback UI', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'auto',
        execution_provider: 'coreml',
      }),
    })
    await render()
    await flush()

    const provider = container.querySelector('[data-testid="vector-diagnostics-provider"]')
    expect(provider).not.toBeNull()
    expect(provider!.textContent).toContain('Auto')
    expect(provider!.textContent).toContain('CoreML')

    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
    expect(container.querySelector('[data-testid="vector-auto-cpu-note"]')).toBeNull()
    expect(text()).not.toContain('Fell back')
    expect(text()).not.toContain('unknown reason')
  })

  it('renders the ov_device badge with the Intel-GPU verdict', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'openvino',
        execution_provider: 'openvino',
        ov_device: 'gpu',
      }),
    })
    await render()
    await flush()

    const badge = container.querySelector('[data-testid="vector-ov-device-badge"]')
    expect(badge).not.toBeNull()
    expect(badge!.textContent).toContain('Intel GPU verified')
    // Honored request → no fallback reason block.
    expect(container.querySelector('[data-testid="vector-fallback-reason"]')).toBeNull()
  })

  it('renders the ov_device badge as a warning when the probe saw no GPU activity', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'openvino',
        execution_provider: 'openvino',
        ov_device: 'cpu',
      }),
    })
    await render()
    await flush()

    const badge = container.querySelector('[data-testid="vector-ov-device-badge"]')
    expect(badge).not.toBeNull()
    expect(badge!.textContent).toContain('No Intel GPU activity')
  })

  it('renders no ov_device badge when the probe did not answer (unverified is not cpu)', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'openvino',
        execution_provider: 'openvino',
        // ov_device absent: xpu-smi missing/failed/timed out — "unverified,
        // not negative"; a missing verdict must never read as "cpu".
      }),
    })
    await render()
    await flush()

    expect(container.querySelector('[data-testid="vector-ov-device-badge"]')).toBeNull()
    expect(text()).not.toContain('No Intel GPU activity')
  })

  it('degrades to a muted note when no embedder is running', async () => {
    useVectorIndexStore.setState({
      status: statusWith({ state: 'unavailable' }),
    })
    await render()
    await flush()

    expect(container.querySelector('[data-testid="vector-diagnostics-idle"]')).not.toBeNull()
    expect(text()).toContain('Embedder is not running')
    expect(container.querySelector('[data-testid="vector-diagnostics-provider"]')).toBeNull()
  })

  it('shows the restart hint only when the saved config diverges from the running embedder', async () => {
    // Running embedder was created with auto/0; config still auto/0 → no hint.
    useVectorIndexStore.setState({
      status: statusWith({ requested_execution_provider: 'auto', device_id: 0 }),
    })
    await render()
    await flush()
    expect(container.querySelector('[data-testid="vector-restart-hint"]')).toBeNull()

    // Now the saved config points at cuda/1 while the embedder runs auto/0.
    // Reopening the settings section is a REMOUNT: render null first so the
    // mount-time config load re-runs against the new mock.
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'cuda', device_id: 1 }))
    await act(async () => {
      await root.render(null)
    })
    await act(async () => {
      await root.render(<VectorIndexSettings />)
    })
    await flush()

    const hint = container.querySelector('[data-testid="vector-restart-hint"]')
    expect(hint).not.toBeNull()
    expect(hint!.textContent).toContain('Restart required')
    expect(hint!.textContent).toContain('cuda')
    expect(hint!.textContent).toContain('auto')
  })

  it('shows the restart hint when only the device id diverges', async () => {
    useVectorIndexStore.setState({
      status: statusWith({ requested_execution_provider: 'auto', device_id: 1 }),
    })
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'auto', device_id: 0 }))
    await render()
    await flush()

    expect(container.querySelector('[data-testid="vector-restart-hint"]')).not.toBeNull()
  })

  it('hides the restart hint when the running embedder facts are unknown', async () => {
    // No embedder ever reported → nothing to compare against.
    useVectorIndexStore.setState({ status: statusWith() })
    await render()
    await flush()

    expect(container.querySelector('[data-testid="vector-restart-hint"]')).toBeNull()
  })
})

describe('VectorIndexSettings — hardware-less host (controls gated off by supported_providers)', () => {
  // A host whose provider ladder carries no hardware rung (Windows, until
  // DirectML ships) must render controls-free: no provider Combobox, no
  // device picker, no restart hint — and no config RPC, since nothing is
  // editable there. The gate is the payload, not the host platform.
  beforeEach(() => {
    mocks.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: ['auto', 'cpu'] })
  })

  it('hides the provider combobox, device picker, and restart hint; shows diagnostics', async () => {
    useVectorIndexStore.setState({
      status: statusWith({
        requested_execution_provider: 'cuda',
        device_id: 1,
      }),
    })
    await render()
    await flush()

    // No provider Combobox trigger anywhere.
    expect(findTrigger('Embedder execution provider')).toBeUndefined()

    // No device control in either shape (named dropdown or numeric input).
    expect(findTrigger('Embedder GPU device')).toBeUndefined()
    expect(
      container.querySelector<HTMLInputElement>('input[aria-label="Embedder GPU device"]'),
    ).toBeNull()

    // The muted note is present.
    expect(container.querySelector('[data-testid="vector-controls-unavailable"]')).not.toBeNull()

    // Cross-platform diagnostics still render (status diverges from the
    // DEFAULT_CONFIG the unhydrated component holds, so the restart hint
    // is the discriminating case: it must be absent despite divergence).
    expect(container.querySelector('[data-testid="vector-diagnostics"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="vector-restart-hint"]')).toBeNull()
  })

  it('issues the list RPC (the data source) but neither config load nor any save', async () => {
    await render()
    await flush()
    await waitForSave()

    expect(mocks.listVectorIndexGPUs).toHaveBeenCalledTimes(1)
    expect(mocks.getConfig).not.toHaveBeenCalled()
    expect(mocks.updateVectorIndexSettings).not.toHaveBeenCalled()
  })

  it('renders without ever showing the loading state', async () => {
    // The list RPC resolves; getConfig would never resolve if it were
    // called — rendering settles immediately past the loading gate even so.
    mocks.getConfig.mockImplementation(() => new Promise(() => {}))
    await render()
    await flush()

    expect(text()).not.toContain('Loading vector index settings')
    expect(text()).toContain('no hardware provider for this OS')
  })
})

describe('VectorIndexSettings — coreml host (data-driven macOS controls)', () => {
  // The darwin-shaped payload: the CoreML device entry and the CoreML rung
  // in supported_providers. Nothing pins the platform — a macOS host renders
  // these controls from data alone, on any CI runner.
  const COREML_LIST = {
    devices: [{ index: 0, name: 'Mac16,12', provider: 'coreml' }],
    supported_providers: ['auto', 'cpu', 'coreml'] as const,
  }

  beforeEach(() => {
    mocks.listVectorIndexGPUs.mockResolvedValue(COREML_LIST)
  })

  it('renders the provider combobox with exactly the supported options', async () => {
    await render()
    await flush()

    expect(findTrigger('Embedder execution provider')).toBeDefined()
    await openMenu('Embedder execution provider')
    const items = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).map(
      (o) => o.textContent?.trim(),
    )
    expect(items).toEqual(['Auto (hardware ladder → CPU)', 'CPU', 'CoreML (Apple Silicon)'])
    // No CUDA/OpenVINO options on a host whose ladder does not carry them.
    expect(items.some((t) => t?.includes('CUDA'))).toBe(false)
    expect(items.some((t) => t?.includes('OpenVINO'))).toBe(false)
  })

  it('pins the device control at 0 with the CoreML note and shows the coreml device entry', async () => {
    // A saved coreml config hydrates the pinned state; under other providers
    // the control is not pinned (the pin follows the saved provider).
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'coreml' }))
    await render()
    await flush()

    // The driver-listed device arrives (dropdown shape), tagged COREML.
    expect(findTrigger('Embedder GPU device')).toBeDefined()
    expect(text()).toContain('0 — Mac16,12 (COREML)')
    expect(text()).toContain('CoreML always runs on device 0')
    // The pinned control is disabled (pinnedReason set).
    const trigger = findTrigger('Embedder GPU device')!
    expect(trigger.hasAttribute('disabled')).toBe(true)
  })

  it('normalizes the device id to 0 when switching the provider to CoreML', async () => {
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'cuda', device_id: 2 }))
    await render()
    await flush()

    await pickOption('Embedder execution provider', 'CoreML (Apple Silicon)', SAVE_DEBOUNCE_MS)

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'coreml',
      device_id: 0,
    })
  })
})

describe('VectorIndexSettings — directml host (data-driven windows controls)', () => {
  // The windows-shaped payload: the DML device entries and the DirectML rung
  // in supported_providers. Nothing pins the platform — a windows host
  // renders these controls from data alone, on any CI runner.
  const DIRECTML_LIST = {
    devices: [
      { index: 0, name: 'NVIDIA GeForce RTX 4070', provider: 'directml' },
      { index: 1, name: 'AMD Radeon RX 7900 XT', provider: 'directml' },
    ],
    supported_providers: ['auto', 'cpu', 'directml'] as const,
  }

  beforeEach(() => {
    mocks.listVectorIndexGPUs.mockResolvedValue(DIRECTML_LIST)
  })

  it('renders the provider combobox with exactly the supported options', async () => {
    await render()
    await flush()

    expect(findTrigger('Embedder execution provider')).toBeDefined()
    await openMenu('Embedder execution provider')
    const items = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).map(
      (o) => o.textContent?.trim(),
    )
    expect(items).toEqual(['Auto (hardware ladder → CPU)', 'CPU', 'DirectML (any GPU)'])
    // No CUDA/OpenVINO/CoreML options on a host whose ladder does not carry
    // them.
    expect(items.some((t) => t?.includes('CUDA'))).toBe(false)
    expect(items.some((t) => t?.includes('OpenVINO'))).toBe(false)
    expect(items.some((t) => t?.includes('CoreML'))).toBe(false)
  })

  it('does not pin the device control — DirectML takes a real DXGI ordinal', async () => {
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'directml', device_id: 1 }))
    await render()
    await flush()

    // The device picker renders the named dropdown in enabled state (no pin
    // note), and the saved non-zero ordinal survives the hydrate.
    const device = findTrigger('Embedder GPU device')
    expect(device).toBeDefined()
    expect(device!.disabled).toBe(false)
    expect(text()).toContain('1 — AMD Radeon RX 7900 XT (DIRECTML)')
    expect(text()).not.toContain('always runs on device 0')
  })

  it('keeps the saved device id when switching the provider to DirectML', async () => {
    // Unlike OpenVINO/CoreML, DirectML device selection is real: a saved
    // non-zero ordinal must NOT be normalized to 0 on the switch.
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'cuda', device_id: 1 }))
    await render()
    await flush()

    await pickOption('Embedder execution provider', 'DirectML (any GPU)', SAVE_DEBOUNCE_MS)

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'directml',
      device_id: 1,
    })
  })

  it('persists a typed DXGI ordinal under DirectML', async () => {
    mocks.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: DIRECTML_LIST.supported_providers })
    mocks.getConfig.mockResolvedValue(configPayload({ execution_provider: 'directml' }))
    await render()
    await flush()

    await typeDevice('2', SAVE_DEBOUNCE_MS)

    expect(mocks.updateVectorIndexSettings).toHaveBeenCalledWith({
      execution_provider: 'directml',
      device_id: 2,
    })
  })
})

describe('VectorIndexSettings — probe-failure degradation (hardware rung derived from status, not host)', () => {
  // The GPU-list RPC rejects only when a probe tool was present but failed
  // ("hardware present, probe failed"). The degraded provider set used to be
  // a hardcoded Linux-shape ladder; now the hardware rung comes from the
  // running embedder's effective provider (the status payload) — backend
  // data, never a host sniff — so a windows host with a running DirectML
  // embedder degrades to directml, a CPU-only host stays muted.
  beforeEach(() => {
    mocks.listVectorIndexGPUs.mockRejectedValue(new Error('driver down'))
  })

  it('degrades to the running embedder\'s hardware rung (directml on a windows-shaped status)', async () => {
    useVectorIndexStore.setState({
      status: statusWith({ requested_execution_provider: 'auto', execution_provider: 'directml' }),
    })
    await render()
    await flush()

    // The controls exist and offer exactly the degraded rung.
    expect(findTrigger('Embedder execution provider')).toBeDefined()
    await openMenu('Embedder execution provider')
    const items = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).map(
      (o) => o.textContent?.trim(),
    )
    expect(items).toEqual(['Auto (hardware ladder → CPU)', 'CPU', 'DirectML (any GPU)'])
    expect(text()).toContain('GPU probe failed — hardware was detected, but the driver probe could not enumerate any GPU.')
    // The probe failed, so no devices: the numeric fallback input.
    expect(
      container.querySelector<HTMLInputElement>('input[aria-label="Embedder GPU device"]'),
    ).not.toBeNull()
    expect(findTrigger('Embedder GPU device')).toBeUndefined()
  })

  it('degrades to the running embedder\'s hardware rung (cuda shape)', async () => {
    useVectorIndexStore.setState({
      status: statusWith({ requested_execution_provider: 'auto', execution_provider: 'cuda' }),
    })
    await render()
    await flush()

    await openMenu('Embedder execution provider')
    const items = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).map(
      (o) => o.textContent?.trim(),
    )
    expect(items).toEqual(['Auto (hardware ladder → CPU)', 'CPU', 'CUDA (NVIDIA GPU)'])
  })

  it('keeps the controls muted when the running embedder reports CPU only', async () => {
    useVectorIndexStore.setState({
      status: statusWith({ requested_execution_provider: 'auto', execution_provider: 'cpu' }),
    })
    await render()
    await flush()

    // No hardware rung is known: the muted note replaces the controls, no
    // config RPC ever fires — and the probe failure is NOT lost: the device
    // picker (the configurable shape's probeError surface) does not mount
    // here, so the section-level warning paragraph renders the error next to
    // the diagnostics instead, and the muted note rewords itself — "no
    // hardware provider for this OS" would be false with hardware present
    // but the probe broken.
    expect(container.querySelector('[data-testid="vector-controls-unavailable"]')).not.toBeNull()
    expect(text()).not.toContain('no hardware provider for this OS')
    expect(container.querySelector('[data-testid="vector-probe-error"]')).not.toBeNull()
    expect(text()).toContain('GPU probe failed — hardware was detected, but the driver probe could not enumerate any GPU.')
    expect(findTrigger('Embedder execution provider')).toBeUndefined()
    expect(
      container.querySelector<HTMLInputElement>('input[aria-label="Embedder GPU device"]'),
    ).toBeNull()
    await waitForSave()
    expect(mocks.getConfig).not.toHaveBeenCalled()
    expect(mocks.updateVectorIndexSettings).not.toHaveBeenCalled()
  })
})
