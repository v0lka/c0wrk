// Package scheduledtasks is the trigger engine of the scheduled-task
// feature: a minute-granularity ticker that fires the due tasks persisted
// by backend/session (specs' scheduled_tasks tables) and dispatches their
// frozen sends through the existing SendMessage gates. The persistence
// contract — task rows, run ledger, the sessions.scheduled_task_id marker —
// lives in backend/session/persistence_scheduled.go; recurrence and params
// blobs are opaque there and THIS package owns their shapes.
package scheduledtasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// RecurrenceKind selects the firing cadence of a recurring task.
type RecurrenceKind string

const (
	RecurrenceDaily   RecurrenceKind = "daily"   // Local calendar days.
	RecurrenceWeekly  RecurrenceKind = "weekly"  // Selected weekdays in active weeks.
	RecurrenceMonthly RecurrenceKind = "monthly" // DayOfMonth clamped to the active month.
)

// Recurrence is the firing schedule of a recurring scheduled task — the
// shape the scheduled_tasks.recurrence blob carries. All times are LOCAL
// wall-clock: the firing time survives DST shifts (a 09:00 daily fires at
// 09:00 on both sides of a transition). An empty Kind — an absent or empty
// recurrence blob — is a one-shot: the task fires once at next_run_at and
// is then removed.
type Recurrence struct {
	Kind       RecurrenceKind `json:"kind"`
	Interval   int            `json:"interval,omitempty"`     // Zero in Go literals means omitted (step 1).
	TimeOfDay  string         `json:"time"`                   // "HH:MM", 24-hour local wall-clock
	Weekdays   []int          `json:"weekdays,omitempty"`     // weekly: 0=Sunday..6=Saturday
	DayOfMonth int            `json:"day_of_month,omitempty"` // monthly: 1..31, clamped to the month
}

// maxAdvanceSteps bounds the catch-up advancement loop (Advance): a task
// missed for years iterates once per interval (a century of daily firings
// is ~36.5k steps), while a degenerate schedule that never lands past now
// must park instead of spinning. 100k steps is seconds-cheap and far past
// any sane backlog.
const maxAdvanceSteps = 100_000

// ParseRecurrence decodes a recurrence blob. A nil, "null" or empty-object
// blob decodes to the zero Recurrence (a one-shot) with no error; a set
// Kind must validate.
func ParseRecurrence(blob json.RawMessage) (Recurrence, error) {
	if len(blob) == 0 || string(blob) == "null" {
		return Recurrence{}, nil
	}
	r := Recurrence{Interval: 1}
	if err := json.Unmarshal(blob, &r); err != nil {
		return Recurrence{}, fmt.Errorf("decode recurrence: %w", err)
	}
	if r.Interval == 0 {
		return Recurrence{}, errors.New("recurrence interval must be positive")
	}
	if r.Kind == "" {
		return Recurrence{}, nil
	}
	if err := r.Validate(); err != nil {
		return Recurrence{}, err
	}
	return r, nil
}

// Recurring reports whether the schedule fires again after each firing
// (false = a one-shot).
func (r Recurrence) Recurring() bool { return r.Kind != "" }

// Validate checks the schedule's fields against its Kind.
func (r Recurrence) Validate() error {
	if r.Interval < 0 || r.Interval > 365 {
		return fmt.Errorf("recurrence interval %d out of range 1..365", r.Interval)
	}
	switch r.Kind {
	case RecurrenceDaily, RecurrenceWeekly, RecurrenceMonthly:
	default:
		return fmt.Errorf("unknown recurrence kind %q", string(r.Kind))
	}
	if _, _, err := r.wallClock(); err != nil {
		return err
	}
	switch r.Kind {
	case RecurrenceWeekly:
		if len(r.Weekdays) == 0 {
			return errors.New("weekly recurrence requires at least one weekday")
		}
		for _, wd := range r.Weekdays {
			if wd < 0 || wd > 6 {
				return fmt.Errorf("weekday %d out of range 0..6", wd)
			}
		}
	case RecurrenceMonthly:
		if r.DayOfMonth < 1 || r.DayOfMonth > 31 {
			return fmt.Errorf("day of month %d out of range 1..31", r.DayOfMonth)
		}
	}
	return nil
}

