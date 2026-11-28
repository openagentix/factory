// Package store keeps run records and dial settings. The Store interface hides
// the database, so another one can back it later. It has no field for a
// secret, and nothing here accepts a credential.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openagentix/factory/internal/api"
)

// Errors that callers may test with errors.Is.
var (
	// ErrNotFound means no run or setting has that key.
	ErrNotFound = errors.New("store: not found")
	// ErrExists means a run with that id is already stored.
	ErrExists = errors.New("store: already exists")
	// ErrBadTransition means a phase change is not allowed.
	ErrBadTransition = errors.New("store: phase change not allowed")
	// ErrAboveCeiling means a dial level is above the ceiling of the task.
	ErrAboveCeiling = errors.New("store: dial level above the ceiling")
	// ErrDamaged means a stored run does not decode or does not validate.
	ErrDamaged = errors.New("store: stored run is damaged")
	// ErrKeyBusy means another unfinished run holds the concurrency key.
	ErrKeyBusy = errors.New("store: concurrency key is held by an unfinished run")
	// ErrDamagedLevel means a stored dial level is not a level.
	ErrDamagedLevel = errors.New("store: stored dial level is damaged")
	// ErrNotDamaged means EndDamaged was called for a run that reads fine.
	ErrNotDamaged = errors.New("store: run is not damaged")
	// ErrNoClaim means the run has no claim.
	ErrNoClaim = errors.New("store: run has no claim")
	// ErrBadStep means a publish step call was not valid: a bad slot, kind or
	// host reference, or a run that has ended.
	ErrBadStep = errors.New("store: publish step not valid")
	// ErrStepConflict means a publish step call disagrees with what is stored:
	// another list of steps, or another host reference.
	ErrStepConflict = errors.New("store: publish step conflicts with the stored step")
	// ErrNewerSchema means the database was made by a newer version.
	ErrNewerSchema = errors.New("store: database schema is newer than this program")
)

// DamagedError names a stored run that cannot be read. It matches ErrDamaged.
type DamagedError struct {
	ID  string
	Err error
}

func (e *DamagedError) Error() string {
	return fmt.Sprintf("store: stored run %q is damaged: %v", e.ID, e.Err)
}

func (e *DamagedError) Unwrap() error { return e.Err }

// Is makes errors.Is(err, ErrDamaged) true.
func (e *DamagedError) Is(target error) bool { return target == ErrDamaged }

// RunFilter picks runs. A zero field matches everything. The fields combine
// with AND.
type RunFilter struct {
	Ticket int
	Goal   int
	Phase  api.Phase
	Task   string
}

// LevelChange is one line of the dial log. Times are UTC.
type LevelChange struct {
	Task string
	Time time.Time
	// Previous is the level before the change. For the first change it is
	// api.LevelOff: a task has no level until one is set.
	Previous api.Level
	Level    api.Level
}

// ClampLevel returns the level cut down to the ceiling. A stored level can sit
// above a ceiling that was lowered later, so read a level through this before
// you act on it. A negative value counts as off.
func ClampLevel(level, ceiling api.Level) api.Level {
	if ceiling < api.LevelOff {
		ceiling = api.LevelOff
	}
	if level < api.LevelOff {
		return api.LevelOff
	}
	if level > ceiling {
		return ceiling
	}
	return level
}

