import { useState, useEffect, useCallback, useMemo, useRef } from 'react'
import { getConfig } from '@/api/config'
import { normalizeChatGPTAuthMode, normalizeKimiAuthRegion } from '@/api/auth'
import { logger } from '@/lib/logger'
import { useProxyDraftStore, isProxyEffective } from '@/stores/proxyDraftStore'
import {
  FIXED_PROVIDERS,
  PROVIDER_SECTIONS,
  instanceNamesOfSection,
  type ProviderConfig,
  type ProviderSection,
} from '@/lib/llm-providers'
import { compositeModelId, isCompositeModelId, decomposeCompositeModelId } from '@/lib/modelId'
import type { FixedProviderKey } from '@/lib/llm-providers'
import type { ConfigProviderFull } from '@/types/models'
import { useLLMConfigSave } from './useLLMConfigSave'

export type { ProviderConfig } from '@/lib/llm-providers'

/** Per-section instance names derived from the flat draft map. */
export type ProviderGroups = Record<ProviderSection, string[]>

/** The three typed families, in the backend's enumeration order. */
const TYPED_FAMILIES: readonly FixedProviderKey[] = FIXED_PROVIDERS

interface UseLLMConfigResult {
    defaultModel: string
    providerConfigs: Record<string, ProviderConfig>
    /** The last failed save's backend message (e.g. the shadowed-record
     *  remedy), surfaced by LLMSettings; null after a successful save. */
    saveError: string | null
    /** Cancels the retained/queued save snapshot and any debounce timer —
     *  the host's explicit-discard close uses it so the unmount flush
     *  cannot re-persist a change the user discarded. `heldByDefaultGate`
     *  marks the cancel as the default-validity gate's doing: the next
     *  flushPendingSave then reports 'held' instead of a silent
     *  'nothing'. */
    cancelDebouncedSave: (heldByDefaultGate?: boolean) => void
    /** Marks the LLM save state discarded by the host's explicit-discard
     *  close: cancels the queued/retained snapshot AND makes every later
     *  debouncedSave/flushPendingSave call a no-op, so an edit committing
     *  inside the dialog's exit-animation window cannot re-persist the
     *  discarded change. */
    beginDiscard: () => void
    /** Server-published inclusive upper bound for auto_retry_seconds
     *  (ADR-065). REQUIRED from the GetConfig payload: the backend always
     *  serializes it (no omitempty) and frontend/backend ship in one
     *  binary, so there is no compiled-in fallback — a payload without it
     *  fails the load loudly instead of silently clamping against a stale
     *  constant. Undefined only until the first successful load. */
    autoRetryMaxSeconds: number | undefined
    /** The persisted llm.service_models section (ADR-131) as loaded from
     *  GetConfig: composite "provider/model" pins per fixed one-shot call
     *  key. {} = no pins (the backend omits the section). The draft OWNS
     *  the section — every full-form save transmits it, so hand-edited
     *  entries round-trip a UI save instead of being silently dropped.
     *  Edited only through the experimental-gated ServiceModelsSettings
     *  block. */
    serviceModels: Record<string, string>
    /** Set or clear one service-model pin; null removes the pin so the
     *  call falls back to the session default. Persists through the same
     *  debounced full-form save as every other LLM field. */
    setServiceModel: (key: string, model: string | null) => void
    /** Instance names per config section, derived from the flat draft map
     *  (single source of truth — no parallel name bookkeeping). Sorted per
     *  section; drives the settings groups and the add-provider uniqueness
     *  check over the flat namespace of ALL instances. */
    providerGroups: ProviderGroups
    isLoading: boolean
    flushPendingSave: () => Promise<'flushed' | 'nothing' | 'held'>
    setDefaultModel: (model: string) => void
    updateProviderConfig: (provider: string, updates: Partial<ProviderConfig>) => void
    toggleModel: (provider: string, model: string) => void
    addProvider: (name: string, config: ProviderConfig) => void
    deleteProvider: (name: string) => void
}

