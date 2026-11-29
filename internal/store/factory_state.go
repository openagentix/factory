package store

import (
	"errors"
	"time"
)

// Errors of the goal, ticket action and label id calls.
var (
	// ErrBadGoal means a goal call was not valid: a bad number, a bad list of
	// lines, a bad event id or a bad comment id. The error never holds the
	// text of a line, because goal lines are untrusted.
	ErrBadGoal = errors.New("store: goal call not valid")
	// ErrGoalConflict means a goal call disagrees with what is stored: other
	// lines for the same goal, or another id where one is set once.
	ErrGoalConflict = errors.New("store: goal call conflicts with the stored goal")
	// ErrBadAction means a ticket action call was not valid.
	ErrBadAction = errors.New("store: ticket action not valid")
	// ErrActionConflict means a ticket action call disagrees with what is
	// stored: another ticket, kind or removal for the key, or another host
	// reference for a done action.
	ErrActionConflict = errors.New("store: ticket action conflicts with the stored action")
	// ErrBadLabelIDs means a map of label ids was not valid.
	ErrBadLabelIDs = errors.New("store: label ids not valid")
	// ErrLabelIDsConflict means label ids are already stored and these are
	// others. Use ReplaceFixedLabelIDs to change them on purpose.
	ErrLabelIDsConflict = errors.New("store: label ids conflict with the stored ids")
)

// Bounds of a goal's recorded lines (record 0003, "Approving a quick-lane
// goal").
const (
	MaxGoalLines    = 3
	MaxGoalLineRune = 200
)

// Goal is an approved goal as stored. The lines are untrusted text, kept
// exactly as given, in order, and never rewritten.
type Goal struct {
	Number int
	// Lines holds 1 to 3 acceptance lines, exact.
	Lines []string
	// Approved is true while the goal is approved. Lines stay when it is not.
	Approved bool
	// EventID is the opaque host id of the label event that approved the
	// goal, and EventAt is the host time of that event.
	EventID string
	EventAt time.Time
	// EchoComment is the id of the comment that repeats the lines. 0 means it
	// is not posted yet. It is set once.
	EchoComment int64
}

// GoalRefusalReason says why an add of the approval label was refused.
type GoalRefusalReason string

// Reasons for a refused approval.
const (
	// RefusedUnreadable is a goal whose lines could not be read.
	RefusedUnreadable GoalRefusalReason = "unreadable"
	// RefusedChangedLines is a goal whose lines differ from the recorded ones.
	RefusedChangedLines GoalRefusalReason = "changed_lines"
)

// Valid reports whether r is a reason.
func (r GoalRefusalReason) Valid() bool {
	return r == RefusedUnreadable || r == RefusedChangedLines
}

// GoalRefusal records one refused add of the approval label. It is keyed by
// the id of the label event, so the fixed comment is posted once per add.
type GoalRefusal struct {
	EventID string
	Goal    int
	Reason  GoalRefusalReason
	// Comment is the id of the fixed comment. 0 means it is not posted yet.
	// It is set once.
	Comment int64
}

// Kinds of ticket actions that the orchestrator makes. A kind is 1 to 40
// lower case letters, digits or underscores, so these are not the only ones.
const (
	ActionNeedsHumanLabel   = "needs_human_label"
	ActionNeedsHumanComment = "needs_human_comment"
	ActionPutBackLabel      = "put_back_label"
	ActionPutBackComment    = "put_back_comment"
)

// TicketActionPlan is a factory action on a ticket that is not a publish
// step of a run.
type TicketActionPlan struct {
	// Key is the orchestrator's action key. It is unique.
	Key    string
	Ticket int
	Kind   string
	// Removal is the host id of the removal of factory:needs-human that the
	// action answers, or 0 for none.
	Removal int64
}

// TicketAction is a stored action. HostRef is empty until the action is done
// and never empty after: a comment id or a label name. DoneAt is the zero
// time until then. Times are UTC.
type TicketAction struct {
	TicketActionPlan
	State     StepState
	HostRef   string
	CreatedAt time.Time
	DoneAt    time.Time
}

// PauseChange is one line of the pause log. Times are UTC.
type PauseChange struct {
	Time   time.Time
	Paused bool
}
