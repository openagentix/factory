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
	// ErrBadArgument means a ticket number, task name or time was not valid.
	ErrBadArgument = errors.New("store: bad argument")
	// ErrBadRemoval means a removal call was not valid: a bad ticket, event
	// id, time or number.
	ErrBadRemoval = errors.New("store: removal call not valid")
	// ErrRemovalConflict means an event id was noted for another ticket.
	ErrRemovalConflict = errors.New("store: removal event is noted for another ticket")
	// ErrRemovalOutOfOrder means a new removal event is older than the latest
	// one noted for the ticket.
	ErrRemovalOutOfOrder = errors.New("store: removal event is older than the latest noted one")
	// ErrGoalOutOfOrder means a new approving event is older than the latest
	// one stored for the goal.
	ErrGoalOutOfOrder = errors.New("store: approving event is older than the latest stored one")
	// ErrUnknownRemoval means a removal number was never noted for the ticket.
	ErrUnknownRemoval = errors.New("store: removal number was never noted for the ticket")
	// ErrLabelNamesMissing means the stored label ids lack a name the caller
	// expects. It is not damage.
	ErrLabelNamesMissing = errors.New("store: stored label ids lack an expected name")
	// ErrBadLabelIDs means a map of label ids was not valid.
	ErrBadLabelIDs = errors.New("store: label ids not valid")
	// ErrLabelIDsConflict means label ids are already stored and these are
	// others. Use ReplaceFixedLabelIDs to change them on purpose.
	ErrLabelIDsConflict = errors.New("store: label ids conflict with the stored ids")
)

// Goal is an approved goal as stored. The lines are untrusted text, kept
// exactly as given, in order, and never rewritten.
type Goal struct {
	Number int
	// Lines holds 1 to 3 acceptance lines, exact.
	Lines []string
	// Approved is true while the goal is approved. Lines stay when it is not.
	Approved bool
	// EventID is the opaque host id of the label event that FIRST approved the
	// goal, and EventAt is the host time of that event.
	EventID string
	EventAt time.Time
	// LatestEventID and LatestEventAt are the latest approving event. They
	// equal the first one until ReapproveGoal is used.
	LatestEventID string
	LatestEventAt time.Time
	// EchoComment is the id of the comment that repeats the lines. 0 means it
	// is not posted yet. It is set once.
	EchoComment int64
}

// RecordResult is what RecordGoal says. Approved is the stored state.
type RecordResult struct {
	// Created is true when this call stored a new goal.
	Created bool
	// Approved is the approved state now stored for the goal.
	Approved bool
}

// ApproveResult is what ReapproveGoal says. Approved is the state now
// stored. Changed is true only when this call flipped it.
type ApproveResult struct {
	Approved bool
	Changed  bool
}

// Removal is a removal of factory:needs-human with the number the store gave.
type Removal struct {
	Ticket  int
	Seq     int64
	EventID string
	At      time.Time
}

// ResetOutcome says what ResetCountsFor did. The zero value is not an outcome.
type ResetOutcome int

// Outcomes of ResetCountsFor.
const (
	// ResetNow means the counts were reset by this call.
	ResetNow ResetOutcome = iota + 1
	// ResetAlready means the counts were already reset for this removal or a
	// newer one. Nothing changed.
	ResetAlready
)

// ResetResult is the result of ResetCountsFor.
type ResetResult struct {
	Outcome ResetOutcome
	// Runs is how many runs stopped counting. It is 0 for ResetAlready.
	Runs int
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
	// Removal is the number (from NoteRemoval) of the removal of
	// factory:needs-human that the action answers. 0 means none, and is
	// allowed only for a kind where KindNeedsRemoval is false.
	Removal int64
}

// KindNeedsRemoval reports whether a ticket action of this kind is about a
// removal, so its removal must be 1 or more. The needs-human label and
// comment can be the first one on a ticket, before any removal. Every other
// kind, known or not, needs a removal: deny by default.
func KindNeedsRemoval(kind string) bool {
	return kind != ActionNeedsHumanLabel && kind != ActionNeedsHumanComment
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
