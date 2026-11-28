package sqlite

import (
	"database/sql"
	"errors"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// runCols is what every read of a run takes: the columns and the body. The
// two before the body are true when the ledger agrees with the row (a reset
// flag has its log line) and when EndDamaged ended the row.
const runCols = `id, task, ticket, goal, phase, created_at, started_at, finished_at, worked, cut_off,
	held_reason, end_reason, conc_lock, claim_open, count_reset, claim_comment,
	(count_reset = 0 OR EXISTS (SELECT 1 FROM count_resets c WHERE c.ticket = runs.ticket)),
	EXISTS (SELECT 1 FROM damaged_ends d WHERE d.run = runs.id), body`

// rowCols is one stored run as it was read.
type rowCols struct {
	id, task, phase, created string
	ticket, goal             int
	started, finished        sql.NullString
	worked, cutOff           bool
	held, end, key           string
	claimOpen, countReset    bool
	claimComment             int64
	ledgerOK, endedDamaged   bool
	body                     string
}

type scanner interface{ Scan(dest ...any) error }

func scanCols(sc scanner) (rowCols, error) {
	var c rowCols
	err := sc.Scan(&c.id, &c.task, &c.ticket, &c.goal, &c.phase, &c.created, &c.started, &c.finished, &c.worked, &c.cutOff,
		&c.held, &c.end, &c.key, &c.claimOpen, &c.countReset, &c.claimComment, &c.ledgerOK, &c.endedDamaged, &c.body)
	return c, err
}

func sameTime(col sql.NullString, t *time.Time) bool {
	if t == nil {
		return !col.Valid
	}
	return col.Valid && col.String == formatTime(*t)
}

// provesStart reports whether a run shows that it started: it reached a work
// phase, or it has a start time.
func provesStart(r *api.Run) bool {
	return reachedWork(r) || r.StartedAt != nil || r.StartedOnHost != nil
}

// decode reads the body and checks that it agrees with every column that is
// kept apart from it. A body that does not decode, or that disagrees, is a
// *store.DamagedError. Every decision about a run goes through this check.
func (c rowCols) decode() (*api.Run, error) {
	if c.endedDamaged {
		return nil, &store.DamagedError{ID: c.id, Err: errors.New("the run was ended by EndDamaged")}
	}
	r, err := api.ParseRun([]byte(c.body))
	if err != nil {
		return nil, &store.DamagedError{ID: c.id, Err: err}
	}
	var why string
	switch {
	case r.ID != c.id:
		why = "id"
	case r.Task != c.task:
		why = "task"
	case r.Ticket != c.ticket:
		why = "ticket"
	case r.Goal != c.goal:
		why = "goal"
	case string(r.Phase) != c.phase:
		why = "phase"
	case r.HeldReason != c.held:
		why = "heldReason"
	case r.EndReason != c.end:
		why = "endReason"
	case r.ConcurrencyKey != c.key:
		why = "concurrencyKey"
	case formatTime(r.CreatedAt) != c.created:
		why = "createdAt"
	case !sameTime(c.started, r.StartedAt):
		why = "startedAt"
	case !sameTime(c.finished, r.FinishedAt):
		why = "finishedAt"
	case c.claimOpen != claimOpen(r):
		why = "claim"
	case c.claimComment != claimComment(r):
		why = "claim comment"
	case c.cutOff != (r.EndReason == api.EndCutOff):
		why = "cut_off"
	case provesStart(r) && !c.worked:
		why = "worked"
	case !c.ledgerOK:
		why = "ledger"
	}
	if why != "" {
		return nil, &store.DamagedError{ID: c.id, Err: errors.New("the " + why + " column disagrees with the body")}
	}
	return r, nil
}

// live reports whether a failed decode is damage that still needs a person.
// A run that EndDamaged ended is reported by ListEndedDamaged instead.
func (c rowCols) live() bool { return !c.endedDamaged }

func claimComment(r *api.Run) int64 {
	if r.Claim == nil {
		return 0
	}
	return r.Claim.Comment
}
