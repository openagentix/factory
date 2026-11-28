package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/openagentix/factory/internal/store"
)

// ListEndedDamaged returns the runs EndDamaged ended, from the columns and
// the log.
func (s *Store) ListEndedDamaged(ctx context.Context) ([]store.EndedDamaged, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.run, r.task, r.ticket, r.goal, d.was_phase, d.at, d.problem, r.claim_comment, r.claim_open
		 FROM damaged_ends d JOIN runs r ON r.id = d.run ORDER BY d.at, d.run`)
	if err != nil {
		return nil, fmt.Errorf("store: list ended damaged runs: %w", err)
	}
	defer rows.Close()
	out := []store.EndedDamaged{}
	for rows.Next() {
		var e store.EndedDamaged
		var at string
		if err := rows.Scan(&e.Run, &e.Task, &e.Ticket, &e.Goal, &e.WasPhase, &at, &e.Problem, &e.ClaimComment, &e.ClaimOpen); err != nil {
			return nil, fmt.Errorf("store: list ended damaged runs: %w", err)
		}
		t, err := time.Parse(timeFormat, at)
		if err != nil {
			return nil, fmt.Errorf("store: ended damaged run %q: bad time %q: %w", e.Run, at, err)
		}
		e.At = t.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
