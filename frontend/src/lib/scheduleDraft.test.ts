// Unit tests for lib/scheduleDraft.ts — the pure schedule-draft helpers:
// defaults, validation against the backend's save contract, the recurrence
// wire translation, the RFC3339 first-firing computation, and the task
// round-trip initialization. All dates are constructed LOCALLY (the draft is
// a local wall-clock; the engine fires recurrences in local time).

import { describe, it, expect } from 'vitest'
import {
  defaultScheduleDraft,
  scheduleDraftFromTask,
  validateScheduleDraft,
  buildRecurrence,
  computeNextRunAt,
  scheduleSummaryLabel,
  formatDateLabel,
  dateToISODate,
  dateToHM,
  type ScheduleDraft,
} from './scheduleDraft'

/** A fixed "now" for deterministic validation: 2026-12-28 14:00 local. */
const NOW = new Date(2026, 11, 28, 14, 0, 0)

/** A valid one-shot draft 2h in the future of NOW. */
function validDraft(overrides: Partial<ScheduleDraft> = {}): ScheduleDraft {
  return {
    name: '',
    dateISO: '2026-12-28',
    timeHM: '16:00',
    recurrenceKind: 'none',
    interval: 1,
    weekdays: [1],
    dayOfMonth: 15,
    singleSession: false,
    ...overrides,
  }
}

describe('defaultScheduleDraft', () => {
  it('defaults to a one-shot roughly an hour ahead with an empty name', () => {
    const d = defaultScheduleDraft(new Date(2026, 11, 28, 14, 23, 45))
    expect(d.name).toBe('')
    expect(d.recurrenceKind).toBe('none')
    expect(d.singleSession).toBe(false)
    expect(d.dateISO).toBe('2026-12-28')
    // +1h with seconds floored to the minute.
    expect(d.timeHM).toBe('15:23')
  })

  it('rolls across midnight when now is late evening', () => {
    const d = defaultScheduleDraft(new Date(2026, 11, 28, 23, 30, 0))
    expect(d.dateISO).toBe('2026-12-29')
    expect(d.timeHM).toBe('00:30')
  })
})

describe('dateToISODate / dateToHM', () => {
  it('formats local date and wall-clock parts', () => {
    const d = new Date(2027, 2, 5, 9, 5, 0)
    expect(dateToISODate(d)).toBe('2027-03-05')
    expect(dateToHM(d)).toBe('09:05')
  })
})

describe('validateScheduleDraft', () => {
  it('accepts a future one-shot', () => {
    expect(validateScheduleDraft(validDraft(), NOW)).toBeNull()
  })

  it('rejects a first firing at or before now (the engine would fire it immediately)', () => {
    expect(validateScheduleDraft(validDraft({ timeHM: '13:00' }), NOW)).not.toBeNull()
    expect(validateScheduleDraft(validDraft({ timeHM: '14:00' }), NOW)).not.toBeNull()
    expect(validateScheduleDraft(validDraft({ timeHM: '14:01' }), NOW)).toBeNull()
  })

  it('rejects impossible dates and malformed times', () => {
    expect(validateScheduleDraft(validDraft({ dateISO: '2026-02-31' }), NOW)).not.toBeNull()
    expect(validateScheduleDraft(validDraft({ dateISO: 'not-a-date' }), NOW)).not.toBeNull()
    expect(validateScheduleDraft(validDraft({ timeHM: '25:00' }), NOW)).not.toBeNull()
    expect(validateScheduleDraft(validDraft({ timeHM: '09:60' }), NOW)).not.toBeNull()
    expect(validateScheduleDraft(validDraft({ timeHM: '9:00' }), NOW)).not.toBeNull()
  })

  it('rejects weekly without weekdays, and out-of-range weekdays', () => {
    expect(
      validateScheduleDraft(validDraft({ recurrenceKind: 'weekly', weekdays: [] }), NOW),
    ).not.toBeNull()
    expect(
      validateScheduleDraft(validDraft({ recurrenceKind: 'weekly', weekdays: [7] }), NOW),
    ).not.toBeNull()
    expect(
      validateScheduleDraft(validDraft({ recurrenceKind: 'weekly', weekdays: [0, 3] }), NOW),
    ).toBeNull()
  })

  it('rejects monthly day-of-month outside 1..31 (NaN included)', () => {
    expect(
      validateScheduleDraft(validDraft({ recurrenceKind: 'monthly', dayOfMonth: 0 }), NOW),
    ).not.toBeNull()
    expect(
      validateScheduleDraft(validDraft({ recurrenceKind: 'monthly', dayOfMonth: 32 }), NOW),
    ).not.toBeNull()
    expect(
      validateScheduleDraft(validDraft({ recurrenceKind: 'monthly', dayOfMonth: Number.NaN }), NOW),
    ).not.toBeNull()
    expect(
      validateScheduleDraft(validDraft({ recurrenceKind: 'monthly', dayOfMonth: 31 }), NOW),
    ).toBeNull()
  })
})

