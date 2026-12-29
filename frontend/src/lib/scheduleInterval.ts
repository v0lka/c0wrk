import type { ScheduledTaskRecurrence } from '@/types/models'

export const MAX_SCHEDULE_INTERVAL = 365

export function isScheduleInterval(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 1 && value <= MAX_SCHEDULE_INTERVAL
}

const units = { daily: 'day', weekly: 'week', monthly: 'month' }
const labels = { daily: 'Daily', weekly: 'Weekly', monthly: 'Monthly' }

export function scheduleUnit(kind: ScheduledTaskRecurrence['kind'], interval: number): string {
  return `${units[kind]}${interval === 1 ? '' : 's'}`
}

export function scheduleCadence(kind: ScheduledTaskRecurrence['kind'], interval = 1): string {
  return interval === 1 ? labels[kind] : `Every ${interval} ${scheduleUnit(kind, interval)}`
}
