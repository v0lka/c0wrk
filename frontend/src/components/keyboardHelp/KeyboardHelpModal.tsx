// KeyboardHelpModal — the F1 keyboard-shortcuts help. The hotkey, the
// sidebar-header entry button, the curation policy, and the visibility gates
// live in specs/domains/frontend/keyboard-help.md; the rendered copy comes
// entirely from keyboardHelpRows.ts.

import { Fragment, useMemo, type ReactNode } from 'react'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { useKeyboardHelpStore } from '@/stores/keyboardHelpStore'
import { useUIStore, selectEffectiveTabsEnabled } from '@/stores/uiStore'
import {
  KEYBOARD_HELP_SECTIONS,
  TABS_SECTION_ID,
  type KeyboardHelpRow,
} from './keyboardHelpRows'

function Kbd({ children }: { children: ReactNode }) {
  return (
    <kbd className="rounded-sm border border-border bg-muted px-1.5 py-0.5 font-mono text-xs text-foreground">
      {children}
    </kbd>
  )
}

/** The chord cell: one kbd chip per chord, wrapping on narrow widths. */
function Chords({ chords }: { chords: readonly string[] }) {
  return (
    <div className="flex flex-wrap gap-1">
      {chords.map((chord) => (
        <Kbd key={chord}>{chord}</Kbd>
      ))}
    </div>
  )
}

function HelpRow({ row }: { row: KeyboardHelpRow }) {
  return (
    <>
      <tr className="border-t border-border/60 align-top">
        <td className="py-1.5 pr-2 text-foreground">{row.action}</td>
        {row.shared !== undefined ? (
          <td colSpan={2} className="py-1.5">
            <Chords chords={row.shared} />
          </td>
        ) : (
          <>
            <td className="py-1.5 pr-2">
              <Chords chords={row.mac ?? []} />
            </td>
            <td className="py-1.5">
              <Chords chords={row.win ?? []} />
            </td>
          </>
        )}
      </tr>
      {row.note !== undefined && (
        <tr className="border-t border-transparent">
          <td colSpan={3} className="pb-2 text-xs text-muted-foreground">
            {row.note}
          </td>
        </tr>
      )}
    </>
  )
}

export function KeyboardHelpModal() {
  const open = useKeyboardHelpStore((s) => s.open)
  const closeHelp = useKeyboardHelpStore((s) => s.closeHelp)
  // The tabs section documents chords that are inert while the tab bar is
  // hidden — with the effective flag off the section would advertise dead
  // keys, so it renders only while the flag is on.
  const tabsEnabled = useUIStore(selectEffectiveTabsEnabled)
  const sections = useMemo(
    () =>
      tabsEnabled
        ? KEYBOARD_HELP_SECTIONS
        : KEYBOARD_HELP_SECTIONS.filter((section) => section.id !== TABS_SECTION_ID),
    [tabsEnabled],
  )

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next) closeHelp()
      }}
    >
      <DialogContent
        data-testid="keyboard-help-modal"
        className="max-h-[calc(var(--ui-vh)*0.85)] overflow-y-auto custom-scrollbar sm:max-w-2xl"
      >
        <DialogHeader>
          <DialogTitle>Keyboard shortcuts</DialogTitle>
          <DialogDescription>
            The shortcuts worth knowing. Everyday conventions — Enter to send, arrows and Tab to
            navigate, Escape to close — are not listed.
          </DialogDescription>
        </DialogHeader>
        <table className="w-full border-collapse text-sm">
          <thead>
            <tr className="text-left text-xs uppercase tracking-wide text-muted-foreground">
              <th scope="col" className="py-1.5 pr-2 font-medium">
                Action
              </th>
              <th scope="col" className="py-1.5 pr-2 font-medium">
                macOS
              </th>
              <th scope="col" className="py-1.5 font-medium">
                Windows / Linux
              </th>
            </tr>
          </thead>
          <tbody>
            {sections.map((section) => (
              <Fragment key={section.id}>
                <tr>
                  <th colSpan={3} scope="colgroup" className="pt-4 pb-1 text-left font-semibold text-foreground">
                    {section.title}
                  </th>
                </tr>
                {section.rows.map((row) => (
                  <HelpRow key={row.id} row={row} />
                ))}
              </Fragment>
            ))}
          </tbody>
        </table>
        <div className="mt-4 space-y-1 border-t border-border pt-3 text-xs text-muted-foreground">
          <p>F1 opens and closes this help — the circled-question button in the sidebar header opens it too.</p>
          <p>Every shortcut works in any keyboard layout (Cyrillic, German, Dvorak…).</p>
        </div>
      </DialogContent>
    </Dialog>
  )
}
