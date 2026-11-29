package orchestrator

import (
	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// Slots of the publish steps. A slot is the part of a run marker id after the
// dot.
const (
	SlotPush    = "push"
	SlotPR      = "pr"
	SlotComment = "comment"
	SlotLabel   = "label"
	// SlotNoAnswer is the slot of the "No answer was found" comment.
	SlotNoAnswer = "noanswer"
)

// PassPlan is the plan of a run whose verify passed: push the branch, open
// the draft pull request, comment. The order is fixed.
func PassPlan() []store.PlannedStep {
	return []store.PlannedStep{
		{Slot: SlotPush, Kind: store.StepPush},
		{Slot: SlotPR, Kind: store.StepPullRequest},
		{Slot: SlotComment, Kind: store.StepComment},
	}
}

// QuestionPlan is the plan of a run that ended with a question: the question
// comment, then the label that stops the ticket.
func QuestionPlan() []store.PlannedStep {
	return []store.PlannedStep{
		{Slot: SlotComment, Kind: store.StepComment},
		{Slot: SlotLabel, Kind: store.StepLabel},
	}
}

// FailPlanInput says how a failed run ended and where its ticket stands. The
// counts are the ones the store had before this run ended.
type FailPlanInput struct {
	EndReason    string
	AttemptsUsed int
	// MaxAttempts is the limit of the task. A limit below 1 is unknown and
	// reads as already reached.
	MaxAttempts int
	// CutOffsBefore and ClaimLostBefore are the store's counts before this
	// ending is recorded. The run counts in them only after it has ended, so
	// the plan adds it (+1).
	CutOffsBefore   int
	ClaimLostBefore int
}

// FailPlan is the plan of a failed run. It is a comment only, and never a
// push or a pull request. When this ending is the one that reaches a limit,
// the label factory:needs-human follows.
func FailPlan(in FailPlanInput) []store.PlannedStep {
	plan := []store.PlannedStep{{Slot: SlotComment, Kind: store.StepComment}}
	atLimit := false
	switch in.EndReason {
	case api.EndCutOff:
		atLimit = in.CutOffsBefore+1 >= MaxCutOffs
	case api.EndClaimLost:
		atLimit = in.ClaimLostBefore+1 >= MaxCutOffs
	default:
		if api.EndReasonUsesAttempt(in.EndReason) {
			atLimit = in.AttemptsUsed >= in.MaxAttempts
		}
	}
	if atLimit {
		plan = append(plan, store.PlannedStep{Slot: SlotLabel, Kind: store.StepLabel})
	}
	return plan
}
