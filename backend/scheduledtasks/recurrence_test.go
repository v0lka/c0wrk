package scheduledtasks

import (
	"encoding/json"
	"testing"
	"time"

	// tzdata embeds the zone database so the DST fixtures load identically
	// on every platform (test-only import; production uses time.Local).
	_ "time/tzdata"
)

// nyc is a DST-observing zone for the fixtures: 2026 transitions are
// Mar 8 02:00→03:00 (spring forward) and Nov 1 02:00→01:00 (fall back).
var nyc = mustLoadLocation("America/New_York")

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func at(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, loc)
}

func TestParseRecurrence(t *testing.T) {
	tests := []struct {
		name    string
		blob    string
		wantRec bool
		wantErr bool
	}{
		{name: "nil blob is a one-shot", blob: "", wantRec: false},
		{name: "null blob is a one-shot", blob: "null", wantRec: false},
		{name: "empty object is a one-shot", blob: "{}", wantRec: false},
		{name: "daily", blob: `{"kind":"daily","time":"09:30"}`, wantRec: true},
		{name: "weekly with weekdays", blob: `{"kind":"weekly","time":"09:30","weekdays":[1,3,5]}`, wantRec: true},
		{name: "monthly", blob: `{"kind":"monthly","time":"09:30","day_of_month":15}`, wantRec: true},
		{name: "unknown kind", blob: `{"kind":"hourly","time":"09:30"}`, wantErr: true},
		{name: "malformed time", blob: `{"kind":"daily","time":"9"}`, wantErr: true},
		{name: "hour out of range", blob: `{"kind":"daily","time":"24:00"}`, wantErr: true},
		{name: "minute out of range", blob: `{"kind":"daily","time":"09:60"}`, wantErr: true},
		{name: "weekly without weekdays", blob: `{"kind":"weekly","time":"09:30"}`, wantErr: true},
		{name: "weekday out of range", blob: `{"kind":"weekly","time":"09:30","weekdays":[7]}`, wantErr: true},
		{name: "day of month zero", blob: `{"kind":"monthly","time":"09:30","day_of_month":0}`, wantErr: true},
		{name: "day of month 32", blob: `{"kind":"monthly","time":"09:30","day_of_month":32}`, wantErr: true},
		{name: "not json", blob: `{kind`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := ParseRecurrence(json.RawMessage(tt.blob))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseRecurrence(%q) = %+v, want error", tt.blob, r)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRecurrence(%q) error: %v", tt.blob, err)
			}
			if r.Recurring() != tt.wantRec {
				t.Errorf("Recurring() = %v, want %v", r.Recurring(), tt.wantRec)
			}
		})
	}
}

func TestNextAfterDaily(t *testing.T) {
	loc := time.UTC
	r := Recurrence{Kind: RecurrenceDaily, TimeOfDay: "09:00"}

	tests := []struct {
		name string
		from time.Time
		want time.Time
	}{
		{"next day", at(2026, 3, 5, 9, 0, loc), at(2026, 3, 6, 9, 0, loc)},
		{"same day before firing", at(2026, 3, 5, 5, 0, loc), at(2026, 3, 5, 9, 0, loc)},
		{"same day at firing goes to tomorrow", at(2026, 3, 5, 9, 0, loc), at(2026, 3, 6, 9, 0, loc)},
		{"month rollover", at(2026, 1, 31, 9, 0, loc), at(2026, 2, 1, 9, 0, loc)},
		{"year rollover", at(2026, 12, 31, 9, 0, loc), at(2027, 1, 1, 9, 0, loc)},
		{"from a different zone converts to loc", at(2026, 3, 5, 9, 0, nyc), at(2026, 3, 6, 9, 0, loc)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := r.NextAfter(tt.from, loc)
			if err != nil {
				t.Fatalf("NextAfter: %v", err)
			}
			if !got.Equal(tt.want) {
				t.Errorf("NextAfter(%v) = %v, want %v", tt.from, got, tt.want)
			}
		})
	}
}

