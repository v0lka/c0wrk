import { useCallback, useEffect, useMemo, useState } from 'react'
import { FlaskConical, Presentation } from 'lucide-react'
import { getConfig } from '@/api/config'
import { setAnswerPresentationEnabled } from '@/api/answerPresent'
import { useAnswerPresentationsStore } from '@/stores/answerPresentationsStore'
import { logger } from '@/lib/logger'
import { Toggle } from './ModelProfilesControls'
import { HighlightedText } from './search/HighlightedText'
import { GENERAL_ANSWER_PRESENTATION_UNIT } from './search/settingsSearchUnits'

/**
 * General-tab control for the answer-presentation own gate (ADR-154),
 * mirroring PromptSuggestionsSettings above it — but rendered only while the
 * experimental master switch is on (the Session Statistics visibility
 * pattern: the block disappears with the switch). The own gate decides
 * whether the card offers the manual Format/Reformat controls at all (the
 * effective gate is the conjunction with experimental.enabled; nothing runs
 * automatically on task completion); disabling it
 * never touches the chat path itself — the subsystem is fail-open and its
 * absence is silent.
 *
 * The value lives in backend config (plain bool, default off), so the
 * section reads it through GetConfig on mount and writes through
 * SetAnswerPresentationEnabled — which persists AND applies in the same call
 * (the manager's outcome gate flips without a restart). Writes are optimistic
 * with a rollback; a successful write also updates the presentation store's
 * gate flag so the chat surface reacts immediately.
 *
 * The row's token cost is visible here (the spec's "costs are visible"
 * contract): the ACTIVE session's latest pass — input + output tokens —
 * read from the presentation store the chat surface keeps current.
 */
export function AnswerPresentationSettings() {
  // null until the config answers — the toggle stays disabled rather than
  // showing a guessed state.
  const [enabled, setEnabled] = useState<boolean | null>(null)
  const [saving, setSaving] = useState(false)
  const rows = useAnswerPresentationsStore((s) => s.rows)
  // The session's newest pass (the store's rows belong to the active
  // session — rows are loaded/reset on session switch).
  const row = useMemo(() => {
    const list = Object.values(rows)
    if (list.length === 0) return null
    return list.reduce((latest, candidate) =>
      candidate.created_at > latest.created_at ? candidate : latest,
    )
  }, [rows])

  useEffect(() => {
    let cancelled = false
    void getConfig()
      .then((cfg) => {
        // Absent block = off (the plain-bool backend default).
        if (!cancelled) setEnabled(cfg.answer_presentation?.enabled ?? false)
      })
      .catch((err) => logger.warn('[answer-presentation] gate read failed', err))
    return () => {
      cancelled = true
    }
  }, [])

  const handleChange = useCallback(
    async (next: boolean) => {
      if (enabled === null) return
      const previous = enabled
      setEnabled(next) // optimistic: the control must feel immediate
      setSaving(true)
      try {
        await setAnswerPresentationEnabled(next)
        // Keep the chat surface's gate flag in step with the persisted
        // value (the Format action's availability follows live).
        useAnswerPresentationsStore.getState().setGate(next, true)
      } catch (err) {
        logger.error('Failed to toggle answer presentation:', err)
        setEnabled(previous) // the backend still holds the previous value
      } finally {
        setSaving(false)
      }
    },
    [enabled],
  )

  return (
    <div className="flex flex-col gap-2" data-testid="answer-presentation-settings">
      <div className="flex items-center gap-2">
        <Presentation className="h-4 w-4 text-muted-foreground" />
        <span className="text-sm font-medium">
          <HighlightedText text={GENERAL_ANSWER_PRESENTATION_UNIT.title} />
        </span>
        {/* Experimental-surface marker: the block is gated on the General
            tab's master experimental switch. Superscript-styled — small,
            raised, theme green — so it reads as an annotation on the title,
            not a block icon; the master switch's own flask in
            ExperimentalSettings keeps the leading-icon slot. */}
        <FlaskConical className="h-3 w-3 -ml-1.5 self-start text-success" />
      </div>
      <Toggle
        checked={enabled ?? false}
        onChange={(next) => void handleChange(next)}
        disabled={enabled === null || saving}
        label={enabled === false ? 'Disabled' : 'Enabled'}
        description={GENERAL_ANSWER_PRESENTATION_UNIT.description}
        hint="A final answer gains Format / Reformat + View controls: Format reformats the answer into a sandboxed HTML artifact opened in the viewer, View reopens it. Nothing runs automatically. Off by default; the change persists and applies immediately. Each pass costs tokens (shown below)."
      />
      {row !== null && (
        <p className="text-xs text-muted-foreground" data-testid="answer-presentation-cost">
          {`Latest pass (this session): ${row.input_tokens} input + ${row.output_tokens} output tokens`}
        </p>
      )}
    </div>
  )
}
