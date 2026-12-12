import { useState, useMemo, useCallback } from 'react'
import { useLLMConfig } from './useLLMConfig'
import { Plus, Sparkles, X } from 'lucide-react'
import { excludeEmbeddedModel, EMBEDDED_PROVIDER_NAME, FIXED_PROVIDERS } from '@/lib/llm-providers'
import { useExperimentalStore } from '@/stores/experimentalStore'
import type { ModelRef } from '@/lib/modelId'
import { Input } from '@/components/ui/input'
import { Button } from '@/components/ui/button'
import { Combobox } from '@/components/ui/combobox'
import { ModelPickerMenu } from '@/components/ui/ModelPickerMenu'
import { FixedProviderForms } from './providers/FixedProviderForms'
import { CompatibleProviderGroup } from './providers/CompatibleProviderGroup'
import { EmbeddedLLMSettings } from './EmbeddedLLMSettings'
import { ServiceModelsSettings } from './ServiceModelsSettings'
import { SettingHint } from './SettingHint'
import { useSettingsSearch } from './search/SettingsSearchContext'
import { HighlightedText } from './search/HighlightedText'

// ---------------------------------------------------------------------------
// Provider name validation
// ---------------------------------------------------------------------------

// Names a user-created compatible provider may never take. The fixed providers
// own their top-level config keys, and `embedded` is the backend-owned key the
// installed local model is generated under — reserving it statically (rather
// than deriving it from the loaded provider sets) is what keeps the name
// rejected while the model is NOT installed, when no `embedded` record exists
// to collide with and a later SyncEmbeddedProvider would silently delete the
// user's provider.
const RESERVED_NAMES = new Set<string>([...FIXED_PROVIDERS, EMBEDDED_PROVIDER_NAME])

/** Regex: must start with a letter, then letters / digits / underscores / hyphens. */
const PROVIDER_NAME_RE = /^[a-zA-Z][a-zA-Z0-9_-]*$/

interface AddFormErrors {
  name?: string
  baseUrl?: string
  apiKey?: string
}

function validateProviderName(
  name: string,
  existingNames: Set<string>,
): string | null {
  const trimmed = name.trim()
  if (!trimmed) return 'Name is required.'
  if (RESERVED_NAMES.has(trimmed)) return `"${trimmed}" is a reserved name.`
  if (existingNames.has(trimmed)) return `A provider named "${trimmed}" already exists.`
  if (!PROVIDER_NAME_RE.test(trimmed)) {
    return 'Name must start with a letter and contain only a-z, A-Z, 0-9, _, -.'
  }
  return null
}

// ---------------------------------------------------------------------------
// Main component
// ---------------------------------------------------------------------------

