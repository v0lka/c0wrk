import { HelpCircle } from 'lucide-react'
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip'

interface SettingHintProps {
  /**
   * Full, self-contained explanation of the setting, shown in the hover
   * tooltip. The always-visible description is its one-line digest; this
   * text carries the complete details.
   */
  text: string
}

/**
 * The "?"-in-circle affordance that trails a setting's one-line description.
 *
 * Settings descriptions used to carry their full explanation inline, which
 * made the settings window verbose: the visible text is now one laconic
 * sentence, and the complete hint lives here — one hover away. Place the
 * icon right after the sentence, inside the same paragraph (`…sentence
 * <SettingHint text="…" />`), or pass the text as the shared `Toggle`'s
 * `hint` prop, which renders it the same way.
 *
 * The trigger is a real focusable <button> (icon-only, named by
 * `aria-label`) so keyboard users can open the tooltip with focus; it
 * rests at a FRACTION of the muted color — deliberately quieter than the
 * caption text it trails, so the glyph reads as punctuation, not as
 * content — and brightens to full muted-foreground on hover. It
 * carries NO `title` on purpose — the Radix tooltip under it is the single
 * hover channel (the title policy's channels are mutually exclusive, see
 * `src/test/buttonTitleInvariant.test.ts`). A LOCAL TooltipProvider wraps
 * the tooltip so the affordance also works in tests and isolated hosts
 * that do not mount the app-root provider; its delay falls back to the
 * shared `TOOLTIP_DELAY_MS` default.
 */
export function SettingHint({ text }: SettingHintProps) {
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <button
            type="button"
            data-testid="setting-hint"
            aria-label="More information"
            className="ml-1 inline-flex shrink-0 cursor-help items-center rounded-xs text-muted-foreground/60 transition-colors hover:text-muted-foreground focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
          >
            <HelpCircle className="size-3.5" />
          </button>
        </TooltipTrigger>
        <TooltipContent className="max-w-80 whitespace-normal text-left leading-relaxed">
          {text}
        </TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}
