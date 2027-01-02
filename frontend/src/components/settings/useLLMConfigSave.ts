import { useCallback, useRef, useEffect } from 'react'
import { updateLLMConfig, MASKED_API_KEY } from '@/api/config'
import { invalidateConfigCache } from '@/hooks/useConfigData'
import { logger } from '@/lib/logger'
import { isCompatibleSection, type ProviderConfig, type ProviderSection } from '@/lib/llm-providers'
import type { LLMFullConfigRequest } from '@/types/models'

interface UseLLMConfigSaveResult {
  /** Immediately persist the full config to the backend. */
  saveFullConfig: (
    defModel: string,
    configs: Record<string, ProviderConfig>,
    serviceModels: Record<string, string>,
  ) => Promise<void>
  /** Debounced wrapper around saveFullConfig (300 ms). */
  debouncedSave: (
    defModel: string,
    configs: Record<string, ProviderConfig>,
    serviceModels: Record<string, string>,
  ) => void
  /** Complete the pending save before an auth flow starts. Resolves
   *  'flushed' when a save ran, 'nothing' when no save was pending, and
   *  'held' when the default-validity gate had CANCELLED the pending edit —
   *  the caller must not proceed as if the persisted config matches the
   *  draft (a sign-in would hit a stale instance, a live fetch the stale
   *  region); surface an honest error instead. */
  flushPendingSave: () => Promise<'flushed' | 'nothing' | 'held'>
  /** Cancel a queued debounced save before it can persist stale state.
   *  `heldByDefaultGate` marks the cancel as the default-validity gate's
   *  doing, so the next flushPendingSave reports 'held' instead of a
   *  silent 'nothing'. */
  cancelDebouncedSave: (heldByDefaultGate?: boolean) => void
  /** Mark the hook discarded by the host's explicit-discard close: cancels
   *  the queued/retained snapshot, aborts a save still waiting behind an
   *  in-flight one (generation guard), AND makes every later debouncedSave
   *  and flushPendingSave call a no-op, so an edit committing inside the
   *  dialog's exit-animation window (Radix Presence keeps the tab mounted
   *  ~200 ms after close) cannot re-persist the change the user just
   *  discarded. A fresh mount starts a fresh hook — the flag never needs
   *  resetting within a session. */
  beginDiscard: () => void
  /** Strip masked API key placeholder before merging into existing config. */
  buildSafeUpdates: (existing: ProviderConfig, updates: Partial<ProviderConfig>) => Partial<ProviderConfig>
}

/**
 * Encapsulates the save/persist side of LLM config management:
 *   - Builds the LLMFullConfigRequest: every entry routed to its section map
 *     by the draft's `section` discriminator (never by its name), the three
 *     typed families plus the two compatible maps
 *   - Debounces saves (300 ms)
 *   - Filters out the MASKED_API_KEY sentinel so we never overwrite a real key
 */
/** One provider instance's slice of the full-form save payload. */
interface ProviderEntryPayload {
  api_key: string
  base_url?: string
  models: string[]
  /** Only set for compatible instances (ADR-054). */
  tls_fingerprint?: string
  /** Per-provider HTTP proxy override (ADR-180), carried by EVERY family.
   *  An explicit null (untouched field) serializes as a JSON null and
   *  keeps the persisted value via the backend's *string nil sentinel;
   *  '' clears (back to the global posture); any other value applies
   *  verbatim. */
  proxy_url?: string | null
  /** Auto-retry interval in seconds. Undefined
   *  (dropped by JSON serialization) keeps the persisted value via the
   *  backend pointer sentinel; an explicit number, including 0, is applied
   *  verbatim. */
  auto_retry_seconds?: number
  /** ChatGPT/Kimi authentication mode ('api_key' | 'oauth'). Undefined
   *  (dropped by JSON serialization) keeps the persisted mode via the
   *  backend pointer sentinel; a loaded subscription-capable entry carries
   *  a concrete value, so switching the selector persists verbatim. */
  auth_mode?: 'api_key' | 'oauth'
  auth_region?: 'global' | 'mainland_cn'
}

