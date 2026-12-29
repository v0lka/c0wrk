// Pure helpers for the schedule dialog's draft state: the draft form, its
// defaults, validation, and the wire translation (recurrence blob +
// RFC3339 first firing). No React, no stores — trivially unit-testable.
//
// The draft is TIMEZONE-LOCAL: `dateISO` + `timeHM` name a local wall-clock
// (the engine fires recurrences in local time); `computeNextRunAt` converts
// them into the RFC3339 instant the ScheduledTaskInput contract requires.

import type { ScheduledTaskRecurrence } from '@/types/models'
import { isScheduleInterval, MAX_SCHEDULE_INTERVAL, scheduleCadence } from './scheduleInterval'

/** The recurrence kind the dialog offers; 'none' is the one-shot. */
export type ScheduleRecurrenceKind = 'none' | 'daily' | 'weekly' | 'monthly'

/** The dialog's editable schedule (the armed form persisted between the
 *  dialog's confirm and the toolbar's save click). */
export interface ScheduleDraft {
  /** Task name; empty = the backend derives one from the message. */
  name: string
  /** First-firing date, 'yyyy-mm-dd' (local). */
  dateISO: string
  /** First-firing time, 'HH:MM' 24-hour (local wall-clock). */
  timeHM: string
  recurrenceKind: ScheduleRecurrenceKind
  interval: number
  /** A DST-normalized next firing can differ from the recurring wall clock. */
  original?: { nextRunAt: string; timeHM: string; recurrenceTime?: string }
  /** weekly: the weekdays it fires on (0=Sunday..6=Saturday). */
  weekdays: number[]
  /** monthly: the day of month (1..31, clamped to the month by the backend). */
  dayOfMonth: number
  /** Recurring only: fire every occurrence into ONE session. */
  singleSession: boolean
}

// --- Formatting / parsing helpers ---

function pad2(n: number): string {
  return n < 10 ? `0${n}` : `${n}`
}

const MONTHS_SHORT = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'] as const

