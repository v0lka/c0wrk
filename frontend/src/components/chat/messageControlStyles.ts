/**
 * The shared visual contract for the inline controls of a message footer.
 *
 * The Copy button is the reference: every action rendered beside it in the
 * footer row (the answer-presentation Format / Reformat / View / Retry
 * controls) uses the same typography, padding, radius, colors and hover
 * transition, so the row reads as one control family.
 */
export const MESSAGE_FOOTER_CONTROL_CLASS =
  'inline-flex items-center gap-1 rounded-md px-1.5 py-1 text-xs text-muted-foreground hover:bg-muted/50 hover:text-foreground transition-colors'

/** Passive footer status text (the indicator, the error message): same metrics, no hover. */
export const MESSAGE_FOOTER_STATUS_CLASS =
  'inline-flex items-center gap-1 rounded-md px-1.5 py-1 text-xs text-muted-foreground'

/** The icon size shared by every footer control's leading icon. */
export const MESSAGE_FOOTER_ICON_CLASS = 'h-3.5 w-3.5'
