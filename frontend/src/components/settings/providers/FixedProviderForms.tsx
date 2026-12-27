import { ProviderAccordion } from './ProviderAccordion'
import type { ProviderConfig } from '@/lib/llm-providers'
import { ChatGPTAuthSection } from './ChatGPTAuthSection'
import { KimiAuthSection } from './KimiAuthSection'
import { useChatGPTModelPreset } from '../useChatGPTModelPreset'
import { useKimiModelPreset } from '../useKimiModelPreset'
import {
  FIXED_PROVIDERS,
  PROVIDER_LABELS,
  instanceLabel,
  instanceNamesOfSection,
} from '@/lib/llm-providers'
import { useSettingsSearch } from '../search/SettingsSearchContext'
import { HighlightedText } from '../search/HighlightedText'

interface FixedProviderFormProps {
  providerConfigs: Record<string, ProviderConfig>
  expandedProviders: Set<string>
  onToggle: (provider: string) => void
  onConfigChange: (provider: string, updates: Partial<{ api_key: string; base_url: string; tls_fingerprint: string; auto_retry_seconds?: number; auth_mode?: 'api_key' | 'oauth'; auth_region?: 'global' | 'mainland_cn' }>) => void
  onToggleModel: (provider: string, model: string) => void
  onDelete: (provider: string) => void
  defaultModel: string
  autoRetryMaxSeconds: number
  /** flushPendingSave: awaited before an OAuth browser flow starts and
   *  before Kimi's region-triggered/manual live model fetches, so a drafted
   *  region or mode change reaches the backend before the fetch. */
  beforeSignIn?: () => Promise<void>
}

/** Everything a typed instance's accordion needs except the per-family
 *  subscription wiring. */
interface InstanceProps extends Omit<FixedProviderFormProps, 'providerConfigs'> {
  name: string
  config: ProviderConfig
  providerConfigs: Record<string, ProviderConfig>
}

/** Per-instance hooks must live in a component of their own — a family can
 *  carry any number of instances, so hooks must never be called in a loop. */
function ChatGPTInstance(props: InstanceProps) {
  const { name, config, onConfigChange, onToggleModel, onToggle, onDelete } = props
  const isOAuth = config.auth_mode === 'oauth'
  const models = useChatGPTModelPreset(isOAuth, name)
  return (
    <ProviderAccordion
      provider={name}
      label={instanceLabel('chatgpt', name)}
      config={config}
      isExpanded={props.expandedProviders.has(name)}
      onToggle={() => onToggle(name)}
      onConfigChange={(updates) => onConfigChange(name, updates)}
      onToggleModel={(model) => onToggleModel(name, model)}
      onDelete={() => onDelete(name)}
      defaultModel={props.defaultModel}
      providerConfigs={props.providerConfigs}
      autoRetryMaxSeconds={props.autoRetryMaxSeconds}
      authSection={
        <ChatGPTAuthSection
          instance={name}
          authMode={config.auth_mode ?? 'api_key'}
          onAuthModeChange={(mode) => onConfigChange(name, { auth_mode: mode })}
          beforeSignIn={props.beforeSignIn}
        />
      }
      subscription={
        isOAuth
          ? {
              models: models.models,
              source: models.source,
              fetch: {
                loading: models.loading,
                error: models.error,
                onRefresh: models.refresh,
              },
              providerLabel: PROVIDER_LABELS.chatgpt,
              liveCatalog: true,
            }
          : undefined
      }
    />
  )
}

