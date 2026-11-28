package sqlite

import (
	"context"
	"errors"
	"fmt"

	"github.com/openagentix/factory/internal/api"
)

// noAttempt is the list of end reasons that use no attempt, as a SQL list.
// The values are fixed constants, never input.
var noAttempt = fmt.Sprintf("('%s', '%s', '%s')", api.EndCutOff, api.EndClaimLost, api.EndGoalNotApproved)

// countRow is what a count reads of a run: its columns and its body.
type countRow struct {
	id, task, phase, held, end, key, body string
	ticket, goal                          int
}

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
		"SELECT id, task, phase, held_reason, end_reason, conc_lock, ticket, goal, body FROM runs WHERE "+scopeCol+" = ? ORDER BY created_at, id",
		scope)
	if err != nil {
		return 0, nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()
	var damaged []string
	for rows.Next() {
		var c countRow
		if err := rows.Scan(&c.id, &c.task, &c.phase, &c.held, &c.end, &c.key, &c.ticket, &c.goal, &c.body); err != nil {
			return 0, nil, fmt.Errorf("store: %s: %w", what, err)
		}
		if !c.agrees() {
			damaged = append(damaged, c.id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return n, damaged, nil
}

// agrees reports whether the body decodes and matches the columns.
func (c countRow) agrees() bool {
	r, err := api.ParseRun([]byte(c.body))
	if err != nil {
		return false
	}
	return r.ID == c.id && r.Task == c.task && string(r.Phase) == c.phase && r.HeldReason == c.held &&
		r.EndReason == c.end && r.ConcurrencyKey == c.key && r.Ticket == c.ticket && r.Goal == c.goal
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
		"end_reason = ? AND count_reset = 0", reason)
}

// ResetCounts sets the cut-off and claim-lost counts of a ticket to zero.
func (s *Store) ResetCounts(ctx context.Context, ticket int) (int, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: reset counts of ticket %d: %w", ticket, err)
	}
	defer tx.Rollback()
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
	if _, err := tx.ExecContext(ctx, "INSERT INTO count_resets (ticket, at, runs) VALUES (?, ?, ?)",
		ticket, formatTime(s.now()), n); err != nil {
		return 0, fmt.Errorf("store: log reset of ticket %d: %w", ticket, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: reset counts of ticket %d: %w", ticket, err)
	}
	return int(n), nil
}
