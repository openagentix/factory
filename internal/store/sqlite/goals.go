package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// validStoredLines is the READ check of a goal's lines. It is looser than the
// write check (api.ValidGoalLine), so a row written under an older rule
// still reads.
func validStoredLines(lines []string) bool {
	if len(lines) < 1 || len(lines) > api.MaxGoalLines {
		return false
	}
	for _, l := range lines {
		n := utf8.RuneCountInString(l)
		if !utf8.ValidString(l) || n < 1 || n > api.MaxGoalLineRune || strings.ContainsRune(l, 0) {
			return false
		}
	}
	return true
}

// checkGoalArgs is the WRITE check. Goal lines are untrusted text, so the
// errors never hold one.
func checkGoalArgs(number int, lines []string, eventID string, at time.Time) error {
	if number < 1 {
		return fmt.Errorf("%w: number must be 1 or more", store.ErrBadGoal)
	}
	if len(lines) < 1 || len(lines) > api.MaxGoalLines {
		return fmt.Errorf("%w: a goal has 1 to %d lines", store.ErrBadGoal, api.MaxGoalLines)
	}
	for i, l := range lines {
		if !api.ValidGoalLine(l) {
			return fmt.Errorf("%w: line %d is not a valid line", store.ErrBadGoal, i+1)
		}
	}
	if !validHostRef(eventID) {
		return fmt.Errorf("%w: the label event id is not valid", store.ErrBadGoal)
	}
	if at.IsZero() {
		return fmt.Errorf("%w: the label event needs a time", store.ErrBadGoal)
	}
	return nil
}

func sameLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// exists reports whether a query finds a row.
func exists(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, query string, args ...any) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// checkNotRefusal fails when the label event is stored as a refusal.
func checkNotRefusal(ctx context.Context, tx *sql.Tx, eventID string) error {
	refused, err := exists(ctx, tx, "SELECT 1 FROM goal_refusals WHERE event_id = ?", eventID)
	if err != nil {
		return fmt.Errorf("store: check label event: %w", err)
	}
	if refused {
		return fmt.Errorf("%w: the label event is stored as a refusal", store.ErrGoalConflict)
	}
	return nil
}

// approvedOf reads the approved column of a goal. Anything but 0 or 1 is damage.
func approvedOf(ctx context.Context, tx *sql.Tx, number int) (bool, error) {
	var v int
	err := tx.QueryRowContext(ctx, "SELECT approved FROM goals WHERE goal = ?", number).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("%w: goal %d", store.ErrNotFound, number)
	}
	if err != nil {
		return false, fmt.Errorf("store: read goal %d: %w", number, err)
	}
	if v != 0 && v != 1 {
		return false, fmt.Errorf("%w: goal %d has a bad approved value", store.ErrDamaged, number)
	}
	return v == 1, nil
}

func goalLines(ctx context.Context, q queryer, goal int) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT n, text FROM goal_lines WHERE goal = ? ORDER BY n", goal)
	if err != nil {
		return nil, fmt.Errorf("store: lines of goal %d: %w", goal, err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var n int
		var text string
		if err := rows.Scan(&n, &text); err != nil {
			return nil, fmt.Errorf("store: lines of goal %d: %w", goal, err)
		}
		if n != len(lines)+1 {
			return nil, fmt.Errorf("%w: lines of goal %d are not numbered 1, 2, 3", store.ErrDamaged, goal)
		}
		lines = append(lines, text)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: lines of goal %d: %w", goal, err)
	}
	if !validStoredLines(lines) {
		return nil, fmt.Errorf("%w: lines of goal %d are not 1 to 3 valid lines", store.ErrDamaged, goal)
	}
	return lines, nil
}

