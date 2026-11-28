package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"unicode"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

const (
	maxSteps      = 32
	maxHostRefLen = 200
)

// slotRE is the slot rule of a run marker id (record 0003, "Publish steps"):
// the part after the dot, with no dot in it.
var slotRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func validHostRef(ref string) bool {
	if ref == "" || len(ref) > maxHostRefLen {
		return false
	}
	for _, r := range ref {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

// PlanSteps stores the steps of a publish, in order, all planned.
func (s *Store) PlanSteps(ctx context.Context, run string, steps []store.PlannedStep) error {
	if len(steps) == 0 || len(steps) > maxSteps {
		return fmt.Errorf("%w: a run has 1 to %d steps", store.ErrBadStep, maxSteps)
	}
	seen := map[string]bool{}
	for _, st := range steps {
		switch {
		case !slotRE.MatchString(st.Slot):
			return fmt.Errorf("%w: slot %q must be 1 to 32 letters, digits, underscore or dash", store.ErrBadStep, st.Slot)
		case !st.Kind.Valid():
			return fmt.Errorf("%w: kind %q is not a step kind", store.ErrBadStep, st.Kind)
		case seen[st.Slot]:
			return fmt.Errorf("%w: slot %q twice", store.ErrBadStep, st.Slot)
		}
		seen[st.Slot] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: plan steps of %q: %w", run, err)
	}
	defer tx.Rollback()
	var phase string
	err = tx.QueryRowContext(ctx, "SELECT phase FROM runs WHERE id = ?", run).Scan(&phase)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: run %q", store.ErrNotFound, run)
	}
	if err != nil {
		return fmt.Errorf("store: plan steps of %q: %w", run, err)
	}
	have, err := stepsOf(ctx, tx, run)
	if err != nil {
		return err
	}
	if len(have) > 0 {
		if len(have) != len(steps) {
			return fmt.Errorf("%w: run %q has %d steps stored, not %d", store.ErrStepConflict, run, len(have), len(steps))
		}
		for i, h := range have {
			if h.Slot != steps[i].Slot || h.Kind != steps[i].Kind {
				return fmt.Errorf("%w: run %q step %d is %s %q, not %s %q", store.ErrStepConflict, run, i+1, h.Kind, h.Slot, steps[i].Kind, steps[i].Slot)
			}
		}
		return nil
	}
	if api.Phase(phase).IsTerminal() {
		return fmt.Errorf("%w: run %q has ended (%s)", store.ErrBadStep, run, phase)
	}
	for i, st := range steps {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO publish_steps (run, slot, ord, kind, state, host_ref) VALUES (?, ?, ?, ?, 'planned', '')",
			run, st.Slot, i+1, string(st.Kind)); err != nil {
			return fmt.Errorf("store: plan steps of %q: %w", run, err)
		}
	}
	return tx.Commit()
}

// MarkStepDone records the host's reference for a step.
func (s *Store) MarkStepDone(ctx context.Context, run, slot, hostRef string) error {
	if !validHostRef(hostRef) {
		return fmt.Errorf("%w: a done step needs a host reference of 1 to %d visible ASCII characters", store.ErrBadStep, maxHostRefLen)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: mark step %q.%q: %w", run, slot, err)
	}
	defer tx.Rollback()
	var state, ref string
	err = tx.QueryRowContext(ctx, "SELECT state, host_ref FROM publish_steps WHERE run = ? AND slot = ?", run, slot).Scan(&state, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: step %q of run %q", store.ErrNotFound, slot, run)
	}
	if err != nil {
		return fmt.Errorf("store: mark step %q.%q: %w", run, slot, err)
	}
	if store.StepState(state) == store.StepDone {
		if ref == hostRef {
			return nil
		}
		return fmt.Errorf("%w: step %q of run %q is done with another reference", store.ErrStepConflict, slot, run)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE publish_steps SET state = 'done', host_ref = ? WHERE run = ? AND slot = ?", hostRef, run, slot); err != nil {
		return fmt.Errorf("store: mark step %q.%q: %w", run, slot, err)
	}
	return tx.Commit()
}

// ListSteps returns the steps of a run in order.
func (s *Store) ListSteps(ctx context.Context, run string) ([]store.PublishStep, error) {
	var one int
	err := s.db.QueryRowContext(ctx, "SELECT 1 FROM runs WHERE id = ?", run).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: run %q", store.ErrNotFound, run)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list steps of %q: %w", run, err)
	}
	return stepsOf(ctx, s.db, run)
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func stepsOf(ctx context.Context, q queryer, run string) ([]store.PublishStep, error) {
	rows, err := q.QueryContext(ctx, "SELECT slot, ord, kind, state, host_ref FROM publish_steps WHERE run = ? ORDER BY ord", run)
	if err != nil {
		return nil, fmt.Errorf("store: steps of %q: %w", run, err)
	}
	defer rows.Close()
	out := []store.PublishStep{}
	for rows.Next() {
		st := store.PublishStep{Run: run}
		var kind, state string
		if err := rows.Scan(&st.Slot, &st.Order, &kind, &state, &st.HostRef); err != nil {
			return nil, fmt.Errorf("store: steps of %q: %w", run, err)
		}
		st.Kind, st.State = store.StepKind(kind), store.StepState(state)
		out = append(out, st)
	}
	return out, rows.Err()
}