/** 'yyyy-mm-dd' of a local Date. */
export function dateToISODate(d: Date): string {
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`
}

/** 'HH:MM' of a local Date (seconds dropped). */
export function dateToHM(d: Date): string {
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

/** Parse 'yyyy-mm-dd' into local Date components; null when malformed. */
function parseISODate(dateISO: string): { y: number; m: number; d: number } | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dateISO)
  if (match === null) return null
  const y = Number(match[1])
  const m = Number(match[2])
  const d = Number(match[3])
  // Round-trip through Date to reject impossible dates (Feb 31 etc.).
  const probe = new Date(y, m - 1, d)
  if (probe.getFullYear() !== y || probe.getMonth() !== m - 1 || probe.getDate() !== d) return null
  return { y, m, d }
}

/** Parse 'HH:MM' into hour/minute; null when malformed or out of range. */
function parseHM(timeHM: string): { h: number; m: number } | null {
  const match = /^(\d{2}):(\d{2})$/.exec(timeHM)
  if (match === null) return null
  const h = Number(match[1])
  const m = Number(match[2])
  if (h < 0 || h > 23 || m < 0 || m > 59) return null
  return { h, m }
}

/** The local Date a draft's date + time name (NaN components fail validation). */
function draftDate(draft: ScheduleDraft): Date | null {
  const date = parseISODate(draft.dateISO)
  const time = parseHM(draft.timeHM)
  if (date === null || time === null) return null
  if (draft.original && draft.timeHM === draft.original.timeHM) {
    const anchor = new Date(draft.original.nextRunAt)
    if (dateToISODate(anchor) === draft.dateISO) return anchor
  }
  return new Date(date.y, date.m - 1, date.d, time.h, time.m)
}

// --- Defaults / initialization ---

/** The default draft: a one-shot roughly an hour from now (seconds floored
 *  to the minute), empty name (the dialog's 1-shot suggestion fills it). */
export function defaultScheduleDraft(now: Date = new Date()): ScheduleDraft {
  const t = new Date(now.getTime() + 60 * 60 * 1000)
  t.setSeconds(0, 0)
  return {
    name: '',
    dateISO: dateToISODate(t),
    timeHM: dateToHM(t),
    recurrenceKind: 'none',
    interval: 1,
    weekdays: [t.getDay()],
    dayOfMonth: t.getDate(),
    singleSession: false,
  }
}

/** Initialize a draft from a loaded task (the edit-arming path): schedule
 *  fields round-trip from the task record; a parked task (no next_run_at)
 *  falls back to the default first firing. */
export function scheduleDraftFromTask(name: string, nextRunAt: string | undefined, recurrence: ScheduledTaskRecurrence | undefined, singleSession: boolean, now: Date = new Date()): ScheduleDraft {
  const base = defaultScheduleDraft(now)
  const nextRun = nextRunAt !== undefined ? new Date(nextRunAt) : null
  const valid = nextRun !== null && !Number.isNaN(nextRun.getTime())
  const draft: ScheduleDraft = {
    name,
    dateISO: valid ? dateToISODate(nextRun as Date) : base.dateISO,
    timeHM: valid ? dateToHM(nextRun as Date) : base.timeHM,
    recurrenceKind: recurrence === undefined ? 'none' : recurrence.kind,
    interval: recurrence?.interval ?? 1,
    original: valid && nextRunAt && nextRun
      ? { nextRunAt, timeHM: dateToHM(nextRun), recurrenceTime: recurrence?.time }
      : undefined,
    weekdays: recurrence?.weekdays !== undefined && recurrence.weekdays.length > 0
      ? [...recurrence.weekdays]
      : base.weekdays,
    dayOfMonth: recurrence?.day_of_month !== undefined && recurrence.day_of_month >= 1
      ? recurrence.day_of_month
      : (valid ? (nextRun as Date).getDate() : base.dayOfMonth),
    singleSession,
  }
  return draft
}

// --- Validation ---

/** Validate a draft against the backend's save contract. Returns null when
 *  the draft can be scheduled, or a human-readable reason (the dialog shows
 *  it and disables the confirm button). */
export function validateScheduleDraft(draft: ScheduleDraft, now: Date = new Date()): string | null {
  const date = parseISODate(draft.dateISO)
  if (date === null) return 'Pick a valid date'
  if (parseHM(draft.timeHM) === null) return 'Pick a valid time'
  if (draft.recurrenceKind !== 'none' && !isScheduleInterval(draft.interval)) {
    return `Interval must be a whole number between 1 and ${MAX_SCHEDULE_INTERVAL}`
  }
  if (draft.recurrenceKind === 'weekly') {
    const unique = new Set(draft.weekdays)
    if (unique.size === 0) return 'Weekly recurrence needs at least one weekday'
    for (const wd of unique) {
      if (wd < 0 || wd > 6) return 'Weekday is out of range'
    }
  }
  if (draft.recurrenceKind === 'monthly') {
    if (!Number.isInteger(draft.dayOfMonth) || draft.dayOfMonth < 1 || draft.dayOfMonth > 31) {
      return 'Day of month must be between 1 and 31'
    }
  }
  const first = draftDate(draft)
  if (first === null) return 'Pick a valid date and time'
  if (first.getTime() <= now.getTime()) {
    return 'The first firing must be in the future'
  }
  return null
}

// --- Wire translation ---

/** The recurrence blob for the input; undefined for a one-shot (the
 *  contract: a one-shot must not carry schedule fields). */
export function buildRecurrence(draft: ScheduleDraft): ScheduledTaskRecurrence | undefined {
  const kind = draft.recurrenceKind
  if (kind === 'none') return undefined
  const time = draft.original?.timeHM === draft.timeHM ? draft.original.recurrenceTime ?? draft.timeHM : draft.timeHM
  const rule = { kind, time, ...(draft.interval === 1 ? {} : { interval: draft.interval }) }
  if (kind === 'weekly') return { ...rule, weekdays: [...new Set(draft.weekdays)].sort((a, b) => a - b) }
  if (kind === 'monthly') return { ...rule, day_of_month: draft.dayOfMonth }
  return rule
}

/** The RFC3339 first-firing instant for the input (`next_run_at`). Seconds
 *  are always zero (the engine's tick is minute-granularity). */
export function computeNextRunAt(draft: ScheduleDraft): string {
  const first = draftDate(draft)
  // Called only after validateScheduleDraft passed; the impossible state
  // still needs a value, so fall back to "now + 1 minute".
  const date = first ?? new Date(Date.now() + 60_000)
  return `${date.getUTCFullYear()}-${pad2(date.getUTCMonth() + 1)}-${pad2(date.getUTCDate())}T${pad2(date.getUTCHours())}:${pad2(date.getUTCMinutes())}:00Z`
}

// --- Display ---

/** Compact human label of a draft (the toolbar's armed hint). */
export function scheduleSummaryLabel(draft: ScheduleDraft): string {
  const date = parseISODate(draft.dateISO)
  const dateLabel = date === null ? draft.dateISO : `${MONTHS_SHORT[date.m - 1]} ${date.d}, ${date.y}`
  if (draft.recurrenceKind === 'none') return `Once · ${dateLabel} ${draft.timeHM}`
  const cadence = scheduleCadence(draft.recurrenceKind, draft.interval)
  const day = draft.recurrenceKind === 'monthly' ? ` day ${draft.dayOfMonth}` : ''
  return `${cadence}${day} ${draft.timeHM} · first ${dateLabel}`
}

/** 'Dec 29, 2026' for the date picker trigger. */
export function formatDateLabel(dateISO: string): string {
  const date = parseISODate(dateISO)
  if (date === null) return dateISO
  return `${MONTHS_SHORT[date.m - 1]} ${date.d}, ${date.y}`
}
