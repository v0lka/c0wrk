import { useState, useMemo, useCallback, useEffect } from 'react'
import { useLLMConfig } from './useLLMConfig'
import { Plus, Sparkles, X } from 'lucide-react'
import {
  PROVIDER_LABELS,
  PROVIDER_SECTIONS,
  instanceLabel,
  isCompatibleSection,
  type FixedProviderKey,
  type ProviderSection,
} from '@/lib/llm-providers'
import { useExperimentalStore } from '@/stores/experimentalStore'
import type { ModelRef } from '@/lib/modelId'
import { Input } from '@/components/ui/input'
import { Button } from '@/components/ui/button'
import { Combobox } from '@/components/ui/combobox'
import { ModelPickerMenu } from '@/components/ui/ModelPickerMenu'
import { FixedProviderForms } from './providers/FixedProviderForms'
import { CompatibleProviderGroup } from './providers/CompatibleProviderGroup'
import { ServiceModelsSettings } from './ServiceModelsSettings'
import { SettingHint } from './SettingHint'
import { useSettingsSearch } from './search/SettingsSearchContext'
import { HighlightedText } from './search/HighlightedText'

// ---------------------------------------------------------------------------
// Provider name validation
// ---------------------------------------------------------------------------

// Names a compatible provider may never take: a record under a typed
// family's id would be shadowed by the typed instance of the same name the
// moment one exists (typed beats compatible), so the family id stays
// reserved for COMPATIBLE adds — except `kimi`: a compatible record named
// kimi is the documented legacy shape (a pre-rename Kimi lived in
// openai_compatible), so it may be created and is shadowed like any other
// name clash. Typed instances may legitimately carry their own family's id
// (the legacy migrated record does exactly that). The retired local model's
// `embedded` key is NOT reserved any more (ADR-163) — a provider under it is
// an ordinary compatible provider.
const RESERVED_NAMES = new Set<string>(['anthropic', 'chatgpt'])

/** Regex: must start with a letter, then letters / digits / underscores / hyphens. */
const PROVIDER_NAME_RE = /^[a-zA-Z][a-zA-Z0-9_-]*$/

/**
 * Display label of every provider section: the add-form's Type entries and
 * the "New <label> provider" heading. The typed families reuse the family
 * labels; the compatible sections carry their transport label (the values
 * the former in-form "API type" dropdown offered — that choice is now part
 * of the section).
 */
const SECTION_LABELS: Record<ProviderSection, string> = {
  anthropic: PROVIDER_LABELS.anthropic,
  chatgpt: PROVIDER_LABELS.chatgpt,
  kimi: PROVIDER_LABELS.kimi,
  openai_compatible: 'OpenAI-compatible',
  anthropic_compatible: 'Anthropic-compatible',
}

interface AddFormErrors {
  name?: string
  baseUrl?: string
}

