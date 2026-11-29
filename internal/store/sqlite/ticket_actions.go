package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/openagentix/factory/internal/store"
)

var kindRE = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

// PlanTicketAction stores a ticket action, planned.
func (s *Store) PlanTicketAction(ctx context.Context, p store.TicketActionPlan) error {
	switch {
	case !validHostRef(p.Key):
		return fmt.Errorf("%w: the action key must be 1 to %d visible ASCII characters", store.ErrBadAction, maxHostRefLen)
	case p.Ticket < 1:
		return fmt.Errorf("%w: ticket must be 1 or more", store.ErrBadAction)
	case !kindRE.MatchString(p.Kind):
		return fmt.Errorf("%w: kind must be 1 to 40 lower case letters, digits or underscores", store.ErrBadAction)
	case p.Removal < 0:
		return fmt.Errorf("%w: removal must be 0 or more", store.ErrBadAction)
	case p.Removal == 0 && store.KindNeedsRemoval(p.Kind):
		return fmt.Errorf("%w: an action of kind %q is about a removal, so removal must be 1 or more", store.ErrBadAction, p.Kind)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: plan action: %w", err)
	}
	defer tx.Rollback()
	var have store.TicketActionPlan
	err = tx.QueryRowContext(ctx, "SELECT ticket, kind, removal FROM ticket_actions WHERE action = ?", p.Key).
		Scan(&have.Ticket, &have.Kind, &have.Removal)
	switch {
	case err == nil:
		if have.Ticket != p.Ticket || have.Kind != p.Kind || have.Removal != p.Removal {
			return fmt.Errorf("%w: the key is stored with another ticket, kind or removal", store.ErrActionConflict)
		}
		return nil
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: plan action: %w", err)
	}
	if p.Removal > 0 {
		noted, err := exists(ctx, tx, "SELECT 1 FROM removals WHERE ticket = ? AND seq = ?", p.Ticket, p.Removal)
		if err != nil {
			return fmt.Errorf("store: plan action: %w", err)
		}
		if !noted {
			return fmt.Errorf("%w: the removal number was never noted for the ticket", store.ErrBadAction)
		}
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO ticket_actions (action, ticket, kind, removal, state, host_ref, created_at) VALUES (?, ?, ?, ?, 'planned', '', ?)",
		p.Key, p.Ticket, p.Kind, p.Removal, formatTime(s.now())); err != nil {
		return fmt.Errorf("store: plan action: %w", err)
	}
	return tx.Commit()
}

// MarkTicketActionDone records the host reference of an action.
func (s *Store) MarkTicketActionDone(ctx context.Context, key, hostRef string) error {
	if !validHostRef(hostRef) {
		return fmt.Errorf("%w: a done action needs a host reference of 1 to %d visible ASCII characters", store.ErrBadAction, maxHostRefLen)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: mark action done: %w", err)
	}
	defer tx.Rollback()
	var state, ref string
	err = tx.QueryRowContext(ctx, "SELECT state, host_ref FROM ticket_actions WHERE action = ?", key).Scan(&state, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: ticket action", store.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("store: mark action done: %w", err)
	}
	if store.StepState(state) == store.StepDone {
		if ref == hostRef {
			return nil
		}
		return fmt.Errorf("%w: the action is done with another reference", store.ErrActionConflict)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ticket_actions SET state = 'done', host_ref = ?, done_at = ? WHERE action = ?",
		hostRef, formatTime(s.now()), key); err != nil {
		return fmt.Errorf("store: mark action done: %w", err)
	}
	return tx.Commit()
}

const actionCols = "action, ticket, kind, removal, state, host_ref, created_at, done_at"

type rowScanner interface{ Scan(dest ...any) error }

func scanAction(r rowScanner) (store.TicketAction, error) {
	var a store.TicketAction
	var state, created, done string
	if err := r.Scan(&a.Key, &a.Ticket, &a.Kind, &a.Removal, &state, &a.HostRef, &created, &done); err != nil {
		return store.TicketAction{}, err
	}
	a.State = store.StepState(state)
	t, err := time.Parse(timeFormat, created)
	if err != nil || (a.State != store.StepPlanned && a.State != store.StepDone) || (a.State == store.StepDone && a.HostRef == "") {
		return store.TicketAction{}, fmt.Errorf("%w: a ticket action row", store.ErrDamaged)
	}
	a.CreatedAt = t
	if a.State == store.StepDone {
		if a.DoneAt, err = time.Parse(timeFormat, done); err != nil {
			return store.TicketAction{}, fmt.Errorf("%w: a ticket action row", store.ErrDamaged)
		}
	}
	return a, nil
}

// GetTicketAction returns an action by key.
func (s *Store) GetTicketAction(ctx context.Context, key string) (store.TicketAction, error) {
	if !validHostRef(key) {
		return store.TicketAction{}, fmt.Errorf("%w: the action key is not valid", store.ErrBadAction)
	}
	a, err := scanAction(s.db.QueryRowContext(ctx, "SELECT "+actionCols+" FROM ticket_actions WHERE action = ?", key))
	if errors.Is(err, sql.ErrNoRows) {
		return store.TicketAction{}, fmt.Errorf("%w: ticket action", store.ErrNotFound)
	}
	return a, err
}

// ListTicketActions returns the actions of a ticket, oldest first.
func (s *Store) ListTicketActions(ctx context.Context, ticket int) ([]store.TicketAction, error) {
	if err := checkTicket(ticket); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+actionCols+" FROM ticket_actions WHERE ticket = ? ORDER BY seq", ticket)
	if err != nil {
		return nil, fmt.Errorf("store: list actions of ticket %d: %w", ticket, err)
	}
	defer rows.Close()
	out := []store.TicketAction{}
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// TicketActionDone reports whether an action of the kind for the removal is
// done on the ticket.
func (s *Store) TicketActionDone(ctx context.Context, ticket int, kind string, removal int64) (bool, error) {
	if err := checkTicket(ticket); err != nil {
		return false, err
	}
	var n int
	err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM ticket_actions WHERE ticket = ? AND kind = ? AND removal = ? AND state = 'done'",
		ticket, kind, removal).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("store: ticket action done: %w", err)
	}
	return n > 0, nil
}

// LatestDoneRemoval returns the highest removal among the done actions.
func (s *Store) LatestDoneRemoval(ctx context.Context, ticket int, kind string) (int64, bool, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, false, err
	}
	var n int64
	err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(removal), 0) FROM ticket_actions WHERE ticket = ? AND kind = ? AND state = 'done' AND removal > 0",
		ticket, kind).Scan(&n)
	if err != nil {
		return 0, false, fmt.Errorf("store: latest done removal: %w", err)
	}
	return n, n > 0, nil
}
