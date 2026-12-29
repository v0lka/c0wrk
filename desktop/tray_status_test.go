// SPDX-License-Identifier: Apache-2.0
//
// tray_status_test.go — pins the Go status derivation against the parity
// table mirrored from frontend/src/lib/activeSessions.test.ts: the tray
// menu is a THIRD surface painting the same session statuses as the radar
// and the session list, and this table is the contract that the two
// implementations (TS and Go) cannot drift apart. Cases are named after
// the frontend cases they mirror; a change here or there is a spec-level
// finding (specs/domains/tray.md owns the pairing).

package desktop

import (
	"testing"

	"github.com/v0lka/c0wrk/backend/session"
)

// statusCase is one deriveTraySessionStatus parity case. The names mirror
// the frontend test wording so a diff review can line the two files up.
type statusCase struct {
	name string
	in   traySessionStatusInput
	want traySessionStatus
}

// parityDerivationCases is the deriveSessionStatus parity table
// (activeSessions.test.ts, "deriveSessionStatus" block).
var parityDerivationCases = []statusCase{
	{"idle: nothing live, nothing unfinished", traySessionStatusInput{}, trayStatusIdle},
	{"pending (yellow): unresolved HITL prompt", traySessionStatusInput{HasPendingHITL: true}, trayStatusPending},
	{"failed (red): db unfinished_task_status failed", traySessionStatusInput{UnfinishedStatus: "failed"}, trayStatusFailed},
	{"active (green): live running flag", traySessionStatusInput{TaskActive: true}, trayStatusActive},
	{"active (green): db status in_progress without live flags", traySessionStatusInput{UnfinishedStatus: "in_progress"}, trayStatusActive},
	{"paused (gray): live paused flag", traySessionStatusInput{Paused: true}, trayStatusPaused},
	{"paused (gray): db status paused without live flags", traySessionStatusInput{UnfinishedStatus: "paused"}, trayStatusPaused},
	{"archived renders idle even with unfinished work", traySessionStatusInput{Archived: true, HasPendingHITL: true, UnfinishedStatus: "failed"}, trayStatusIdle},
	{"pending beats failed", traySessionStatusInput{HasPendingHITL: true, UnfinishedStatus: "failed"}, trayStatusPending},
	{"pending beats active and paused", traySessionStatusInput{HasPendingHITL: true, TaskActive: true, Paused: true}, trayStatusPending},
	{"failed beats active (restart-race never paints failure green)", traySessionStatusInput{UnfinishedStatus: "failed", TaskActive: true}, trayStatusFailed},
	{"failed beats paused", traySessionStatusInput{UnfinishedStatus: "failed", Paused: true}, trayStatusFailed},
	{"active beats paused (live running beats live suspended)", traySessionStatusInput{TaskActive: true, Paused: true}, trayStatusActive},
	{"an unknown non-empty status renders active, not idle", traySessionStatusInput{UnfinishedStatus: "queued"}, trayStatusActive},
}

