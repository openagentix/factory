package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/openagentix/factory/internal/store"
)

// GetPaused returns the pause flag. An unset flag is (false, false, nil) and
// the caller must hold: see store.Store. A value that is not 0 or 1, or a bad
// time, is damage.
func (s *Store) GetPaused(ctx context.Context) (bool, bool, error) {
	var p int
	var at string
	err := s.db.QueryRowContext(ctx, "SELECT paused, at FROM pause_state WHERE id = 1").Scan(&p, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("store: read pause flag: %w", err)
	}
	if _, perr := time.Parse(timeFormat, at); (p != 0 && p != 1) || perr != nil {
		return false, false, fmt.Errorf("%w: the pause flag does not read", store.ErrDamaged)
	}
	return p == 1, true, nil
}

// SetPaused writes the flag and logs a change.
func (s *Store) SetPaused(ctx context.Context, paused bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set pause flag: %w", err)
	}
	defer tx.Rollback()
	var have int
	err = tx.QueryRowContext(ctx, "SELECT paused FROM pause_state WHERE id = 1").Scan(&have)
	if err == nil && have == b2i(paused) {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: set pause flag: %w", err)
	}
	now := formatTime(s.now())
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO pause_state (id, paused, at) VALUES (1, ?, ?) ON CONFLICT (id) DO UPDATE SET paused = excluded.paused, at = excluded.at",
		b2i(paused), now); err != nil {
		return fmt.Errorf("store: set pause flag: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO pause_log (paused, at) VALUES (?, ?)", b2i(paused), now); err != nil {
		return fmt.Errorf("store: log pause flag: %w", err)
	}
	return tx.Commit()
}

// PauseLog lists the logged changes.
func (s *Store) PauseLog(ctx context.Context) ([]store.PauseChange, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT paused, at FROM pause_log ORDER BY seq")
	if err != nil {
		return nil, fmt.Errorf("store: pause log: %w", err)
	}
	defer rows.Close()
	out := []store.PauseChange{}
	for rows.Next() {
		var p int
		var at string
		if err := rows.Scan(&p, &at); err != nil {
			return nil, fmt.Errorf("store: pause log: %w", err)
		}
		t, err := time.Parse(timeFormat, at)
		if err != nil || (p != 0 && p != 1) {
			return nil, fmt.Errorf("%w: a pause log line does not read", store.ErrDamaged)
		}
		out = append(out, store.PauseChange{Time: t, Paused: p == 1})
	}
	return out, rows.Err()
}

// checkLabelIDs checks the shape only: at least one name, valid names and
// ids, and no id twice. The names come from the caller.
func checkLabelIDs(ids map[string]string) error {
	if len(ids) == 0 {
		return fmt.Errorf("%w: no labels", store.ErrBadLabelIDs)
	}
	seen := map[string]bool{}
	for name, id := range ids {
		switch {
		case !validHostRef(name):
			return fmt.Errorf("%w: a label name is not valid", store.ErrBadLabelIDs)
		case !validHostRef(id):
			return fmt.Errorf("%w: the id of %q is not a valid id", store.ErrBadLabelIDs, name)
		case seen[id]:
			return fmt.Errorf("%w: two labels have the same id", store.ErrBadLabelIDs)
		}
		seen[id] = true
	}
	return nil
}

func storedLabelIDs(ctx context.Context, q queryer) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT name, id FROM label_ids")
	if err != nil {
		return nil, fmt.Errorf("store: read label ids: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, id string
		if err := rows.Scan(&n, &id); err != nil {
			return nil, fmt.Errorf("store: read label ids: %w", err)
		}
		out[n] = id
	}
	return out, rows.Err()
}

func sameIDs(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (s *Store) writeLabelIDs(ctx context.Context, ids map[string]string, replace bool) error {
	if err := checkLabelIDs(ids); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: write label ids: %w", err)
	}
	defer tx.Rollback()
	have, err := storedLabelIDs(ctx, tx)
	if err != nil {
		return err
	}
	if sameIDs(have, ids) {
		return nil
	}
	if len(have) > 0 && !replace {
		return fmt.Errorf("%w: other ids are stored", store.ErrLabelIDsConflict)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM label_ids"); err != nil {
		return fmt.Errorf("store: write label ids: %w", err)
	}
	changed := 0
	for n, id := range ids {
		if have[n] != id {
			changed++
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO label_ids (name, id) VALUES (?, ?)", n, id); err != nil {
			return fmt.Errorf("store: write label ids: %w", err)
		}
	}
	if replace && len(have) > 0 {
		if _, err := tx.ExecContext(ctx, "INSERT INTO label_id_log (at, changed) VALUES (?, ?)", formatTime(s.now()), changed); err != nil {
			return fmt.Errorf("store: log label ids: %w", err)
		}
	}
	return tx.Commit()
}

// SetFixedLabelIDs stores the label ids once.
func (s *Store) SetFixedLabelIDs(ctx context.Context, ids map[string]string) error {
	return s.writeLabelIDs(ctx, ids, false)
}

// ReplaceFixedLabelIDs stores new label ids on purpose and logs it.
func (s *Store) ReplaceFixedLabelIDs(ctx context.Context, ids map[string]string) error {
	return s.writeLabelIDs(ctx, ids, true)
}

// GetFixedLabelIDs returns all the stored ids. names are the ones the caller
// expects.
func (s *Store) GetFixedLabelIDs(ctx context.Context, names []string) (map[string]string, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("%w: give the label names to expect", store.ErrBadLabelIDs)
	}
	for _, n := range names {
		if !validHostRef(n) {
			return nil, fmt.Errorf("%w: an expected label name is not valid", store.ErrBadLabelIDs)
		}
	}
	got, err := storedLabelIDs(ctx, s.db)
	if err != nil {
		return nil, err
	}
	if len(got) == 0 {
		return nil, fmt.Errorf("%w: label ids", store.ErrNotFound)
	}
	if checkLabelIDs(got) != nil {
		return nil, fmt.Errorf("%w: the stored label ids do not read", store.ErrDamaged)
	}
	for _, n := range names {
		if _, ok := got[n]; !ok {
			return nil, fmt.Errorf("%w: %q", store.ErrLabelNamesMissing, n)
		}
	}
	return got, nil
}
