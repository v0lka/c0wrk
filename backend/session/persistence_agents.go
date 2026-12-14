package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// SaveAgentMentions replaces the task's requested subagents in one
// transaction: the set belongs to the task's latest request, so a request that
// mentions none clears it.
func (s *SQLiteSessionStore) SaveAgentMentions(ctx context.Context, taskID string, names []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin agent mention replace: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			s.log().Warn("failed to roll back agent mention replace", "error", err)
		}
	}()
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_agent_mentions WHERE task_id = ?`, taskID); err != nil {
		return fmt.Errorf("clear agent mentions: %w", err)
	}
	for _, name := range names {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_agent_mentions (task_id, agent_name)
			VALUES (?, ?) ON CONFLICT(task_id, agent_name) DO NOTHING`, taskID, name); err != nil {
			return fmt.Errorf("persist agent mention: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit agent mention replace: %w", err)
	}
	return nil
}

// LoadAgentMentions returns the task's requested subagents ordered by name.
func (s *SQLiteSessionStore) LoadAgentMentions(ctx context.Context, taskID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT agent_name FROM task_agent_mentions WHERE task_id = ? ORDER BY agent_name`, taskID)
	if err != nil {
		return nil, fmt.Errorf("load agent mentions: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close agent mention rows", "error", err)
		}
	}()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan agent mention: %w", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent mentions: %w", err)
	}
	return names, nil
}
