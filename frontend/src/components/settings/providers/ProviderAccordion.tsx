import { useState, useMemo } from 'react'
import type { ReactNode } from 'react'
import { ProviderConfigForm } from '../ProviderConfigForm'
import { useModelFetch } from '../useModelFetch'
import { ModelConfigDialog } from '../ModelConfigDialog'
import { SettingHint } from '../SettingHint'
import { HighlightedText } from '../search/HighlightedText'
import { invalidateConfigCache } from '@/hooks/useConfigData'
import { compositeModelId, bareModel } from '@/lib/modelId'
import { formatContextWindow } from '@/lib/chatgptFormat'
import type { SubscriptionModelPresetEntry } from '@/types/models'
import { ChevronDown, ChevronRight, X, SlidersHorizontal } from 'lucide-react'

export interface ProviderConfig {
  api_key: string
  base_url: string
  models: string[]
  /** Transport for compatible providers: "openai" | "anthropic". */
  type?: 'openai' | 'anthropic'
  /** Per-provider TLS pin (ADR-054): '' = standard CA verification (override
   *  off), non-empty = only the pinned key is accepted. */
  tls_fingerprint: string
  /** Session-layer resend interval: undefined keeps persisted; 0 disables. */
  auto_retry_seconds?: number
  /** ChatGPT/Kimi authentication mode ('api_key' | 'oauth'). Mirrors the
   *  useLLMConfig draft field; other fixed providers leave it absent. */
  auth_mode?: 'api_key' | 'oauth'
  auth_region?: 'global' | 'mainland_cn'
}

export interface ProviderAccordionProps {
  provider: string
  label: string
  config: ProviderConfig
  isExpanded: boolean
  onToggle: () => void
  onConfigChange: (updates: Partial<{ api_key: string; base_url: string; tls_fingerprint: string; auto_retry_seconds?: number; auth_mode?: 'api_key' | 'oauth'; auth_region?: 'global' | 'mainland_cn' }>) => void
  onToggleModel: (model: string) => void
  onDelete?: () => void
  defaultModel: string
  providerConfigs: Record<string, ProviderConfig>
  /** Server-published auto_retry_seconds upper bound (ADR-065), threaded
   *  to ProviderConfigForm's interval input. REQUIRED — LLMSettings gates
   *  the forms until the bound has loaded. */
  autoRetryMaxSeconds: number
  /** Extra section rendered above the config form (the subscription-capable
   *  accordion's mode selector + browser sign-in flow + status). */
  authSection?: ReactNode
  /** Subscription presentation; undefined selects ordinary API-key behavior. */
  subscription?: SubscriptionPresentation
}

export interface SubscriptionPresentation {
  models: readonly SubscriptionModelPresetEntry[]
  source: 'preset' | 'subscription'
  fetch?: {
    loading: boolean
    error: string | null
    onRefresh: () => void
  }
  providerLabel: string
  liveCatalog: boolean
}

