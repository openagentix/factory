package sqlite

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// ListRuns returns the runs that match the filter, oldest first.
func (s *Store) ListRuns(ctx context.Context, f store.RunFilter) ([]*api.Run, []string, error) {
	var (
		where []string
		args  []any
	)
	if f.Ticket != 0 {
		where, args = append(where, "ticket = ?"), append(args, f.Ticket)
	}
	if f.Goal != 0 {
		where, args = append(where, "goal = ?"), append(args, f.Goal)
	}
	if f.Phase != "" {
		if !f.Phase.Valid() {
			return nil, nil, fmt.Errorf("store: %q is not a run phase", f.Phase)
		}
		where, args = append(where, "phase = ?"), append(args, string(f.Phase))
	}
	if f.Task != "" {
		where, args = append(where, "task = ?"), append(args, f.Task)
	}
	q := "SELECT id, body FROM runs"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY created_at, id"
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("store: list runs: %w", err)
	}
	defer rows.Close()
	runs := []*api.Run{}
	var damaged []string
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, nil, fmt.Errorf("store: list runs: %w", err)
		}
		r, err := decodeRun(id, body)
		if err != nil {
			damaged = append(damaged, id)
			continue
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("store: list runs: %w", err)
	}
	return runs, damaged, nil
}

// latest returns the latest of now, the creation time and the start time, so
// a run never finishes before it began, even if the clock moved back.
func latest(now, created time.Time, started *time.Time) time.Time {
	out := now
	if created.After(out) {
		out = created
	}
	if started != nil && started.After(out) {
		out = *started
	}
	return out.UTC()
}
