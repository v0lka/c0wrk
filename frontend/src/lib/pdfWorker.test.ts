// pdfWorker — pdf.js worker configuration: real worker when the webview
// allows custom-scheme dedicated workers, deterministic main-thread fallback
// when it refuses (constructor throw or a load error event).
//
// The seams under test are fully mocked: 'react-pdf' (the pdfjs
// GlobalWorkerOptions seam), the `?url` worker asset, and the fallback
// worker-module import (lib/loadPdfWorkerModule — mocked through the
// standard hoisted vi.mock + vi.fn seam, which is the one reliable way to
// control a dynamic import nested inside another module). Worker viability
// is driven through stubbed global Worker constructors; the probe's grace
// window runs on fake timers.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'

// Hoisted mutable state the vi.mock factories close over.
const state = vi.hoisted(() => ({
  /** The GlobalWorkerOptions object the mocked 'react-pdf' exposes. */
  globalWorkerOptions: { workerSrc: '' },
  /** The fallback worker-module import seam (defaults to success). */
  loadWorkerModuleMock: vi.fn(),
}))

vi.mock('react-pdf', () => ({
  pdfjs: { GlobalWorkerOptions: state.globalWorkerOptions },
}))
vi.mock('pdfjs-dist/build/pdf.worker.min.mjs?url', () => ({
  default: 'mocked-worker-url',
}))
vi.mock('@/lib/loadPdfWorkerModule', () => ({
  loadPdfWorkerModule: state.loadWorkerModuleMock,
}))

class HealthyWorker {
  static instances: HealthyWorker[] = []
  terminated = false
  errorListeners: Array<() => void> = []
  constructor() {
    HealthyWorker.instances.push(this)
  }
  addEventListener(type: string, listener: () => void): void {
    if (type === 'error') this.errorListeners.push(listener)
  }
  terminate(): void {
    this.terminated = true
  }
}

/** Counts constructions and always throws (webview refusal). */
class RefusingWorker {
  static constructions = 0
  constructor() {
    RefusingWorker.constructions++
    throw new Error('SecurityError: workers are not allowed')
  }
}

/** Worker constructor currently installed on globalThis (restored in afterEach). */
let installedWorker: (new (url: string, opts?: { type?: string }) => unknown) | undefined

function installWorker(ctor: (new (url: string, opts?: { type?: string }) => unknown)): void {
  installedWorker = ctor
  ;(globalThis as Record<string, unknown>).Worker = ctor
}

function restoreWorker(): void {
  if (installedWorker !== undefined) {
    delete (globalThis as Record<string, unknown>).Worker
    installedWorker = undefined
  }
}

/** Fresh module generation: a new single-flight slot per test. */
async function freshLib(): Promise<typeof import('./pdfWorker')> {
  vi.resetModules()
  state.globalWorkerOptions.workerSrc = ''
  return import('./pdfWorker')
}

beforeEach(() => {
  vi.useFakeTimers()
  state.loadWorkerModuleMock.mockReset()
  state.loadWorkerModuleMock.mockResolvedValue(undefined)
})

afterEach(() => {
  restoreWorker()
  HealthyWorker.instances = []
  RefusingWorker.constructions = 0
  vi.useRealTimers()
})