// Store is the run record and dial store. Every method is safe for use by
// several goroutines in one process.
type Store interface {
	// CreateRun validates and stores a new run. It fails with ErrExists when
	// the id is taken.
	CreateRun(ctx context.Context, r *api.Run) error
	// GetRun returns the run, ErrNotFound, or a *DamagedError.
	GetRun(ctx context.Context, id string) (*api.Run, error)
	// ListRuns returns the runs that match, oldest first. A stored run that
	// does not decode or validate is left out and its id is returned in the
	// second value, so one bad row does not hide the others.
	ListRuns(ctx context.Context, f RunFilter) ([]*api.Run, []string, error)
	// UpdateRun validates and replaces a stored run. A changed phase must be
	// an allowed transition, or the call fails with ErrBadTransition. The
	// task, goal, ticket and creation time cannot change.
	UpdateRun(ctx context.Context, r *api.Run) error

	// MarkClaimReleased sets claim.released on a run, in any phase, even an
	// ended one. It is the only change a run that has ended can take. It
	// fails with ErrNoClaim when the run has no claim, and does nothing when
	// the release was already recorded.
	MarkClaimReleased(ctx context.Context, id string) error
	// EndDamaged ends a damaged run that is not finished. See its use in
	// record 0003: a damaged row would hold its concurrency key for ever.
	// It works on the columns only. The run is failed, worked stays as it
	// was, so the attempt still counts, and the key is free. A log line says
	// what was wrong and when. The row stays damaged for ever, so counts
	// keep returning its id. It refuses a row that reads fine (ErrNotDamaged)
	// and a row that has ended (ErrBadTransition).
	EndDamaged(ctx context.Context, id string) error
	// ListEndedDamaged returns the runs that EndDamaged ended, oldest first,
	// with what the columns say of them. They are not in any damaged list.
	// A caller shows them, and releases the claim of each one whose ClaimOpen
	// is true, then calls MarkClaimReleased.
	ListEndedDamaged(ctx context.Context) ([]EndedDamaged, error)
	// ListUnreleasedClaims returns the runs that ended with a claim whose
	// release was not recorded, oldest first. Damaged runs are returned by id
	// in the second value.
	ListUnreleasedClaims(ctx context.Context) ([]*api.Run, []string, error)

	// The count functions return the count and the ids of damaged runs among
	// the runs they looked at. A run is damaged when its body does not
	// decode or does not agree with its columns. A damaged run is still
	// counted by its columns, so the number is never lower than the truth,
	// and the caller must hold the ticket while the second value is not empty.

	// CountAttempts counts the work-stage starts of a ticket, for the tasks
	// that share its attempts (implement and fix-ci). A run that ended with
	// cut_off, claim_lost or goal_not_approved does not count. A run that
	// ended with no_process does.
	CountAttempts(ctx context.Context, ticket int) (int, []string, error)
	// CountGoalAttempts counts the work-stage starts of one task for a goal,
	// by the same rule as CountAttempts. Goal must be 1 or more.
	CountGoalAttempts(ctx context.Context, goal int, task string) (int, []string, error)
	// CountCutOffs counts the runs of a ticket, of any task, that ended with
	// cut_off since the last ResetCounts.
	CountCutOffs(ctx context.Context, ticket int) (int, []string, error)
	// CountClaimLost counts the runs of a ticket, of any task, that ended with
	// claim_lost since the last ResetCounts.
	CountClaimLost(ctx context.Context, ticket int) (int, []string, error)
	// ResetCounts sets the cut-off and claim-lost counts of a ticket to zero.
	// Call it when a trusted person removes factory:needs-human. It never
	// changes attempts. It returns how many runs stopped counting.
	ResetCounts(ctx context.Context, ticket int) (int, error)

	// FailInterrupted cuts off every run that a previous process left in the
	// working phase: it ends failed with the end reason cut_off. Runs in
	// verifying and publishing are not changed. They are returned in Resume
	// so the caller can resume them. Queued and held runs lost no work and
	// are left alone. Call it at start-up.
	FailInterrupted(ctx context.Context) (Interrupted, error)

	// PlanSteps stores the publish steps of a run, in order, all planned. The
	// run must exist and not have ended. When steps are already stored, the
	// list must be the same, and nothing changes. Another list fails with
	// ErrStepConflict.
	PlanSteps(ctx context.Context, run string, steps []PlannedStep) error
	// MarkStepDone records the host's reference for a planned step. An empty
	// reference is refused. The same reference again is a no-op. Another
	// reference fails with ErrStepConflict. An unknown run or slot fails with
	// ErrNotFound. It works on a run that has ended, because it records
	// something that already happened.
	MarkStepDone(ctx context.Context, run, slot, hostRef string) error
	// ListSteps returns the steps of a run in order. A run with no steps
	// gives an empty list. An unknown run fails with ErrNotFound.
	ListSteps(ctx context.Context, run string) ([]PublishStep, error)

	// SetAcceptanceSource records the commit the acceptance checks of a goal
	// were made at and the run that made it. The run must exist and belong to
	// the goal. A second call replaces the first.
	SetAcceptanceSource(ctx context.Context, goal int, commit, run string) error
	// GetAcceptanceSource returns the source of a goal, or ErrNotFound. It
	// never returns a zero value without an error.
	GetAcceptanceSource(ctx context.Context, goal int) (AcceptanceSource, error)

	// GetLevel returns the stored dial level of a task. When none was set it
	// returns api.LevelOff and false, never a level that runs work. A stored
	// value that is not a level is an ErrDamagedLevel error. The stored level
	// is not changed when a ceiling is lowered later, so it can sit above the
	// ceiling. Pass it through ClampLevel with the current ceiling before you
	// act on it. An empty task name is an error.
	GetLevel(ctx context.Context, task string) (api.Level, bool, error)
	// SetLevel stores the level, and logs the change. The ceiling comes from
	// the task file or the platform. A level above it fails with
	// ErrAboveCeiling and changes nothing.
	SetLevel(ctx context.Context, task string, level, ceiling api.Level) error
	// LevelLog lists the changes for a task, oldest first.
	LevelLog(ctx context.Context, task string) ([]LevelChange, error)

	// Close releases the database.
	Close() error
}