function validateProviderName(
  name: string,
  existingNames: Set<string>,
  reserved: boolean,
): string | null {
  const trimmed = name.trim()
  if (!trimmed) return 'Name is required.'
  if (reserved && RESERVED_NAMES.has(trimmed)) return `"${trimmed}" is a reserved name.`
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
  onLLMLoadStateChange,
  onSaveErrorChange,
  onSaveControls,
}: {
  onSettingsSaved?: () => void
  onDefaultModelChange?: (model: string) => void
  /** Close-gate input for SettingsModal: 'pending' until the config load
   *  settles, 'loaded' on success, 'failed' when it could not be loaded (the
   *  draft default is then unknown, not empty). */
  onLLMLoadStateChange?: (state: 'pending' | 'loaded' | 'failed') => void
  /** Reports the last failed save's backend message (null after a
   *  successful save) so the host's close gate can warn before an
   *  unsaved-draft discard. */
  onSaveErrorChange?: (message: string | null) => void
  /** Hands the host a synchronous discard handle (the explicit-discard
   *  close must cancel the retained/queued save snapshot and arm the
   *  discard flag in the same commit, not race the dialog's
   *  exit-animation unmount); revoked with null on unmount. */
  onSaveControls?: (controls: { beginDiscard: () => void } | null) => void
}) {
  const {
    defaultModel,
    providerConfigs,
    autoRetryMaxSeconds,
    providerGroups,
    serviceModels,
    isLoading,
    beginDiscard,
    flushPendingSave,
    setDefaultModel,
    updateProviderConfig,
    toggleModel,
    addProvider,
    deleteProvider,
    setServiceModel,
  } = useLLMConfig(onSettingsSaved, onDefaultModelChange, onSaveErrorChange)

  const [expandedProviders, setExpandedProviders] = useState<Set<string>>(new Set())

  // Hand the host a synchronous discard handle (cancels the retained/queued
  // save snapshot and arms the discard flag so the exit-animation window
  // cannot re-persist a discarded change — all in the same commit as the
  // discard click, not racing the dialog's exit-animation unmount); revoke
  // on unmount — the snapshot is gone with this component.
  useEffect(() => {
    onSaveControls?.({ beginDiscard })
    return () => onSaveControls?.(null)
  }, [onSaveControls, beginDiscard])

  // Identity-stable: the auth flow's `api` memo keys on this callback, so a
  // fresh closure per render would re-run the status RPC and re-arm the
  // auth-state subscription on every keystroke that re-renders this panel.
  const flushBeforeSignIn = useCallback(async () => {
    // A flush cancelled by the default-validity gate must not let the
    // sign-in proceed against the stale persisted config (a freshly added
    // instance would be unknown to the backend); surface the gate honestly
    // in the auth section's error state instead. A REJECTED flush (failed
    // save) aborts too, but without re-reporting the failure — the host's
    // banner already carries it from the save choke point.
    const flushed = await flushPendingSave().catch(() => 'failed')
    if (flushed === 'failed') {
      throw new Error('The provider configuration save failed — resolve the error banner above before signing in')
    }
    if (flushed === 'held') {
      throw new Error('Unsaved provider changes need a valid default model before sign-in — pick an enabled model first')
    }
  }, [flushPendingSave])

  // Derived load state for the host's close gate (see onLLMLoadStateChange).
  const llmLoadState = isLoading ? 'pending' : autoRetryMaxSeconds === undefined ? 'failed' : 'loaded'
  useEffect(() => {
    onLLMLoadStateChange?.(llmLoadState)
  }, [llmLoadState, onLLMLoadStateChange])

  // The experimental switch gates the service-model block below. Read
  // reactively so flipping the switch in Settings hides/reveals within the
  // same session without a reload (the same contract as the E2S gate).
  const experimentalEnabled = useExperimentalStore((s) => s.enabled)

  // Settings search: each section gates on its corpus unit. The add-provider
  // form carries no unit (the corpus indexes no creation action), so it stays
  // outside the gating like the About tab's brand blocks. Outside the modal's
  // search provider the predicate is a constant true, so a bare render keeps
  // every section.
  const { matchesUnit } = useSettingsSearch()

  // --- Add-provider form state -------------------------------------------
  // `null` = closed; otherwise the Type — the section the new provider lands
  // in ('openai_compatible' is the default). A typed family creates a named
  // instance of itself; a compatible section fixes the transport with the
  // section (the former in-form "API type" choice).
  const [addFormSection, setAddFormSection] = useState<ProviderSection | null>(null)
  const [addFormName, setAddFormName] = useState('')
  const [addFormBaseUrl, setAddFormBaseUrl] = useState('')
  const [addFormErrors, setAddFormErrors] = useState<AddFormErrors>({})

  // True while the selected Type is one of the two compatible sections —
  // the only sections with a base URL, a TLS pin and the fixed-name
  // reservation.
  const compatibleSection = addFormSection !== null && isCompatibleSection(addFormSection)

  const resetAddForm = useCallback(() => {
    setAddFormSection(null)
    setAddFormName('')
    setAddFormBaseUrl('')
    setAddFormErrors({})
  }, [])

  const openAddForm = useCallback(() => {
    setAddFormSection('openai_compatible')
    setAddFormName('')
    setAddFormBaseUrl('')
    setAddFormErrors({})
  }, [])

  // Uniqueness runs over the FLAT namespace of all instances — typed
  // instances and compatible providers share one name space (the backend's
  // ValidateProviderInstanceNames enforces the same rule).
  const allInstanceNames = useMemo(
    () => new Set(Object.keys(providerConfigs)),
    [providerConfigs],
  )

  const handleAddProvider = useCallback(() => {
    if (addFormSection === null) return
    const nameErr = validateProviderName(addFormName, allInstanceNames, compatibleSection)
    const errors: AddFormErrors = {}
    if (nameErr) errors.name = nameErr
    // A compatible provider's key is optional, its base URL is not: an
    // empty-URL record would persist unusable (Fetch gated, nothing to
    // dial), so the add form refuses it up front. Typed families talk to
    // their vendor endpoints and carry no URL at all.
    if (compatibleSection && !addFormBaseUrl.trim()) {
      errors.baseUrl = 'A base URL is required for compatible providers (for example http://localhost:11434/v1)'
    }
    setAddFormErrors(errors)
    if (Object.keys(errors).length > 0) return

    const name = addFormName.trim()
    addProvider(name, {
      // Creation fixes only type + name (+ the base URL for a compatible
      // section) — how the provider authenticates is chosen afterwards in
      // its accordion (subscription / OAuth vs API key), so a new provider
      // starts with no key at all.
      api_key: '',
      base_url: compatibleSection ? addFormBaseUrl : '',
      models: [],
      section: addFormSection,
      // A new provider starts with standard CA verification; the pin is set
      // afterwards in its accordion (ADR-054).
      tls_fingerprint: '',
      // No proxy override yet: null = untouched, so the first save carries
      // the null keep sentinel and the provider follows the global posture
      // until the user commits a URL (ADR-180).
      proxy_url: null,
    })
    // Expand the new provider immediately.
    setExpandedProviders((prev) => new Set(prev).add(name))
    resetAddForm()
  }, [
    addFormSection,
    compatibleSection,
    addFormName,
    addFormBaseUrl,
    allInstanceNames,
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
        // Typed instances group under their instance label (bare account
        // name; the legacy family-named instance reads as the family
        // label); compatible entries keep their config key.
        const family: FixedProviderKey | undefined =
          cfg.section === 'anthropic' || cfg.section === 'chatgpt' || cfg.section === 'kimi'
            ? cfg.section
            : undefined
        const label = family ? instanceLabel(family, p) : undefined
        for (const m of cfg.models) {
          result.push({ name: m, provider: p, providerLabel: label })
        }
      }
    }
    return result
  }, [providerConfigs])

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

      {/* Service-model overrides (ADR-131) — gated by the experimental switch.
          Honest end-to-end: while the switch is off the backend adapter drops
          llm.service_models from every BuilderConfig, so a block rendered then
          would advertise pins that resolve nothing. The pins are part of the
          useLLMConfig draft, so edits save through the standard debounced
          full-form save. Carries the same corpus-side experimental gate. */}
      {experimentalEnabled && matchesUnit('llm:service-models') && (
        <ServiceModelsSettings
          models={allEnabledModels}
          defaultModel={defaultModel}
          value={serviceModels}
          onChange={setServiceModel}
        />
      )}

      {/* Add-provider action — one button for all five sections, kept above
          the accordions it creates so the "add a provider" action still sits
          with the model selection rather than at the very bottom of the
          section. The form's Type dropdown picks the section: a typed family
          adds a NAMED instance of itself, a compatible section fixes the
          transport along with the section. No corpus units: creation stays
          reachable under any query. */}
      {/* While the form is closed the block IS the button row (the placement
          contract: the block sits directly after the service-models block
          and directly before the provider groups). */}
      <div className={addFormSection !== null ? 'flex flex-col gap-3' : 'flex flex-wrap gap-2'}>
        {!addFormSection && (
          <Button
            variant="outline"
            size="sm"
            className="gap-2"
            onClick={openAddForm}
          >
            <Plus className="h-4 w-4" />
            Add Provider
          </Button>
        )}

        {addFormSection !== null && (
          <div className="rounded-lg border p-4">
            <div className="mb-3 flex items-center justify-between">
              <h4 className="text-sm font-medium">
                {`New ${SECTION_LABELS[addFormSection]} provider`}
              </h4>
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
              {/* Type — first field, above every other input: the section the
                  new provider lands in. A typed family's endpoint family IS
                  its section; a compatible section speaks its transport (the
                  former in-form "API type" choice is folded in here). */}
              <div className="flex flex-col gap-1">
                <label className="text-xs text-muted-foreground">Type</label>
                <Combobox
                  ariaLabel="Type"
                  value={addFormSection}
                  onChange={(v) => {
                    setAddFormSection(v as ProviderSection)
                    // Field set and validation rules are section-dependent
                    // (base URL requirement, reserved-name rule), so a Type
                    // switch drops the previous section's stale errors.
                    setAddFormErrors({})
                  }}
                  options={PROVIDER_SECTIONS.map((s) => ({ value: s, label: SECTION_LABELS[s] }))}
                />
              </div>

              {/* Name */}
              <div className="flex flex-col gap-1">
                <label className="text-xs text-muted-foreground">Name</label>
                <Input
                  placeholder={compatibleSection ? 'e.g. deepseek' : 'e.g. work'}
                  value={addFormName}
                  onChange={(e) => setAddFormName(e.target.value)}
                  className="h-9 text-sm"
                />
                {addFormErrors.name && (
                  <span className="text-xs text-destructive">{addFormErrors.name}</span>
                )}
              </div>

              {/* Base URL — compatible sections only; typed families talk
                  to their vendor endpoints. */}
              {compatibleSection && (
                <div className="flex flex-col gap-1">
                  <label className="text-xs text-muted-foreground">Base URL</label>
                  <Input
                    placeholder={addFormSection === 'anthropic_compatible' ? 'https://my-anthropic-proxy.example.com' : 'http://localhost:1234'}
                    value={addFormBaseUrl}
                    onChange={(e) => setAddFormBaseUrl(e.target.value)}
                    className="h-9 text-sm"
                  />
                  {addFormErrors.baseUrl && (
                    <span className="text-xs text-destructive">{addFormErrors.baseUrl}</span>
                  )}
                </div>
              )}

              {/* No API Key field: creation fixes only type + name — how the
                  provider authenticates (subscription / OAuth vs API key)
                  is configured afterwards in its accordion. */}

              {/* Actions */}
              <div className="flex items-center gap-2 pt-1">
                <Button
                  size="sm"
                  title="Add Provider"
                  onClick={handleAddProvider}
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

      {/* Typed provider groups — one accordion per named instance of each
          family's config map. The per-instance subscription (oauth) wiring
          lives in FixedProviderForms; an empty family renders no group here
          (its Add button above is the creation affordance). */}
      <FixedProviderForms
        providerConfigs={providerConfigs}
        expandedProviders={expandedProviders}
        onToggle={toggleExpanded}
        onConfigChange={updateProviderConfig}
        onToggleModel={toggleModel}
        onDelete={deleteProvider}
        defaultModel={defaultModel}
        autoRetryMaxSeconds={autoRetryMaxSeconds}
        beforeSignIn={flushBeforeSignIn}
      />

      {/* Compatible provider groups — each transport type gathered under one
          heading; an accordion's label is just the provider name. An empty
          group (no providers of that transport yet) renders no heading. The
          group heading is its corpus unit's title, so the whole group gates
          on the unit. */}
      {matchesUnit('llm:openai-compatible-providers') && (
        <CompatibleProviderGroup
          heading="OpenAI-compatible providers"
          providerNames={new Set(providerGroups.openai_compatible)}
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
          providerNames={new Set(providerGroups.anthropic_compatible)}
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