export function LLMSettings({
  onSettingsSaved,
  onDefaultModelChange,
}: {
  onSettingsSaved?: () => void
  onDefaultModelChange?: (model: string) => void
}) {
  const {
    defaultModel,
    providerConfigs,
    autoRetryMaxSeconds,
    openaiCompatibleProviderNames,
    anthropicCompatibleProviderNames,
    serviceModels,
    isLoading,
    flushPendingSave,
    setDefaultModel,
    updateProviderConfig,
    toggleModel,
    addProvider,
    deleteProvider,
    setServiceModel,
  } = useLLMConfig(onSettingsSaved, onDefaultModelChange)

  const [expandedProviders, setExpandedProviders] = useState<Set<string>>(new Set())

  // The experimental switch is the embedded local model's frontend
  // availability gate: it hides the EmbeddedLLMSettings block below and drops
  // the model's entries from the default-model picker. Read reactively so
  // flipping the switch in Settings hides/reveals within the same session
  // without a reload (the same contract as the E2S gate).
  const experimentalEnabled = useExperimentalStore((s) => s.enabled)

  // Settings search: each section gates on its corpus unit. The add-provider
  // form carries no unit (the corpus indexes no creation action), so it stays
  // outside the gating like the About tab's brand blocks. Outside the modal's
  // search provider the predicate is a constant true, so a bare render keeps
  // every section.
  const { matchesUnit } = useSettingsSearch()

  // --- Add-provider form state -------------------------------------------
  const [showAddForm, setShowAddForm] = useState(false)
  const [addFormName, setAddFormName] = useState('')
  const [addFormBaseUrl, setAddFormBaseUrl] = useState('')
  const [addFormApiKey, setAddFormApiKey] = useState('')
  // Transport type for the new compatible provider: 'openai' (default) or 'anthropic'.
  const [addFormType, setAddFormType] = useState<'openai' | 'anthropic'>('openai')
  const [addFormErrors, setAddFormErrors] = useState<AddFormErrors>({})
  const [addFormSubmitting, setAddFormSubmitting] = useState(false)

  const resetAddForm = useCallback(() => {
    setShowAddForm(false)
    setAddFormName('')
    setAddFormBaseUrl('')
    setAddFormApiKey('')
    setAddFormType('openai')
    setAddFormErrors({})
  }, [])

  // All compatible provider names (both transports) for uniqueness validation.
  const allCompatibleNames = useMemo(
    () => new Set([...openaiCompatibleProviderNames, ...anthropicCompatibleProviderNames]),
    [openaiCompatibleProviderNames, anthropicCompatibleProviderNames],
  )

  const handleAddProvider = useCallback(() => {
    const nameErr = validateProviderName(addFormName, allCompatibleNames)
    const errors: AddFormErrors = {}
    if (nameErr) errors.name = nameErr
    setAddFormErrors(errors)
    if (Object.keys(errors).length > 0) return

    setAddFormSubmitting(true)
    const name = addFormName.trim()
    addProvider(name, {
      api_key: addFormApiKey,
      base_url: addFormBaseUrl,
      models: [],
      type: addFormType,
      // A new provider starts with standard CA verification; the pin is set
      // afterwards in its accordion (ADR-054).
      tls_fingerprint: '',
    })
    // Expand the new provider immediately.
    setExpandedProviders((prev) => new Set(prev).add(name))
    resetAddForm()
    setAddFormSubmitting(false)
  }, [
    addFormName,
    addFormBaseUrl,
    addFormApiKey,
    addFormType,
    allCompatibleNames,
    addProvider,
    resetAddForm,
  ])

  // --- Accordion helpers -------------------------------------------------
  const toggleExpanded = (provider: string) => {
    setExpandedProviders((prev) => {
      const next = new Set(prev)
      if (next.has(provider)) next.delete(provider)
      else next.add(provider)
      return next
    })
  }

  // All enabled models across all providers for the global default picker,
  // built from the DRAFT provider configs so a just-toggled model is
  // immediately selectable (or droppable) without saving first. Each entry
  // carries its composite "provider/name" selector (the value sent to the
  // backend) plus the bare name shown to the user.
  const allEnabledModels = useMemo(() => {
    const result: ModelRef[] = []
    for (const p of Object.keys(providerConfigs)) {
      const cfg = providerConfigs[p]
      if (cfg) {
        for (const m of cfg.models) {
          result.push({ name: m, provider: p })
        }
      }
    }
    // The experimental gate drops the backend-generated `embedded` record's
    // models from the picker while the switch is off (the draft still carries
    // the record whenever the local model is installed).
    return excludeEmbeddedModel(result, experimentalEnabled)
  }, [providerConfigs, experimentalEnabled])

  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-8">
        <span className="text-sm text-muted-foreground">Loading LLM settings...</span>
      </div>
    )
  }

  // The server-published auto-retry bound (llm.auto_retry_max_seconds) is a
  // REQUIRED config field (ADR-065) — there is no compiled-in fallback, so
  // the provider forms (whose interval input clamps against it) must not run
  // against an unknown bound. Reaching this state means the load FAILED the
  // contract check (the error is logged in useLLMConfig); the forms stay
  // gated and the user retries by reopening the dialog. Cannot happen
  // against a healthy backend (the field always serializes).
  if (autoRetryMaxSeconds === undefined) {
    return (
      <div className="flex items-center justify-center py-8">
        <span className="text-sm text-destructive">
          LLM settings failed to load completely (missing auto-retry bound) — reopen the settings dialog to retry.
        </span>
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-6">
      {/* Global Default Model */}
      {matchesUnit('llm:default-model') && (
        <div className="flex flex-col gap-2">
          <label className="flex items-center gap-2 text-sm font-medium">
            <Sparkles className="h-4 w-4 text-muted-foreground" />
            <HighlightedText text="Default Model" />
          </label>
          <ModelPickerMenu
            ariaLabel="Default model"
            models={allEnabledModels}
            defaultModel={defaultModel}
            loaded={!isLoading}
            value={defaultModel}
            onSelect={(id) => { if (id) setDefaultModel(id) }}
            // A "use the default" entry would be self-referential here — this
            // picker IS the default. An empty selection stays surfaced by the
            // warning below until a concrete model is picked.
            hideDefaultOption
            menuHeading="Default model"
            className="w-full h-9 text-sm px-3 max-w-none"
          />
          <p className="text-xs text-muted-foreground">
            <HighlightedText text="Used for every request without a per-message model override" />
            <SettingHint text="Requests that pick no specific model run on this one; it must be enabled in at least one provider below." />
          </p>
          {!defaultModel && (
            <p className="text-xs text-destructive" role="alert">
              Choose a default model to save your provider changes.
            </p>
          )}
        </div>
      )}

      {/* Embedded LLM — the pinned local model's whole lifecycle (install,
          per-component progress, remove, load/unload, auto unload) inside a
          collapsed-by-default collapsible shell. It LEADS the provider
          section: running fully local is the primary offering, so the block
          sits directly under the default-model field. Gated by the
          experimental switch (frontend-only gate): with the switch off the
          block is not mounted and the model's entries stay out of the
          default-model picker above. The search unit is DOUBLE-gated — the
          corpus marks it experimental too, so a query cannot reach it while
          the switch is off, and the render gate here keeps the section
          hidden even when a stale match slips through. */}
      {experimentalEnabled && matchesUnit('llm:embedded-llm') && <EmbeddedLLMSettings />}

      {/* Service-model overrides (ADR-131) — the SAME experimental gate as the
          embedded block above. Honest end-to-end: while the switch is off the
          backend adapter drops llm.service_models from every BuilderConfig,
          so a block rendered then would advertise pins that resolve nothing.
          The pins are part of the useLLMConfig draft, so edits save through
          the standard debounced full-form save. Carries the same corpus-side
          experimental gate as the embedded unit. */}
      {experimentalEnabled && matchesUnit('llm:service-models') && (
        <ServiceModelsSettings
          models={allEnabledModels}
          defaultModel={defaultModel}
          value={serviceModels}
          onChange={setServiceModel}
        />
      )}

      {/* Add compatible provider — kept BELOW the Embedded block (and above the
          accordions it creates) so the "add a remote endpoint" action still
          sits with the model selection rather than at the very bottom of the
          section. */}
      <div className="flex flex-col gap-3">
        {!showAddForm && (
          <Button
            variant="outline"
            size="sm"
            className="self-start gap-2"
            onClick={() => setShowAddForm(true)}
          >
            <Plus className="h-4 w-4" />
            Add compatible provider
          </Button>
        )}

        {showAddForm && (
          <div className="rounded-lg border p-4">
            <div className="mb-3 flex items-center justify-between">
              <h4 className="text-sm font-medium">New compatible provider</h4>
              <Button
                variant="ghost"
                size="icon"
                className="h-7 w-7"
                title="Cancel"
                onClick={resetAddForm}
              >
                <X className="h-4 w-4" />
              </Button>
            </div>

            <div className="flex flex-col gap-3">
              {/* Transport type */}
              <div className="flex flex-col gap-1">
                <label className="text-xs text-muted-foreground">API type</label>
                <Combobox
                  ariaLabel="API type"
                  value={addFormType}
                  onChange={(v) => setAddFormType(v as 'openai' | 'anthropic')}
                  options={[
                    { value: 'openai', label: 'OpenAI-compatible' },
                    { value: 'anthropic', label: 'Anthropic-compatible' },
                  ]}
                />
                <p className="text-xs text-muted-foreground">
                  Choose the API protocol spoken by the custom endpoint
                </p>
              </div>

              {/* Name */}
              <div className="flex flex-col gap-1">
                <label className="text-xs text-muted-foreground">Name</label>
                <Input
                  placeholder="e.g. deepseek"
                  value={addFormName}
                  onChange={(e) => setAddFormName(e.target.value)}
                  className="h-9 text-sm"
                />
                {addFormErrors.name && (
                  <span className="text-xs text-destructive">{addFormErrors.name}</span>
                )}
              </div>

              {/* Base URL */}
              <div className="flex flex-col gap-1">
                <label className="text-xs text-muted-foreground">Base URL</label>
                <Input
                  placeholder={addFormType === 'anthropic' ? 'https://my-anthropic-proxy.example.com' : 'http://localhost:1234'}
                  value={addFormBaseUrl}
                  onChange={(e) => setAddFormBaseUrl(e.target.value)}
                  className="h-9 text-sm"
                />
              </div>

              {/* API Key */}
              <div className="flex flex-col gap-1">
                <label className="text-xs text-muted-foreground">API Key</label>
                <Input
                  type={addFormApiKey.startsWith('${') ? 'text' : 'password'}
                  placeholder="Enter API key (optional for local servers)"
                  value={addFormApiKey}
                  onChange={(e) => setAddFormApiKey(e.target.value)}
                  className="h-9 text-sm"
                />
              </div>

              {/* Actions */}
              <div className="flex items-center gap-2 pt-1">
                <Button
                  size="sm"
                  title="Add Provider"
                  onClick={handleAddProvider}
                  disabled={addFormSubmitting}
                >
                  Add Provider
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={resetAddForm}
                >
                  Cancel
                </Button>
              </div>
            </div>
          </div>
        )}
      </div>

      {/* Fixed Provider Accordions */}
      <FixedProviderForms
        providerConfigs={providerConfigs}
        expandedProviders={expandedProviders}
        onToggle={toggleExpanded}
        onConfigChange={updateProviderConfig}
        onToggleModel={toggleModel}
        defaultModel={defaultModel}
        autoRetryMaxSeconds={autoRetryMaxSeconds}
        beforeSignIn={flushPendingSave}
      />

      {/* Compatible provider groups — each transport type gathered under one
          heading; an accordion's label is just the provider name. An empty
          group (no providers of that transport yet) renders no heading. The
          group heading is its corpus unit's title, so the whole group gates
          on the unit. */}
      {matchesUnit('llm:openai-compatible-providers') && (
        <CompatibleProviderGroup
          heading="OpenAI-compatible providers"
          providerNames={openaiCompatibleProviderNames}
          providerConfigs={providerConfigs}
          expandedProviders={expandedProviders}
          onToggle={toggleExpanded}
          onConfigChange={updateProviderConfig}
          onToggleModel={toggleModel}
          onDelete={deleteProvider}
          defaultModel={defaultModel}
          autoRetryMaxSeconds={autoRetryMaxSeconds}
        />
      )}

      {matchesUnit('llm:anthropic-compatible-providers') && (
        <CompatibleProviderGroup
          heading="Anthropic-compatible providers"
          providerNames={anthropicCompatibleProviderNames}
          providerConfigs={providerConfigs}
          expandedProviders={expandedProviders}
          onToggle={toggleExpanded}
          onConfigChange={updateProviderConfig}
          onToggleModel={toggleModel}
          onDelete={deleteProvider}
          defaultModel={defaultModel}
          autoRetryMaxSeconds={autoRetryMaxSeconds}
        />
      )}
    </div>
  )
}
