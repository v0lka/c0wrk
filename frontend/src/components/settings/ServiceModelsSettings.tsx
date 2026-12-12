// Service-model override section of the Settings "LLM" tab (ADR-131).
//
// One collapsed-by-default collapsible shell — the provider accordions' /
// EmbeddedLLMSettings header anatomy — listing every fixed one-shot service
// call `llm.service_models` can re-route onto a dedicated composite
// "provider/model": the tool-call judge (assisted/silent confirmations), the
// routing classifier, the ReAct reflector, and the seven ServiceKind calls
// (titles, commit messages, the two prompt-optimization passes, the
// compaction summarizer, goal suggestions, follow-up suggestions).
//
// Each row is a ModelPickerMenu over the DRAFT's enabled models (the same
// list the global default picker above uses, embedded models included) with
// an explicit "Not set" entry (onSelect(null)) that clears the pin. The unset
// wording names each consumer's ACTUAL fallback — they are not all the same:
// the in-loop consumers (judge, router, reflector, compaction summarizer,
// goal suggestions) run inside a session and ride its current model ("Not set
// (same as session)"); the five app-level one-shot services (titles, commit
// messages, both prompt-optimization passes, follow-up suggestions) run
// OUTSIDE any session on the application-level builder and follow the global
// default model ("Not set (same as default)").
//
// GATED: LLMSettings mounts this block only while the experimental switch is
// on — mirroring the embedded section. The gate is honest end-to-end: the
// backend adapter (serviceModelsWithExperimentalGate) drops the persisted
// llm.service_models section from every BuilderConfig while the switch is
// off, so a block rendered then would advertise pins that resolve nothing.
// The pins themselves stay persisted and reappear when the switch returns.
//
// This component holds no state beyond the shell's expanded flag: the pins
// live in useLLMConfig's draft (value / onChange), so they save through the
// standard debounced full-form save and survive the dialog lifecycle.

import { useState } from 'react'
import { ArrowRightLeft, ChevronDown, ChevronRight, FlaskConical } from 'lucide-react'
import { ModelPickerMenu } from '@/components/ui/ModelPickerMenu'
import type { ModelRef } from '@/lib/modelId'
import { SettingHint } from './SettingHint'
import { HighlightedText } from './search/HighlightedText'

/**
 * The fixed service keys and their presentation, in the backend's canonical
 * declaration order (backend/config/service_models.go serviceModelKeyList).
 * The set is closed on the Go side — an unknown key cannot reach this list
 * because it is dropped at load/save with a warning — so a new backend key
 * must be added here in the same change that extends the backend.
 *
 * `description` is each row's one-line visible digest; the full explanation
 * (when one is needed) rides the trailing "?" affordance as `hint`.
 *
 * The judge/router/reflector hints also state the pinned-reasoning semantics
 * (ADR-131): a router/reflector pin re-stamps the pin's own tier-Off spelling
 * onto every call (overrideWrap in core/model_overrides.go), so the session's
 * reasoning-effort setting is inert on the wire for those two; the judge's
 * reasoning-off is fixed with or without a pin (judgeReasoningEffort in
 * core/tools/judge.go), so its pin changes the model, not the policy.
 * Keep the wording in lockstep with those sources.
 */
const SERVICE_MODEL_ROWS: ReadonlyArray<{
  key: string
  label: string
  /** One-line digest of what the call is, always visible under the picker. */
  description: string
  /** Full explanation shown by the trailing "?" affordance (SettingHint);
   *  omitted when the one-liner already says it all. */
  hint?: string
  /** What an unset pin falls back to: the in-loop consumers ride the session's
   *  current model; the app-level one-shot services run outside any session on
   *  the application-level builder (backend/application.go app.builder) and
   *  follow the global default model. */
  fallback: 'session' | 'default'
}> = [
  {
    key: 'judge',
    label: 'Tool-call judge',
    description: 'Strict verdicts for assisted/silent tool confirmations',
    hint: 'Verdicts always run with reasoning off for whichever model serves them — a pin changes that model, not the reasoning policy.',
    fallback: 'session',
  },
  {
    key: 'router',
    label: 'Routing classifier',
    description: 'Message classification on every send',
    hint: 'A pinned model always runs with reasoning off for its own family — the session\'s reasoning-effort setting does not apply.',
    fallback: 'session',
  },
  {
    key: 'reflector',
    label: 'Reflector',
    description: 'Between-steps reflection of the ReAct loop',
    hint: 'A pinned model always runs with reasoning off for its own family — the session\'s reasoning-effort setting does not apply.',
    fallback: 'session',
  },
  {
    key: 'title',
    label: 'Session titles',
    description: 'One-shot title generation',
    fallback: 'default',
  },
  {
    key: 'commit_message',
    label: 'Commit messages',
    description: 'Git commit message generation',
    fallback: 'default',
  },
  {
    key: 'optimize_extract',
    label: 'Prompt optimization — extract',
    description: 'Extract pass of prompt optimization',
    fallback: 'default',
  },
  {
    key: 'optimize_rewrite',
    label: 'Prompt optimization — rewrite',
    description: 'Rewrite pass of prompt optimization',
    fallback: 'default',
  },
  {
    key: 'compaction_summarize',
    label: 'Compaction summarizer',
    description: 'Context-compaction summarization',
    fallback: 'session',
  },
  {
    key: 'goal_suggest',
    label: 'Goal suggestions',
    description: 'Goal-loop suggestion call',
    fallback: 'session',
  },
  {
    key: 'prompt_suggest',
    label: 'Follow-up suggestions',
    description: 'Proactive follow-up prompt suggestions',
    fallback: 'default',
  },
]

