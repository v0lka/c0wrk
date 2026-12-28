import { useState, useEffect, useCallback, useRef } from 'react'
import { AlertTriangle, RefreshCw } from 'lucide-react'
import { Combobox } from '@/components/ui/combobox'
import { getConfig, updateVectorIndexSettings } from '@/api/config'
import { listVectorIndexGPUs } from '@/api/vector'
import { useVectorIndexStore } from '@/stores/vectorIndexStore'
import { logger } from '@/lib/logger'
import { VectorIndexDevicePicker } from './VectorIndexDevicePicker'
import { VectorIndexDiagnostics } from './VectorIndexDiagnostics'
import { SettingHint } from './SettingHint'
import type { ExecutionProvider, GPUDeviceResponse } from '@/types/models'

const PROVIDER_DISPLAY_NAMES: Record<ExecutionProvider, string> = {
  auto: 'Auto (hardware ladder → CPU)',
  cpu: 'CPU',
  cuda: 'CUDA (NVIDIA GPU)',
  openvino: 'OpenVINO (Intel GPU)',
  coreml: 'CoreML (Apple Silicon)',
  directml: 'DirectML (any GPU)',
}

/**
 * Per-provider visible digest + hover hint for the execution-provider
 * setting. The digest is the one-line statement of what the provider does;
 * the hint carries the fallback contract (mirrors the
 * vector_index.execution_provider block in config.example.yaml: every
 * hardware failure degrades loudly — WARN log, runtime-error toast,
 * requested-vs-effective mismatch in the status payload — never a silent
 * switch and never a hard failure).
 */
const PROVIDER_HINTS: Record<ExecutionProvider, { summary: string; hint: string }> = {
  auto: {
    summary: 'Tries hardware acceleration first, falling back to CPU',
    hint: 'Walk this OS\'s hardware ladder — CoreML on macOS, DirectML on Windows, NVIDIA CUDA then OpenVINO on Linux — and fall back to CPU when no rung is usable. A failed hardware attempt is logged and search continues on CPU — never a hard failure, never a silent switch.',
  },
  cpu: {
    summary: 'Always runs the embedder on CPU',
    hint: 'Always run the embedder on CPU. Use when GPU acceleration is unwanted or unstable.',
  },
  cuda: {
    summary: 'Runs the embedder on an NVIDIA GPU',
    hint: 'Require an NVIDIA GPU. When CUDA cannot come up (no GPU build, no driver, bad device id) the vector index falls back to CPU with a warning — a WARN log and a dismissable runtime-error toast, never a silent switch.',
  },
  openvino: {
    summary: 'Runs the embedder on Intel GPUs via OpenVINO',
    hint: 'Target Intel GPUs via the OpenVINO execution provider. Requires the OpenVINO provider plugin; when it fails to load, the vector index falls back to CPU with a warning — never a silent switch.',
  },
  coreml: {
    summary: 'Runs the embedder on Apple Silicon via CoreML',
    hint: 'Target Apple Silicon via the CoreML execution provider (built into the standard macOS ONNX Runtime build — nothing extra to install). CoreML dispatches the graph across the ANE/GPU/CPU compute units itself; when it cannot come up, the vector index falls back to CPU with a warning — never a silent switch.',
  },
  directml: {
    summary: 'Runs the embedder on any DirectX 12 GPU via DirectML',
    hint: 'Target any DirectX 12 adapter — NVIDIA, AMD or Intel — via the DirectML execution provider (the windows/amd64 ONNX Runtime build ships DirectML.dll beside onnxruntime.dll; the device id is the DXGI adapter ordinal). When it cannot come up (CPU-only build, no D3D12 adapter), the vector index falls back to CPU with a warning — never a silent switch.',
  },
}

/** Device ids are ONNX ordinals: whole numbers, first GPU is 0. */
function parseDeviceId(raw: string): number | null {
  const trimmed = raw.trim()
  if (trimmed === '' || !/^\d+$/.test(trimmed)) return null
  const parsed = Number(trimmed)
  return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null
}

/**
 * Providers whose surface has no caller-selected device at all: the
 * backend accepts device_id 0 only and resolves the concrete
 * device/compute unit itself. Switching to one normalizes the saved pair
 * so an impossible id can never persist, and the device control renders
 * pinned with its own explanation. DirectML is deliberately absent: its
 * device id is a real DXGI adapter ordinal (numeric picker, not a pin).
 */
