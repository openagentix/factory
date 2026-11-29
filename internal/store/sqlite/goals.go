package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openagentix/factory/internal/store"
)

// Goal lines are untrusted text. They are stored as given and never put in
// an error.
func validGoalLines(lines []string) bool {
	if len(lines) < 1 || len(lines) > store.MaxGoalLines {
		return false
	}
	for _, l := range lines {
		n := utf8.RuneCountInString(l)
		if !utf8.ValidString(l) || n < 1 || n > store.MaxGoalLineRune || strings.ContainsRune(l, 0) {
			return false
		}
	}
	return true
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
	if !validGoalLines(lines) {
		return nil, fmt.Errorf("%w: lines of goal %d are not 1 to 3 valid lines", store.ErrDamaged, goal)
	}
	return lines, nil
}

// RecordGoal stores an approved goal, or does nothing when the same lines
// are stored.
func (s *Store) RecordGoal(ctx context.Context, g store.Goal) (bool, error) {
	switch {
	case g.Number < 1:
		return false, fmt.Errorf("%w: number must be 1 or more", store.ErrBadGoal)
	case !validGoalLines(g.Lines):
		return false, fmt.Errorf("%w: a goal has 1 to %d lines of 1 to %d valid characters", store.ErrBadGoal, store.MaxGoalLines, store.MaxGoalLineRune)
	case !validHostRef(g.EventID):
		return false, fmt.Errorf("%w: the label event id is not valid", store.ErrBadGoal)
	case g.EventAt.IsZero():
		return false, fmt.Errorf("%w: the label event needs a time", store.ErrBadGoal)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	defer tx.Rollback()
	var one int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM goals WHERE goal = ?", g.Number).Scan(&one)
	switch {
	case err == nil:
		have, err := goalLines(ctx, tx, g.Number)
		if err != nil {
			return false, err
		}
		if !sameLines(have, g.Lines) {
			return false, fmt.Errorf("%w: goal %d is stored with other lines", store.ErrGoalConflict, g.Number)
		}
		return false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO goals (goal, approved, event_id, event_at, at) VALUES (?, 1, ?, ?, ?)",
		g.Number, g.EventID, formatTime(g.EventAt), formatTime(s.now())); err != nil {
		return false, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	for i, l := range g.Lines {
		if _, err := tx.ExecContext(ctx, "INSERT INTO goal_lines (goal, n, text) VALUES (?, ?, ?)", g.Number, i+1, l); err != nil {
			return false, fmt.Errorf("store: record goal %d: %w", g.Number, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: record goal %d: %w", g.Number, err)
	}
	return true, nil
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
	g := store.Goal{Number: number}
	var approved int
	var at string
	err = tx.QueryRowContext(ctx, "SELECT approved, event_id, event_at, echo_comment FROM goals WHERE goal = ?", number).
		Scan(&approved, &g.EventID, &at, &g.EchoComment)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Goal{}, fmt.Errorf("%w: goal %d", store.ErrNotFound, number)
	}
	if err != nil {
		return store.Goal{}, fmt.Errorf("store: get goal %d: %w", number, err)
	}
	if g.EventAt, err = time.Parse(timeFormat, at); err != nil || !validHostRef(g.EventID) {
		return store.Goal{}, fmt.Errorf("%w: goal %d has a bad event", store.ErrDamaged, number)
	}
	if g.Lines, err = goalLines(ctx, tx, number); err != nil {
		return store.Goal{}, err
	}
	g.Approved = approved == 1
	return g, nil
}

// SetGoalApproved sets the approved flag and logs a change.
func (s *Store) SetGoalApproved(ctx context.Context, number int, approved bool) error {
	if number < 1 {
		return fmt.Errorf("%w: number must be 1 or more", store.ErrBadGoal)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set goal %d approved: %w", number, err)
	}
	defer tx.Rollback()
	var have int
	err = tx.QueryRowContext(ctx, "SELECT approved FROM goals WHERE goal = ?", number).Scan(&have)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: goal %d", store.ErrNotFound, number)
	}
	if err != nil {
		return fmt.Errorf("store: set goal %d approved: %w", number, err)
	}
	want := b2i(approved)
	if have == want {
		return nil
	}
	now := formatTime(s.now())
	if _, err := tx.ExecContext(ctx, "UPDATE goals SET approved = ? WHERE goal = ?", want, number); err != nil {
		return fmt.Errorf("store: set goal %d approved: %w", number, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO goal_log (goal, approved, at) VALUES (?, ?, ?)", number, want, now); err != nil {
		return fmt.Errorf("store: log goal %d: %w", number, err)
	}
	return tx.Commit()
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
