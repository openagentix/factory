package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// maxProblem cuts the problem text kept in the log.
const maxProblem = 300

// EndDamaged ends a damaged run that has not finished, in the columns only.
func (s *Store) EndDamaged(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: end damaged run %q: %w", id, err)
	}
	defer tx.Rollback()
	c, err := scanCols(tx.QueryRowContext(ctx, "SELECT "+runCols+" FROM runs WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: run %q", store.ErrNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("store: end damaged run %q: %w", id, err)
	}
	if api.Phase(c.phase).IsTerminal() {
		return fmt.Errorf("%w: run %q has ended (%s)", store.ErrBadTransition, id, c.phase)
	}
	_, derr := c.decode()
	if derr == nil {
		return fmt.Errorf("%w: run %q", store.ErrNotDamaged, id)
	}
	problem := derr.Error()
	if utf8.RuneCountInString(problem) > maxProblem {
		problem = string([]rune(problem)[:maxProblem])
	}
	now := formatTime(s.now())
	// A run that was working, verifying or publishing did start, so worked
	// becomes 1 and the attempt counts. So does a row with a start time, even
	// when its phase column was changed. Another row leaves worked as it was. The failed phase
	// frees the key. no_process is the end reason that uses an attempt.
	if _, err := tx.ExecContext(ctx,
		`UPDATE runs SET phase = 'failed', end_reason = ?, cut_off = 0, finished_at = COALESCE(finished_at, ?),
		 worked = CASE WHEN phase IN ('working', 'verifying', 'publishing') OR started_at IS NOT NULL THEN 1 ELSE worked END WHERE id = ?`,
		api.EndNoProcess, now, id); err != nil {
		return fmt.Errorf("store: end damaged run %q: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO damaged_ends (run, at, was_phase, problem) VALUES (?, ?, ?, ?)", id, now, c.phase, problem); err != nil {
		return fmt.Errorf("store: log damaged run %q: %w", id, err)
	}
	return tx.Commit()
}
