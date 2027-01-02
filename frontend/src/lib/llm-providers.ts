/** Fixed (non-compatible) provider families. */
import type { ChatGPTAuthMode } from '@/types/models'

export const FIXED_PROVIDERS = ['anthropic', 'chatgpt', 'kimi'] as const
export type FixedProviderKey = (typeof FIXED_PROVIDERS)[number]

/** Canonical list of fixed LLM provider keys. */
export const PROVIDERS = FIXED_PROVIDERS
export type ProviderKey = FixedProviderKey

export const PROVIDER_LABELS: Record<FixedProviderKey, string> = {
  anthropic: 'Anthropic',
  chatgpt: 'ChatGPT',
  kimi: 'Kimi',
}

/** Display label of one typed instance. Like the compatible entries, an
 *  account-named instance displays as its bare name — the family is carried
 *  by the grouping context (the family heading above the accordion in
 *  Settings; adjacent same-family groups in the model pickers). Only the
 *  legacy instance named after its own family keeps the canonical provider
 *  label ("ChatGPT"). */
export function instanceLabel(family: FixedProviderKey, name: string): string {
  return name === family ? PROVIDER_LABELS[family] : name
}

/**
 * Transport type for a compatible provider — determines which backend map
 * (openai_compatible vs anthropic_compatible) the provider is saved under.
 *
 * - `'openai'`    → OpenAI Chat Completions API transport
 * - `'anthropic'` → Anthropic Messages API transport
 *
 * Fixed providers do not carry a transport type; only compatible (named,
 * custom-endpoint) providers do.
 */
export type CompatibleType = 'openai' | 'anthropic'

/**
 * Which config section an instance lives in — the draft discriminator.
 * Every provider section is a name→instance map on the backend: the three
 * typed families carry named instances under `llm.<family>.<name>`, the two
 * compatible sections are the operator-defined maps. An instance's section —
 * NOT its name — decides the save routing, the form fields (base URL / TLS
 * pin are compatible-only) and the settings group it renders under: names
 * are unique across all five sections but never identify the family.
 */
export type ProviderSection =
  | FixedProviderKey
  | 'openai_compatible'
  | 'anthropic_compatible'

/** Every provider section, in the save/load enumeration order. */
export const PROVIDER_SECTIONS: readonly ProviderSection[] = [
  'anthropic',
  'chatgpt',
  'kimi',
  'openai_compatible',
  'anthropic_compatible',
]

/** The two compatible (operator-defined, custom-endpoint) sections. */
export type CompatibleSection = Extract<
  ProviderSection,
  'openai_compatible' | 'anthropic_compatible'
>

/** True for the compatible sections; false for the typed families. */
export function isCompatibleSection(
  section: ProviderSection | undefined,
): section is CompatibleSection {
  return section === 'openai_compatible' || section === 'anthropic_compatible'
}

/** Transport spoken by a compatible section; undefined for typed families. */
export function compatibleTransport(
  section: ProviderSection | undefined,
): CompatibleType | undefined {
  if (section === 'anthropic_compatible') return 'anthropic'
  if (section === 'openai_compatible') return 'openai'
  return undefined
}

/** Sorted instance names of one section out of the flat draft map. */
export function instanceNamesOfSection(
  configs: Record<string, { section?: ProviderSection }>,
  section: ProviderSection,
): string[] {
  const names: string[] = []
  for (const [name, cfg] of Object.entries(configs)) {
    if (cfg?.section === section) names.push(name)
  }
  return names.sort()
}

/**
 * The Settings draft of one provider instance, keyed by its (globally
 * unique) instance name in useLLMConfig's flat map. `section` is the
 * discriminator: it — never the name — decides which backend map the entry
 * saves under and which settings group renders it.
 */
export interface ProviderConfig {
  api_key: string
  base_url: string
  models: string[]
  /** Which config section this instance belongs to. */
  section: ProviderSection
  /** Per-provider TLS pin (ADR-054): '' = standard CA verification
   *  (override off), non-empty = only the pinned key is accepted.
   *  Compatible sections only — typed families talk to vendor endpoints
   *  with public certificates. */
  tls_fingerprint: string
  /** Per-provider HTTP proxy override (ADR-180). null/undefined = the
   *  field is untouched (the save carries an explicit null keep sentinel);
   *  '' = an explicit clear (back to the global proxy posture); any other
   *  value is the committed draft, applied verbatim. */
  proxy_url?: string | null
  /** The persisted override as GetConfig served it — MASKED
   *  (proxy.MaskURL), credentials never leave the backend. Display-only
   *  seed shown while `proxy_url` is untouched; it NEVER enters a save
   *  payload (the untouched field saves null = keep, not the mask). */
  persisted_proxy_url_masked?: string
  /** Session-layer resend interval: undefined keeps persisted; 0 disables. */
  auto_retry_seconds?: number
  /**
   * How a ChatGPT or Kimi instance authenticates ('api_key' | 'oauth').
   * Loaded subscription-capable instances carry a concrete mode; undefined
   * keeps the persisted mode through the backend pointer sentinel.
   */
  auth_mode?: ChatGPTAuthMode
  auth_region?: 'global' | 'mainland_cn'
}

/**
 * True when a proxy URL display value carries masked credentials — the
 * `***` password `proxy.MaskURL` serves (percent-encoded `%2A%2A%2A` in the
 * userinfo, ADR-180) or literal asterisks someone typed. The backend keeps
 * the persisted URL only when the incoming value equals the EXACT mask it
 * was served, so a partially edited masked URL is stored verbatim and the
 * asterisks become the real password — UIs show a re-enter-in-full warning
 * while this is true.
 */
export function proxyURLHasMaskedCredentials(value: string | null | undefined): boolean {
  return /\*\*\*|%2A%2A%2A/i.test(value ?? '')
}