function KimiInstance(props: InstanceProps) {
  const { name, config, onConfigChange, onToggleModel, onToggle, onDelete } = props
  const isOAuth = config.auth_mode === 'oauth'
  const region = config.auth_region ?? 'global'
  const models = useKimiModelPreset(isOAuth, region, name, props.beforeSignIn)
  return (
    <ProviderAccordion
      provider={name}
      label={instanceLabel('kimi', name)}
      config={config}
      isExpanded={props.expandedProviders.has(name)}
      onToggle={() => onToggle(name)}
      onConfigChange={(updates) => onConfigChange(name, updates)}
      onToggleModel={(model) => onToggleModel(name, model)}
      onDelete={() => onDelete(name)}
      defaultModel={props.defaultModel}
      providerConfigs={props.providerConfigs}
      autoRetryMaxSeconds={props.autoRetryMaxSeconds}
      authSection={
        <KimiAuthSection
          instance={name}
          authMode={config.auth_mode ?? 'api_key'}
          onAuthModeChange={(mode) => onConfigChange(name, { auth_mode: mode })}
          authRegion={region}
          onAuthRegionChange={(r) => onConfigChange(name, { auth_region: r })}
          beforeSignIn={props.beforeSignIn}
        />
      }
      subscription={
        isOAuth
          ? {
              models: models.models,
              source: models.source,
              fetch: {
                loading: models.loading,
                error: models.error,
                onRefresh: models.refresh,
              },
              providerLabel: PROVIDER_LABELS.kimi,
              liveCatalog: true,
            }
          : undefined
      }
    />
  )
}

function AnthropicInstance(props: InstanceProps) {
  const { name, config, onConfigChange, onToggleModel, onToggle, onDelete } = props
  return (
    <ProviderAccordion
      provider={name}
      label={instanceLabel('anthropic', name)}
      config={config}
      isExpanded={props.expandedProviders.has(name)}
      onToggle={() => onToggle(name)}
      onConfigChange={(updates) => onConfigChange(name, updates)}
      onToggleModel={(model) => onToggleModel(name, model)}
      onDelete={() => onDelete(name)}
      defaultModel={props.defaultModel}
      providerConfigs={props.providerConfigs}
      autoRetryMaxSeconds={props.autoRetryMaxSeconds}
    />
  )
}

/** instanceLabel lives in @/lib/llm-providers (shared with the model
 *  pickers' group headers — same bare-instance-name convention). */

/**
 * The typed families (anthropic / chatgpt / kimi), one accordion per
 * INSTANCE of each family's config map. An empty family renders no heading
 * — its "Add <label> provider" button (in LLMSettings, always reachable)
 * is the creation affordance. A query that names another family hides the
 * whole group: each family is its own corpus unit (llm:provider-<family>).
 */
export function FixedProviderForms({
  providerConfigs,
  expandedProviders,
  onToggle,
  onConfigChange,
  onToggleModel,
  onDelete,
  defaultModel,
  autoRetryMaxSeconds,
  beforeSignIn,
}: FixedProviderFormProps) {
  // Settings search: each typed family's group gates on its corpus unit;
  // outside the modal's search provider the predicate is a constant true,
  // so a bare render keeps every group.
  const { matchesUnit } = useSettingsSearch()

  return (
    <>
      {FIXED_PROVIDERS.map((family) => {
        const names = instanceNamesOfSection(providerConfigs, family)
        if (names.length === 0) return null
        if (!matchesUnit(`llm:provider-${family}`)) return null

        return (
          <section key={family} className="flex flex-col gap-3">
            <h3 className="text-sm font-medium">
              <HighlightedText text={PROVIDER_LABELS[family]} />
            </h3>
            {names.map((name) => {
              const config = providerConfigs[name]
              if (!config) return null
              const props: InstanceProps = {
                name,
                config,
                providerConfigs,
                expandedProviders,
                onToggle,
                onConfigChange,
                onToggleModel,
                onDelete,
                defaultModel,
                autoRetryMaxSeconds,
                beforeSignIn,
              }
              if (family === 'chatgpt') return <ChatGPTInstance key={name} {...props} />
              if (family === 'kimi') return <KimiInstance key={name} {...props} />
              return <AnthropicInstance key={name} {...props} />
            })}
          </section>
        )
      })}
    </>
  )
}