const DEVICE_RESOLVED_PROVIDERS: ReadonlySet<ExecutionProvider> = new Set(['openvino', 'coreml'])

interface SavedConfig {
  execution_provider: ExecutionProvider
  device_id: number
}

const DEFAULT_CONFIG: SavedConfig = { execution_provider: 'auto', device_id: 0 }

/**
 * Embedder half of the Search tab's Indexing section: the vector-index
 * embedder's ONNX Runtime execution provider and GPU device. Saves are
 * validated client-side, then validated
 * and persisted by the backend with no hot application — the embedder is
 * created once per process, so a changed provider/device only takes effect
 * after an app restart. The restart hint and diagnostics block make that
 * contract visible instead of letting edits look ignored.
 *
 * The provider/device controls are data-driven, not host-gated: the GPU-list
 * RPC carries `supported_providers` (the per-OS selectable list), and the
 * section renders the controls only when that list includes at least one
 * hardware provider (P4 — data instead of isLinuxHost()). Off-hardware
 * hosts render a muted note plus the
 * cross-platform diagnostics block — and issue no config RPC and no save;
 * hardware hosts additionally offer the providers the backend listed, so a
 * macOS host sees CoreML and a windows host sees DirectML from the same
 * component without any host check.
 */
export function VectorIndexSettings() {
  const status = useVectorIndexStore((s) => s.status)

  // supportedProviders is the backend's per-OS selectable list; the controls
  // exist only when it carries at least one hardware provider. Unknown until
  // the GPU-list RPC settles — every other decision below keys off that.
  const [supportedProviders, setSupportedProviders] = useState<ExecutionProvider[]>([])
  const [hardwareKnown, setHardwareKnown] = useState(false)
  const hasHardwareProvider = supportedProviders.some((p) => p !== 'auto' && p !== 'cpu')

  const [config, setConfig] = useState<SavedConfig>(DEFAULT_CONFIG)
  const [isLoading, setIsLoading] = useState(true)
  const [gpus, setGpus] = useState<GPUDeviceResponse[]>([])
  const [gpusLoaded, setGpusLoaded] = useState(false)
  const [gpuLoadError, setGpuLoadError] = useState<string | null>(null)
  const [deviceInput, setDeviceInput] = useState('0')
  const [saveError, setSaveError] = useState<string | null>(null)
  const saveTimeoutRef = useRef<NodeJS.Timeout | null>(null)
  const pendingConfigRef = useRef<SavedConfig | null>(null)

  // GPU list (and, with it, the supported-provider set). An empty device
  // list is the "no probe tool on this host" path (numeric fallback input) —
  // on darwin the CoreML entry still arrives without any probe. A rejection
  // means the probe itself failed (driver present but broken); diagnostics
  // degrade to the numeric fallback with the failure surfaced next to it.
  useEffect(() => {
    let cancelled = false
    const load = async () => {
      try {
        const result = await listVectorIndexGPUs()
        if (cancelled) return
        setSupportedProviders(result.supported_providers)
        setGpus(result.devices)
        setGpusLoaded(true)
      } catch (err) {
        if (cancelled) return
        logger.error('Failed to list vector index GPUs:', err)
        // The RPC rejects only when an external probe was present but failed
        // ("hardware present, probe failed") — absent tools answer with an
        // empty list instead. Hardware therefore EXISTS here, so the controls
        // stay configurable: degrade to auto/cpu plus the ONE hardware rung
        // the running embedder reports — the status payload's effective
        // provider, backend data instead of a host sniff (the ladder shape is
        // the backend's decision, so a windows host with a running DirectML
        // embedder degrades to directml, a linux host with a broken
        // nvidia-smi probe to cuda). A host whose embedder runs on CPU only
        // keeps the controls muted — and because hardware exists in every
        // shape that reaches this catch, the muted note rewords itself (the
        // "no hardware provider" claim would be false here) and the probe
        // error renders next to the diagnostics via the section-level
        // warning paragraph; the configurable shape carries the same message
        // through the device picker's probeError surface.
        const effective = useVectorIndexStore.getState().status?.execution_provider
        const hardwareRung =
          effective && effective !== 'auto' && effective !== 'cpu' ? [effective as ExecutionProvider] : []
        setSupportedProviders(['auto', 'cpu', ...hardwareRung])
        setGpuLoadError('GPU probe failed — hardware was detected, but the driver probe could not enumerate any GPU.')
        setGpusLoaded(true)
      } finally {
        if (!cancelled) setHardwareKnown(true)
      }
    }
    void load()
    return () => { cancelled = true }
  }, [])

  // Load the persisted config once the host is known to offer hardware: the
  // hydrate feeds only the controls, so a hardware-less host keeps the
  // section passive (one mount RPC total — the list above — and no save).
  useEffect(() => {
    // The gate stays closed until BOTH sources settle: the list RPC
    // (hardwareKnown) and — on a hardware host — the config hydrate.
    // Closing it on !hardwareKnown alone would render default-valued
    // controls during the list-RPC window (a hardware host would flash the
    // muted "no hardware provider" note and auto/device-0 defaults before
    // the saved pair arrives), so the hardware-unknown case only skips the
    // load for now.
    if (!hardwareKnown) return
    if (!hasHardwareProvider) {
      setIsLoading(false)
      return
    }
    let cancelled = false
    const load = async () => {
      try {
        const result = await getConfig()
        if (cancelled) return
        if (result?.vector_index) {
          setConfig(result.vector_index)
          setDeviceInput(String(result.vector_index.device_id))
        }
      } catch (err) {
        logger.error('Failed to load vector index config:', err)
      } finally {
        if (!cancelled) setIsLoading(false)
      }
    }
    void load()
    return () => { cancelled = true }
  }, [hardwareKnown, hasHardwareProvider])

  const saveSettings = useCallback(async (newConfig: SavedConfig) => {
    try {
      await updateVectorIndexSettings(newConfig)
      setSaveError(null)
    } catch (err) {
      logger.error('Failed to save vector index settings:', err)
      setSaveError('Failed to save vector index settings')
    }
  }, [])

  const debouncedSave = useCallback((newConfig: SavedConfig) => {
    pendingConfigRef.current = newConfig
    if (saveTimeoutRef.current) clearTimeout(saveTimeoutRef.current)
    saveTimeoutRef.current = setTimeout(() => {
      saveTimeoutRef.current = null
      pendingConfigRef.current = null
      void saveSettings(newConfig)
    }, 500)
  }, [saveSettings])

  // Radix Tabs unmount inactive TabsContent: leaving the General tab (or
  // closing the modal) unmounts this section. Flush a pending debounced save
  // so an edit followed by an immediate tab switch is not lost.
  useEffect(() => () => {
    if (saveTimeoutRef.current) {
      clearTimeout(saveTimeoutRef.current)
      saveTimeoutRef.current = null
    }
    const pending = pendingConfigRef.current
    pendingConfigRef.current = null
    if (pending) void saveSettings(pending)
  }, [saveSettings])

  const handleProviderChange = (value: string) => {
    const provider = value as ExecutionProvider
    const newConfig = { ...config, execution_provider: provider }
    // The OpenVINO plugin surface and the CoreML EP both resolve their
    // concrete device/compute unit themselves and accept device 0 only;
    // normalize the saved pair so a switch to either can never persist a
    // device id the embedder would reject at creation time.
    if (DEVICE_RESOLVED_PROVIDERS.has(provider) && newConfig.device_id !== 0) {
      newConfig.device_id = 0
      setDeviceInput('0')
    }
    setConfig(newConfig)
    debouncedSave(newConfig)
  }

  const handleDeviceChange = (value: string) => {
    setDeviceInput(value)
    const parsed = parseDeviceId(value)
    // Never persist an invalid id — the backend would reject the whole
    // update; keep it buffered instead. The invalid-input alert is DERIVED
    // from the input (below), so re-entering any valid value — including the
    // one already persisted — clears it immediately.
    if (parsed === null) return
    if (parsed === config.device_id) return
    const newConfig = { ...config, device_id: parsed }
    setConfig(newConfig)
    debouncedSave(newConfig)
  }

  // Derived by construction: the alert shows exactly while the input does not
  // parse as a valid device id, so it can never go stale (e.g. correcting an
  // invalid entry back to the persisted value clears it with the input).
  const deviceError = parseDeviceId(deviceInput) === null ? 'Device id must be a whole number ≥ 0.' : null

  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-8">
        <span className="text-sm text-muted-foreground">Loading vector index settings...</span>
      </div>
    )
  }

  // The combobox offers exactly what the host's ladder supports, in the
  // backend's display order (auto, cpu, then the hardware rungs). A saved
  // provider the host does not offer (a config synced from another machine)
  // stays displayed as the current selection — the restart hint below and
  // the status payload's requested-vs-effective pair surface the divergence.
  const providerOptions = supportedProviders.map((key) => ({
    value: key,
    label: PROVIDER_DISPLAY_NAMES[key] ?? key,
  }))

  const deviceDisabled = config.execution_provider === 'cpu'
  // The device-resolving providers accept device 0 only (the plugin picks
  // the concrete Intel device; CoreML picks its compute unit), so the
  // control is pinned with its own explanation rather than the CPU note.
  const devicePinnedReason = config.execution_provider === 'openvino'
    ? 'OpenVINO always runs on device 0 — the plugin picks the concrete Intel device itself.'
    : config.execution_provider === 'coreml'
      ? 'CoreML always runs on device 0 — it picks the compute unit (ANE/GPU/CPU) itself.'
      : undefined

  // ── Restart-pending detection ────────────────────────────────────────
  // The running embedder's creation-time facts travel in VectorIndexStatus;
  // the saved config is what the NEXT restart will use. A divergence means
  // the running embedder predates the config change → restart required.
  const runningProvider = status?.requested_execution_provider
  const runningDeviceId = status?.device_id ?? 0
  const restartPending =
    typeof runningProvider === 'string' &&
    (runningProvider !== config.execution_provider || runningDeviceId !== config.device_id)

  return (
    <div className="flex flex-col gap-4">
      {!hasHardwareProvider && (
        <p data-testid="vector-controls-unavailable" className="text-xs text-muted-foreground">
          {gpuLoadError
            ? 'Execution-provider and GPU-device selection needs hardware-acceleration support on this host — hardware was detected, but the GPU probe failed, so no hardware provider can be configured. The runtime diagnostics below still apply.'
            : 'Execution-provider and GPU-device selection needs hardware-acceleration support on this host — the backend reported no hardware provider for this OS. The runtime diagnostics below still apply.'}
        </p>
      )}

      {hasHardwareProvider && (
        <div className="flex flex-col gap-2">
          <label className="text-xs text-muted-foreground">Execution Provider</label>
          <Combobox
            ariaLabel="Embedder execution provider"
            value={config.execution_provider}
            onChange={handleProviderChange}
            className="min-w-[180px]"
            options={providerOptions}
          />
          <p className="text-xs text-muted-foreground">
            {PROVIDER_HINTS[config.execution_provider].summary}
            <SettingHint text={PROVIDER_HINTS[config.execution_provider].hint} />
          </p>
        </div>
      )}

      {hasHardwareProvider && (
        <VectorIndexDevicePicker
          gpus={gpus}
          gpusLoaded={gpusLoaded}
          disabled={deviceDisabled}
          pinnedReason={devicePinnedReason}
          provider={config.execution_provider}
          value={config.device_id}
          input={deviceInput}
          error={deviceError}
          probeError={gpuLoadError}
          onChange={handleDeviceChange}
        />
      )}

      {/* Probe failure on the muted path: the device picker — the probeError
          surface for the configurable shape — does not mount without a
          hardware rung, so the error renders here instead. Without this
          paragraph a broken driver probe would be indistinguishable from a
          genuinely hardware-less host, and the muted note would misdirect
          diagnosis toward an OS/config problem. */}
      {!hasHardwareProvider && gpuLoadError && (
        <p
          data-testid="vector-probe-error"
          className="flex items-start gap-2 rounded-md border border-warning/30 bg-warning/10 p-2 text-xs text-warning"
        >
          <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
          <span>{gpuLoadError}</span>
        </p>
      )}

      <VectorIndexDiagnostics status={status} />

      {hasHardwareProvider && restartPending && (
        <div
          data-testid="vector-restart-hint"
          className="flex items-start gap-2 rounded-md border border-info/30 bg-info/10 p-3 text-sm text-info"
        >
          <RefreshCw className="mt-0.5 size-4 shrink-0" />
          <p className="text-xs">
            Restart required: saved settings ({config.execution_provider}, device{' '}
            {config.device_id}) differ from what the running embedder uses (
            {runningProvider}, device {runningDeviceId}). The embedder is created once
            per app start; reload the app to apply the change.
          </p>
        </div>
      )}

      {hasHardwareProvider && saveError && (
        <p className="text-sm text-destructive mt-2">{saveError}</p>
      )}
    </div>
  )
}
