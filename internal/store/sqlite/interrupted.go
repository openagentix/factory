package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// FailInterrupted cuts off the runs a previous process left working. Runs in
// verifying and publishing are only listed, so they can be resumed.
func (s *Store) FailInterrupted(ctx context.Context) (store.Interrupted, error) {
	var out store.Interrupted
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, fmt.Errorf("store: fail interrupted runs: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx,
		`SELECT `+runCols+` FROM runs WHERE phase IN (?, ?, ?) ORDER BY created_at, id`,
		string(api.PhaseWorking), string(api.PhaseVerifying), string(api.PhasePublishing))
	if err != nil {
		return out, fmt.Errorf("store: fail interrupted runs: %w", err)
	}
	var working []*api.Run
	for rows.Next() {
		c, err := scanCols(rows)
		if err != nil {
			rows.Close()
			return out, fmt.Errorf("store: fail interrupted runs: %w", err)
		}
		r, err := c.decode()
		switch {
		case err != nil && !c.live():
		case err != nil:
			out.Damaged = append(out.Damaged, c.id)
		case r.Phase == api.PhaseWorking:
			working = append(working, r)
		default:
			out.Resume = append(out.Resume, c.id)
		}
	}
	if err := rows.Close(); err != nil {
		return out, fmt.Errorf("store: fail interrupted runs: %w", err)
	}
	now := s.now().UTC()
	out.CutOff = []string{}
	for _, r := range working {
		end := latest(now, r.CreatedAt, r.StartedAt)
		r.Phase = api.PhaseFailed
		r.EndReason = api.EndCutOff
		r.FinishedAt = &end
		body, p, err := encodeRun(r)
		if err != nil {
			return store.Interrupted{}, err
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE runs SET phase = ?, finished_at = ?, cut_off = 1, end_reason = ?, body = ? WHERE id = ?`,
			string(p.Phase), formatTime(end), p.EndReason, string(body), p.ID)
		if err != nil {
			return store.Interrupted{}, fmt.Errorf("store: fail interrupted run %q: %w", p.ID, err)
		}
		out.CutOff = append(out.CutOff, p.ID)
	}
	if err := tx.Commit(); err != nil {
		return store.Interrupted{}, fmt.Errorf("store: fail interrupted runs: %w", err)
	}
	return out, nil
}

// MarkClaimReleased records that the release of a run's claim was posted.
func (s *Store) MarkClaimReleased(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: release claim of %q: %w", id, err)
	}
	defer tx.Rollback()
	c, err := scanCols(tx.QueryRowContext(ctx, "SELECT "+runCols+" FROM runs WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: run %q", store.ErrNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("store: release claim of %q: %w", id, err)
	}
	if c.endedDamaged {
		return releaseEndedDamaged(ctx, tx, c)
	}
	r, err := c.decode()
	if err != nil {
		return err
	}
	if r.Claim == nil {
		return fmt.Errorf("%w: run %q", store.ErrNoClaim, id)
	}
	if r.Claim.Released {
		return nil
	}
	r.Claim.Released = true
	nb, _, err := encodeRun(r)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE runs SET claim_open = 0, body = ? WHERE id = ?", string(nb), id); err != nil {
		return fmt.Errorf("store: release claim of %q: %w", id, err)
	}
	return tx.Commit()
}

// ListUnreleasedClaims returns ended runs whose claim release was not recorded.
func (s *Store) ListUnreleasedClaims(ctx context.Context) ([]*api.Run, []string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+runCols+` FROM runs WHERE claim_open = 1 AND phase IN (?, ?, ?, ?) ORDER BY created_at, id`,
		string(api.PhaseSucceeded), string(api.PhaseFailed), string(api.PhaseNeedsHuman), string(api.PhaseCancelled))
	if err != nil {
		return nil, nil, fmt.Errorf("store: list unreleased claims: %w", err)
	}
	defer rows.Close()
	runs := []*api.Run{}
	var damaged []string
	for rows.Next() {
		c, err := scanCols(rows)
		if err != nil {
			return nil, nil, fmt.Errorf("store: list unreleased claims: %w", err)
		}
		r, err := c.decode()
		if err != nil && !c.live() {
			continue
		}
		if err != nil {
			damaged = append(damaged, c.id)
			continue
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("store: list unreleased claims: %w", err)
	}
	return runs, damaged, nil
}

// releaseEndedDamaged records a release for a run that EndDamaged ended. Its
// body cannot be trusted, so only the columns change.
func releaseEndedDamaged(ctx context.Context, tx *sql.Tx, c rowCols) error {
	if c.claimComment == 0 {
		return fmt.Errorf("%w: run %q", store.ErrNoClaim, c.id)
	}
	if !c.claimOpen {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE runs SET claim_open = 0 WHERE id = ?", c.id); err != nil {
		return fmt.Errorf("store: release claim of %q: %w", c.id, err)
	}
	return tx.Commit()
}
