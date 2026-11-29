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
}

// RunGoalStep looks at every issue that carries the goal label by name now,
// reads each one in one response, plans and carries out the outcome. Cost per
// cycle: one list of the goal issues (paged), one GraphQL read for each open
// goal issue and for each closed goal that the store still holds approved, and
// a few reads of the local store. Closed goals that are not approved are not
// read from the host.
//
// The list is by label name and only holds issues by authors with write
// permission or the factory. The label ids decide in PlanGoal, never the name.
// A goal whose goal label was taken off is not in the list, so a stored
// approval of it is not looked at here (see the report of this package).
func RunGoalStep(ctx context.Context, h Host, st GoalStore, labels LabelIDs, trust *Trust) GoalReport {
	rep := GoalReport{Ran: true}
	issues, err := h.ListIssues(ctx, githost.LabelGoal)
	var cut *githost.TruncatedError
	switch {
	case errors.As(err, &cut):
		rep.ListCut = true
	case err != nil:
		rep.ListErr = GoalListFailed
		return rep
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	seen := map[int]bool{}
	for _, is := range issues {
		if is.Number < 1 || seen[is.Number] {
			continue
		}
		seen[is.Number] = true
		res := GoalResult{Number: is.Number}
		stored := readStored(ctx, st, is.Number)
		if is.State == "closed" && !(stored.Read && stored.Found && stored.Goal.Approved) {
			continue // nothing to end, and nothing to read
		}
		if !stored.Read {
			res.Err = GoalErrStore
			rep.Results = append(rep.Results, res)
			continue
		}
		facts, err := h.IssueFacts(ctx, is.Number)
		if err != nil || facts.Number != is.Number {
			res.Err = GoalErrFacts
			rep.Results = append(rep.Results, res)
			continue
		}
		out := PlanGoal(GoalInput{
			Facts: facts, GoalLabelID: labels.ID(githost.LabelGoal), ApprovedLabelID: labels.ID(githost.LabelApproved),
			Trust: trust, Stored: stored,
		})
		res.Kind = out.Kind
		if err := ApplyGoal(ctx, st, h, out); err != nil {
			res.Err = GoalErrApply
		}
		rep.Results = append(rep.Results, res)
	}
	return rep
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