function toProviderConfig(p: ConfigProviderFull, section: ProviderSection): ProviderConfig {
    const isSubscriptionCapable = section === 'chatgpt' || section === 'kimi'
    return {
        api_key: p.api_key,
        base_url: p.base_url ?? '',
        models: Array.isArray(p.models) ? [...p.models] : [],
        section,
        tls_fingerprint: p.tls_fingerprint ?? '',
        // Untouched: the save carries the explicit null keep sentinel, never
        // the masked display value (which rides separately below — ADR-180).
        proxy_url: null,
        persisted_proxy_url_masked: p.proxy_url,
        // Passed through VERBATIM (undefined stays undefined): a disabled or
        // absent interval must not become an explicit 0 in the draft, or every
        // full-form save would send 0 and disable a persisted interval. An
        // undefined draft omits the key from the save payload, which the
        // backend pointer sentinel treats as "keep the persisted value".
        auto_retry_seconds: p.auto_retry_seconds,
        // ChatGPT and Kimi instances carry auth modes; undefined for other
        // sections means "not applicable" and the save payload omits the key.
        auth_mode: isSubscriptionCapable && p.auth_mode !== undefined
            ? normalizeChatGPTAuthMode(p.auth_mode)
            : undefined,
        auth_region: section === 'kimi' ? normalizeKimiAuthRegion(p.auth_region) : undefined,
    }
}

/**
 * Normalize a `default_model` value to its composite "provider/name" form so
 * the rest of the settings dialog can compare against composite identifiers
 * unambiguously (the "default" badge, delete-confirmation ownership, and the
 * default-model dropdown all key off composite ids).
 *
 * - Already composite ("provider/name"): returned unchanged.
 * - Bare model name: resolved to the first provider that exposes it. The
 *   `configs` object is built by {@link useLLMConfig}'s load in the backend's
 *   `allProviderEntries` order — typed families (anthropic, chatgpt, kimi,
 *   instance names sorted within each) first, then the compatible maps whose
 *   JSON keys arrive alphabetically sorted — so `Object.entries` iteration
 *   order mirrors the backend, and the first match wins just like
 *   `config.LLMConfig.ResolveDefaultModelProvider`.
 * - Stale bare name not enabled in any provider: returned unchanged so the
 *   dropdown shows its placeholder and no badge is rendered.
 */
function normalizeDefaultModel(
    def: string,
    configs: Record<string, ProviderConfig>,
): string {
    if (!def || isCompositeModelId(def)) return def
    for (const [provider, cfg] of Object.entries(configs)) {
        if (cfg?.models.includes(def)) {
            return compositeModelId(provider, def)
        }
    }
    return def
}

/**
 * Return true when `defaultModel` resolves to a model currently enabled in
 * some provider within `configs`. Mirrors the backend invariant: a default
 * must resolve to an enabled model. Used to self-clear a dangling default
 * after a provider is deleted or its backing model is disabled.
 *
 * - Composite "provider/name": the named provider must enable the model.
 * - Bare name: any provider enabling it counts (first match wins).
 *
 * Exported for direct unit testing of the reconciliation semantics.
 */
export function defaultModelIsValid(
    defaultModel: string,
    configs: Record<string, ProviderConfig>,
): boolean {
    if (!defaultModel) return false
    const parts = decomposeCompositeModelId(defaultModel)
    if (parts) {
        return configs[parts.provider]?.models.includes(parts.model) ?? false
    }
    return Object.values(configs).some((cfg) => cfg?.models.includes(defaultModel))
}

/**
 * Manages LLM config state: loading, default model, per-instance config, and
 * model toggling. Every provider section is a name→instance map; the draft
 * is one flat map keyed by the globally unique instance name, each entry
 * carrying its section discriminator. Persistence is delegated to
 * useLLMConfigSave.
 */
