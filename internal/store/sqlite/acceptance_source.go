package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// SetAcceptanceSource records the source of a goal's acceptance checks.
func (s *Store) SetAcceptanceSource(ctx context.Context, goal int, commit, run string) error {
	if goal < 1 {
		return errors.New("store: goal must be 1 or more")
	}
	if !api.ValidCommitID(commit) {
		return errors.New("store: acceptance source must be a full commit id")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set acceptance source of goal %d: %w", goal, err)
	}
	defer tx.Rollback()
	var runGoal int
	err = tx.QueryRowContext(ctx, "SELECT goal FROM runs WHERE id = ?", run).Scan(&runGoal)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: run %q", store.ErrNotFound, run)
	}
	if err != nil {
		return fmt.Errorf("store: set acceptance source of goal %d: %w", goal, err)
	}
	if runGoal != goal {
		return fmt.Errorf("store: run %q belongs to goal %d, not goal %d", run, runGoal, goal)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO acceptance_sources (goal, commit_id, run, at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (goal) DO UPDATE SET commit_id = excluded.commit_id, run = excluded.run, at = excluded.at`,
		goal, commit, run, formatTime(s.now())); err != nil {
		return fmt.Errorf("store: set acceptance source of goal %d: %w", goal, err)
	}
	return tx.Commit()
}

// GetAcceptanceSource returns the source of a goal, or ErrNotFound.
func (s *Store) GetAcceptanceSource(ctx context.Context, goal int) (store.AcceptanceSource, error) {
	if goal < 1 {
		return store.AcceptanceSource{}, errors.New("store: goal must be 1 or more")
	}
	out := store.AcceptanceSource{Goal: goal}
	err := s.db.QueryRowContext(ctx, "SELECT commit_id, run FROM acceptance_sources WHERE goal = ?", goal).Scan(&out.Commit, &out.Run)
	if errors.Is(err, sql.ErrNoRows) {
		return store.AcceptanceSource{}, fmt.Errorf("%w: acceptance source of goal %d", store.ErrNotFound, goal)
	}
	if err != nil {
		return store.AcceptanceSource{}, fmt.Errorf("store: get acceptance source of goal %d: %w", goal, err)
	}
	if !api.ValidCommitID(out.Commit) || out.Run == "" {
		return store.AcceptanceSource{}, fmt.Errorf("%w: acceptance source of goal %d is damaged", store.ErrDamaged, goal)
	}
	return out, nil
}
