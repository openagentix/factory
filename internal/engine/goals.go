package engine

import (
	"context"
	"errors"
	"sort"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

// Codes of the goal step.
const (
	GoalSkipNotReady = "not_ready"
	GoalListFailed   = "goal_list"
	GoalErrStore     = "goal_store"
	GoalErrFacts     = "goal_facts"
	GoalErrApply     = "goal_apply"
)

// GoalResult is what one goal issue came to.
type GoalResult struct {
	Number int
	Kind   GoalKind
	// Err is a short code, "" when the outcome was carried out.
	Err string
}

// GoalState is what one goal comes to in one cycle.
type GoalState int

const (
	// GoalStateUnknown is the zero value: not read in full. A ticket of the goal is held.
	GoalStateUnknown GoalState = iota
	// GoalStateNotApproved means the goal is not approved.
	GoalStateNotApproved
	// GoalStateApproved means the goal is approved, and this cycle's read of the host agrees.
	GoalStateApproved
)

// MaxApprovedGoalsPerCycle is the most goals held as approved that one cycle
// reads by number. The rest are Unknown and named in the report.
const MaxApprovedGoalsPerCycle = 200

var approvedGoalCap = MaxApprovedGoalsPerCycle

// GoalReport is what the goal step did in one cycle.
type GoalReport struct {
	// Ran is false when the step was skipped. Skip then says why.
	Ran  bool
	Skip string
	// ListErr is set when the list of goal issues could not be read at all.
	ListErr string
	// ListCut is true when the list hit a size cap. The goals read so far were
	// handled, and the ones after the cut were not seen.
	ListCut bool
	Results []GoalResult
	// AllUnknown is true when the goals the store holds as approved could not be listed.
	AllUnknown bool
	States     map[int]GoalState
	// CapHit is true when more goals were held as approved than the step reads
	// in one cycle (MaxApprovedGoalsPerCycle). Unread lists the numbers that were
	// not read, and their state is GoalStateUnknown.
	CapHit bool
	Unread []int
}

// State is the state of a goal this cycle. It is GoalStateUnknown when the step did
// not run or could not list the approved goals. A goal that the store does not
// hold as approved and the step did not look at is GoalStateNotApproved.
func (r GoalReport) State(n int) GoalState {
	if !r.Ran || r.AllUnknown {
		return GoalStateUnknown
	}
	if st, ok := r.States[n]; ok {
		return st
	}
	return GoalStateNotApproved
}

// RunGoalStep keeps the approval of every goal true to the host. It looks at
// two sets of goal issues, each by number:
//
//  1. every open issue that carries the goal label by name now (the list
//     ListOpenIssues gives: only authors with write permission);
//  2. every goal the store holds as approved, whether or not the issue is in
//     that list. A goal whose label was taken off, whose author lost write
//     access, that is closed, or that fell outside a cut list is still read, so
//     a stored approval cannot outlive the end of the approval.
//
// Each is read in one response, planned with PlanGoal, and the outcome is
// carried out. The report holds the state of every goal looked at, and
// AllUnknown when the approved goals could not be listed.
//
// Cost per cycle: one list of open goal issues (paged), one GraphQL read for
// each goal in either set, one host permission read for each listed person
// that acted on a goal label (once per cycle, cached in trust), and a few
// reads of the local store. The trust must have its permission reader set
// (UsePermissions, which Gather does), or approvals are held as unknown.
//
// The permission of an approving person is read before an approval is
// applied. A person without write permission counts as a stranger. A
// permission that cannot be read holds the goal as unknown, with no comment.
func RunGoalStep(ctx context.Context, h Host, st GoalStore, labels LabelIDs, trust *Trust) GoalReport {
	rep := GoalReport{Ran: true, States: map[int]GoalState{}}
	seen := map[int]bool{}

	issues, err := h.ListOpenIssues(ctx, githost.LabelGoal)
	var cut *githost.TruncatedError
	switch {
	case errors.As(err, &cut):
		rep.ListCut = true
	case err != nil:
		rep.ListErr = GoalListFailed
		issues = nil
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	for _, is := range issues {
		if is.Number < 1 || seen[is.Number] || is.State != "open" {
			continue
		}
		seen[is.Number] = true
		rep.look(ctx, h, st, labels, trust, is.Number)
	}

	approved, err := st.ListApprovedGoals(ctx)
	if err != nil {
		rep.AllUnknown = true
		return rep
	}
	read := 0 // goals held as approved that were read this cycle, either pass
	for _, n := range approved {
		if n < 1 {
			continue
		}
		if seen[n] {
			read++
			continue
		}
		seen[n] = true
		if read >= approvedGoalCap {
			// Said, not skipped: the goal is unknown and named in the report.
			rep.CapHit = true
			rep.Unread = append(rep.Unread, n)
			rep.States[n] = GoalStateUnknown
			continue
		}
		read++
		rep.look(ctx, h, st, labels, trust, n)
	}
	return rep
}

// look reads one goal, plans, applies and records the result and the state.
func (rep *GoalReport) look(ctx context.Context, h Host, st GoalStore, labels LabelIDs, trust *Trust, number int) {
	res := GoalResult{Number: number}
	finish := func(state GoalState) {
		rep.Results = append(rep.Results, res)
		rep.States[number] = state
	}
	stored := readStored(ctx, st, number)
	if !stored.Read {
		res.Err = GoalErrStore
		finish(GoalStateUnknown)
		return
	}
	facts, err := h.IssueFacts(ctx, number)
	if err != nil || facts.Number != number {
		res.Err = GoalErrFacts
		finish(GoalStateUnknown)
		return
	}
	goalID, approvedID := labels.ID(githost.LabelGoal), labels.ID(githost.LabelApproved)
	out := PlanGoal(GoalInput{
		Facts: facts, GoalLabelID: goalID, ApprovedLabelID: approvedID,
		Trust: trust, Perms: readPermissions(ctx, trust, facts, goalID, approvedID), Stored: stored,
	})
	res.Kind = out.Kind
	applyErr := ApplyGoal(ctx, st, h, out)
	if applyErr != nil {
		res.Err = GoalErrApply
	}
	finish(goalState(out.Kind, applyErr, readStored(ctx, st, number)))
}

// goalState is the one rule for the state of a goal this cycle. The host read
// was complete, or this is not reached.
//
// GoalStateApproved only when the plan said "approved" (already approved, an
// approval, or an approval again), the apply had no error, and the store read
// back says approved with the echo comment stored. So no ticket starts before
// the person was shown the lines, and a failed write is never believed.
//
// GoalStateNotApproved only when the plan said not approved, un-approve or
// refuse, the apply had no error, and the store read back says not approved.
//
// Everything else, every apply error and every failed read back included, is
// GoalStateUnknown.
func goalState(kind GoalKind, applyErr error, after StoredGoal) GoalState {
	if applyErr != nil || !after.Read {
		return GoalStateUnknown
	}
	approved := after.Found && after.Goal.Approved
	switch kind {
	case GoalAlreadyApproved, GoalApproveAndEcho, GoalReapprove:
		if approved && after.Goal.EchoComment != 0 {
			return GoalStateApproved
		}
	case GoalNotAGoal, GoalIdle, GoalUnapprove, GoalRefuseUnreadable, GoalRefuseChangedLines:
		if !approved {
			return GoalStateNotApproved
		}
	}
	return GoalStateUnknown
}

// readPermissions reads the write permission of every listed actor of the
// events of the two labels. An actor that is not listed is not read.
func readPermissions(ctx context.Context, t *Trust, f githost.IssueFacts, labelIDs ...string) Permissions {
	perms := Permissions{}
	for _, e := range f.LabelEvents {
		if !e.ActorKnown {
			continue
		}
		for _, id := range labelIDs {
			if e.Is(id) {
				if p, listed := t.permission(ctx, e.Actor, e.ActorKind); listed {
					perms[e.Actor.ID] = p
				}
			}
		}
	}
	return perms
}

func readStored(ctx context.Context, st GoalStore, number int) StoredGoal {
	g, err := st.GetGoal(ctx, number)
	switch {
	case err == nil:
		return StoredGoal{Read: true, Found: true, Goal: g}
	case errors.Is(err, store.ErrNotFound):
		return StoredGoal{Read: true}
	}
	return StoredGoal{}
}

// ConfirmGoal says whether one goal is still approved, from one fresh read of
// the host and the store. It writes nothing: no record, no comment. It is for
// the driver, just before a start, when the goal state of the cycle may be
// old. It is true only when the plan says "already approved" with nothing due
// and the store holds the approval and the echo comment. Anything else, a
// failed read included, is false.
func ConfirmGoal(ctx context.Context, h interface {
	IssueFacts(ctx context.Context, number int) (githost.IssueFacts, error)
}, st GoalStore, labels LabelIDs, trust *Trust, number int) bool {
	if h == nil || st == nil || trust == nil || number < 1 {
		return false
	}
	stored := readStored(ctx, st, number)
	if !stored.Read || !stored.Found || !stored.Goal.Approved || stored.Goal.EchoComment == 0 {
		return false
	}
	facts, err := h.IssueFacts(ctx, number)
	if err != nil || facts.Number != number {
		return false
	}
	goalID, approvedID := labels.ID(githost.LabelGoal), labels.ID(githost.LabelApproved)
	out := PlanGoal(GoalInput{
		Facts: facts, GoalLabelID: goalID, ApprovedLabelID: approvedID,
		Trust: trust, Perms: readPermissions(ctx, trust, facts, goalID, approvedID), Stored: stored,
	})
	return out.Kind == GoalAlreadyApproved && !out.EchoDue && !out.Unapprove
}