export function useLLMConfigSave(onSettingsSaved?: () => void, onSaveError?: (message: string) => void): UseLLMConfigSaveResult {
  const debounceRef = useRef<NodeJS.Timeout | null>(null)
  // Latest snapshot queued by debouncedSave and not yet persisted. Held so the
  // unmount cleanup can FLUSH it (cancelDebouncedSave discards it instead —
  // the "cancel stale state" semantics its callers rely on).
  const pendingSaveRef = useRef<{
    defModel: string
    configs: Record<string, ProviderConfig>
    serviceModels: Record<string, string>
  } | null>(null)
  const inFlightSaveRef = useRef<Promise<void> | null>(null)
  // Set by beginDiscard: after the host's explicit discard no queue attempt
  // or flush may persist anything — the exit-animation window must not
  // resurrect the discarded change.
  const discardedRef = useRef(false)
  // Bumped by beginDiscard so an ALREADY-LAUNCHED save that is still waiting
  // behind an in-flight predecessor detects the discard when it resumes:
  // discardedRef stops new queueing and flushes, the generation guard stops
  // the launched one from persisting after its await. An updateLLMConfig
  // RPC already dispatched to the backend cannot be recalled client-side.
  const discardEpochRef = useRef(0)
  // Set by cancelDebouncedSave(held=true) — the default-validity gate's
  // cancel — and consumed by the next flushPendingSave, which reports
  // 'held' so the auth seams refuse instead of proceeding silently.
  const heldByDefaultGateRef = useRef(false)
  const onSavedRef = useRef(onSettingsSaved)
  onSavedRef.current = onSettingsSaved
  const onSaveErrorRef = useRef(onSaveError)
  onSaveErrorRef.current = onSaveError

  // --- saveFullConfig ----------------------------------------------------------
  const saveFullConfig = useCallback(
    (defModel: string, configs: Record<string, ProviderConfig>, serviceModels: Record<string, string>) => {
      const req: LLMFullConfigRequest = { default_model: defModel }
      const maps: Record<ProviderSection, Record<string, ProviderEntryPayload>> = {
        anthropic: {},
        chatgpt: {},
        kimi: {},
        openai_compatible: {},
        anthropic_compatible: {},
      }

      for (const [name, cfg] of Object.entries(configs)) {
        if (!cfg) continue
        const entry: ProviderEntryPayload = {
          api_key: cfg.api_key,
          models: cfg.models,
          // ADR-180: the proxy override travels with every family. The
          // untouched field sends an explicit null (the Go *string nil
          // sentinel keeps the persisted value); a committed '' clears it;
          // a committed URL applies verbatim. The masked display seed
          // (persisted_proxy_url_masked) never enters the payload.
          proxy_url: cfg.proxy_url ?? null,
        }
        // Undefined keeps the persisted interval; an explicit 0 disables it.
        if (cfg.auto_retry_seconds !== undefined) {
          entry.auto_retry_seconds = cfg.auto_retry_seconds
        }
        if (isCompatibleSection(cfg.section)) {
          // Only compatible instances carry a base URL and a TLS pin
          // (ADR-054): typed families talk to vendor endpoints. The pin
          // always travels along so the backend applies it atomically with
          // the rest of the entry; the pointer sentinel on the Go side
          // means an explicit '' here clears the pin.
          entry.base_url = cfg.base_url
          entry.tls_fingerprint = cfg.tls_fingerprint
        } else if (cfg.section === 'chatgpt' || cfg.section === 'kimi') {
          // The auth mode rides along its ChatGPT/Kimi instance's entry: the
          // draft carries a concrete mode, so the selector's flip persists
          // atomically with the rest of the form.
          if (cfg.auth_mode !== undefined) {
            entry.auth_mode = cfg.auth_mode
          }
          if (cfg.section === 'kimi' && cfg.auth_region !== undefined) {
            entry.auth_region = cfg.auth_region
          }
        }
        maps[cfg.section][name] = entry
      }

      // This is a full-form replacement payload: transmit ALL five section
      // maps even when empty. On the backend, nil means "leave this section
      // unchanged", while {} means "replace it with no instances"; omitting
      // an empty map would make deleting the last instance of a section
      // impossible.
      req.anthropic = maps.anthropic
      req.chatgpt = maps.chatgpt
      req.kimi = maps.kimi
      req.openai_compatible = maps.openai_compatible
      req.anthropic_compatible = maps.anthropic_compatible

      // The service-model pins (ADR-131) are part of the full-form payload:
      // transmit ALWAYS (like the section maps — this is a replacement
      // payload). The backend sentinel: a present map replaces the section
      // wholesale, {} clears it, and invalid entries drop fail-soft on the
      // Go side (config.CleanServiceModels). Sending an empty object here is
      // what makes "clear the last pin" possible.
      req.service_models = serviceModels

      const snapshot = { defModel, configs, serviceModels }
      pendingSaveRef.current = snapshot
      const epoch = discardEpochRef.current
      const promise = (async () => {
        // Serialize overlapping full-form saves: every payload replaces the
        // whole config, so an older snapshot completing after a newer one
        // would silently resurrect reverted state (a deleted instance back
        // on the backend while the UI shows it gone).
        const previous = inFlightSaveRef.current
        if (previous) await previous.catch(() => undefined)
        if (discardEpochRef.current !== epoch) {
          // beginDiscard landed while this save waited behind its
          // predecessor: the change it carries was discarded — persisting
          // it would resurrect exactly what the exit guard cancelled.
          return
        }
        try {
          await updateLLMConfig(req)
          if (pendingSaveRef.current === snapshot) pendingSaveRef.current = null
          invalidateConfigCache()
          onSavedRef.current?.()
        } catch (error) {
          logger.error('Failed to save LLM config:', error)
          // Surface the rejection (e.g. the shadowed-record remedy) — the
          // debounced path re-queues and the structural path is
          // fire-and-forget, so without this the failure is invisible.
          onSaveErrorRef.current?.(error instanceof Error ? error.message : String(error))
          throw error
        }
      })()
      inFlightSaveRef.current = promise
      const clearInFlight = () => {
        if (inFlightSaveRef.current === promise) inFlightSaveRef.current = null
      }
      void promise.then(clearInFlight, clearInFlight)
      return promise
    },
    [], // stable — uses refs for external deps
  )

  // --- debouncedSave -----------------------------------------------------------
  const debouncedSave = useCallback(
    (defModel: string, configs: Record<string, ProviderConfig>, serviceModels: Record<string, string>) => {
      if (discardedRef.current) return
      // Queueing a save supersedes a previous default-gate cancel: the only
      // caller runs on the gate's VALID branch, so the persisted config is
      // about to match the draft again — a stale held flag here would make
      // the auth seams refuse a sign-in/fetch that the just-queued save
      // makes legitimate.
      heldByDefaultGateRef.current = false
      pendingSaveRef.current = { defModel, configs, serviceModels }
      if (debounceRef.current) clearTimeout(debounceRef.current)
      debounceRef.current = setTimeout(() => {
        debounceRef.current = null
        const pending = pendingSaveRef.current
        pendingSaveRef.current = null
        if (!pending) return
        // saveFullConfig retains its snapshot on failure (retention IS the
        // re-queue), so a failed debounced save stays retryable via the
        // next flush without an explicit re-queue here.
        void saveFullConfig(pending.defModel, pending.configs, pending.serviceModels).catch(() => undefined)
      }, 300)
    },
    [saveFullConfig],
  )

  const cancelDebouncedSave = useCallback((heldByDefaultGate = false) => {
    if (debounceRef.current) {
      clearTimeout(debounceRef.current)
      debounceRef.current = null
    }
    pendingSaveRef.current = null
    heldByDefaultGateRef.current = heldByDefaultGate
  }, [])

  const beginDiscard = useCallback(() => {
    discardedRef.current = true
    discardEpochRef.current++
    cancelDebouncedSave()
  }, [cancelDebouncedSave])

  const flushPendingSave = useCallback(async (): Promise<'flushed' | 'nothing' | 'held'> => {
    if (discardedRef.current) return 'nothing'
    // 'flushed' = at least one save ran to completion on this flush (an
    // in-flight save drained or a pending snapshot persisted). A failed
    // save rejects instead, so it never masquerades as 'flushed'.
    let ran = false
    for (;;) {
      if (debounceRef.current) {
        clearTimeout(debounceRef.current)
        debounceRef.current = null
      }
      const saving = inFlightSaveRef.current
      if (saving) {
        await saving
        ran = true
        continue
      }
      const pending = pendingSaveRef.current
      pendingSaveRef.current = null
      if (!pending) {
        // Distinguish "nothing was pending" from "the default-validity gate
        // cancelled the pending edit": the auth seams (beforeSignIn /
        // beforeLiveFetch) must refuse honestly in the second case instead
        // of proceeding against the stale persisted config.
        if (heldByDefaultGateRef.current) {
          heldByDefaultGateRef.current = false
          return 'held'
        }
        return ran ? 'flushed' : 'nothing'
      }
      heldByDefaultGateRef.current = false
      // saveFullConfig retains its snapshot in pendingSaveRef on failure
      // (retention IS the re-queue): the retryable pending save survives
      // for the next flush — a region change that never reaches the
      // backend would otherwise start OAuth against the previous region.
      // The rejection propagates to the flush caller.
      await saveFullConfig(pending.defModel, pending.configs, pending.serviceModels)
      ran = true
    }
  }, [saveFullConfig])

  // Flush a pending debounced save on unmount so field/model/default edits
  // made within the 300 ms window survive closing the settings dialog or
  // switching tabs (cancelDebouncedSave would silently discard them).
  // Safe against half-typed API keys: the provider forms commit a key edit
  // only on blur/Enter (ProviderConfigForm.commitApiKeyDraft), so a pending
  // snapshot can never carry a keystroke-level fragment over the stored key.
  // The rejection is swallowed here: saveFullConfig already surfaced it
  // through onSaveError at the choke point, and a second report would
  // double-count the host's warn-once close gate for the same failure.
  useEffect(() => () => {
    void flushPendingSave().catch(() => undefined)
  }, [flushPendingSave])

  // --- buildSafeUpdates --------------------------------------------------------
  const buildSafeUpdates = useCallback(
    (_existing: ProviderConfig, updates: Partial<ProviderConfig>): Partial<ProviderConfig> => {
      const safe = { ...updates }
      if (safe.api_key === MASKED_API_KEY) {
        delete safe.api_key
      }
      return safe
    },
    [],
  )

  return { saveFullConfig, debouncedSave, cancelDebouncedSave, beginDiscard, flushPendingSave, buildSafeUpdates }
}