func TestNextAfterDailyDST(t *testing.T) {
	r := Recurrence{Kind: RecurrenceDaily, TimeOfDay: "09:00"}

	// Spring forward: 2026-03-08 02:00 EST → 03:00 EDT. The 09:00
	// wall-clock exists on both sides; the firing stays at 09:00 local and
	// only the offset moves.
	got, err := r.NextAfter(at(2026, 3, 7, 9, 0, nyc), nyc)
	if err != nil {
		t.Fatalf("NextAfter: %v", err)
	}
	if want := at(2026, 3, 8, 9, 0, nyc); !got.Equal(want) {
		t.Errorf("day before transition: got %v, want %v", got, want)
	}
	got, err = r.NextAfter(at(2026, 3, 8, 9, 0, nyc), nyc)
	if err != nil {
		t.Fatalf("NextAfter: %v", err)
	}
	if want := at(2026, 3, 9, 9, 0, nyc); !got.Equal(want) {
		t.Errorf("day after transition: got %v, want %v", got, want)
	}
	if _, offset := got.Zone(); offset != -4*int(time.Hour/time.Second) {
		t.Errorf("post-transition offset = %ds, want EDT (-4h)", offset)
	}

	// Fall back: 2026-11-01 02:00 EDT → 01:00 EST. Oct 31 09:00 EDT →
	// Nov 1 09:00 EST is a 25-hour day; the wall-clock firing survives.
	got, err = r.NextAfter(at(2026, 10, 31, 9, 0, nyc), nyc)
	if err != nil {
		t.Fatalf("NextAfter: %v", err)
	}
	if want := at(2026, 11, 1, 9, 0, nyc); !got.Equal(want) {
		t.Errorf("fall-back day: got %v, want %v", got, want)
	}
	if elapsed := got.Sub(at(2026, 10, 31, 9, 0, nyc)); elapsed != 25*time.Hour {
		t.Errorf("fall-back elapsed = %v, want 25h", elapsed)
	}
}

func TestNextAfterWeekly(t *testing.T) {
	loc := time.UTC
	// Mon/Wed/Fri at 09:00. 2026-03-06 is a Friday, 2026-03-08 a Sunday.
	r := Recurrence{Kind: RecurrenceWeekly, TimeOfDay: "09:00", Weekdays: []int{1, 3, 5}}

	tests := []struct {
		name string
		from time.Time
		want time.Time
	}{
		{"friday firing skips the weekend", at(2026, 3, 6, 9, 0, loc), at(2026, 3, 9, 9, 0, loc)},
		{"sunday morning finds monday", at(2026, 3, 8, 5, 0, loc), at(2026, 3, 9, 9, 0, loc)},
		{"friday after the firing skips to monday", at(2026, 3, 6, 10, 0, loc), at(2026, 3, 9, 9, 0, loc)},
		{"wednesday firing finds friday", at(2026, 3, 4, 9, 0, loc), at(2026, 3, 6, 9, 0, loc)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := r.NextAfter(tt.from, loc)
			if err != nil {
				t.Fatalf("NextAfter: %v", err)
			}
			if !got.Equal(tt.want) {
				t.Errorf("NextAfter(%v) = %v, want %v", tt.from, got, tt.want)
			}
		})
	}
}

