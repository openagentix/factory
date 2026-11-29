package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openagentix/factory/internal/api"
)

// noAttempt is the list of end reasons that use no attempt, as a SQL list.
// The values are fixed constants, never input.
var noAttempt = fmt.Sprintf("('%s', '%s', '%s')", api.EndCutOff, api.EndClaimLost, api.EndGoalNotApproved)

// countRuns runs the count query and, in the same transaction, reads the
// rows it looked at, so that a damaged row is reported with the number. A
// damaged row is counted by its columns. The ids come back oldest first.
func (s *Store) countRuns(ctx context.Context, what, scopeCol string, scope int, extra string, extraArgs ...any) (int, []string, error) {
	where := scopeCol + " = ? AND " + extra
	args := append([]any{scope}, extraArgs...)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM runs WHERE "+where, args...).Scan(&n); err != nil {
		return 0, nil, fmt.Errorf("store: %s: %w", what, err)
	}
	// The runs that could change the number are every run of the ticket or
	// goal that the where clause names, so look at the whole set.
	rows, err := tx.QueryContext(ctx,
		"SELECT "+runCols+" FROM runs WHERE "+scopeCol+" = ? ORDER BY created_at, id",
		scope)
	if err != nil {
		return 0, nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()
	var damaged []string
	for rows.Next() {
		c, err := scanCols(rows)
		if err != nil {
			return 0, nil, fmt.Errorf("store: %s: %w", what, err)
		}
		if _, err := c.decode(); err != nil && c.live() {
			damaged = append(damaged, c.id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return n, damaged, nil
}

func checkTicket(ticket int) error {
	if ticket < 1 {
		return errors.New("store: ticket must be 1 or more")
	}
	return nil
}

// CountAttempts counts the work-stage starts of a ticket.
func (s *Store) CountAttempts(ctx context.Context, ticket int) (int, []string, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, nil, err
	}
	return s.countRuns(ctx, fmt.Sprintf("count attempts for ticket %d", ticket), "ticket", ticket,
		"task IN (?, ?) AND worked = 1 AND end_reason NOT IN "+noAttempt,
		api.TaskImplement, api.TaskFixCI)
}

// CountGoalAttempts counts the work-stage starts of a task for a goal.
func (s *Store) CountGoalAttempts(ctx context.Context, goal int, task string) (int, []string, error) {
	if goal < 1 || task == "" {
		return 0, nil, errors.New("store: goal must be 1 or more and task must be set")
	}
	return s.countRuns(ctx, fmt.Sprintf("count attempts of %q for goal %d", task, goal), "goal", goal,
		"task = ? AND worked = 1 AND end_reason NOT IN "+noAttempt, task)
}

// CountCutOffs counts the cut-offs of a ticket since the last reset.
func (s *Store) CountCutOffs(ctx context.Context, ticket int) (int, []string, error) {
	return s.countEnded(ctx, ticket, api.EndCutOff)
}

// CountClaimLost counts the lost claims of a ticket since the last reset.
func (s *Store) CountClaimLost(ctx context.Context, ticket int) (int, []string, error) {
	return s.countEnded(ctx, ticket, api.EndClaimLost)
}

func (s *Store) countEnded(ctx context.Context, ticket int, reason string) (int, []string, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, nil, err
	}
	return s.countRuns(ctx, fmt.Sprintf("count %s for ticket %d", reason, ticket), "ticket", ticket,
		"end_reason = ? AND (count_reset = 0 OR NOT EXISTS (SELECT 1 FROM count_resets c WHERE c.ticket = runs.ticket))", reason)
}

// ResetCounts sets the cut-off and claim-lost counts of a ticket to zero. It
// records no removal id.
func (s *Store) ResetCounts(ctx context.Context, ticket int) (int, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, err
	}
	return s.reset(ctx, ticket, 0)
}

// ResetCountsFor resets the counts for a removal of factory:needs-human and
// records its id. An id that is not newer than the latest recorded one
// changes nothing.
func (s *Store) ResetCountsFor(ctx context.Context, ticket int, removal int64) (int, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, err
	}
	if removal < 1 {
		return 0, errors.New("store: removal id must be 1 or more")
	}
	return s.reset(ctx, ticket, removal)
}

// reset does the work of both. With a removal id it first checks, inside the
// transaction, that the id is newer than the latest one recorded.
func (s *Store) reset(ctx context.Context, ticket int, removal int64) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: reset counts of ticket %d: %w", ticket, err)
	}
	defer tx.Rollback()
	if removal > 0 {
		var latest int64
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(removal), 0) FROM count_resets WHERE ticket = ?", ticket).Scan(&latest); err != nil {
			return 0, fmt.Errorf("store: reset counts of ticket %d: %w", ticket, err)
		}
		if removal <= latest {
			return 0, nil
		}
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE runs SET count_reset = 1 WHERE ticket = ? AND end_reason IN (?, ?) AND count_reset = 0",
		ticket, api.EndCutOff, api.EndClaimLost)
	if err != nil {
		return 0, fmt.Errorf("store: reset counts of ticket %d: %w", ticket, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: reset counts of ticket %d: %w", ticket, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO count_resets (ticket, at, runs, removal) VALUES (?, ?, ?, ?)",
		ticket, formatTime(s.now()), n, removal); err != nil {
		return 0, fmt.Errorf("store: log reset of ticket %d: %w", ticket, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: reset counts of ticket %d: %w", ticket, err)
	}
	return int(n), nil
}

// CountsResetFor returns the latest removal id that a reset recorded.
func (s *Store) CountsResetFor(ctx context.Context, ticket int) (int64, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, err
	}
	var n int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(removal), 0) FROM count_resets WHERE ticket = ?", ticket).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: counts reset for ticket %d: %w", ticket, err)
	}
	return n, nil
}

// CountStartedSince counts the runs of a task that started at or after since,
// by the host's time in the run record. A row that does not read fine is
// counted by its started_at column (the machine's clock) when that is set,
// and named when EndDamaged has not ended it.
func (s *Store) CountStartedSince(ctx context.Context, task string, since time.Time) (int, []string, error) {
	if task == "" || since.IsZero() {
		return 0, nil, errors.New("store: task and since must be set")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+runCols+" FROM runs WHERE task = ? ORDER BY created_at, id", task)
	if err != nil {
		return 0, nil, fmt.Errorf("store: count started %q: %w", task, err)
	}
	defer rows.Close()
	n := 0
	var damaged []string
	for rows.Next() {
		c, err := scanCols(rows)
		if err != nil {
			return 0, nil, fmt.Errorf("store: count started %q: %w", task, err)
		}
		r, derr := c.decode()
		if derr == nil {
			if r.StartedOnHost != nil && !r.StartedOnHost.Before(since) {
				n++
			}
			continue
		}
		if c.started.Valid {
			if t, perr := time.Parse(timeFormat, c.started.String); perr != nil || !t.Before(since) {
				n++
			}
		}
		if c.live() {
			damaged = append(damaged, c.id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("store: count started %q: %w", task, err)
	}
	return n, damaged, nil
}
