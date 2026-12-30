import { useMemo, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent } from 'react'
import { Input } from '@/components/ui/input'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { ChevronDown, Loader2 } from 'lucide-react'
import { isCompatibleSection, proxyURLHasMaskedCredentials, type ProviderConfig } from '@/lib/llm-providers'
import { getProviderTLSCertificate, MASKED_API_KEY } from '@/api/config'
import { logger } from '@/lib/logger'
import { EditableCombobox } from '@/components/ui/EditableCombobox'
import type { SubscriptionPresentation } from './providers/ProviderAccordion'
import { SettingHint } from './SettingHint'

/** Preset auto-resend intervals offered in the dropdown, in seconds. */
const AUTO_RETRY_PRESETS = [0, 5, 10, 30, 60, 120, 300] as const
/** Bounds for the auto-resend interval, in seconds. The MIN is fixed; the
 *  MAX is REQUIRED: the SERVER-published bound (llm.auto_retry_max_seconds —
 *  the same bound validate()/UpdateLLMConfig enforce, ADR-065) via the
 *  autoRetryMaxSeconds prop — no compiled-in fallback exists, and LLMSettings
 *  gates the forms until the bound has loaded. */
const AUTO_RETRY_MIN = 0

interface ProviderConfigFormProps {
  activeProvider: string
  config: ProviderConfig
  apiKeyDirty: boolean
  hasRequiredCredentials: boolean
  modelsLoading: boolean
  onConfigChange: (updates: Partial<ProviderConfig>) => void
  onApply: () => void
  /** Server-published inclusive upper bound for auto_retry_seconds
   *  (GetConfig → llm.auto_retry_max_seconds, ADR-065). REQUIRED — no
   *  compiled-in fallback; LLMSettings gates the forms until the bound is
   *  loaded. */
  autoRetryMaxSeconds: number
  /** Subscription presentation; undefined selects ordinary API-key behavior. */
  subscription?: SubscriptionPresentation
}

