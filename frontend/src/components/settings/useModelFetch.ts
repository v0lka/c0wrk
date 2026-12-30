import { useState, useEffect, useCallback, useRef, useMemo } from 'react'
import { listProviderModels } from '@/api/mcp'
import { compatibleTransport, isCompatibleSection } from '@/lib/llm-providers'
import type { ProviderConfig } from './useLLMConfig'
import type { ModelMetadataInfo } from '@/types/models'

interface UseModelFetchResult {
    models: string[]
    /** Detector-chain metadata for the fetched listing, keyed by the exact
     *  model name (specs/domains/llm-providers.md, "Detector chain").
     *  Undefined until a fetch succeeds / when the endpoint exposed nothing
     *  parseable. Feeds the accordion badges and the Configure dialog's
     *  prefill of override-free fields — an explicit override still wins. */
    modelsMetadata: Record<string, ModelMetadataInfo> | undefined
    modelsLoading: boolean
    modelsError: string | null
    apiKeyDirty: boolean
    handleApply: () => Promise<void>
    hasRequiredCredentials: boolean
}

export function useModelFetch(activeProvider: string, providerConfigs: Record<string, ProviderConfig>): UseModelFetchResult {
    const [models, setModels] = useState<string[]>([])
    const [modelsMetadata, setModelsMetadata] = useState<Record<string, ModelMetadataInfo> | undefined>(undefined)
    const [modelsLoading, setModelsLoading] = useState(false)
    const [modelsError, setModelsError] = useState<string | null>(null)
    const [apiKeyDirty, setApiKeyDirty] = useState(true)
    const fetchIdRef = useRef(0)

    const credentialKey = (!activeProvider || !providerConfigs[activeProvider])
        ? ''
        : `${activeProvider}|${providerConfigs[activeProvider].api_key}|${providerConfigs[activeProvider].base_url}`

    useEffect(() => {
        fetchIdRef.current += 1
        setModels([])
        setModelsMetadata(undefined)
        setModelsError(null)
        setApiKeyDirty(true)
    }, [credentialKey])

    const hasRequiredCredentials = useMemo(() => {
        if (!activeProvider || !providerConfigs[activeProvider]) return false
        const config = providerConfigs[activeProvider]
        const needsBaseUrl = isCompatibleSection(config.section)
        // A compatible provider's API key is OPTIONAL — the add form promises
        // "optional for local servers" (Ollama/LM Studio need none) and the
        // backend lists a keyless draft fine; a missing key on a remote
        // endpoint surfaces as an honest fetch error instead. A typed
        // instance needs a key only in api_key mode: an oauth-mode
        // subscription authenticates through its keychain token source.
        const needsApiKey = !needsBaseUrl && config.auth_mode !== 'oauth'
        if (needsBaseUrl && !config.base_url) return false
        if (needsApiKey && !config.api_key) return false
        return true
    }, [activeProvider, providerConfigs])

    const handleApply = useCallback(async () => {
        if (!activeProvider) return
        const config = providerConfigs[activeProvider]
        if (!config) return
        const myId = ++fetchIdRef.current
        setModelsLoading(true)
        setModelsError(null)
        try {
            // Pass draft credentials so an unsaved compatible provider
            // (first-run / no default_model yet) can still list models —
            // ListProviderModels only sees persisted config otherwise.
            // The draft TLS pin (ADR-054) rides along so Fetch Models
            // reaches self-signed endpoints before the first save. Sent
            // verbatim — an explicit draft '' must win over the persisted
            // value (the backend treats an omitted field as "keep").
            //
            // Deliberately NOT part of credentialKey above: keying the reset
            // effect on the pin would clear an already-fetched model list on
            // every keystroke in the fingerprint field. A failed fetch leaves
            // apiKeyDirty true (it is only cleared on success), so adding a
            // pin and retrying works without that reset.
            const list = await listProviderModels({
                provider: activeProvider,
                api_key: config.api_key,
                base_url: config.base_url || undefined,
                // The transport matters only for compatible providers; typed
                // instances leave it empty so the backend derives it from the
                // addressed instance.
                type: compatibleTransport(config.section),
                tls_fingerprint: config.tls_fingerprint,
                // The draft proxy override (ADR-179) rides the same verbatim
                // discipline: an untouched field (null) stays ABSENT — the
                // listing dials the persisted override (or the global
                // posture); a committed value applies as-is, including an
                // explicit '' clear that wins over the persisted value.
                ...(config.proxy_url != null ? { proxy_url: config.proxy_url } : {}),
            })
            if (myId !== fetchIdRef.current) return
            setModels(list.models || [])
            setModelsMetadata(list.metadata)
            setApiKeyDirty(false)
        } catch (err) {
            if (myId !== fetchIdRef.current) return
            setModelsError(err instanceof Error ? err.message : String(err))
            setModels([])
            setModelsMetadata(undefined)
        } finally {
            if (myId === fetchIdRef.current) setModelsLoading(false)
        }
    }, [activeProvider, providerConfigs])

    return {
        models,
        modelsMetadata,
        modelsLoading,
        modelsError,
        apiKeyDirty,
        handleApply,
        hasRequiredCredentials,
    }
}