func TestNextAfterMonthly(t *testing.T) {
	loc := time.UTC
	tests := []struct {
		name string
		r    Recurrence
		from time.Time
		want time.Time
	}{
		{
			name: "mid-month rolls to next month",
			r:    Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", DayOfMonth: 15},
			from: at(2026, 3, 15, 9, 0, loc), want: at(2026, 4, 15, 9, 0, loc),
		},
		{
			name: "before the day lands this month",
			r:    Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", DayOfMonth: 15},
			from: at(2026, 3, 5, 9, 0, loc), want: at(2026, 3, 15, 9, 0, loc),
		},
		{
			name: "day 31 clamps into february (non-leap)",
			r:    Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", DayOfMonth: 31},
			from: at(2026, 1, 31, 9, 0, loc), want: at(2026, 2, 28, 9, 0, loc),
		},
		{
			name: "clamped february firing keeps the 31st next month",
			r:    Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", DayOfMonth: 31},
			from: at(2026, 2, 28, 9, 0, loc), want: at(2026, 3, 31, 9, 0, loc),
		},
		{
			name: "day 31 clamps into april",
			r:    Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", DayOfMonth: 31},
			from: at(2026, 3, 31, 9, 0, loc), want: at(2026, 4, 30, 9, 0, loc),
		},
		{
			name: "leap february keeps day 29",
			r:    Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", DayOfMonth: 29},
			from: at(2028, 1, 29, 9, 0, loc), want: at(2028, 2, 29, 9, 0, loc),
		},
		{
			name: "year rollover",
			r:    Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", DayOfMonth: 31},
			from: at(2026, 12, 31, 9, 0, loc), want: at(2027, 1, 31, 9, 0, loc),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.r.NextAfter(tt.from, loc)
			if err != nil {
				t.Fatalf("NextAfter: %v", err)
			}
			if !got.Equal(tt.want) {
				t.Errorf("NextAfter(%v) = %v, want %v", tt.from, got, tt.want)
			}
		})
	}
}

func TestAdvanceCollapsesMissedIntervals(t *testing.T) {
	loc := time.UTC
	r := Recurrence{Kind: RecurrenceDaily, TimeOfDay: "09:00"}

	// Anchor Monday 09:00, now Friday 08:00 — four missed firings collapse
	// into one dispatch; the next firing is this morning at 09:00.
	got, err := r.Advance(at(2026, 3, 2, 9, 0, loc), at(2026, 3, 6, 8, 0, loc), loc)
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if want := at(2026, 3, 6, 9, 0, loc); !got.Equal(want) {
		t.Errorf("Advance = %v, want %v", got, want)
	}

	// now exactly at a firing time: that firing is the current dispatch,
	// the advance lands strictly after it.
	got, err = r.Advance(at(2026, 3, 6, 9, 0, loc), at(2026, 3, 6, 9, 0, loc), loc)
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if want := at(2026, 3, 7, 9, 0, loc); !got.Equal(want) {
		t.Errorf("Advance at firing time = %v, want %v", got, want)
	}

	// A weekly cadence missed for two weeks lands on the next matching day.
	w := Recurrence{Kind: RecurrenceWeekly, TimeOfDay: "09:00", Weekdays: []int{1}}
	got, err = w.Advance(at(2026, 3, 2, 9, 0, loc), at(2026, 3, 13, 10, 0, loc), loc)
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if want := at(2026, 3, 16, 9, 0, loc); !got.Equal(want) {
		t.Errorf("weekly Advance = %v, want %v", got, want)
	}
}

func TestAdvanceAcrossDSTBoundary(t *testing.T) {
	// Daily 09:00 New York, missed across the 2026-03-08 spring-forward:
	// the advance lands on the first post-now 09:00 wall-clock, on the
	// EDT side of the transition.
	r := Recurrence{Kind: RecurrenceDaily, TimeOfDay: "09:00"}
	got, err := r.Advance(at(2026, 3, 6, 9, 0, nyc), at(2026, 3, 10, 7, 30, nyc), nyc)
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if want := at(2026, 3, 10, 9, 0, nyc); !got.Equal(want) {
		t.Errorf("Advance = %v, want %v", got, want)
	}
	if _, offset := got.Zone(); offset != -4*int(time.Hour/time.Second) {
		t.Errorf("offset = %ds, want EDT (-4h)", offset)
	}
}

