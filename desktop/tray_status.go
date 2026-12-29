package desktop

import (
	"sort"

	"github.com/v0lka/c0wrk/backend/session"
)

// Pure status derivation for the system tray menu — the Go double of
// frontend/src/lib/activeSessions.ts, whose derivation is THE single
// implementation every session-status surface in the webview shares. The
// tray cannot import TS, so this file replicates the same priority table
// one level down; tray_status_test.go pins the parity with a case table
// mirroring activeSessions.test.ts, and any drift between the two tables
// is a spec-level finding (specs/domains/tray.md owns the pairing).
//
// Where the frontend reads chatStore's LIVE overlay for taskActive/paused,
// the tray reads the session manager's in-memory live-work set
// (Manager().ActiveSessions) and the desktop HITL pending maps — the Go
// side's equivalent of "live knowledge"; the DB snapshot
// (unfinished_task_status) is the fallback exactly as in the webview.

// traySessionStatus is the Go double of the frontend SessionDisplayStatus:
// exactly one display status per session, see deriveTraySessionStatus for
// the priority.
type traySessionStatus int

const (
	// trayStatusPending: an unresolved HITL prompt awaits the user — the
	// most urgent signal even while a task is still running.
	trayStatusPending traySessionStatus = iota
	// trayStatusFailed: an unfinished task recorded as failed (resumable).
	trayStatusFailed
	// trayStatusActive: a task is running live, or the DB says in_progress.
	trayStatusActive
	// trayStatusPaused: cooperatively suspended, or the DB says paused.
	trayStatusPaused
	// trayStatusIdle: nothing live, no unfinished task (or archived).
	trayStatusIdle
)

// traySessionStatusInput is the Go double of SessionStatusInput: the single
// derivation input, independent of which snapshot a surface reads.
// UnfinishedStatus is the EFFECTIVE status (” = no unfinished task;
// 'failed' | 'in_progress' | 'paused' | unknown future values).
type traySessionStatusInput struct {
	TaskActive       bool
	Paused           bool
	HasPendingHITL   bool
	Archived         bool
	UnfinishedStatus string
}

// deriveTraySessionStatus is the Go double of deriveSessionStatus.
// Priority (most urgent first): pending > failed > active > paused > idle.
//   - pending — an unresolved HITL prompt: the user's response is the next
//     step, the most informative signal even while taskActive is true.
//   - failed — beats a concurrently true running flag so a restart-race
//     never paints failure green.
//   - active — running live, OR the status says in_progress.
//   - paused — live-paused, OR the status says paused.
//   - Unknown non-empty status values render as active — the session IS
//     unfinished; silently showing idle would hide it.
//
// Archived sessions always render idle (a dot only surfaces live work).
func deriveTraySessionStatus(in traySessionStatusInput) traySessionStatus {
	if in.Archived {
		return trayStatusIdle
	}
	if in.HasPendingHITL {
		return trayStatusPending
	}
	if in.UnfinishedStatus == "failed" {
		return trayStatusFailed
	}
	if in.TaskActive || in.UnfinishedStatus == "in_progress" {
		return trayStatusActive
	}
	if in.Paused || in.UnfinishedStatus == "paused" {
		return trayStatusPaused
	}
	if in.UnfinishedStatus != "" {
		return trayStatusActive
	}
	return trayStatusIdle
}

// isLiveTraySession is the Go double of isLiveSession: a session is worth
// surfacing when it is NOT archived and ANY of: the effective status says
// it has an unfinished task (non-empty), a task is live-running or
// live-paused, or an unresolved HITL prompt awaits the user.
func isLiveTraySession(in traySessionStatusInput) bool {
	if in.Archived {
		return false
	}
	if in.TaskActive || in.Paused || in.HasPendingHITL {
		return true
	}
	return in.UnfinishedStatus != ""
}

// trayLiveRow is the Go double of LiveSessionRow: one live session with its
// derived display status. Rows carry the whole SessionInfo so the menu model
// builder can label and route clicks without a second lookup.
type trayLiveRow struct {
	Session session.SessionInfo
	Status  traySessionStatus
}

// trayLiveSnapshot is the tray's Go-side substitute for chatStore's live
// overlay (deriveLiveSessionFlags + mergePendingOverride in the frontend):
// the session manager's live-work set (running task or in-flight manual
// compaction) plus the desktop HITL pending maps, keyed by session id.
// Paused has no live source here — a cooperative pause is persisted into
// unfinished_task_status and re-read on the session_paused/resumed events
// (which mirror into sessions:changed and re-trigger the tray refresh), so
// the DB status string carries it.
type trayLiveSnapshot struct {
	RunningTask map[string]bool
	PendingHITL map[string]bool
}

// buildTrayLiveRows folds the DB snapshot and the live overlay into the
// live-row list — the Go double of sortedLiveRows's row-collection step.
// Missing entries in the live maps fall back to zero flags (a session the
// manager knows nothing about is judged purely on its DB snapshot), exactly
// like the frontend's NO_LIVE_FLAGS fallback.
func buildTrayLiveRows(sessions []session.SessionInfo, live trayLiveSnapshot) []trayLiveRow {
	rows := make([]trayLiveRow, 0, len(sessions))
	for i := range sessions {
		in := traySessionStatusInput{
			TaskActive:       live.RunningTask[sessions[i].ID],
			Paused:           false, // no live paused source — see trayLiveSnapshot
			HasPendingHITL:   live.PendingHITL[sessions[i].ID],
			Archived:         sessions[i].Archived,
			UnfinishedStatus: sessions[i].UnfinishedTaskStatus,
		}
		if !isLiveTraySession(in) {
			continue
		}
		rows = append(rows, trayLiveRow{Session: sessions[i], Status: deriveTraySessionStatus(in)})
	}
	sortTrayLiveRows(rows)
	return rows
}