func TestDeriveTraySessionStatus_ParityTable(t *testing.T) {
	for _, tc := range parityDerivationCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deriveTraySessionStatus(tc.in); got != tc.want {
				t.Errorf("deriveTraySessionStatus(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsLiveTraySession_Parity(t *testing.T) {
	cases := []struct {
		name string
		in   traySessionStatusInput
		want bool
	}{
		{"idle, non-archived", traySessionStatusInput{}, false},
		{"each unfinished_task_status value", traySessionStatusInput{UnfinishedStatus: "in_progress"}, true},
		{"explicitly empty status string", traySessionStatusInput{UnfinishedStatus: ""}, false},
		{"live running flag", traySessionStatusInput{TaskActive: true}, true},
		{"live paused flag", traySessionStatusInput{Paused: true}, true},
		{"pending HITL", traySessionStatusInput{HasPendingHITL: true}, true},
		{"archived always wins — never live regardless of flags or status", traySessionStatusInput{Archived: true, TaskActive: true, HasPendingHITL: true, UnfinishedStatus: "failed"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isLiveTraySession(tc.in); got != tc.want {
				t.Errorf("isLiveTraySession(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// trayTestSession builds a SessionInfo literal with the fields the
// derivation consumes; defaults keep the table rows one line each.
func trayTestSession(id, project, lastActive string) session.SessionInfo {
	return session.SessionInfo{
		ID:                   id,
		ProjectID:            project,
		Name:                 "Session " + id,
		LastActiveAt:         lastActive,
		UnfinishedTaskStatus: "",
	}
}

func TestBuildTrayLiveRows_FoldsSnapshotAndLiveOverlay(t *testing.T) {
	sessions := []session.SessionInfo{
		// Live via the manager's running set, no DB status.
		trayTestSession("s-run", "p1", "2026-01-01T10:00:00Z"),
		// Live via pending HITL only.
		trayTestSession("s-pending", "p1", "2026-01-01T09:00:00Z"),
		// Live via the DB snapshot alone (frontend NO_LIVE_FLAGS fallback).
		func() session.SessionInfo {
			s := trayTestSession("s-db", "p2", "2026-01-01T08:00:00Z")
			s.UnfinishedTaskStatus = "failed"
			return s
		}(),
		// Idle: nothing live anywhere.
		trayTestSession("s-idle", "p2", "2026-01-01T12:00:00Z"),
		// Archived with unfinished work: never live.
		func() session.SessionInfo {
			s := trayTestSession("s-arch", "p2", "2026-01-01T11:00:00Z")
			s.Archived = true
			s.UnfinishedTaskStatus = "in_progress"
			return s
		}(),
	}

	rows := buildTrayLiveRows(sessions, trayLiveSnapshot{
		RunningTask: map[string]bool{"s-run": true},
		PendingHITL: map[string]bool{"s-pending": true},
	})

	got := make(map[string]traySessionStatus, len(rows))
	for _, row := range rows {
		got[row.Session.ID] = row.Status
	}
	want := map[string]traySessionStatus{
		"s-run":     trayStatusActive,
		"s-pending": trayStatusPending,
		"s-db":      trayStatusFailed,
	}
	if len(rows) != len(want) {
		t.Fatalf("live rows = %d (%v), want %d", len(rows), got, len(want))
	}
	for id, status := range want {
		if got[id] != status {
			t.Errorf("session %s status = %v, want %v", id, got[id], status)
		}
	}
}

func TestSortTrayLiveRows_UrgentFirstThenRecency(t *testing.T) {
	rows := []trayLiveRow{
		{Session: trayTestSession("old-active", "p", "2026-01-01T09:00:00Z"), Status: trayStatusActive},
		{Session: trayTestSession("new-failed", "p", "2026-01-01T08:00:00Z"), Status: trayStatusFailed},
		{Session: trayTestSession("newest-active", "p", "2026-01-01T12:00:00Z"), Status: trayStatusActive},
		{Session: trayTestSession("new-pending", "p", "2026-01-01T10:00:00Z"), Status: trayStatusPending},
		{Session: trayTestSession("old-pending", "p", "2026-01-01T07:00:00Z"), Status: trayStatusPending},
		{Session: trayTestSession("paused", "p", "2026-01-01T11:00:00Z"), Status: trayStatusPaused},
	}

	sortTrayLiveRows(rows)

	got := make([]string, len(rows))
	for i, row := range rows {
		got[i] = row.Session.ID
	}
	// Urgent (pending/failed) first as ONE group, most recent within it;
	// then non-urgent by recency. The paused row is newest of the
	// non-urgent but still follows every urgent row — matching the
	// frontend comparator, which applies recency across the whole urgent
	// group, not per status.
	want := []string{
		"new-pending", "new-failed", "old-pending",
		"newest-active", "paused", "old-active",
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sort order = %v, want %v", got, want)
		}
	}
}

func TestAggregateTrayBadgeFlags_Parity(t *testing.T) {
	t.Run("empty set", func(t *testing.T) {
		if f := aggregateTrayBadgeFlags(nil); f != (trayBadgeFlags{}) {
			t.Errorf("aggregate over no rows = %+v, want the zero flags", f)
		}
	})
	t.Run("all-idle sessions contribute nothing", func(t *testing.T) {
		f := aggregateTrayBadgeFlags([]trayLiveRow{{Status: trayStatusIdle}})
		if f != (trayBadgeFlags{}) {
			t.Errorf("aggregate over an idle row = %+v, want the zero flags", f)
		}
	})
	t.Run("error only: one failed session", func(t *testing.T) {
		f := aggregateTrayBadgeFlags([]trayLiveRow{{Status: trayStatusFailed}})
		if !f.Error || f.Attention || f.Active || f.Paused || !f.AnyLive {
			t.Errorf("failed-only aggregate = %+v, want Error/AnyLive only", f)
		}
	})
	t.Run("attention only: one session blocked on HITL", func(t *testing.T) {
		f := aggregateTrayBadgeFlags([]trayLiveRow{{Status: trayStatusPending}})
		if f.Error || !f.Attention || f.Active || f.Paused || !f.AnyLive {
			t.Errorf("pending-only aggregate = %+v, want Attention/AnyLive only", f)
		}
	})
	t.Run("active only: one running session", func(t *testing.T) {
		f := aggregateTrayBadgeFlags([]trayLiveRow{{Status: trayStatusActive}})
		if f.Error || f.Attention || !f.Active || f.Paused || !f.AnyLive {
			t.Errorf("active-only aggregate = %+v, want Active/AnyLive only", f)
		}
	})
	t.Run("paused only: one paused session", func(t *testing.T) {
		f := aggregateTrayBadgeFlags([]trayLiveRow{{Status: trayStatusPaused}})
		if f.Error || f.Attention || f.Active || !f.Paused || !f.AnyLive {
			t.Errorf("paused-only aggregate = %+v, want Paused/AnyLive only", f)
		}
	})
	t.Run("mixed: all four flags true at once", func(t *testing.T) {
		f := aggregateTrayBadgeFlags([]trayLiveRow{
			{Status: trayStatusPending}, {Status: trayStatusFailed},
			{Status: trayStatusActive}, {Status: trayStatusPaused},
		})
		if !f.Error || !f.Attention || !f.Active || !f.Paused || !f.AnyLive {
			t.Errorf("mixed aggregate = %+v, want every flag", f)
		}
	})
}

func TestTrayBadgeDot_MostUrgentWins(t *testing.T) {
	// The radar badge paints a dot cluster in red → yellow → green → gray
	// order; the single tray dot shows the first present flag in that order.
	cases := []struct {
		name string
		in   trayBadgeFlags
		want trayDotStatus
	}{
		{"nothing live: no dot", trayBadgeFlags{}, trayDotNone},
		{"paused only: gray", trayBadgeFlags{Paused: true, AnyLive: true}, trayDotIdle},
		{"active beats paused: green", trayBadgeFlags{Active: true, Paused: true, AnyLive: true}, trayDotOK},
		{"attention beats active: yellow", trayBadgeFlags{Attention: true, Active: true, AnyLive: true}, trayDotWarning},
		{"error beats everything: red", trayBadgeFlags{Error: true, Attention: true, Active: true, Paused: true, AnyLive: true}, trayDotError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trayBadgeDot(tc.in); got != tc.want {
				t.Errorf("trayBadgeDot(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildTrayMenuModel(t *testing.T) {
	t.Run("no live rows carries no session entries", func(t *testing.T) {
		model := buildTrayMenuModel(nil, map[string]string{"p": "Project"})
		if len(model.Rows) != 0 {
			t.Errorf("empty rows built %d menu rows, want 0", len(model.Rows))
		}
	})
	t.Run("CODE rows read Project • Session, CHAT and unknown fall back to the name", func(t *testing.T) {
		rows := []trayLiveRow{
			{Session: trayTestSession("s1", "proj-1", "2026-01-01T10:00:00Z")},
			{Session: trayTestSession("s2", "chat", "2026-01-01T09:00:00Z")},
			{Session: trayTestSession("s3", "gone", "2026-01-01T08:00:00Z")},
		}
		model := buildTrayMenuModel(rows, map[string]string{
			"proj-1": "My Project",
			// "chat" (No Project) and "gone" (unknown) are absent from the
			// map: the bare session name — the fail-soft fallback.
		})
		if len(model.Rows) != 3 {
			t.Fatalf("built %d menu rows, want 3", len(model.Rows))
		}
		wantLabels := []string{"My Project • Session s1", "Session s2", "Session s3"}
		for i, row := range model.Rows {
			if row.Label != wantLabels[i] {
				t.Errorf("row %d label = %q, want %q", i, row.Label, wantLabels[i])
			}
			if row.SessionID != rows[i].Session.ID || row.ProjectID != rows[i].Session.ProjectID {
				t.Errorf("row %d routing = %q/%q, want %q/%q",
					i, row.SessionID, row.ProjectID, rows[i].Session.ID, rows[i].Session.ProjectID)
			}
		}
	})
	t.Run("nil project labels fail soft to bare names", func(t *testing.T) {
		model := buildTrayMenuModel([]trayLiveRow{{Session: trayTestSession("s1", "p", "")}}, nil)
		if len(model.Rows) != 1 || model.Rows[0].Label != "Session s1" {
			t.Errorf("nil labeler row = %+v, want the bare session name", model.Rows)
		}
	})
	t.Run("scheduled markers prefix the label with the kind glyph", func(t *testing.T) {
		scheduled := func(id, taskID string, recurring bool) trayLiveRow {
			s := trayTestSession(id, "proj-1", "2026-01-01T10:00:00Z")
			s.ScheduledTaskID = taskID
			s.ScheduledTaskRecurring = recurring
			return trayLiveRow{Session: s}
		}
		rows := []trayLiveRow{
			scheduled("s1", "task-recurring", true),
			scheduled("s2", "task-oneshot", false),
			scheduled("s3", "task-recurring", false),
			{Session: trayTestSession("s4", "proj-1", "2026-01-01T07:00:00Z")},
		}
		model := buildTrayMenuModel(rows, map[string]string{"proj-1": "My Project"})
		wantLabels := []string{
			trayGlyphRecurring + " My Project • Session s1",
			trayGlyphOneShot + " My Project • Session s2",
			trayGlyphOneShot + " My Project • Session s3",
			"My Project • Session s4",
		}
		if len(model.Rows) != len(wantLabels) {
			t.Fatalf("built %d menu rows, want %d", len(model.Rows), len(wantLabels))
		}
		for i, want := range wantLabels {
			if model.Rows[i].Label != want {
				t.Errorf("row %d label = %q, want %q", i, model.Rows[i].Label, want)
			}
		}
	})
	t.Run("missing project label preserves the one-shot glyph", func(t *testing.T) {
		s := trayTestSession("s1", "chat", "2026-01-01T10:00:00Z")
		s.ScheduledTaskID = "task-gone"
		model := buildTrayMenuModel([]trayLiveRow{{Session: s}}, nil)
		if len(model.Rows) != 1 || model.Rows[0].Label != trayGlyphOneShot+" Session s1" {
			t.Errorf("unlabelled row = %+v, want the one-shot glyph prefix", model.Rows)
		}
	})
}

// TestTrayMenuLabelConstants pins the fixed menu strings — the tray is a
// native surface; its wording cannot be regress-tested through the UI, so
// the constants themselves are the contract ("No active sessions" mirrors
// the radar dropdown's empty state verbatim).
func TestTrayMenuLabelConstants(t *testing.T) {
	if trayMenuOpenItemLabel != "Open c0wrk" {
		t.Errorf("open item label = %q", trayMenuOpenItemLabel)
	}
	if trayMenuEmptyLabel != "No active sessions" {
		t.Errorf("empty label = %q", trayMenuEmptyLabel)
	}
	if trayMenuExitItemLabel != "Exit" {
		t.Errorf("exit item label = %q", trayMenuExitItemLabel)
	}
}