func TestAdvanceLongBacklog(t *testing.T) {
	// A year of missed daily firings still advances cheaply and lands on
	// the first future firing.
	loc := time.UTC
	r := Recurrence{Kind: RecurrenceDaily, TimeOfDay: "09:00"}
	got, err := r.Advance(at(2024, 3, 1, 9, 0, loc), at(2026, 3, 1, 10, 0, loc), loc)
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if want := at(2026, 3, 2, 9, 0, loc); !got.Equal(want) {
		t.Errorf("Advance = %v, want %v", got, want)
	}
}

func TestRecurrenceInterval(t *testing.T) {
	for blob, want := range map[string]int{
		`{"kind":"daily","time":"09:00"}`:                1,
		`{"kind":"daily","time":"09:00","interval":1}`:   1,
		`{"kind":"daily","time":"09:00","interval":365}`: 365,
	} {
		r, err := ParseRecurrence(json.RawMessage(blob))
		if err != nil || r.Interval != want {
			t.Errorf("ParseRecurrence(%s) = %+v, %v; want interval %d", blob, r, err, want)
		}
	}
	for _, n := range []string{"-1", "0", "1.5", "366", `"2"`} {
		if _, err := ParseRecurrence(json.RawMessage(`{"kind":"daily","time":"09:00","interval":` + n + `}`)); err == nil {
			t.Errorf("accepted interval %s", n)
		}
	}
}

func TestAdvanceCalendarIntervals(t *testing.T) {
	daily := Recurrence{Kind: RecurrenceDaily, TimeOfDay: "09:00", Interval: 3}
	weekly := Recurrence{Kind: RecurrenceWeekly, TimeOfDay: "09:00", Interval: 2, Weekdays: []int{0, 3, 1, 3}}
	monthly := Recurrence{Kind: RecurrenceMonthly, TimeOfDay: "09:00", Interval: 2, DayOfMonth: 31}
	for _, tc := range []struct {
		name              string
		rule              Recurrence
		anchor, now, want time.Time
	}{
		{"spring gap keeps local hour", daily, at(2026, 3, 6, 9, 0, nyc), at(2026, 3, 8, 12, 0, nyc), at(2026, 3, 9, 9, 0, nyc)},
		{"fall back exact tick", daily, at(2026, 10, 30, 9, 0, nyc), at(2026, 11, 2, 9, 0, nyc), at(2026, 11, 5, 9, 0, nyc)},
		{"unselected Tuesday anchor", weekly, at(2026, 3, 3, 9, 0, nyc), at(2026, 3, 3, 12, 0, nyc), at(2026, 3, 4, 9, 0, nyc)},
		{"Sunday ends active week", weekly, at(2026, 3, 4, 9, 0, nyc), at(2026, 3, 8, 8, 0, nyc), at(2026, 3, 8, 9, 0, nyc)},
		{"skip inactive Monday", weekly, at(2026, 3, 8, 9, 0, nyc), at(2026, 3, 9, 8, 0, nyc), at(2026, 3, 16, 9, 0, nyc)},
		{"catch up inside active week", weekly, at(2026, 3, 2, 9, 0, nyc), at(2026, 3, 30, 9, 0, nyc), at(2026, 4, 1, 9, 0, nyc)},
		{"leap month", monthly, at(2027, 12, 31, 9, 0, nyc), at(2028, 2, 28, 12, 0, nyc), at(2028, 2, 29, 9, 0, nyc)},
		{"restore 31 after clamps", monthly, at(2027, 12, 31, 9, 0, nyc), at(2028, 7, 15, 9, 0, nyc), at(2028, 8, 31, 9, 0, nyc)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.rule.Advance(tc.anchor.UTC(), tc.now.UTC(), nyc)
			if err != nil || !got.Equal(tc.want) {
				t.Fatalf("Advance = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestNextAfterOneShotRejected(t *testing.T) {
	r := Recurrence{}
	if _, err := r.NextAfter(time.Now(), time.UTC); err == nil {
		t.Fatal("NextAfter on a one-shot must fail")
	}
}