// trayStatusUrgent reports whether a status sorts to the top of the menu —
// the Go double of the frontend's URGENT_STATUSES set: something needs the
// user (pending) or died and can be resumed (failed).
func trayStatusUrgent(status traySessionStatus) bool {
	return status == trayStatusPending || status == trayStatusFailed
}

// sortTrayLiveRows orders live rows urgent-first (pending/failed), then by
// most recent activity (last_active_at descending) within each group — the
// Go double of sortedLiveRows's sort. RFC 3339 timestamps sort
// chronologically as plain strings, like the ISO-8601 strings on the
// frontend. Stable, so equal-activity rows keep list order.
func sortTrayLiveRows(rows []trayLiveRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		ui, uj := trayStatusUrgent(rows[i].Status), trayStatusUrgent(rows[j].Status)
		if ui != uj {
			return ui
		}
		return rows[i].Session.LastActiveAt > rows[j].Session.LastActiveAt
	})
}

// trayBadgeFlags is the Go double of BadgeFlags: the aggregate over ALL
// live sessions, folded from per-session display statuses.
type trayBadgeFlags struct {
	Error     bool // at least one live session has a failed task
	Attention bool // at least one session awaits a HITL response
	Active    bool // at least one session is actively processing
	Paused    bool // at least one session is paused
	AnyLive   bool // any of the above
}

// aggregateTrayBadgeFlags is the Go double of aggregateBadgeFlags: each
// flag is true when at least one live session shows the corresponding
// status. Idle and archived sessions contribute nothing.
func aggregateTrayBadgeFlags(rows []trayLiveRow) trayBadgeFlags {
	var f trayBadgeFlags
	for i := range rows {
		switch rows[i].Status {
		case trayStatusPending:
			f.Attention = true
		case trayStatusFailed:
			f.Error = true
		case trayStatusActive:
			f.Active = true
		case trayStatusPaused:
			f.Paused = true
		}
	}
	f.AnyLive = f.Error || f.Attention || f.Active || f.Paused
	return f
}

// trayBadgeDot folds the aggregate badge flags into the ONE status the
// tray icon's circle fill can carry. The webview's radar badge paints an
// overlapping dot CLUSTER (ActiveSessionsBadge, red → yellow → green →
// gray); the tray icon has a single fill, so it shows the most urgent
// state in the same color order: error → trayDotError, attention →
// trayDotWarning, active → trayDotOK, paused → trayDotIdle, nothing live
// → no fill.
func trayBadgeDot(f trayBadgeFlags) trayDotStatus {
	switch {
	case f.Error:
		return trayDotError
	case f.Attention:
		return trayDotWarning
	case f.Active:
		return trayDotOK
	case f.Paused:
		return trayDotIdle
	default:
		return trayDotNone
	}
}

// ── Menu model ──────────────────────────────────────────────────────────

// The tray menu's fixed strings. The labels match the webview's wording
// ("No active sessions" is the radar dropdown's empty state verbatim).
const (
	trayMenuOpenItemLabel = "Open c0wrk"
	trayMenuEmptyLabel    = "No active sessions"
	trayMenuExitItemLabel = "Exit"
)

// trayMenuRow is one session row of the tray menu: the label to render and
// the routing payload for the click.
type trayMenuRow struct {
	SessionID string
	ProjectID string
	Label     string
}

// trayMenuModel is the platform-neutral menu the controller renders. The
// session rows mirror the radar dropdown's rows: every live session
// (isLiveSession), sorted urgent-first then by recency; zero rows renders
// the disabled empty label instead.
type trayMenuModel struct {
	Rows []trayMenuRow
}

// Text equivalents of ScheduledSessionGlyph for native menu labels.
const (
	trayGlyphOneShot   = "⏱"
	trayGlyphRecurring = "🔁"
)

// buildTrayMenuModel labels the live rows for the menu. projectLabels is
// the per-refresh project-id → display-name map (ONE list read per
// refresh, resolved by the caller): a "" or missing entry carries the
// session name alone (a CHAT / No Project session, an unknown project, a
// lookup failure — all fail soft to the bare session name, like the
// radar's projectNameById.get() fallback). CODE rows read
// "Project • Session", the dot-and-icon layout of ActiveSessionRow
// flattened into one text label.
func buildTrayMenuModel(rows []trayLiveRow, projectLabels map[string]string) trayMenuModel {
	model := trayMenuModel{Rows: make([]trayMenuRow, 0, len(rows))}
	for i := range rows {
		label := rows[i].Session.Name
		if name := projectLabels[rows[i].Session.ProjectID]; name != "" {
			label = name + " • " + label
		}
		if rows[i].Session.ScheduledTaskID != "" {
			glyph := trayGlyphOneShot
			if rows[i].Session.ScheduledTaskRecurring {
				glyph = trayGlyphRecurring
			}
			label = glyph + " " + label
		}
		model.Rows = append(model.Rows, trayMenuRow{
			SessionID: rows[i].Session.ID,
			ProjectID: rows[i].Session.ProjectID,
			Label:     label,
		})
	}
	return model
}