export function ServiceModelsSettings({
  models,
  defaultModel,
  value,
  onChange,
}: {
  /** Enabled models across the draft's providers — the same list the global
   *  default picker consumes; the embedded entry appears whenever installed. */
  models: readonly ModelRef[]
  /** The draft's global default (composite id) — marks the default entry in
   *  each menu; unset rows are labeled by their fallback class, so the
   *  default-class rows read "Not set (same as default)". */
  defaultModel: string
  /** Current pins: service key → composite "provider/model"; missing key = default. */
  value: Record<string, string>
  /** Set (composite id) or clear (null) one pin. */
  onChange: (key: string, model: string | null) => void
}) {
  // The collapsible shell: collapsed by default like the embedded block — an
  // advanced, gated surface the operator opens deliberately.
  const [expanded, setExpanded] = useState(false)

  return (
    <div className="flex flex-col rounded-lg border" data-testid="service-models-settings">
      {/* Collapsible header — the provider accordions' header anatomy: a
          full-width button with the chevron + label on the left. */}
      <button
        type="button"
        title="Service models"
        aria-expanded={expanded}
        data-testid="service-models-toggle"
        className="flex w-full items-center justify-between px-4 py-3 text-sm font-medium hover:bg-muted/50"
        onClick={() => setExpanded((v) => !v)}
      >
        <span className="flex items-center gap-2">
          {expanded ? (
            <ChevronDown className="h-4 w-4" />
          ) : (
            <ChevronRight className="h-4 w-4" />
          )}
          <ArrowRightLeft className="h-4 w-4 text-muted-foreground" />
          <HighlightedText text="Service models" />
          {/* Experimental-surface marker: the block rides the SAME master
              experimental switch as the embedded one above.
              Superscript-styled — small, raised, theme green — so it reads
              as an annotation on the title, not a block icon. */}
          <FlaskConical className="h-3 w-3 -ml-1.5 self-start text-success" />
        </span>
      </button>

      {expanded && (
        <div className="flex flex-col gap-3 border-t px-4 py-4">
          <p className="text-xs text-muted-foreground">
            <HighlightedText text="Route individual one-shot service calls to a dedicated model" />
            <SettingHint
              text="Pick e.g. a small fast local model for titles and commit messages, a strict one for the tool-call judge. Each picker lists the models enabled on the providers above; 'Not set' clears the override — a call made inside a running session (the judge, routing, reflection, compaction, goal suggestions) then uses that session's current model, while a call made outside any session (titles, commit messages, prompt optimization, follow-up suggestions) uses the global default model. Pins are applied when this dialog saves and in every new session. A pin is validated against the provider name only: one naming a provider that is no longer configured falls back the same way (a warning is logged), while the model part is passed to that provider as-is — it is not checked against the provider's enabled models."
            />
          </p>

          {SERVICE_MODEL_ROWS.map(({ key, label, description, hint, fallback }) => (
            <div key={key} className="flex flex-col gap-1" data-testid={`service-model-row-${key}`}>
              <label className="text-xs font-medium">{label}</label>
              <ModelPickerMenu
                ariaLabel={`${label} model`}
                models={models}
                defaultModel={defaultModel}
                loaded
                value={value[key] ?? null}
                onSelect={(id) => onChange(key, id)}
                unsetLabel={
                  fallback === 'default'
                    ? 'Not set (same as default)'
                    : 'Not set (same as session)'
                }
                className="w-full h-9 text-sm px-3 max-w-none"
              />
              <p className="text-xs text-muted-foreground">
                {description}
                {hint && <SettingHint text={hint} />}
              </p>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
