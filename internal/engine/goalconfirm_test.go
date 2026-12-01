package engine

import (
	"context"
	"testing"

	"github.com/openagentix/factory/internal/githost"
)

// ConfirmGoal re-reads one goal and writes nothing. It says "approved" only
// when the host and the store still agree, and the echo is stored.
func TestConfirmGoalReadsOneGoalAndWritesNothing(t *testing.T) {
	e := newEnv(t, false)
	e.setLevel(2)
	goal := approvedGoal(t, e, "alice")
	g := e.gather()
	ctx := context.Background()
	confirm := func() bool {
		return ConfirmGoal(ctx, e.h, e.s, g.Labels.V, g.Trust.V, goal)
	}
	if !confirm() {
		t.Fatal("an approved goal that nobody touched must be confirmed")
	}
	comments := func() int {
		cs, err := e.h.ListComments(ctx, goal, timeZero)
		if err != nil {
			t.Fatal(err)
		}
		return len(cs)
	}
	before := comments()

	// The approval label is removed on the host, and the goal step has not run.
	e.h.SimulateUnlabelAs(goal, githost.LabelApproved, e.id("alice"))
	if confirm() {
		t.Fatal("a goal whose approval label was removed must not be confirmed")
	}
	if comments() != before {
		t.Fatal("ConfirmGoal must write nothing")
	}
	if !e.approved(goal) {
		t.Fatal("ConfirmGoal must not change the store")
	}

	// Not a goal at all, and a goal the store does not know.
	if ConfirmGoal(ctx, e.h, e.s, g.Labels.V, g.Trust.V, goal+500) {
		t.Fatal("an unknown goal must not be confirmed")
	}
	if ConfirmGoal(ctx, e.h, e.s, g.Labels.V, nil, goal) {
		t.Fatal("no trust, no confirmation")
	}
}

func TestConfirmGoalBodyEditedAfterApproval(t *testing.T) {
	e := newEnv(t, false)
	e.setLevel(2)
	goal := approvedGoal(t, e, "alice")
	g := e.gather()
	e.h.EditIssueBody(goal, goodBody+"\nAnd one more thing.\n")
	if ConfirmGoal(context.Background(), e.h, e.s, g.Labels.V, g.Trust.V, goal) {
		t.Fatal("a body edited after the approval must not be confirmed")
	}
}