// wallClock parses TimeOfDay into hour and minute.
func (r Recurrence) wallClock() (hour, minute int, err error) {
	var h, m int
	if n, parseErr := fmt.Sscanf(r.TimeOfDay, "%d:%d", &h, &m); parseErr != nil || n != 2 {
		return 0, 0, fmt.Errorf("recurrence time %q is not HH:MM", r.TimeOfDay)
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("recurrence time %q is out of range", r.TimeOfDay)
	}
	return h, m, nil
}

// fireAt builds the local wall-clock firing time; time.Date normalizes
// overflowing components (day 32 → next month) and DST-gap wall-clocks.
func fireAt(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, loc)
}

// daysInMonth returns the number of days in the (possibly overflowing)
// year/month — time.Date normalizes month 13 to January of the next year,
// and day 0 to the last day of the preceding month.
func daysInMonth(year int, month time.Month) int {
	return fireAt(year, month+1, 0, 0, 0, time.UTC).Day()
}

// clampDayOfMonth bounds day to the month's length — a monthly firing on
// the 29th/30th/31st lands on the month's last day instead of spilling
// into the next month, so the user's chosen day survives short months.
func clampDayOfMonth(day, year int, month time.Month) int {
	if n := daysInMonth(year, month); day > n {
		return n
	}
	return day
}

// weekdaySet indexes the schedule's weekday numbers (0=Sunday..6=Saturday)
// to time.Weekday values.
func (r Recurrence) weekdaySet() [7]bool {
	var set [7]bool
	for _, wd := range r.Weekdays {
		if wd >= 0 && wd <= 6 {
			set[wd] = true
		}
	}
	return set
}

// NextAfter returns the first firing strictly after from, on the local
// wall-clock in loc. The wall-clock time survives DST transitions (the
// firing is rebuilt with time.Date in the zone's current offset; a
// wall-clock that falls inside a DST gap normalizes per time.Date).
func (r Recurrence) NextAfter(from time.Time, loc *time.Location) (time.Time, error) {
	if !r.Recurring() {
		return time.Time{}, errors.New("one-shot recurrence has no next firing")
	}
	if err := r.Validate(); err != nil {
		return time.Time{}, err
	}
	hour, minute, err := r.wallClock()
	if err != nil {
		return time.Time{}, err
	}
	local := from.In(loc)
	y, mo, d := local.Date()
	step := max(1, r.Interval)

	switch r.Kind {
	case RecurrenceDaily:
		cand := fireAt(y, mo, d, hour, minute, loc)
		if !cand.After(local) {
			cand = fireAt(y, mo, d+step, hour, minute, loc)
		}
		return cand, nil

	case RecurrenceWeekly:
		set := r.weekdaySet()
		// Convert Sunday=0 to a Monday-relative offset before skipping weeks.
		monday := d - (int(local.Weekday())+6)%7
		for _, start := range [...]int{monday, monday + 7*step} {
			for offset := range 7 {
				if !set[(offset+1)%7] {
					continue
				}
				cand := fireAt(y, mo, start+offset, hour, minute, loc)
				if cand.After(local) {
					return cand, nil
				}
			}
		}
		return time.Time{}, errors.New("weekly recurrence found no firing in active weeks")

	case RecurrenceMonthly:
		cand := fireAt(y, mo, clampDayOfMonth(r.DayOfMonth, y, mo), hour, minute, loc)
		if !cand.After(local) {
			mo += time.Month(step)
			cand = fireAt(y, mo, clampDayOfMonth(r.DayOfMonth, y, mo), hour, minute, loc)
		}
		return cand, nil
	}
	return time.Time{}, fmt.Errorf("unknown recurrence kind %q", string(r.Kind))
}

// Advance walks the schedule forward from anchor (the missed firing — in
// the past at a due tick) to the first firing strictly after now, so N
// missed intervals collapse into exactly one dispatch. The iteration
// budget guards a degenerate schedule that never lands past now.
func (r Recurrence) Advance(anchor, now time.Time, loc *time.Location) (time.Time, error) {
	next := anchor
	for steps := 0; steps < maxAdvanceSteps; steps++ {
		var err error
		next, err = r.NextAfter(next, loc)
		if err != nil {
			return time.Time{}, err
		}
		if next.After(now) {
			return next, nil
		}
	}
	return time.Time{}, errors.New("recurrence did not advance past now within the iteration budget")
}