describe('pdfWorker — real worker path', () => {
  it('arms workerSrc with the ?url asset and reports worker mode', async () => {
    installWorker(HealthyWorker)
    const lib = await freshLib()

    const pending = lib.ensurePdfWorkerConfigured()
    await vi.advanceTimersByTimeAsync(200)
    await expect(pending).resolves.toBe('worker')
    expect(state.globalWorkerOptions.workerSrc).toBe('mocked-worker-url')
    // The fallback import never runs on the worker path.
    expect(state.loadWorkerModuleMock).not.toHaveBeenCalled()
    // The probe worker is terminated; pdf.js spawns its own afterwards.
    expect(HealthyWorker.instances).toHaveLength(1)
    expect(HealthyWorker.instances[0]?.terminated).toBe(true)
  })

  it('treats a worker load error arriving after the grace window as settled success', async () => {
    installWorker(HealthyWorker)
    const lib = await freshLib()

    const pending = lib.ensurePdfWorkerConfigured()
    await vi.advanceTimersByTimeAsync(200)
    await expect(pending).resolves.toBe('worker')

    // A late error event (worker died after the probe settled) must not
    // retroactively flip the configuration — pdf.js supervises its own
    // worker with its internal fallback.
    HealthyWorker.instances[0]?.errorListeners.forEach((fire) => fire())
    expect(state.loadWorkerModuleMock).not.toHaveBeenCalled()
    expect(state.globalWorkerOptions.workerSrc).toBe('mocked-worker-url')
  })
})

describe('pdfWorker — main-thread fallback', () => {
  it('falls back when the Worker constructor throws (webview refusal)', async () => {
    installWorker(RefusingWorker)
    const lib = await freshLib()

    const pending = lib.ensurePdfWorkerConfigured()
    await expect(pending).resolves.toBe('main-thread')
    expect(state.loadWorkerModuleMock).toHaveBeenCalledTimes(1)
    expect(state.globalWorkerOptions.workerSrc).toBe('mocked-worker-url')
  })

  it('falls back when the worker fires a load error within the grace window', async () => {
    installWorker(HealthyWorker)
    const lib = await freshLib()

    const pending = lib.ensurePdfWorkerConfigured()
    // Simulate the async script-load failure before the grace timeout.
    HealthyWorker.instances[0]?.errorListeners.forEach((fire) => fire())
    await expect(pending).resolves.toBe('main-thread')
    expect(state.loadWorkerModuleMock).toHaveBeenCalledTimes(1)
    expect(HealthyWorker.instances[0]?.terminated).toBe(true)
  })
})

describe('pdfWorker — single-flight contract', () => {
  it('probes once for concurrent and repeated callers', async () => {
    installWorker(HealthyWorker)
    const lib = await freshLib()

    const first = lib.ensurePdfWorkerConfigured()
    const second = lib.ensurePdfWorkerConfigured()
    expect(second).toBe(first)
    await vi.advanceTimersByTimeAsync(200)
    await expect(first).resolves.toBe('worker')
    expect(lib.ensurePdfWorkerConfigured()).toBe(first)
    expect(HealthyWorker.instances).toHaveLength(1)
    expect(state.loadWorkerModuleMock).not.toHaveBeenCalled()
  })

  it('falls back once even under concurrent callers on a refused webview', async () => {
    installWorker(RefusingWorker)
    const lib = await freshLib()

    const first = lib.ensurePdfWorkerConfigured()
    const second = lib.ensurePdfWorkerConfigured()
    expect(second).toBe(first)
    await expect(first).resolves.toBe('main-thread')
    expect(state.loadWorkerModuleMock).toHaveBeenCalledTimes(1)
  })

  it('clears the slot on failure so the next call retries instead of caching the rejection', async () => {
    installWorker(RefusingWorker)
    const lib = await freshLib()
    // The fallback chunk import fails once (transient chunk-load failure).
    state.loadWorkerModuleMock.mockRejectedValueOnce(new Error('chunk load failed'))

    await expect(lib.ensurePdfWorkerConfigured()).rejects.toThrow('chunk load failed')
    expect(RefusingWorker.constructions).toBe(1)
    expect(state.loadWorkerModuleMock).toHaveBeenCalledTimes(1)

    // The failure is not cached: the next call runs a fresh probe (a second
    // Worker construction) and a fresh fallback attempt, which now succeeds.
    await expect(lib.ensurePdfWorkerConfigured()).resolves.toBe('main-thread')
    expect(RefusingWorker.constructions).toBe(2)
    expect(state.loadWorkerModuleMock).toHaveBeenCalledTimes(2)
  })
})