describe('recurrence intervals', () => {
  it('defaults legacy rules to 1 and rejects invalid intervals only for recurring tasks', () => {
    expect(defaultScheduleDraft(NOW).interval).toBe(1)
    expect(scheduleDraftFromTask('', undefined, { kind: 'daily' }, false, NOW).interval).toBe(1)
    for (const interval of [0, -1, 1.5, 366, Number.NaN]) {
      expect(validateScheduleDraft(validDraft({ recurrenceKind: 'daily', interval }), NOW)).toMatch(/Interval/)
      expect(validateScheduleDraft(validDraft({ interval }), NOW)).toBeNull()
    }
  })

  it('round-trips the interval and local anchor for every kind', () => {
    for (const recurrenceKind of ['daily', 'weekly', 'monthly'] as const) {
      const draft = validDraft({ recurrenceKind, interval: 365 })
      expect(validateScheduleDraft(draft, NOW)).toBeNull()
      const rule = buildRecurrence(draft)
      expect(rule?.interval).toBe(365)
      const anchor = computeNextRunAt(draft)
      const edit = scheduleDraftFromTask('', anchor, rule, false, NOW)
      expect(buildRecurrence(edit)).toEqual(rule)
      expect(computeNextRunAt(edit)).toBe(anchor)
      expect(scheduleSummaryLabel(edit)).toContain('Every 365')
    }
  })

  it('keeps a distinct recurring time on interval-only edits', () => {
    const anchor = new Date(2027, 2, 14, 3, 30).toISOString()
    const draft = scheduleDraftFromTask('', anchor, { kind: 'daily', time: '02:30' }, false, NOW)
    draft.interval = 2
    expect(buildRecurrence(draft)).toEqual({ kind: 'daily', time: '02:30', interval: 2 })
    expect(new Date(computeNextRunAt(draft)).toISOString()).toBe(anchor)
    draft.timeHM = '10:00'
    expect(buildRecurrence(draft)?.time).toBe('10:00')
  })
})

describe('buildRecurrence', () => {
  it('maps a one-shot to undefined (no schedule fields on the wire)', () => {
    expect(buildRecurrence(validDraft())).toBeUndefined()
  })

  it('maps daily to kind + time-of-day', () => {
    expect(buildRecurrence(validDraft({ recurrenceKind: 'daily' }))).toEqual({
      kind: 'daily',
      time: '16:00',
    })
  })

  it('maps weekly to deduplicated sorted weekdays', () => {
    expect(
      buildRecurrence(validDraft({ recurrenceKind: 'weekly', weekdays: [5, 1, 5, 3] })),
    ).toEqual({ kind: 'weekly', time: '16:00', weekdays: [1, 3, 5] })
  })

  it('maps monthly to day-of-month', () => {
    expect(buildRecurrence(validDraft({ recurrenceKind: 'monthly', dayOfMonth: 15 }))).toEqual({
      kind: 'monthly',
      time: '16:00',
      day_of_month: 15,
    })
  })
})

describe('computeNextRunAt', () => {
  it('renders the local wall-clock as a UTC RFC3339 instant with zero seconds', () => {
    // 2026-12-28 16:00 LOCAL — the expected UTC depends on the zone, so the
    // assertion round-trips through the same local constructors.
    const iso = computeNextRunAt(validDraft())
    const back = new Date(iso)
    expect(back.getFullYear()).toBe(2026)
    expect(back.getMonth()).toBe(11)
    expect(back.getDate()).toBe(28)
    expect(back.getHours()).toBe(16)
    expect(back.getMinutes()).toBe(0)
    expect(back.getSeconds()).toBe(0)
    expect(iso).toMatch(/^2026-12-28T\d{2}:00:00Z$/)
  })
})

describe('scheduleDraftFromTask', () => {
  it('round-trips a recurring task schedule', () => {
    const draft = scheduleDraftFromTask(
      'Nightly build',
      new Date(2027, 0, 2, 3, 30).toISOString(),
      { kind: 'weekly', time: '03:30', weekdays: [2, 4] },
      true,
    )
    expect(draft.name).toBe('Nightly build')
    expect(draft.dateISO).toBe('2027-01-02')
    expect(draft.timeHM).toBe('03:30')
    expect(draft.recurrenceKind).toBe('weekly')
    expect(draft.weekdays).toEqual([2, 4])
    expect(draft.singleSession).toBe(true)
  })

  it('falls back to defaults for a parked task (no next_run_at)', () => {
    const now = new Date(2026, 11, 28, 14, 0, 0)
    const draft = scheduleDraftFromTask('Parked', undefined, undefined, false, now)
    expect(draft.name).toBe('Parked')
    expect(draft.recurrenceKind).toBe('none')
    expect(draft.dateISO).toBe('2026-12-28')
    expect(draft.timeHM).toBe('15:00')
  })
})

describe('display labels', () => {
  it('formats date labels and summaries per kind', () => {
    expect(formatDateLabel('2026-12-28')).toBe('Dec 28, 2026')
    expect(scheduleSummaryLabel(validDraft({ name: 'x' }))).toBe('Once · Dec 28, 2026 16:00')
    expect(scheduleSummaryLabel(validDraft({ recurrenceKind: 'daily' }))).toBe('Daily 16:00 · first Dec 28, 2026')
    expect(scheduleSummaryLabel(validDraft({ recurrenceKind: 'monthly' }))).toBe(
      'Monthly day 15 16:00 · first Dec 28, 2026',
    )
  })
})
