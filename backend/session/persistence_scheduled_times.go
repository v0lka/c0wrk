package session

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Normalize on open, before indexed comparisons. CAST bypasses the driver's
// TIMESTAMP decoder, which may not recognize every legacy zone abbreviation.
func (s *SQLiteSessionStore) normalizeScheduledTimes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, column := range []struct{ read, write string }{
		{`SELECT rowid, CAST(next_run_at AS TEXT) FROM scheduled_tasks WHERE next_run_at NOT GLOB ?`,
			`UPDATE scheduled_tasks SET next_run_at = ? WHERE rowid = ?`},
		{`SELECT rowid, CAST(last_run_at AS TEXT) FROM scheduled_tasks WHERE last_run_at NOT GLOB ?`,
			`UPDATE scheduled_tasks SET last_run_at = ? WHERE rowid = ?`},
		{`SELECT rowid, CAST(created_at AS TEXT) FROM scheduled_tasks WHERE created_at NOT GLOB ?`,
			`UPDATE scheduled_tasks SET created_at = ? WHERE rowid = ?`},
		{`SELECT rowid, CAST(started_at AS TEXT) FROM scheduled_task_runs WHERE started_at NOT GLOB ?`,
			`UPDATE scheduled_task_runs SET started_at = ? WHERE rowid = ?`},
	} {
		var after int64
		for {
			batch, err := readScheduledTimeBatch(ctx, tx, column.read, after)
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			for _, row := range batch {
				if _, err := tx.ExecContext(ctx, column.write, scheduledTaskTimestamp(&row.at), row.id); err != nil {
					return err
				}
				after = row.id
			}
		}
	}
	return tx.Commit()
}

type scheduledTimeRow struct {
	id int64
	at time.Time
}

func readScheduledTimeBatch(ctx context.Context, tx *sql.Tx, query string, after int64) ([]scheduledTimeRow, error) {
	const canonical = "????-??-??T??:??:??.?????????Z"
	rows, err := tx.QueryContext(ctx, query+` AND rowid > ? ORDER BY rowid LIMIT 512`, canonical, after)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var batch []scheduledTimeRow
	for rows.Next() {
		var row scheduledTimeRow
		var raw string
		if err := rows.Scan(&row.id, &raw); err != nil {
			return nil, err
		}
		row.at, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			// Go's String includes a numeric offset followed by a variable
			// zone label and sometimes a monotonic reading. Only the offset matters.
			parts := strings.Fields(raw)
			if len(parts) >= 3 {
				row.at, err = time.Parse("2006-01-02 15:04:05 -0700", strings.Join(parts[:3], " "))
			}
			if err != nil {
				return nil, fmt.Errorf("parse scheduled timestamp at row %d: %w", row.id, err)
			}
		}
		batch = append(batch, row)
	}
	return batch, rows.Err()
}
