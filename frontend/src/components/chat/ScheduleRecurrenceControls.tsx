// The schedule dialog's recurrence controls: the kind switch
// (one-shot/daily/weekly/monthly) plus the kind-specific fields — weekly
// weekday toggles, monthly day-of-month — and the recurring-only
// "single session" checkbox. Controlled purely by props; validation lives
// in lib/scheduleDraft (the caller surfaces `validationError`).

import { Input } from '@/components/ui/input'
import { SegmentedControl } from '@/components/ui/segmented-control'
import { cn } from '@/lib/utils'
import type { ScheduleRecurrenceKind } from '@/lib/scheduleDraft'
import { MAX_SCHEDULE_INTERVAL, scheduleUnit } from '@/lib/scheduleInterval'

const WEEKDAYS = ['Su', 'Mo', 'Tu', 'We', 'Th', 'Fr', 'Sa'] as const
const WEEKDAY_TITLES = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'] as const

export interface ScheduleRecurrenceControlsProps {
  recurrenceKind: ScheduleRecurrenceKind
  onRecurrenceKindChange: (kind: ScheduleRecurrenceKind) => void
  interval: string
  onIntervalChange: (value: string) => void
  /** weekly: the selected weekdays (0=Sunday..6=Saturday). */
  weekdays: number[]
  onWeekdaysChange: (weekdays: number[]) => void
  /** monthly: the day of month as the user typed it (validated upstream). */
  dayOfMonth: string
  onDayOfMonthChange: (day: string) => void
  singleSession: boolean
  onSingleSessionChange: (single: boolean) => void
}

export function ScheduleRecurrenceControls({
  recurrenceKind,
  onRecurrenceKindChange,
  interval,
  onIntervalChange,
  weekdays,
  onWeekdaysChange,
  dayOfMonth,
  onDayOfMonthChange,
  singleSession,
  onSingleSessionChange,
}: ScheduleRecurrenceControlsProps) {
  const recurring = recurrenceKind !== 'none'

  const toggleWeekday = (wd: number) => {
    if (weekdays.includes(wd)) {
      onWeekdaysChange(weekdays.filter((w) => w !== wd))
    } else {
      onWeekdaysChange([...weekdays, wd])
    }
  }

  return (
    <div className="flex flex-col gap-2">
      <SegmentedControl
        semantic="radio"
        size="sm"
        ariaLabel="Recurrence"
        items={[
          { value: 'none', label: 'Once', testId: 'schedule-recurrence-none' },
          { value: 'daily', label: 'Daily', testId: 'schedule-recurrence-daily' },
          { value: 'weekly', label: 'Weekly', testId: 'schedule-recurrence-weekly' },
          { value: 'monthly', label: 'Monthly', testId: 'schedule-recurrence-monthly' },
        ]}
        value={recurrenceKind}
        onValueChange={(v) => onRecurrenceKindChange(v as ScheduleRecurrenceKind)}
      />
      {recurring && (
        <label className="flex items-center gap-2 text-sm">
          <span className="text-muted-foreground">Every</span>
          <Input
            type="number"
            min={1}
            max={MAX_SCHEDULE_INTERVAL}
            step={1}
            value={interval}
            onChange={(e) => onIntervalChange(e.target.value)}
            className="h-8 w-20 tabular-nums"
            aria-label="Repeat interval"
            data-testid="schedule-interval"
          />
          <span>{scheduleUnit(recurrenceKind, Number(interval))}</span>
        </label>
      )}
      {recurrenceKind === 'weekly' && (
        <div className="flex items-center gap-1">
          {[1, 2, 3, 4, 5, 6, 0].map((i) => {
            const wd = WEEKDAYS[i]
            const selected = weekdays.includes(i)
            return (
              <button
                key={wd}
                type="button"
                onClick={() => toggleWeekday(i)}
                className={cn(
                  'size-6 rounded-md text-xs transition-colors hover:bg-muted/50',
                  selected && 'bg-primary text-primary-foreground font-semibold hover:bg-primary/90 hover:text-primary-foreground',
                )}
                aria-pressed={selected}
                title={WEEKDAY_TITLES[i]}
                aria-label={WEEKDAY_TITLES[i]}
                data-testid={`schedule-weekday-${i}`}
              >
                {wd}
              </button>
            )
          })}
        </div>
      )}
      {recurrenceKind === 'monthly' && (
        <label className="flex items-center gap-2 text-sm">
          <span className="text-muted-foreground">Day of month</span>
          <Input
            type="number"
            min={1}
            max={31}
            value={dayOfMonth}
            onChange={(e) => onDayOfMonthChange(e.target.value)}
            className="h-8 w-20 tabular-nums"
            aria-label="Day of month"
            data-testid="schedule-day-of-month"
          />
        </label>
      )}
      {recurring && (
        <label className="flex items-center gap-2 text-sm cursor-pointer" title="Every firing sends into one reused session instead of creating a new one">
          <input
            type="checkbox"
            checked={singleSession}
            onChange={(e) => onSingleSessionChange(e.target.checked)}
            className="size-4 accent-primary"
            data-testid="schedule-single-session"
          />
          <span>Run in a single session</span>
        </label>
      )}
    </div>
  )
}
