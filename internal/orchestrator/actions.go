package orchestrator

import (
	"strconv"

	"github.com/openagentix/factory/internal/api"
)

// Action is one thing the driver must do. Key is the idempotency key. The
// driver stores it before the side effect, so a repeat is a no-op.
type Action interface {
	Key() string
	// Kind is a short fixed name of the action.
	Kind() string
}

// Hold records that a ticket waits, with a stored held reason.
type Hold struct {
	Ticket int
	Reason string
}

func (a Hold) Key() string  { return "hold/" + strconv.Itoa(a.Ticket) + "/" + a.Reason }
func (a Hold) Kind() string { return "hold" }

// StartWork starts the work stage of one run. The driver claims the ticket,
// stores the run in the working phase and then starts the runner.
type StartWork struct {
	Ticket  int
	Goal    int
	Attempt int
	Task    string
	RunID   string
	// FromHeld is true when RunID is the id of the ticket's held run, which
	// the driver moves to working. Otherwise the run is new.
	FromHeld bool
	// Base is the full id of the default branch commit the work is built on.
	Base           string
	BodyHash       string
	ConcurrencyKey string
	MaxAttempts    int
	// TriggerKind and TriggerRef are the trigger of the run record.
	TriggerKind string
	TriggerRef  string
}

func (a StartWork) Key() string  { return "start/" + a.RunID }
func (a StartWork) Kind() string { return "start_work" }

// ResumeRun resumes a run that a restart left in verifying or publishing.
type ResumeRun struct {
	RunID string
	Phase api.Phase
}

func (a ResumeRun) Key() string  { return "resume/" + a.RunID + "/" + string(a.Phase) }
func (a ResumeRun) Kind() string { return "resume_run" }

// FailRun ends a working run that has no live handle, while the process kept
// running. EndReason is api.EndNoProcess, which uses an attempt.
type FailRun struct {
	RunID     string
	EndReason string
}

func (a FailRun) Key() string  { return "fail/" + a.RunID + "/" + a.EndReason }
func (a FailRun) Kind() string { return "fail_run" }

// CutOffRun ends a working run that a restart left behind. It uses no
// attempt, and it counts toward the cut-off limit.
type CutOffRun struct{ RunID string }

func (a CutOffRun) Key() string  { return "cutoff/" + a.RunID }
func (a CutOffRun) Kind() string { return "cut_off_run" }

// ReleaseClaim posts the release of the claim of an ended run.
type ReleaseClaim struct {
	RunID   string
	Ticket  int
	Comment int64
	// Damaged is true for a run that a repair call ended. Its fields come
	// from the columns, and the driver records the release with
	// MarkClaimReleased.
	Damaged bool
}

func (a ReleaseClaim) Key() string  { return "release/" + a.RunID }
func (a ReleaseClaim) Kind() string { return "release_claim" }

// Why a ticket stops for a person.
const (
	WhyAttempts  = "attempts"
	WhyCutOffs   = "cut_offs"
	WhyClaimLost = "claim_lost"
)

// MarkNeedsHuman labels a ticket factory:needs-human and posts one fixed
// comment, for the parts that are not there yet. It is decided once: when the
// label and the comment are already there, there is no action.
type MarkNeedsHuman struct {
	Ticket int
	// Why is WhyAttempts, WhyCutOffs or WhyClaimLost.
	Why string
	// Run is the latest run of the ticket. The comment marker names it.
	Run string
	// AddLabel and PostComment say which parts are missing.
	AddLabel    bool
	PostComment bool
	// Removal is the id of the latest removal of the label, or 0.
	Removal int64
}

// Key is made of what the action does and of the latest removal of the
// label. A removal by a person makes the next put-back a new decision.
func (a MarkNeedsHuman) Key() string {
	return "needs_human/" + strconv.Itoa(a.Ticket) + "/" + strconv.FormatInt(a.Removal, 10) + "/" + a.Why + "/" + parts(true, a.AddLabel, a.PostComment)
}

// parts names what an action does: label, comment or label+comment.
func parts(_ bool, label, comment bool) string {
	switch {
	case label && comment:
		return "label+comment"
	case label:
		return "label"
	case comment:
		return "comment"
	}
	return "nothing"
}
func (a MarkNeedsHuman) Kind() string { return "mark_needs_human" }

// PutBackNeedsHuman puts the label factory:needs-human back on a ticket whose
// question has no answer, and posts the fixed comment "No answer was found"
// once for each removal of the label.
type PutBackNeedsHuman struct {
	Ticket int
	// Question is the id of the question comment.
	Question int64
	// Removal is the id of the removal this answers.
	Removal int64
	// Run and Attempt come from the question, for the comment marker.
	Run         string
	Attempt     int
	PostComment bool
}

func (a PutBackNeedsHuman) Key() string {
	return "put_back/" + strconv.Itoa(a.Ticket) + "/" + strconv.FormatInt(a.Removal, 10) + "/" + parts(true, true, a.PostComment)
}
func (a PutBackNeedsHuman) Kind() string { return "put_back_needs_human" }

// CancelRun ends a queued run that has no live handle. It uses no attempt and
// frees the concurrency key.
type CancelRun struct{ RunID string }

func (a CancelRun) Key() string  { return "cancel/" + a.RunID }
func (a CancelRun) Kind() string { return "cancel_run" }

// Refusal names a task or trigger kind that this build does not serve.
type Refusal struct {
	Task string
	// Why is RefusedTask or RefusedTrigger.
	Why string
}

// Refusal reasons.
const (
	RefusedTask    = "task_not_served"
	RefusedTrigger = "trigger_not_served"
)

// HeldTicket is a ticket that waits, with its reason. It is listed even
// when the hold was stored before and needs no action.
type HeldTicket struct {
	Ticket int
	Reason string
}

// Result is what Plan decided.
type Result struct {
	Actions []Action
	Held    []HeldTicket
	Refused []Refusal
	// Global is the held reason that stops every start, or "". The caller
	// prints it when there is no ticket to hold.
	Global string
}
