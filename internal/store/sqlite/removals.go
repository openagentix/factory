package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/openagentix/factory/internal/store"
)

// NoteRemoval gives a removal its number. The host's label event ids have no
// order, so the numbers follow the order of the calls: the caller notes
// removals in the order the host lists them, oldest first. A new event older
// than the latest noted one is refused.
func (s *Store) NoteRemoval(ctx context.Context, ticket int, eventID string, at time.Time) (int64, error) {
	switch {
	case ticket < 1:
		return 0, fmt.Errorf("%w: ticket must be 1 or more", store.ErrBadRemoval)
	case !validHostRef(eventID):
		return 0, fmt.Errorf("%w: the label event id is not valid", store.ErrBadRemoval)
	case at.IsZero():
		return 0, fmt.Errorf("%w: the label event needs a time", store.ErrBadRemoval)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: note removal: %w", err)
	}
	defer tx.Rollback()
	var haveTicket int
	var seq int64
	err = tx.QueryRowContext(ctx, "SELECT ticket, seq FROM removals WHERE event_id = ?", eventID).Scan(&haveTicket, &seq)
	switch {
	case err == nil:
		if haveTicket != ticket {
			return 0, fmt.Errorf("%w: the label event is noted for ticket %d", store.ErrRemovalConflict, haveTicket)
		}
		return seq, nil
	case !errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("store: note removal: %w", err)
	}
	// A new event must not be older than the latest one noted.
	var latestAt string
	err = tx.QueryRowContext(ctx, "SELECT at FROM removals WHERE ticket = ? ORDER BY seq DESC LIMIT 1", ticket).Scan(&latestAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store: note removal: %w", err)
	}
	if err == nil && formatTime(at) < latestAt {
		return 0, fmt.Errorf("%w: ticket %d", store.ErrRemovalOutOfOrder, ticket)
	}
	// The next number is above every number any table remembers for the
	// ticket, so a hand-deleted row cannot make a number come back.
	if err := tx.QueryRowContext(ctx, `SELECT MAX(
		(SELECT COALESCE(MAX(seq), 0) FROM removals WHERE ticket = ?1),
		(SELECT COALESCE(MAX(removal), 0) FROM count_resets WHERE ticket = ?1),
		(SELECT COALESCE(MAX(removal), 0) FROM ticket_actions WHERE ticket = ?1)) + 1`, ticket).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: note removal: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO removals (ticket, seq, event_id, at) VALUES (?, ?, ?, ?)",
		ticket, seq, eventID, formatTime(at)); err != nil {
		return 0, fmt.Errorf("store: note removal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: note removal: %w", err)
	}
	return seq, nil
}

// GetRemoval returns a removal by its number.
func (s *Store) GetRemoval(ctx context.Context, ticket int, seq int64) (store.Removal, error) {
	if ticket < 1 || seq < 1 {
		return store.Removal{}, fmt.Errorf("%w: ticket and number must be 1 or more", store.ErrBadRemoval)
	}
	r := store.Removal{Ticket: ticket, Seq: seq}
	var at string
	err := s.db.QueryRowContext(ctx, "SELECT event_id, at FROM removals WHERE ticket = ? AND seq = ?", ticket, seq).Scan(&r.EventID, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Removal{}, fmt.Errorf("%w: removal %d of ticket %d", store.ErrNotFound, seq, ticket)
	}
	if err != nil {
		return store.Removal{}, fmt.Errorf("store: get removal: %w", err)
	}
	if r.At, err = time.Parse(timeFormat, at); err != nil {
		return store.Removal{}, fmt.Errorf("%w: removal time", store.ErrDamaged)
	}
	return r, nil
}

// LatestRemoval returns the highest number given for the ticket, or 0.
func (s *Store) LatestRemoval(ctx context.Context, ticket int) (int64, error) {
	if err := checkTicket(ticket); err != nil {
		return 0, err
	}
	var n int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM removals WHERE ticket = ?", ticket).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: latest removal: %w", err)
	}
	return n, nil
}
