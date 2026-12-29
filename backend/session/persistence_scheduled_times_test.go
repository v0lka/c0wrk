package session

import (
	"errors"
	"testing"
	"time"
)

func TestScheduledMixedTimestampMigration(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()
	base := time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC)
	east := base.In(time.FixedZone("MSK", 3*3600))
	west := base.Add(2 * time.Nanosecond).In(time.FixedZone("EST", -5*3600))
	for _, id := range []string{"early", "late", "whole"} {
		if err := store.SaveScheduledTask(ctx, scheduledTaskFixture(id, base)); err != nil {
			t.Fatal(err)
		}
	}
	// Reproduce both the default driver's Go strings and whole-second RFC3339.
	if _, err := store.db.ExecContext(ctx, `UPDATE scheduled_tasks SET next_run_at = CASE id
		WHEN 'early' THEN ? WHEN 'late' THEN ? ELSE ? END, created_at = ?, last_run_at = ?`,
		east.Add(-time.Hour).String(), west.String(), base.Format(time.RFC3339), east.String(), west.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO scheduled_task_runs(id, task_id, started_at, status)
		VALUES ('legacy', 'late', ?, 'dispatched')`, west.String()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var err error
		store, err = NewSQLiteSessionStore(store.db)
		if err != nil {
			t.Fatal(err)
		}
	}
	middle := base.Add(time.Nanosecond)
	if err := store.SaveScheduledTask(ctx, scheduledTaskFixture("middle", middle)); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveScheduledTaskRun(ctx, ScheduledTaskRun{ID: "current", TaskID: "late", StartedAt: middle, Status: ScheduledRunFailed}); err != nil {
		t.Fatal(err)
	}
	all, err := store.ListScheduledTasksByProject(ctx, testProjectID)
	if err != nil || len(all) != 4 || all[0].ID != "early" || all[1].ID != "whole" || all[2].ID != "middle" || all[3].ID != "late" {
		t.Fatalf("mixed list order: %+v, %v", all, err)
	}
	if !all[3].CreatedAt.Equal(base) || all[3].LastRunAt == nil || !all[3].LastRunAt.Equal(west) {
		t.Fatalf("legacy bookkeeping: %+v", all[3])
	}
	due, err := store.ListDueScheduledTasks(ctx, east.Add(time.Nanosecond))
	if err != nil || len(due) != 3 || due[0].ID != "early" || due[1].ID != "whole" || due[2].ID != "middle" {
		t.Fatalf("mixed due order: %+v, %v", due, err)
	}
	runs, err := store.ListScheduledTaskRuns(ctx, "late")
	if err != nil || len(runs) != 2 || runs[0].ID != "legacy" || !runs[0].StartedAt.Equal(west) {
		t.Fatalf("mixed ledger: %+v, %v", runs, err)
	}
	summaries, err := store.ListScheduledTaskRunSummaries(ctx, []string{"late"})
	if err != nil || summaries["late"].Last == nil || summaries["late"].Last.ID != "legacy" {
		t.Fatalf("mixed summary: %+v, %v", summaries, err)
	}
	if err := store.UpdateScheduledTaskSchedule(ctx, "late", &middle, nil, nil); !errors.Is(err, ErrScheduledTaskScheduleRace) {
		t.Fatalf("stale CAS: %v", err)
	}
	if err := store.UpdateScheduledTaskSchedule(ctx, "late", &west, nil, &west); err != nil {
		t.Fatalf("legacy CAS: %v", err)
	}
	if err := store.UpdateScheduledTaskSchedule(ctx, "late", nil, &middle, &west); err != nil {
		t.Fatalf("parked CAS: %v", err)
	}
}

func TestScheduledAuthorUpdateRejectsConsumedOccurrence(t *testing.T) {
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	advanced := at.Add(24 * time.Hour)
	for _, tc := range []struct {
		name string
		tick time.Time
		next *time.Time
	}{
		{"first run advances", at, &advanced},
		{"late run parks", at.Add(time.Minute), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			ctx := t.Context()
			task := scheduledTaskFixture("slow-save", at)
			if tc.next != nil {
				task.LastRunAt = nil
			}
			if err := store.SaveScheduledTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			edit, err := store.LoadScheduledTask(ctx, task.ID)
			if err != nil || edit == nil {
				t.Fatalf("load edit: %+v, %v", edit, err)
			}
			// The engine finishes while the editor converts its attachments.
			if err := store.UpdateScheduledTaskSchedule(ctx, task.ID, &at, tc.next, &tc.tick); err != nil {
				t.Fatal(err)
			}
			edit.Name, edit.Params = "stale", nil
			if err := store.UpdateScheduledTaskRow(ctx, *edit); !errors.Is(err, ErrScheduledTaskEditConflict) {
				t.Fatalf("expected edit conflict, got %v", err)
			}
			got, err := store.LoadScheduledTask(ctx, task.ID)
			if err != nil || got == nil {
				t.Fatalf("reload: %+v, %v", got, err)
			}
			task.NextRunAt, task.LastRunAt = tc.next, &tc.tick
			assertScheduledTaskEqual(t, *got, task)
			if due, err := store.ListDueScheduledTasks(ctx, tc.tick); err != nil || len(due) != 0 {
				t.Fatalf("due after stale save: %+v, %v", due, err)
			}
		})
	}
}

func TestScheduledAuthorUpdatePreservesConcurrentBookkeeping(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()
	at := time.Date(2026, 12, 30, 6, 0, 0, 123, time.UTC)
	task := scheduledTaskFixture("edited", at)
	if err := store.SaveScheduledTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	advanced := at.Add(time.Hour)
	if err := store.UpdateScheduledTaskSchedule(ctx, task.ID, &at, &advanced, &at); err != nil {
		t.Fatal(err)
	}
	if err := store.SetScheduledTaskPinned(ctx, task.ID, false); err != nil {
		t.Fatal(err)
	}
	chosen := advanced.Add(time.Nanosecond)
	edit := task
	edit.Name, edit.NextRunAt, edit.CreatedAt = "replacement", &chosen, time.Time{}
	if err := store.UpdateScheduledTaskRow(ctx, edit); err != nil {
		t.Fatal(err)
	}
	edit.ProjectID, edit.Name = "other", "wrong project"
	if err := store.UpdateScheduledTaskRow(ctx, edit); err == nil {
		t.Error("accepted cross-project edit")
	}
	if err := store.UpdateScheduledTaskSchedule(ctx, task.ID, &advanced, nil, nil); !errors.Is(err, ErrScheduledTaskScheduleRace) {
		t.Errorf("stale firing after edit: %v", err)
	}
	got, err := store.LoadScheduledTask(ctx, task.ID)
	if err != nil || got == nil {
		t.Fatalf("load: %+v, %v", got, err)
	}
	task.Name, task.NextRunAt, task.LastRunAt, task.Pinned = "replacement", &chosen, &at, false
	assertScheduledTaskEqual(t, *got, task)
}
