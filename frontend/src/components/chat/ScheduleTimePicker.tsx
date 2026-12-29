// The schedule dialog's time picker — hour + minute columns in a Radix
// popover, minute granularity (every minute of the day is selectable, the
// engine's tick cadence). Zoom-safe by construction: trigger-anchored
// positioning is Radix/floating-ui's (the global platform patch compensates
// the UI-scale zoom), sizes are absolute lengths, and the columns scroll
// inside the popover's `--radix-popover-content-available-height` cap.
//
// Picking a cell updates the value LIVE (an hour and a minute are two
// choices — closing on the first would force a reopen); Esc / outside click
// closes, the standard Radix behavior.

import { useEffect, useRef, useState, type RefObject } from 'react'
import { Clock3 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'

function pad2(n: number): string {
  return n < 10 ? `0${n}` : `${n}`
}

/** One scrollable value column (hours or minutes). The selected cell
 *  attaches the caller's ref so the open effect can scroll it into view. */
function ValueColumn({
  label,
  count,
  selected,
  onPick,
  selectedRef,
  testIdPrefix,
}: {
  label: string
  count: number
  /** The selected value (0-based), or -1 when none. */
  selected: number
  onPick: (value: number) => void
  selectedRef: RefObject<HTMLButtonElement | null>
  testIdPrefix: string
}) {
  return (
    <div className="flex flex-col items-stretch">
      <span className="pb-1 text-center text-xs text-muted-foreground select-none">{label}</span>
      <div className="flex max-h-[240px] flex-col gap-0.5 overflow-y-auto custom-scrollbar pr-0.5">
        {Array.from({ length: count }, (_, v) => (
          <button
            key={v}
            type="button"
            ref={v === selected ? selectedRef : undefined}
            onClick={() => onPick(v)}
            title={`${label} ${pad2(v)}`}
            className={cn(
              'h-6 w-12 rounded-md text-xs tabular-nums transition-colors hover:bg-muted/50',
              v === selected && 'bg-primary text-primary-foreground font-semibold hover:bg-primary/90 hover:text-primary-foreground',
            )}
            aria-pressed={v === selected}
            data-testid={`${testIdPrefix}-${pad2(v)}`}
          >
            {pad2(v)}
          </button>
        ))}
      </div>
    </div>
  )
}

export interface ScheduleTimePickerProps {
  /** Current value, 'HH:MM' 24-hour local wall-clock. */
  value: string
  /** Emits the recomposed 'HH:MM' after a cell pick. */
  onChange: (value: string) => void
  disabled?: boolean
}

export function ScheduleTimePicker({ value, onChange, disabled }: ScheduleTimePickerProps) {
  const [open, setOpen] = useState(false)
  const selectedHourRef = useRef<HTMLButtonElement | null>(null)
  const selectedMinuteRef = useRef<HTMLButtonElement | null>(null)

  const [hourStr, minuteStr] = value.split(':')
  const hour = /^\d{1,2}$/.test(hourStr ?? '') ? Number(hourStr) : -1
  const minute = /^\d{1,2}$/.test(minuteStr ?? '') ? Number(minuteStr) : -1

  // Reopening scrolls both columns to their selection so the current time
  // is visible without hunting (jsdom lacks scrollIntoView — the optional
  // call keeps tests mount-safe).
  useEffect(() => {
    if (open) {
      selectedHourRef.current?.scrollIntoView?.({ block: 'nearest' })
      selectedMinuteRef.current?.scrollIntoView?.({ block: 'nearest' })
    }
  }, [open])

  const pickHour = (h: number) => onChange(`${pad2(h)}:${pad2(Math.max(minute, 0))}`)
  const pickMinute = (m: number) => onChange(`${pad2(Math.max(hour, 0))}:${pad2(m)}`)

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={disabled}
          className="h-8 w-[92px] justify-start gap-2 font-normal tabular-nums"
          title="First firing time (local)"
          aria-label="First firing time (local)"
          data-testid="schedule-time-trigger"
        >
          <Clock3 className="size-3.5 shrink-0 text-muted-foreground" />
          <span>{value}</span>
        </Button>
      </PopoverTrigger>
      <PopoverContent className="w-auto p-2" align="start">
        <div className="flex gap-2">
          <ValueColumn
            label="Hour"
            count={24}
            selected={hour}
            onPick={pickHour}
            selectedRef={selectedHourRef}
            testIdPrefix="schedule-hour"
          />
          <ValueColumn
            label="Minute"
            count={60}
            selected={minute}
            onPick={pickMinute}
            selectedRef={selectedMinuteRef}
            testIdPrefix="schedule-minute"
          />
        </div>
      </PopoverContent>
    </Popover>
  )
}
