// The schedule dialog's date picker — a month-grid calendar in a Radix
// popover. Zoom-safe by construction: trigger-anchored positioning is
// Radix/floating-ui's (the global platform patch compensates the UI-scale
// zoom), all sizes are absolute lengths, and no viewport unit or raw
// pointer coordinate is involved.
//
// The value is a local 'yyyy-mm-dd' string (the ScheduleDraft form); the
// picker is controlled — it never parses or defaults on its own.

import { useEffect, useState } from 'react'
import { CalendarDays, ChevronLeft, ChevronRight } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'
import { dateToISODate, formatDateLabel } from '@/lib/scheduleDraft'

const WEEKDAY_HEADERS = ['Su', 'Mo', 'Tu', 'We', 'Th', 'Fr', 'Sa'] as const
const MONTHS_LONG = [
  'January', 'February', 'March', 'April', 'May', 'June',
  'July', 'August', 'September', 'October', 'November', 'December',
] as const

interface MonthView {
  year: number
  /** 0-based month. */
  month: number
}

function viewOf(dateISO: string): MonthView {
  const d = new Date(`${dateISO}T00:00:00`)
  if (Number.isNaN(d.getTime())) {
    const now = new Date()
    return { year: now.getFullYear(), month: now.getMonth() }
  }
  return { year: d.getFullYear(), month: d.getMonth() }
}

function shiftMonth(view: MonthView, delta: number): MonthView {
  const zero = new Date(view.year, view.month + delta, 1)
  return { year: zero.getFullYear(), month: zero.getMonth() }
}

function isoOfDay(view: MonthView, day: number): string {
  const d = new Date(view.year, view.month, day)
  return dateToISODate(d)
}

export interface ScheduleDatePickerProps {
  /** Current value, 'yyyy-mm-dd'. */
  value: string
  /** Emits the picked day ('yyyy-mm-dd') and closes the popover. */
  onChange: (value: string) => void
  disabled?: boolean
}

export function ScheduleDatePicker({ value, onChange, disabled }: ScheduleDatePickerProps) {
  const [open, setOpen] = useState(false)
  const [view, setView] = useState<MonthView>(() => viewOf(value))

  // Reopening always lands on the selected month (navigating away, closing
  // and reopening returns to the selection, not the last-browsed month).
  useEffect(() => {
    if (open) setView(viewOf(value))
  }, [open, value])

  const daysInMonth = new Date(view.year, view.month + 1, 0).getDate()
  const firstWeekday = new Date(view.year, view.month, 1).getDay()
  const todayISO = dateToISODate(new Date())

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={disabled}
          className="h-8 w-[150px] justify-start gap-2 font-normal tabular-nums"
          title="First firing date"
          aria-label="First firing date"
          data-testid="schedule-date-trigger"
        >
          <CalendarDays className="size-3.5 shrink-0 text-muted-foreground" />
          <span className="truncate">{formatDateLabel(value)}</span>
        </Button>
      </PopoverTrigger>
      <PopoverContent className="w-auto p-2" align="start">
        <div className="flex items-center justify-between pb-1">
          <Button
            variant="ghost"
            size="icon-xs"
            onClick={() => setView(shiftMonth(view, -1))}
            title="Previous month"
            aria-label="Previous month"
            data-testid="schedule-date-prev-month"
          >
            <ChevronLeft className="size-3.5" />
          </Button>
          <span className="text-xs font-medium select-none" data-testid="schedule-date-month-label">
            {`${MONTHS_LONG[view.month]} ${view.year}`}
          </span>
          <Button
            variant="ghost"
            size="icon-xs"
            onClick={() => setView(shiftMonth(view, 1))}
            title="Next month"
            aria-label="Next month"
            data-testid="schedule-date-next-month"
          >
            <ChevronRight className="size-3.5" />
          </Button>
        </div>
        <div className="grid grid-cols-7 gap-0.5">
          {WEEKDAY_HEADERS.map((wd) => (
            <span key={wd} className="size-7 flex items-center justify-center text-xs text-muted-foreground select-none">
              {wd}
            </span>
          ))}
          {Array.from({ length: firstWeekday }, (_, i) => (
            <span key={`blank-${i}`} className="size-7" />
          ))}
          {Array.from({ length: daysInMonth }, (_, i) => i + 1).map((day) => {
            const iso = isoOfDay(view, day)
            const selected = iso === value
            const isToday = iso === todayISO
            return (
              <button
                key={day}
                type="button"
                onClick={() => {
                  onChange(iso)
                  setOpen(false)
                }}
                title={`${MONTHS_LONG[view.month]} ${day}, ${view.year}`}
                className={cn(
                  'size-7 rounded-md text-xs transition-colors hover:bg-muted/50',
                  isToday && !selected && 'text-primary font-semibold',
                  selected && 'bg-primary text-primary-foreground font-semibold hover:bg-primary/90 hover:text-primary-foreground',
                )}
                aria-pressed={selected}
                aria-label={`${MONTHS_LONG[view.month]} ${day}`}
                data-testid={`schedule-day-${iso}`}
              >
                {day}
              </button>
            )
          })}
        </div>
      </PopoverContent>
    </Popover>
  )
}