export function ProviderAccordion({
  provider,
  label,
  config,
  isExpanded,
  onToggle,
  onConfigChange,
  onToggleModel,
  onDelete,
  defaultModel,
  providerConfigs,
  autoRetryMaxSeconds,
  authSection,
  subscription,
}: ProviderAccordionProps) {
  const isOAuth = subscription !== undefined
  const presetModels = subscription?.models
  const presetSource = subscription?.source ?? 'preset'
  const subscriptionFetch = subscription?.fetch
  const oauthProviderLabel = subscription?.providerLabel ?? 'ChatGPT'
  const liveSubscriptionCatalog = subscription?.liveCatalog ?? true
  const {
    models,
    modelsMetadata,
    modelsLoading,
    modelsError,
    apiKeyDirty,
    handleApply,
    hasRequiredCredentials,
  } = useModelFetch(provider, providerConfigs)

  // The visible model list. In subscription (oauth) mode it comes from the
  // provider's preset/catalog rather than the API-key listing; enabled models
  // missing from that list are appended so a checked row never silently
  // vanishes (the accordion's no-disappear invariant). In api_key mode it
  // stays the deduplicated union of the
  // models fetched from the provider API and the models already enabled in
  // the config: enabled models never disappear from the list — even when a
  // later fetch (or a reopened settings dialog) no longer reports them —
  // until the user unchecks them; duplicates (endpoints reporting the same
  // ID twice) are collapsed into a single row. Sorted so the order is stable
  // regardless of fetch state.
  const displayModels = useMemo(() => {
    const seen = new Set<string>()
    const result: string[] = []
    if (isOAuth) {
      // Preset order (subscription-catalog priority) is the product decision — keep it.
      for (const entry of presetModels ?? []) {
        if (seen.has(entry.name)) continue
        seen.add(entry.name)
        result.push(entry.name)
      }
      const extras = config.models.filter((m) => !seen.has(m)).sort()
      return [...result, ...extras]
    }
    for (const m of [...models, ...config.models]) {
      if (seen.has(m)) continue
      seen.add(m)
      result.push(m)
    }
    result.sort()
    return result
  }, [isOAuth, presetModels, models, config.models])

  // Preset metadata badges (oauth mode): context window and the reasoning
  // flag come from the model registry via GetChatGPTModelPreset/GetKimiModelPreset.
  const presetByName = useMemo(() => {
    const map = new Map<string, SubscriptionModelPresetEntry>()
    for (const entry of presetModels ?? []) map.set(entry.name, entry)
    return map
  }, [presetModels])

  const isEmpty = displayModels.length === 0

  // A fetch has completed successfully when the key is no longer dirty
  // (useModelFetch clears apiKeyDirty only on success) and no fetch error
  // is pending. Before that we simply don't know what the endpoint reports,
  // so no staleness signal is shown. In oauth mode no fetch ever runs, so
  // the flag stays false and the "not reported by endpoint" badge never
  // renders.
  const fetchCompleted = !isOAuth && !apiKeyDirty && modelsError === null

  // Deletion confirmation: warn when the provider owns the default model.
  // `defaultModel` is a composite "provider/name" selector (normalized by
  // useLLMConfig), so compare against the composite id built from this
  // provider's enabled models rather than the bare name — this avoids both
  // false positives (another provider exposing the same bare name) and false
  // negatives (a composite default never matching a bare-name list).
  const [confirmDelete, setConfirmDelete] = useState(false)
  const ownsDefaultModel = config.models.some(
    (m) => compositeModelId(provider, m) === defaultModel,
  )

  // Per-model Configure dialog: tracks which model's dialog is open (null when
  // closed). Bare model name — ModelConfigDialog addresses the model directly.
  const [configModel, setConfigModel] = useState<string | null>(null)

  const handleDeleteClick = () => {
    if (ownsDefaultModel && !confirmDelete) {
      setConfirmDelete(true)
      return
    }
    onDelete?.()
  }

  return (
    <div className="rounded-lg border">
      <button
        type="button"
        title={label}
        className="flex w-full items-center justify-between px-4 py-3 text-sm font-medium hover:bg-muted/50"
        onClick={onToggle}
      >
        <span className="flex items-center gap-2">
          {isExpanded ? (
            <ChevronDown className="h-4 w-4" />
          ) : (
            <ChevronRight className="h-4 w-4" />
          )}
          <HighlightedText text={label} />
        </span>
        <span className="flex items-center gap-2">
          <span className="text-xs text-muted-foreground">
            {config.models.length} model{config.models.length !== 1 ? 's' : ''} enabled
          </span>
          {onDelete && (
            <span
              role="button"
              tabIndex={0}
              className="ml-1 flex h-5 w-5 cursor-pointer items-center justify-center rounded text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
              onClick={(e) => {
                e.stopPropagation()
                handleDeleteClick()
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') {
                  e.preventDefault()
                  e.stopPropagation()
                  handleDeleteClick()
                }
              }}
              title={
                confirmDelete
                  ? 'Click again to confirm deletion'
                  : 'Delete provider'
              }
            >
              <X className="h-3.5 w-3.5" />
            </span>
          )}
        </span>
      </button>

      {confirmDelete && (
        <div className="border-t px-4 py-2 text-xs text-destructive">
          This provider contains the default model &ldquo;{bareModel(defaultModel)}&rdquo;.
          Click the X again to confirm deletion.
        </div>
      )}

      {isExpanded && (
        <div className="flex flex-col gap-4 border-t px-4 py-4">
          {authSection}
          <ProviderConfigForm
            activeProvider={provider}
            config={config}
            apiKeyDirty={apiKeyDirty}
            hasRequiredCredentials={hasRequiredCredentials}
            modelsLoading={modelsLoading}
            onConfigChange={onConfigChange}
            onApply={handleApply}
            autoRetryMaxSeconds={autoRetryMaxSeconds}
            subscription={subscription}
          />

          {/* Model Checklist */}
          <div className="flex flex-col gap-2">
            <label className="text-sm font-medium">Enabled Models</label>
            {isOAuth && (
              <span className="text-xs text-muted-foreground">
                {presetSource === 'subscription'
                  ? `Live from your ${oauthProviderLabel} subscription — press Fetch models to refresh the list.`
                  : liveSubscriptionCatalog
                    ? (
                      <>
                        {`${oauthProviderLabel} fallback preset (offline).`}
                        <SettingHint
                          text={`Sign in and press Fetch models to load the models your ${oauthProviderLabel} subscription actually serves.`}
                        />
                      </>
                    )
                    : `${oauthProviderLabel} model preset (offline) — choose the models to enable.`}
              </span>
            )}
            {isOAuth && subscriptionFetch?.error && (
              <span className="text-xs text-destructive">{subscriptionFetch.error}</span>
            )}
            {!isOAuth && modelsLoading && (
              <span className="text-xs text-muted-foreground">Fetching models...</span>
            )}
            {!isOAuth && modelsError && (
              <span className="text-xs text-destructive">{modelsError}</span>
            )}
            <div className="flex max-h-48 flex-col gap-1 overflow-y-auto custom-scrollbar rounded-md border p-2">
              {isEmpty && !modelsLoading && !(isOAuth && subscriptionFetch?.loading) && (
                <span className="text-xs text-muted-foreground">
                  {isOAuth
                    ? liveSubscriptionCatalog
                      ? `No ${oauthProviderLabel} models loaded yet — sign in above and click "Fetch models".`
                      : `No ${oauthProviderLabel} models loaded yet — click "Fetch models" to reload the preset.`
                    : hasRequiredCredentials
                      ? 'No models available. Click "Fetch Models" to load them.'
                      : 'Configure API key and click "Fetch Models" to load available models.'}
                </span>
              )}
              {isOAuth && subscriptionFetch?.loading && isEmpty && (
                <span className="text-xs text-muted-foreground">Fetching subscription models…</span>
              )}
              {displayModels.map((model) => {
                const isEnabled = config.models.includes(model)
                // `defaultModel` is a composite "provider/name" selector, so
                // badge the entry whose composite id matches — this pins the
                // badge to the single provider that owns the default even when
                // the same bare name is exposed by multiple providers.
                const isDefault = compositeModelId(provider, model) === defaultModel
                // Enabled but absent from the last successful fetch: the
                // endpoint no longer reports this model. Surfaced so the user
                // notices the drift instead of silently keeping a model that
                // may fail at request time. Never in oauth mode (no fetch).
                const notReported =
                  fetchCompleted && isEnabled && !models.includes(model)
                // Preset metadata (oauth mode): registry-sourced context
                // window and reasoning flag, from GetChatGPTModelPreset/GetKimiModelPreset.
                // Metadata is fail-soft — zeros mean the async registry had
                // nothing to say, and zeros render no badge.
                // Api-key mode: the detector-chain view of the same listing
                // (ListProviderModels metadata) supplies the same badges.
                const preset = isOAuth ? presetByName.get(model) : undefined
                const endpointMeta = !isOAuth ? modelsMetadata?.[model] : undefined
                const metaCtx = preset?.context_window ?? endpointMeta?.context_window ?? 0
                const metaOut = preset?.output_limit ?? endpointMeta?.output_limit ?? 0
                const metaReasoning = preset?.reasoning ?? endpointMeta?.capabilities?.reasoning ?? false
                const advertisedProtocol = endpointMeta?.protocol === 'responses' ? 'Responses'
                  : endpointMeta?.protocol === 'chat_completions' ? 'Chat Completions' : undefined
                return (
                  <label
                    key={model}
                    className="group flex cursor-pointer items-center gap-2 rounded px-2 py-1 text-xs hover:bg-muted"
                  >
                    <input
                      type="checkbox"
                      checked={isEnabled}
                      onChange={() => onToggleModel(model)}
                      className="h-3.5 w-3.5"
                    />
                    <span className="flex-1">{model}</span>
                    {advertisedProtocol && (
                      <span
                        className="rounded bg-muted px-1.5 py-0.5 text-xs text-muted-foreground"
                        title="Protocol advertised by the catalog. Review and save it under Configure."
                      >
                        {advertisedProtocol}
                      </span>
                    )}
                    {metaReasoning && (
                      <span className="rounded bg-info/10 px-1.5 py-0.5 text-xs font-medium text-info">
                        reasoning
                      </span>
                    )}
                    {metaCtx > 0 && (
                      <span
                        className="rounded bg-muted px-1.5 py-0.5 text-xs text-muted-foreground"
                        title={`Context window: ${metaCtx.toLocaleString('en')} tokens${metaOut > 0 ? ` · output limit: ${metaOut.toLocaleString('en')}` : ''}`}
                      >
                        {formatContextWindow(metaCtx)}
                      </span>
                    )}
                    {isDefault && (
                      <span className="rounded bg-primary/10 px-1.5 py-0.5 text-xs font-medium text-primary">
                        default
                      </span>
                    )}
                    {notReported && (
                      <span
                        className="rounded bg-warning/10 px-1.5 py-0.5 text-xs font-medium text-warning"
                        title="Enabled in the config, but the last successful fetch did not report this model. It may have been removed from the endpoint."
                      >
                        not reported by endpoint
                      </span>
                    )}
                    <button
                      type="button"
                      className="flex h-5 w-5 cursor-pointer items-center justify-center rounded text-muted-foreground opacity-0 transition-opacity hover:bg-primary/10 hover:text-primary group-hover:opacity-100 focus:opacity-100"
                      title={`Configure ${model}`}
                      aria-label={`Configure ${model}`}
                      onClick={(e) => {
                        e.preventDefault()
                        e.stopPropagation()
                        setConfigModel(model)
                      }}
                    >
                      <SlidersHorizontal className="h-3 w-3" />
                    </button>
                  </label>
                )
              })}
            </div>
          </div>
        </div>
      )}

      <ModelConfigDialog
        model={configModel ?? ''}
        open={configModel !== null}
        listingMetadata={configModel ? modelsMetadata?.[configModel] : undefined}
        onOpenChange={(o) => { if (!o) setConfigModel(null) }}
        onSaved={invalidateConfigCache}
      />
    </div>
  )
}