export function useLLMConfig(onSettingsSaved?: () => void, onDefaultModelChange?: (model: string) => void, onSaveErrorChange?: (message: string | null) => void): UseLLMConfigResult {
    const [defaultModel, setDefaultModelState] = useState('')
    const [providerConfigs, setProviderConfigs] = useState<Record<string, ProviderConfig>>({})
    const [autoRetryMaxSeconds, setAutoRetryMaxSeconds] = useState<number | undefined>(undefined)
    const [serviceModels, setServiceModelState] = useState<Record<string, string>>({})
    const [isLoading, setIsLoading] = useState(true)
    const [saveError, setSaveError] = useState<string | null>(null)

    // Instance names per section, derived from the flat draft map — no
    // parallel per-section bookkeeping to keep in sync across mutations.
    const providerGroups = useMemo<ProviderGroups>(() => {
        const groups = Object.fromEntries(
            PROVIDER_SECTIONS.map((s) => [s, [] as string[]]),
        ) as ProviderGroups
        for (const section of PROVIDER_SECTIONS) {
            groups[section] = instanceNamesOfSection(providerConfigs, section)
        }
        return groups
    }, [providerConfigs])

    // The per-provider pin gate lives in proxyDraftStore and is read by
    // ProviderConfigForm directly (per host, ADR-054). This hook only SEEDS
    // the store from its own config payload (a no-op once known) for the
    // case where the LLM tab is opened first and the General tab never
    // mounted.
    const seedProxyActive = useProxyDraftStore((s) => s.seedActive)
    const seedBypassList = useProxyDraftStore((s) => s.seedBypassList)

    // Mutable ref for providerConfigs so setDefaultModel stays stable (fix #5).
    const configsRef = useRef(providerConfigs)
    configsRef.current = providerConfigs

    // Mutable ref for serviceModels so the persist helpers and setServiceModel
    // always transmit the latest section without re-creating their callbacks
    // (same pattern as configsRef).
    const serviceModelsRef = useRef(serviceModels)
    serviceModelsRef.current = serviceModels

    // Mutable ref for the onDefaultModelChange callback so loadConfig (and the
    // provider mutators below) stay stable while still reporting the effective
    // default to the parent on every change — including load, delete, and toggle.
    const onDefaultModelChangeRef = useRef(onDefaultModelChange)
    onDefaultModelChangeRef.current = onDefaultModelChange

    const onSettingsSavedRef = useRef(onSettingsSaved)
    onSettingsSavedRef.current = onSettingsSaved
    const onSaveErrorChangeRef = useRef(onSaveErrorChange)
    onSaveErrorChangeRef.current = onSaveErrorChange
    // A successful save clears the surfaced save error and notifies the host
    // (banner refresh + defensive close-block reset live there); a failed one
    // sets it (the LLM tab renders it — save rejections must not be invisible).
    const handleSettingsSaved = useCallback(() => {
        setSaveError(null)
        onSaveErrorChangeRef.current?.(null)
        onSettingsSavedRef.current?.()
    }, [])
    // Single save-error choke point: the LLM tab renders the message and the
    // host's close gate consumes it. Also delivered through onSaveError on
    // unmount, where this hook's local state is dead but the host outlives
    // the child.
    const handleSaveError = useCallback((message: string) => {
        setSaveError(message)
        onSaveErrorChangeRef.current?.(message)
    }, [])
    const { saveFullConfig, debouncedSave, cancelDebouncedSave, beginDiscard, flushPendingSave, buildSafeUpdates } = useLLMConfigSave(handleSettingsSaved, handleSaveError)

    const persistWhenDefaultIsValid = useCallback((model: string, configs: Record<string, ProviderConfig>, pins: Record<string, string> = serviceModelsRef.current) => {
        if (!defaultModelIsValid(model, configs)) {
            // Keep the edited provider list locally until the user selects an
            // enabled replacement default. This also cancels a timer queued
            // before the default was removed, preventing an invalid RPC —
            // and marks the cancel as the default gate's doing, so the auth
            // seams' flushPendingSave reports 'held' instead of silently
            // proceeding against the stale persisted config.
            cancelDebouncedSave(true)
            return
        }
        debouncedSave(model, configs, pins)
    }, [cancelDebouncedSave, debouncedSave])

    /**
     * Immediate variant of {@link persistWhenDefaultIsValid} for structural
     * mutations (add/delete provider). The debounced path cancels its timer
     * on unmount, and these mutations are followed by exactly that — closing
     * the settings dialog or switching its tab unmounts LLMSettings — so a
     * debounced save made within 300 ms of the click would be silently
     * dropped. Saving synchronously closes that window; cancel any queued
     * timer so its stale pre-mutation snapshot cannot land after this save,
     * and hold the change locally (no RPC) until a valid default exists.
     */
    const persistImmediatelyWhenDefaultIsValid = useCallback((model: string, configs: Record<string, ProviderConfig>, pins: Record<string, string> = serviceModelsRef.current) => {
        // Cancel any queued debounce timer on BOTH branches. The timer
        // captures its (model, configs) arguments when it is queued, so a
        // timer queued by an edit within the previous 300 ms holds the
        // PRE-mutation snapshot and would otherwise fire AFTER this immediate
        // save — silently reverting the structural change (a deleted provider
        // resurrected / a just-added provider erased) on the backend while the
        // UI still shows the new state. The immediate save carries the fresh
        // configs, so dropping the timer loses nothing. The cancel is marked
        // gate-held exactly when this save is DECLINED (invalid default): the
        // draft is then unpersistable, so the auth seams' next flush must
        // report 'held' and refuse instead of silently proceeding against the
        // stale persisted config — and a valid structural save clears any
        // stale held flag from a previous gate cancel.
        const valid = defaultModelIsValid(model, configs)
        cancelDebouncedSave(!valid)
        if (!valid) {
            return
        }
        // Fire-and-forget structural save: saveFullConfig's error choke
        // point already surfaces the rejection (e.g. the shadowed-record
        // remedy); this catch only swallows the rethrown error.
        void saveFullConfig(model, configs, pins).catch(() => undefined)
    }, [cancelDebouncedSave, saveFullConfig])

    const loadConfig = useCallback(async () => {
        try {
            const result = await getConfig()
            // Seed the pin UI gate from the same payload the provider
            // configs come from. seedActive never overwrites a value the
            // General tab already published, so a draft toggle wins.
            seedProxyActive(isProxyEffective(result?.proxy))
            seedBypassList(result?.proxy?.bypass_list ?? [])
            const llm = result?.llm
            if (llm) {
                // The auto-retry bound is a REQUIRED field of the payload
                // (backend always serializes it; ADR-065): a missing or
                // non-positive value means the frontend/backend contract is
                // broken — fail the load LOUDLY instead of silently clamping
                // against a stale compiled-in constant. The throw lands in
                // the catch below (logger.error) and leaves the previous
                // successfully loaded state untouched.
                if (typeof llm.auto_retry_max_seconds !== 'number' || llm.auto_retry_max_seconds <= 0) {
                    throw new Error(
                        `getConfig: llm.auto_retry_max_seconds missing or invalid (${String(llm.auto_retry_max_seconds)}) — the Settings form cannot clamp the auto-retry interval`,
                    )
                }
                setAutoRetryMaxSeconds(llm.auto_retry_max_seconds)
                const rawDefault = llm.default_model || ''
                const configs: Record<string, ProviderConfig> = {}

                // Mirror the backend's allProviderEntries enumeration order:
                // the typed families first (anthropic, chatgpt, kimi —
                // instance names sorted within each), then the compatible
                // maps. A compatible entry whose name a typed instance
                // already owns is SHADOWED (typed beats compatible): it stays
                // in the YAML but is hidden from the draft, exactly like the
                // backend hides it from every provider enumeration — the
                // live conflict surfaces as a config_errors warning in the
                // Settings header banner.
                for (const family of TYPED_FAMILIES) {
                    const instances = llm[family]
                    if (!instances || typeof instances !== 'object') continue
                    for (const name of Object.keys(instances).sort()) {
                        const cfg = instances[name]
                        if (!cfg) continue
                        configs[name] = toProviderConfig(cfg, family)
                    }
                }
                for (const mapKey of ['openai_compatible', 'anthropic_compatible'] as const) {
                    const providers = llm[mapKey]
                    if (!providers || typeof providers !== 'object') continue
                    for (const name of Object.keys(providers).sort()) {
                        if (name in configs) continue // shadowed by a typed instance
                        const cfg = providers[name]
                        if (!cfg) continue
                        configs[name] = toProviderConfig(cfg, mapKey)
                    }
                }

                // Normalize the default model to its composite "provider/name"
                // form so every comparison in the dialog (badge, delete
                // confirmation, dropdown) keys off composite ids consistently.
                // Then validate against the loaded providers: a stale default
                // pointing at a removed/disabled model is treated as empty so
                // the settings dialog can block close until a new one is picked.
                const normalized = normalizeDefaultModel(rawDefault, configs)
                const effective = defaultModelIsValid(normalized, configs) ? normalized : ''
                setDefaultModelState(effective)
                setProviderConfigs(configs)
                // The service-model pins ride the same payload (ADR-131);
                // absence = no pins — the backend omits the empty section.
                setServiceModelState(llm.service_models ? { ...llm.service_models } : {})
                onDefaultModelChangeRef.current?.(effective)
            } else {
                setDefaultModelState('')
                setProviderConfigs({})
                setServiceModelState({})
                onDefaultModelChangeRef.current?.('')
            }
        } catch (error) {
            logger.error('Failed to load LLM config:', error)
            // Preserve the last successfully loaded provider state. A transient
            // or validation error must not make custom providers disappear.
        } finally {
            setIsLoading(false)
        }
    }, [seedProxyActive, seedBypassList])

    useEffect(() => { loadConfig() }, [loadConfig])

    const setDefaultModel = useCallback((model: string) => {
        setDefaultModelState(model)
        onDefaultModelChangeRef.current?.(model)
        persistWhenDefaultIsValid(model, configsRef.current)
    }, [persistWhenDefaultIsValid])

    const updateProviderConfig = useCallback((provider: string, updates: Partial<ProviderConfig>) => {
        // Compute next state outside the setState updater so side effects
        // (debouncedSave → RPC) are not invoked during render. React may run a
        // state updater more than once (notably StrictMode in dev), which would
        // otherwise duplicate the save RPC. We read the latest committed state
        // via configsRef instead.
        const prev = configsRef.current
        const existing = prev[provider]
        if (!existing) return
        const safeUpdates = buildSafeUpdates(existing, updates)
        const updated = { ...existing, ...safeUpdates }
        const next = { ...prev, [provider]: updated }
        setProviderConfigs(next)
        persistWhenDefaultIsValid(defaultModel, next)
    }, [defaultModel, persistWhenDefaultIsValid, buildSafeUpdates])

    const toggleModel = useCallback((provider: string, model: string) => {
        // Compute next state outside the setState updater so side effects are
        // not invoked during render (React may run a state updater more than
        // once, notably StrictMode in dev, which would otherwise duplicate
        // the save RPC and the parent default-model notification).
        const prev = configsRef.current
        const existing = prev[provider]
        if (!existing) return
        const enabling = !existing.models.includes(model)
        const models = enabling
            ? [...existing.models, model]
            : existing.models.filter((m) => m !== model)
        const updated = { ...existing, models }
        const next = { ...prev, [provider]: updated }
        // If disabling this model invalidated the current default, clear it
        // so the dialog blocks close until a new default is picked. The
        // backend re-validation (UpdateLLMConfig) is a second line of
        // defense; doing it here keeps local UI state in sync immediately.
        let effectiveDefault = defaultModelIsValid(defaultModel, next) ? defaultModel : ''
        // First-run / empty default: enabling a model also claims it as the
        // default so provider credentials and the model list can persist
        // without a separate trip to the Default Model picker. Without this,
        // Fetch Models works but "Add provider" appears stuck — drafts never
        // reach config.yaml while default_model is unset.
        if (!effectiveDefault && enabling) {
            effectiveDefault = compositeModelId(provider, model)
        }
        setProviderConfigs(next)
        if (effectiveDefault !== defaultModel) {
            setDefaultModelState(effectiveDefault)
            onDefaultModelChangeRef.current?.(effectiveDefault)
        }
        persistWhenDefaultIsValid(effectiveDefault, next)
    }, [defaultModel, persistWhenDefaultIsValid])

    const addProvider = useCallback((name: string, config: ProviderConfig) => {
        // Compute next state outside the setState updater so the save RPC is
        // not invoked during render (React may run a state updater more than
        // once, notably StrictMode in dev).
        const next = { ...configsRef.current, [name]: config }
        setProviderConfigs(next)
        // Structural change — persist immediately (not debounced): the
        // debounce is cancelled on unmount, and the settings dialog closes /
        // switches tabs right after this action.
        persistImmediatelyWhenDefaultIsValid(defaultModel, next)
    }, [defaultModel, persistImmediatelyWhenDefaultIsValid])

    const deleteProvider = useCallback((name: string) => {
        // Compute next state outside the setState updater so persistence and
        // parent default-model notification are not invoked during render
        // (React may run a state updater more than once, notably StrictMode
        // in dev, which would otherwise duplicate the save RPC).
        const next = { ...configsRef.current }
        delete next[name]
        // If the deleted provider owned the default, clear it so the
        // dialog blocks close until a new default is picked. The backend
        // re-validation (UpdateLLMConfig) mirrors this; doing it here
        // keeps local UI state in sync immediately.
        const effectiveDefault = defaultModelIsValid(defaultModel, next) ? defaultModel : ''
        setProviderConfigs(next)
        if (effectiveDefault !== defaultModel) {
            setDefaultModelState(effectiveDefault)
            onDefaultModelChangeRef.current?.(effectiveDefault)
        }
        // Structural change — persist immediately (not debounced): the
        // debounce is cancelled on unmount, and the settings dialog closes /
        // switches tabs right after this action. Deleting the LAST instance
        // of any section relies on the explicit empty-map semantics in the
        // request (a present empty map replaces the section wholesale).
        persistImmediatelyWhenDefaultIsValid(effectiveDefault, next)
    }, [defaultModel, persistImmediatelyWhenDefaultIsValid])

    const setServiceModel = useCallback((key: string, model: string | null) => {
        // Compute the next section outside the setState updater so the save
        // RPC is not invoked during render (StrictMode may run updaters
        // twice, duplicating the RPC — same rationale as the mutators above).
        const next = { ...serviceModelsRef.current }
        if (model) {
            next[key] = model
        } else {
            delete next[key]
        }
        setServiceModelState(next)
        // The pins are independent of the default model, but the save payload
        // is full-form: persist through the same default-validity gate so the
        // section never lands alongside an unresolvable default.
        persistWhenDefaultIsValid(defaultModel, configsRef.current, next)
    }, [defaultModel, persistWhenDefaultIsValid])

    return {
        defaultModel,
        providerConfigs,
        autoRetryMaxSeconds,
        providerGroups,
        serviceModels,
        isLoading,
        saveError,
        cancelDebouncedSave,
        beginDiscard,
        flushPendingSave,
        setDefaultModel,
        updateProviderConfig,
        toggleModel,
        addProvider,
        deleteProvider,
        setServiceModel,
    }
}