export function ProviderConfigForm({
  activeProvider,
  config,
  apiKeyDirty,
  hasRequiredCredentials,
  modelsLoading,
  onConfigChange,
  onApply,
  autoRetryMaxSeconds,
  subscription,
}: ProviderConfigFormProps) {
  const showBaseUrl = isCompatibleSection(config?.section)
  const showApiKey = true
  // Only compatible providers store a pin: the fixed ones talk to vendor
  // endpoints with public certificates, where pinning is pointless.
  const showTLSSection = showBaseUrl
  // In oauth mode the subscription credential replaces the static key.
  const isOAuth = subscription !== undefined
  const subscriptionFetch = subscription?.fetch
  const oauthProviderLabel = subscription?.providerLabel ?? 'ChatGPT'
  const liveSubscriptionCatalog = subscription?.liveCatalog ?? true

  // The pin itself is the switch (ADR-054) — an empty field means standard
  // verification — so there is deliberately no checkbox mirroring it. The
  // local state here is purely visual: whether the Advanced settings section
  // (auto-retry interval + proxy override + TLS pin) is expanded, plus the
  // in-flight/error state of the Get button. Collapsed by default to keep
  // the form short.
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const [fpLoading, setFpLoading] = useState(false)
  const [fpError, setFpError] = useState<string | null>(null)

  // Presets clamped to the SERVER-published bound (ADR-065): EditableCombobox
  // clamps only typed input, so a preset above max would otherwise be pushed
  // into the draft verbatim and the save would be rejected wholesale by the
  // UpdateLLMConfig range check — the form must never offer a value the save
  // refuses. Memoized so the presets array keeps a stable reference.
  const autoRetryPresets = useMemo(
    () => AUTO_RETRY_PRESETS.filter((p) => p <= autoRetryMaxSeconds),
    [autoRetryMaxSeconds],
  )

  // API-key edit draft: null when no edit is in progress (the input then
  // displays the committed value, which renders as an empty string while the
  // stored key is masked), a string while the user is typing. Keystrokes
  // NEVER reach onConfigChange: the stored key is invisible here, so an
  // autosaved half-typed fragment could overwrite the real key with a value
  // the user never finished entering. The draft is committed to the save
  // flow on blur or Enter — the single point where a key edit becomes
  // saveable — so the debounced save and its unmount flush only ever carry
  // committed keys.
  const [apiKeyDraft, setApiKeyDraft] = useState<string | null>(null)
  const storedApiKey = config?.api_key ?? ''
  // The committed value as displayed: a masked stored key renders as an
  // empty input.
  const committedApiKeyView = storedApiKey === MASKED_API_KEY ? '' : storedApiKey
  const displayedApiKey = apiKeyDraft ?? committedApiKeyView

  const commitApiKeyDraft = () => {
    if (apiKeyDraft === null) return
    const draft = apiKeyDraft
    setApiKeyDraft(null)
    // An untouched or fully-cleared draft is a no-op: committing '' over a
    // masked stored key would flip the draft to a real '' (hiding the
    // "Configured" badge and the Fetch models button) even though the
    // backend would have kept the stored key. '' never reaches the backend:
    // the guard below keeps a cleared field over a stored REAL key a no-op
    // as well — this dialog deliberately has no clear path.
    if (draft === committedApiKeyView) return
    // A cleared field over a stored REAL key is a no-op too: the backend
    // keeps a persisted key on an empty api_key (resolveTypedAPIKey / the
    // compatible merges' keep-on-empty contract), so sending '' would only
    // make the UI lie — badge gone, Fetch hidden — while every request still
    // authenticates with the old key. Overwrite the key to change it; this
    // dialog deliberately has no clear path.
    if (draft === '' && storedApiKey !== '' && storedApiKey !== MASKED_API_KEY) {
      setApiKeyDraft(null)
      return
    }
    onConfigChange({ api_key: draft })
  }

  const handleApiKeyKeyDown = (e: ReactKeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault()
      commitApiKeyDraft()
    }
  }

  // Per-provider proxy override (ADR-179): an explicit-commit field like the
  // API key. The untouched field stays null in the draft record — the save
  // then carries the null keep sentinel and the probe omits the override —
  // while the display shows the persisted value in its MASKED form
  // (persisted_proxy_url_masked): credentials never reach the frontend, so
  // the mask is what "configured" looks like here, exactly like the global
  // proxy field. A committed value is the verbatim typed string ('' = an
  // explicit clear back to the global posture); the mask can never enter
  // the record because an unchanged blur/Enter is a no-op.
  const [proxyUrlDraft, setProxyUrlDraft] = useState<string | null>(null)
  const committedProxyView = config?.proxy_url ?? config?.persisted_proxy_url_masked ?? ''
  const displayedProxyUrl = proxyUrlDraft ?? committedProxyView

  const commitProxyDraft = () => {
    if (proxyUrlDraft === null) return
    const draft = proxyUrlDraft
    setProxyUrlDraft(null)
    if (draft === committedProxyView) return
    onConfigChange({ proxy_url: draft })
  }

  const handleProxyKeyDown = (e: ReactKeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault()
      commitProxyDraft()
    }
  }

  // Unconditional with respect to the configured pin: no fingerprint is
  // sent, and the result overwrites whatever the field holds. Pressing Get
  // always answers "what is this endpoint serving right now?". The draft
  // proxy override rides along (ADR-179), so the answer is what a working
  // request would see: a committed value dials strictly through it, the
  // untouched field (null) stays absent and the backend falls back to the
  // persisted override, itself falling back to the global proxy posture
  // (bypass-aware).
  const handleGetFingerprint = async () => {
    setFpLoading(true)
    setFpError(null)
    try {
      const resp = await getProviderTLSCertificate({
        provider: activeProvider,
        base_url: config.base_url || undefined,
        // The untouched field (null) stays ABSENT — the backend falls back to
        // the persisted override, itself falling back to the global posture
        // (bypass-aware). A committed value (including an explicit '') is
        // forwarded verbatim.
        ...(config.proxy_url != null ? { proxy_url: config.proxy_url } : {}),
      })
      onConfigChange({ tls_fingerprint: resp.fingerprint })
    } catch (err) {
      setFpError(err instanceof Error ? err.message : String(err))
      logger.error('Get fingerprint failed:', err)
    } finally {
      setFpLoading(false)
    }
  }

  return (
    <>
      {/* Base URL — compatible providers only (both transports); the fixed
          providers talk to their vendor endpoints. */}
      {showBaseUrl && (
        <div className="flex flex-col gap-2">
          <label className="text-xs text-muted-foreground">Base URL</label>
          <div className="flex items-center gap-2">
            <Input
              placeholder="http://localhost:1234"
              value={config?.base_url ?? ''}
              onChange={(e) => onConfigChange({ base_url: e.target.value })}
              className="h-9 text-sm flex-1"
            />
          </div>
        </div>
      )}

      {/* API Key */}
      {showApiKey && (
        <div className="flex flex-col gap-2">
          <label className="text-xs text-muted-foreground">API Key</label>
          <div className="flex items-center gap-2">
            <Input
              type={displayedApiKey.startsWith('${') ? 'text' : 'password'}
              placeholder={isOAuth ? 'Not used — subscription signs requests' : 'Enter API key'}
              value={displayedApiKey}
              onChange={(e) => setApiKeyDraft(e.target.value)}
              onBlur={commitApiKeyDraft}
              onKeyDown={isOAuth ? undefined : handleApiKeyKeyDown}
              disabled={isOAuth}
              title={
                isOAuth
                  ? `The API key is not used while ${oauthProviderLabel} subscription sign-in is active. Switch Authentication back to API key to edit it.`
                  : undefined
              }
              className="h-9 text-sm flex-1"
            />
            {config?.api_key === MASKED_API_KEY && (
              <Badge variant="outline" className="text-xs">
                Configured
              </Badge>
            )}
            {isOAuth ? (
              // Subscription mode fetches the provider's live account catalog,
              // not a static-key provider API listing.
              <>
                <Button
                  size="sm"
                  onClick={subscriptionFetch?.onRefresh}
                  disabled={!subscriptionFetch || subscriptionFetch.loading}
                  title={liveSubscriptionCatalog
                    ? `Fetch the models your ${oauthProviderLabel} subscription serves (requires sign-in).`
                    : `Reload the ${oauthProviderLabel} model preset.`}
                >
                  {subscriptionFetch?.loading ? <Loader2 className="h-4 w-4 animate-spin" /> : 'Fetch models'}
                </Button>
                {subscriptionFetch?.error && (
                  <span className="text-xs text-destructive">{subscriptionFetch.error}</span>
                )}
              </>
            ) : (
              apiKeyDirty && hasRequiredCredentials && (
                <Button size="sm" title="Fetch models" onClick={onApply} disabled={modelsLoading}>
                  {modelsLoading ? <Loader2 className="h-4 w-4 animate-spin" /> : 'Fetch models'}
                </Button>
              )
            )}
          </div>
          {isOAuth && (
            <span className="text-xs text-muted-foreground">
              The stored API key is unused while subscription sign-in is active
              <SettingHint
                text={`Your ${oauthProviderLabel} subscription signs requests instead; the key stays stored and returns when you switch Authentication back to API key. Press Fetch models to reload the ${oauthProviderLabel} model list.`}
              />
            </span>
          )}
        </div>
      )}

      {/* Advanced settings — collapsed by default so the common path stays
          short. Houses the session-layer auto-retry interval, the
          per-provider proxy override (ADR-179, every family) and, for
          compatible providers, the TLS verification override (ADR-054).
          Base URL and API Key stay outside, on the always-visible path. */}
      <Collapsible open={advancedOpen} onOpenChange={setAdvancedOpen} className="rounded-lg border border-border bg-card/50">
        <CollapsibleTrigger className="flex w-full items-center justify-between px-4 py-3">
          <span className="text-sm font-semibold">Advanced settings</span>
          <ChevronDown className={`h-4 w-4 text-muted-foreground transition-transform ${advancedOpen ? 'rotate-180' : ''}`} />
        </CollapsibleTrigger>
        <CollapsibleContent>
          <div className="flex flex-col gap-4 px-4 pb-4">
            {/* Session-layer resend, independent of endpoint and
                authentication. */}
            <div className="flex flex-col gap-2">
              <label className="text-xs text-muted-foreground">Auto-retry interval</label>
              <div className="flex max-w-[240px] items-center gap-2">
                <EditableCombobox
                  value={config?.auto_retry_seconds ?? 0}
                  presets={autoRetryPresets}
                  min={AUTO_RETRY_MIN}
                  max={autoRetryMaxSeconds}
                  unit="s"
                  onChange={(n) => onConfigChange({ auto_retry_seconds: n })}
                  ariaLabel="Auto-retry interval"
                />
              </div>
              <span className="text-xs text-muted-foreground">
                0 = auto-resend off (retry only inside the engine)
              </span>
            </div>

            {/* Per-provider HTTP proxy override (ADR-179) — every provider
                family, typed ones included. Strictly-through routing: a
                non-empty URL carries ALL of this provider's traffic and
                overrides the global proxy posture entirely (including its
                bypass list); empty follows the global HTTP proxy (Settings →
                General → HTTP Proxy, bypass-aware). A plain, non-collapsible
                block like the pin: the field is the switch. */}
            <div className="flex flex-col gap-2">
              <span className="text-sm font-semibold">Proxy</span>
              <div className="flex items-center gap-2">
                <Input
                  placeholder="http://user:password@proxy.example.com:8080"
                  value={displayedProxyUrl}
                  onChange={(e) => setProxyUrlDraft(e.target.value)}
                  onBlur={commitProxyDraft}
                  onKeyDown={handleProxyKeyDown}
                  className="h-9 text-sm flex-1"
                />
              </div>
              {proxyURLHasMaskedCredentials(displayedProxyUrl) && (
                <span className="text-xs text-warning" data-testid="proxy-mask-warning">
                  This URL hides stored credentials (***). If you edit anything, re-type the whole URL
                  including the real password — a partially edited URL saves the asterisks literally.
                </span>
              )}
              <span className="text-xs text-muted-foreground">
                Empty = follow the global HTTP proxy
                <SettingHint text="A non-empty URL routes all of this provider's traffic strictly through it and overrides the global proxy entirely — the global HTTP proxy setting and its bypass list no longer apply to this provider. Empty follows the global proxy (Settings → General → HTTP Proxy) with its bypass list. A configured URL is stored masked: its credentials never leave the app." />
              </span>
            </div>

            {/* TLS verification override — compatible providers only
                (ADR-054). A plain, non-collapsible block: the pin itself is
                the switch, so an empty field already means "standard
                verification" and a nested collapse would only hide the Get
                button behind an extra click. The pin applies to proxied
                connections too: the Get probe dials this provider's
                effective path (draft proxy override, else the persisted one,
                else the global posture), so the fingerprint it reports is
                what a working request verifies against. */}
            {showTLSSection && (
              <div className="flex flex-col gap-2">
                <span className="text-sm font-semibold">Pin TLS certificate</span>
                <div className="flex items-center gap-2">
                  <Input
                    placeholder="base64(SHA-256(SPKI DER)) pin"
                    value={config?.tls_fingerprint ?? ''}
                    onChange={(e) => onConfigChange({ tls_fingerprint: e.target.value })}
                    className="h-9 text-sm flex-1 font-mono"
                  />
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={handleGetFingerprint}
                    disabled={fpLoading || !config?.base_url}
                    title={
                      config?.base_url
                        ? 'Connect and read the fingerprint the server currently presents'
                        : 'Set a base URL first'
                    }
                  >
                    {fpLoading ? <Loader2 className="h-4 w-4 animate-spin" /> : 'Get'}
                  </Button>
                </div>
                <span className="text-xs text-muted-foreground">
                  Controls which TLS certificate this provider accepts
                  <SettingHint text="Empty means standard certificate verification. A pinned fingerprint (base64(SHA-256(SPKI DER))) accepts only the certificate with that public key and survives certificate renewal that reuses the key pair. Get reads whatever the server presents right now, dialing through this provider's effective proxy path." />
                </span>
                {fpError && <span className="text-xs text-destructive">{fpError}</span>}
              </div>
            )}
          </div>
        </CollapsibleContent>
      </Collapsible>
    </>
  )
}