// EndedDamaged is a run that EndDamaged ended. Every field comes from the
// columns and the log, never from the body, which cannot be trusted.
type EndedDamaged struct {
	Run      string
	Task     string
	Ticket   int
	Goal     int
	WasPhase string
	At       time.Time
	Problem  string
	// ClaimComment is the claim comment id the run held, or 0 for no claim.
	ClaimComment int64
	// ClaimOpen is true while the release of that claim is owed.
	ClaimOpen bool
}

// Interrupted is what FailInterrupted found.
type Interrupted struct {
	// CutOff holds the ids of the working runs that were ended with cut_off.
	CutOff []string
	// Resume holds the ids of the verifying and publishing runs, unchanged.
	Resume []string
	// Damaged holds the ids of runs in those phases that could not be read.
	// They are left as they are.
	Damaged []string
}

// StepKind is the kind of a publish step.
type StepKind string

// Publish step kinds.
const (
	StepPush        StepKind = "push"
	StepPullRequest StepKind = "open_pr"
	StepComment     StepKind = "comment"
	StepLabel       StepKind = "label"
)

// Valid reports whether k is a step kind.
func (k StepKind) Valid() bool {
	switch k {
	case StepPush, StepPullRequest, StepComment, StepLabel:
		return true
	}
	return false
}

// StepState is the state of a publish step.
type StepState string

// Publish step states.
const (
	StepPlanned StepState = "planned"
	StepDone    StepState = "done"
)

// PlannedStep is one step to plan. The slot is the part of a run marker id
// after the dot: 1 to 32 letters, digits, underscore or dash.
type PlannedStep struct {
	Slot string
	Kind StepKind
}

// PublishStep is a stored step. Order starts at 1. HostRef is empty until the
// step is done, and is never empty after.
type PublishStep struct {
	Run     string
	Slot    string
	Kind    StepKind
	State   StepState
	HostRef string
	Order   int
}

// AcceptanceSource is the commit the acceptance checks of a goal were made
// at, and the run that made it.
type AcceptanceSource struct {
	Goal   int
	Commit string
	Run    string
}
