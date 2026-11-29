package engine

import (
	"slices"
	"time"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

// GoalKind is what one look at a goal issue decides. The zero value is
// GoalKindUnknown: hold, change nothing.
type GoalKind int

const (
	// GoalKindUnknown means a read or a fact is missing or cut. Nothing changes.
	GoalKindUnknown GoalKind = iota
	// GoalNotAGoal means factory:goal is not in effect and nothing approved is stored.
	GoalNotAGoal
	// GoalIdle means a goal that is not approved and has nothing to do.
	GoalIdle
	// GoalApproveAndEcho is the first approval: record the lines, then post the echo.
	GoalApproveAndEcho
	// GoalAlreadyApproved means approved and recorded. Nothing to do.
	GoalAlreadyApproved
	// GoalReapprove is a new add of the label with the recorded lines.
	GoalReapprove
	// GoalUnapprove means the approval no longer holds.
	GoalUnapprove
	// GoalRefuseUnreadable is an add of the label whose lines cannot be read.
	GoalRefuseUnreadable
	// GoalRefuseChangedLines is an add of the label with other lines than the recorded ones.
	GoalRefuseChangedLines
)

// GoalOutcome is the decision for one goal issue.
type GoalOutcome struct {
	Kind   GoalKind
	Number int
	// Lines are the lines read from the response, for GoalApproveAndEcho and GoalReapprove.
	Lines []string
	// EventID and EventAt are the approving label event: the latest add that counts.
	EventID string
	EventAt time.Time
	// Unapprove is true on a refusal when the store still says approved: the
	// executor un-approves first, because a removal was missed between two cycles.
	Unapprove bool
	// EchoDue is true when the goal is recorded as approved but its echo
	// comment is not stored: a crash came between the record and the post. It
	// is set on GoalAlreadyApproved and GoalReapprove, and the executor then
	// finishes the echo. Lines are the recorded ones.
	EchoDue bool
}

// StoredGoal is what the store says of a goal. Read is false when the read
// failed. Found is false when the store has no such goal.
type StoredGoal struct {
	Read  bool
	Found bool
	Goal  store.Goal
}

// GoalInput is everything PlanGoal needs.
type GoalInput struct {
	Facts           githost.IssueFacts
	GoalLabelID     string
	ApprovedLabelID string
	Trust           *Trust
	// Perms holds the write permission of the listed actors of the label
	// events. The caller reads it before it plans (see RunGoalStep).
	Perms  Permissions
	Stored StoredGoal
}

// PlanGoal decides what to do with one goal issue. It makes no call. The
// rules, from record 0003:
//
//   - A goal is approved only when the issue is open, factory:goal is in
//     effect, factory:approved is in effect by a trusted person's add, that
//     add is later than the last edit of the body (a body never edited passes;
//     an edit in the same second counts as after), and the lines parse.
//   - Anything that definitely says "no" ends the approval: the stored
//     approval is un-approved. A cut history is only an unknown when nothing
//     else says "no".
//   - A new add of the approval label (an event the store has not seen) is
//     looked at once: same lines re-approve the goal; other lines or lines
//     that cannot be read are refused. The factory's own label acts never
//     count as a person's.
//
// The lines come from the same response as the label events, never from a
// second read.
func PlanGoal(in GoalInput) GoalOutcome {
	f := in.Facts
	out := GoalOutcome{Number: f.Number}
	if !f.Complete || f.Number < 1 || (f.State != "open" && f.State != "closed") ||
		in.Trust == nil || in.GoalLabelID == "" || in.ApprovedLabelID == "" || in.GoalLabelID == in.ApprovedLabelID ||
		!in.Stored.Read || (in.Stored.Found && in.Stored.Goal.Number != f.Number) {
		return out
	}
	storedApproved := in.Stored.Found && in.Stored.Goal.Approved
	goalState, _ := Effective(f, in.GoalLabelID, in.Trust, in.Perms, false)
	appState, add := Effective(f, in.ApprovedLabelID, in.Trust, in.Perms, true)

	no := f.State == "closed" || goalState == LabelOff || appState == LabelOff
	if appState == LabelOn && !no {
		if add.At.IsZero() || add.ID == "" {
			return out // an event with no time or no id cannot be compared
		}
		if f.BodyEdited && !add.At.After(f.BodyEditedAt) {
			no = true
		}
	}
	if no {
		switch {
		case storedApproved:
			out.Kind = GoalUnapprove
		case goalState == LabelOff:
			out.Kind = GoalNotAGoal
		default:
			out.Kind = GoalIdle
		}
		return out
	}
	if goalState != LabelOn || appState != LabelOn {
		return out // unknown
	}

	lines, code := ParseGoalLines(f.Body)
	st := in.Stored.Goal
	out.EventID, out.EventAt = add.ID, add.At
	switch {
	case in.Stored.Found && add.ID == st.LatestEventID:
		switch {
		case !st.Approved:
			// The same add as before: a goal that was closed and opened
			// again, or un-approved for another reason. It stays held until
			// a person removes the label and adds it again.
			out.Kind = GoalIdle
		case code == ParseOK && slices.Equal(lines, st.Lines):
			out.Kind, out.Lines, out.EchoDue = GoalAlreadyApproved, slices.Clone(st.Lines), st.EchoComment == 0
		default:
			out.Kind = GoalUnapprove
		}
		out.EventID, out.EventAt = "", time.Time{}
	case code != ParseOK:
		out.Kind, out.Unapprove = GoalRefuseUnreadable, storedApproved
	case !in.Stored.Found:
		out.Kind, out.Lines = GoalApproveAndEcho, lines
	case !slices.Equal(lines, st.Lines):
		out.Kind, out.Unapprove = GoalRefuseChangedLines, storedApproved
	default:
		out.Kind, out.Lines, out.EchoDue = GoalReapprove, lines, st.EchoComment == 0
	}
	return out
}