// RecordGoal stores an approved goal, or does nothing when the same lines
// are stored. The result says what is stored.
func (s *Store) RecordGoal(ctx context.Context, g store.Goal) (store.RecordResult, error) {
	if err := checkGoalArgs(g.Number, g.Lines, g.EventID, g.EventAt); err != nil {
		return store.RecordResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return store.RecordResult{}, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	defer tx.Rollback()
	if err := checkNotRefusal(ctx, tx, g.EventID); err != nil {
		return store.RecordResult{}, err
	}
	have, err := exists(ctx, tx, "SELECT 1 FROM goals WHERE goal = ?", g.Number)
	if err != nil {
		return store.RecordResult{}, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	if have {
		lines, err := goalLines(ctx, tx, g.Number)
		if err != nil {
			return store.RecordResult{}, err
		}
		if !sameLines(lines, g.Lines) {
			return store.RecordResult{}, fmt.Errorf("%w: goal %d is stored with other lines", store.ErrGoalConflict, g.Number)
		}
		approved, err := approvedOf(ctx, tx, g.Number)
		if err != nil {
			return store.RecordResult{}, err
		}
		return store.RecordResult{Approved: approved}, nil
	}
	taken, err := exists(ctx, tx, "SELECT 1 FROM goal_events WHERE event_id = ?", g.EventID)
	if err != nil {
		return store.RecordResult{}, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	if taken {
		return store.RecordResult{}, fmt.Errorf("%w: the label event approved another goal", store.ErrGoalConflict)
	}
	now := formatTime(s.now())
	if _, err := tx.ExecContext(ctx, "INSERT INTO goals (goal, approved, event_id, event_at, at) VALUES (?, 1, ?, ?, ?)",
		g.Number, g.EventID, formatTime(g.EventAt), now); err != nil {
		return store.RecordResult{}, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO goal_events (goal, event_id, event_at, at) VALUES (?, ?, ?, ?)",
		g.Number, g.EventID, formatTime(g.EventAt), now); err != nil {
		return store.RecordResult{}, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	for i, l := range g.Lines {
		if _, err := tx.ExecContext(ctx, "INSERT INTO goal_lines (goal, n, text) VALUES (?, ?, ?)", g.Number, i+1, l); err != nil {
			return store.RecordResult{}, fmt.Errorf("store: record goal %d: %w", g.Number, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return store.RecordResult{}, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	return store.RecordResult{Created: true, Approved: true}, nil
}

// GetGoal returns a stored goal.
func (s *Store) GetGoal(ctx context.Context, number int) (store.Goal, error) {
	if number < 1 {
		return store.Goal{}, fmt.Errorf("%w: number must be 1 or more", store.ErrBadGoal)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return store.Goal{}, fmt.Errorf("store: get goal %d: %w", number, err)
	}
	defer tx.Rollback()
	approved, err := approvedOf(ctx, tx, number)
	if err != nil {
		return store.Goal{}, err
	}
	g := store.Goal{Number: number, Approved: approved}
	var at, latestID, latestAt string
	err = tx.QueryRowContext(ctx, "SELECT event_id, event_at, echo_comment FROM goals WHERE goal = ?", number).Scan(&g.EventID, &at, &g.EchoComment)
	if err != nil {
		return store.Goal{}, fmt.Errorf("store: get goal %d: %w", number, err)
	}
	err = tx.QueryRowContext(ctx, "SELECT event_id, event_at FROM goal_events WHERE goal = ? ORDER BY seq DESC LIMIT 1", number).Scan(&latestID, &latestAt)
	if err != nil {
		return store.Goal{}, fmt.Errorf("%w: goal %d has no approving event", store.ErrDamaged, number)
	}
	if g.EventAt, err = time.Parse(timeFormat, at); err != nil || !validHostRef(g.EventID) {
		return store.Goal{}, fmt.Errorf("%w: goal %d has a bad event", store.ErrDamaged, number)
	}
	if g.LatestEventAt, err = time.Parse(timeFormat, latestAt); err != nil || !validHostRef(latestID) {
		return store.Goal{}, fmt.Errorf("%w: goal %d has a bad event", store.ErrDamaged, number)
	}
	g.LatestEventID = latestID
	if g.Lines, err = goalLines(ctx, tx, number); err != nil {
		return store.Goal{}, err
	}
	return g, nil
}

// setApproved sets the flag and logs a change.
func (s *Store) setApproved(ctx context.Context, tx *sql.Tx, number int, approved bool) error {
	have, err := approvedOf(ctx, tx, number)
	if err != nil || have == approved {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE goals SET approved = ? WHERE goal = ?", b2i(approved), number); err != nil {
		return fmt.Errorf("store: set goal %d approved: %w", number, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO goal_log (goal, approved, at) VALUES (?, ?, ?)", number, b2i(approved), formatTime(s.now())); err != nil {
		return fmt.Errorf("store: log goal %d: %w", number, err)
	}
	return nil
}

// UnapproveGoal marks a goal as not approved.
func (s *Store) UnapproveGoal(ctx context.Context, number int) error {
	if number < 1 {
		return fmt.Errorf("%w: number must be 1 or more", store.ErrBadGoal)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: unapprove goal %d: %w", number, err)
	}
	defer tx.Rollback()
	if err := s.setApproved(ctx, tx, number, false); err != nil {
		return err
	}
	return tx.Commit()
}

// ReapproveGoal approves a stored goal again, with a new label event.
func (s *Store) ReapproveGoal(ctx context.Context, number int, lines []string, eventID string, at time.Time) (store.ApproveResult, error) {
	if err := checkGoalArgs(number, lines, eventID, at); err != nil {
		return store.ApproveResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return store.ApproveResult{}, fmt.Errorf("store: reapprove goal %d: %w", number, err)
	}
	defer tx.Rollback()
	if err := checkNotRefusal(ctx, tx, eventID); err != nil {
		return store.ApproveResult{}, err
	}
	was, err := approvedOf(ctx, tx, number)
	if err != nil {
		return store.ApproveResult{}, err
	}
	have, err := goalLines(ctx, tx, number)
	if err != nil {
		return store.ApproveResult{}, err
	}
	if !sameLines(have, lines) {
		return store.ApproveResult{}, fmt.Errorf("%w: goal %d is stored with other lines; changed lines need a new goal", store.ErrGoalConflict, number)
	}
	var goal int
	err = tx.QueryRowContext(ctx, "SELECT goal FROM goal_events WHERE event_id = ?", eventID).Scan(&goal)
	switch {
	case err == nil && goal == number:
		return store.ApproveResult{Approved: was}, nil
	case err == nil:
		return store.ApproveResult{}, fmt.Errorf("%w: the label event approved another goal", store.ErrGoalConflict)
	case !errors.Is(err, sql.ErrNoRows):
		return store.ApproveResult{}, fmt.Errorf("store: reapprove goal %d: %w", number, err)
	}
	var latest string
	if err := tx.QueryRowContext(ctx, "SELECT event_at FROM goal_events WHERE goal = ? ORDER BY seq DESC LIMIT 1", number).Scan(&latest); err != nil {
		return store.ApproveResult{}, fmt.Errorf("%w: goal %d has no approving event", store.ErrDamaged, number)
	}
	if formatTime(at) < latest {
		return store.ApproveResult{}, fmt.Errorf("%w: goal %d", store.ErrGoalOutOfOrder, number)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO goal_events (goal, event_id, event_at, at) VALUES (?, ?, ?, ?)",
		number, eventID, formatTime(at), formatTime(s.now())); err != nil {
		return store.ApproveResult{}, fmt.Errorf("store: reapprove goal %d: %w", number, err)
	}
	if err := s.setApproved(ctx, tx, number, true); err != nil {
		return store.ApproveResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return store.ApproveResult{}, fmt.Errorf("store: reapprove goal %d: %w", number, err)
	}
	return store.ApproveResult{Approved: true, Changed: !was}, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// setOnce sets an id column that is 0 until set, in one transaction. The
// same id again is a no-op and another one is a conflict.
func (s *Store) setOnce(ctx context.Context, what, table, col, whereCol string, where any, id int64) error {
	if id < 1 {
		return fmt.Errorf("%w: a comment id is 1 or more", store.ErrBadGoal)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set %s: %w", what, err)
	}
	defer tx.Rollback()
	var have int64
	err = tx.QueryRowContext(ctx, "SELECT "+col+" FROM "+table+" WHERE "+whereCol+" = ?", where).Scan(&have)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", store.ErrNotFound, what)
	}
	if err != nil {
		return fmt.Errorf("store: set %s: %w", what, err)
	}
	switch {
	case have == id:
		return nil
	case have != 0:
		return fmt.Errorf("%w: %s has another comment id", store.ErrGoalConflict, what)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET "+col+" = ? WHERE "+whereCol+" = ?", id, where); err != nil {
		return fmt.Errorf("store: set %s: %w", what, err)
	}
	return tx.Commit()
}

// SetGoalEcho records the echo comment of a goal, once.
func (s *Store) SetGoalEcho(ctx context.Context, number int, comment int64) error {
	if number < 1 {
		return fmt.Errorf("%w: number must be 1 or more", store.ErrBadGoal)
	}
	return s.setOnce(ctx, fmt.Sprintf("echo of goal %d", number), "goals", "echo_comment", "goal", number, comment)
}

// RecordGoalRefusal records a refused add of the approval label.
func (s *Store) RecordGoalRefusal(ctx context.Context, r store.GoalRefusal) (bool, error) {
	switch {
	case !validHostRef(r.EventID):
		return false, fmt.Errorf("%w: the label event id is not valid", store.ErrBadGoal)
	case r.Goal < 1:
		return false, fmt.Errorf("%w: number must be 1 or more", store.ErrBadGoal)
	case !r.Reason.Valid():
		return false, fmt.Errorf("%w: unknown refusal reason", store.ErrBadGoal)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: record refusal: %w", err)
	}
	defer tx.Rollback()
	approval, err := exists(ctx, tx, "SELECT 1 FROM goal_events WHERE event_id = ?", r.EventID)
	if err != nil {
		return false, fmt.Errorf("store: record refusal: %w", err)
	}
	if approval {
		return false, fmt.Errorf("%w: the label event approved a goal", store.ErrGoalConflict)
	}
	var goal int
	var reason string
	err = tx.QueryRowContext(ctx, "SELECT goal, reason FROM goal_refusals WHERE event_id = ?", r.EventID).Scan(&goal, &reason)
	switch {
	case err == nil:
		if goal != r.Goal || reason != string(r.Reason) {
			return false, fmt.Errorf("%w: the label event has another refusal stored", store.ErrGoalConflict)
		}
		return false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("store: record refusal: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO goal_refusals (event_id, goal, reason, at) VALUES (?, ?, ?, ?)",
		r.EventID, r.Goal, string(r.Reason), formatTime(s.now())); err != nil {
		return false, fmt.Errorf("store: record refusal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: record refusal: %w", err)
	}
	return true, nil
}

// SetGoalRefusalComment records the fixed comment of a refusal, once.
func (s *Store) SetGoalRefusalComment(ctx context.Context, eventID string, comment int64) error {
	if !validHostRef(eventID) {
		return fmt.Errorf("%w: the label event id is not valid", store.ErrBadGoal)
	}
	return s.setOnce(ctx, "comment of a refusal", "goal_refusals", "comment", "event_id", eventID, comment)
}

// GetGoalRefusal returns the refusal of a label event.
func (s *Store) GetGoalRefusal(ctx context.Context, eventID string) (store.GoalRefusal, error) {
	if !validHostRef(eventID) {
		return store.GoalRefusal{}, fmt.Errorf("%w: the label event id is not valid", store.ErrBadGoal)
	}
	r := store.GoalRefusal{EventID: eventID}
	var reason string
	err := s.db.QueryRowContext(ctx, "SELECT goal, reason, comment FROM goal_refusals WHERE event_id = ?", eventID).Scan(&r.Goal, &reason, &r.Comment)
	if errors.Is(err, sql.ErrNoRows) {
		return store.GoalRefusal{}, fmt.Errorf("%w: refusal of a label event", store.ErrNotFound)
	}
	if err != nil {
		return store.GoalRefusal{}, fmt.Errorf("store: get refusal: %w", err)
	}
	r.Reason = store.GoalRefusalReason(reason)
	if !r.Reason.Valid() {
		return store.GoalRefusal{}, fmt.Errorf("%w: refusal reason", store.ErrDamaged)
	}
	return r, nil
}

// ListApprovedGoals returns the numbers of the goals held as approved.
func (s *Store) ListApprovedGoals(ctx context.Context) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT goal FROM goals WHERE approved <> 0 ORDER BY goal")
	if err != nil {
		return nil, fmt.Errorf("store: list approved goals: %w", err)
	}
	defer rows.Close()
	out := []int{}
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("store: list approved goals: %w", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list approved goals: %w", err)
	}
	return out, nil
}
