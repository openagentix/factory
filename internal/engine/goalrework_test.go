package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

// approvedGoal makes an approved goal in the store, through one cycle, and
// returns its number.
func approvedGoal(t *testing.T, e *env, author string) int {
	t.Helper()
	ctx := context.Background()
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	num := e.h.SeedIssue("Goal", goodBody, author, "MEMBER")
	e.h.SimulateLabelAs(num, githost.LabelGoal, alice)
	e.h.SimulateLabelAs(num, githost.LabelApproved, alice)
	g := e.gather()
	if g.Goals.State(num) != GoalStateApproved {
		t.Fatalf("setup: %+v", g.Goals)
	}
	if goal, err := e.s.GetGoal(ctx, num); err != nil || !goal.Approved {
		t.Fatalf("setup: %+v %v", goal, err)
	}
	return num
}

func (e *env) id(login string) githost.Identity {
	return githost.Identity{Login: login, ID: e.h.UserID(login)}
}

func (e *env) approved(num int) bool {
	e.t.Helper()
	g, err := e.s.GetGoal(context.Background(), num)
	if err != nil {
		e.t.Fatal(err)
	}
	return g.Approved
}

func TestApprovalEndsWhenAPersonTakesOffTheGoalLabel(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	e.h.SimulateUnlabelAs(num, githost.LabelGoal, e.id("bob"))
	g := e.gather()
	if e.approved(num) || g.Goals.State(num) != GoalStateNotApproved {
		t.Fatalf("still approved: %+v", g.Goals)
	}
}

func TestApprovalEndsWhenAStrangerTakesOffTheGoalLabelAndAPersonTheApprovalLabel(t *testing.T) {
	e := newEnv(t, false)
	e.h.SetPermission("mallory", "write") // a writer who is not on the list
	num := approvedGoal(t, e, "alice")
	e.h.SimulateUnlabelAs(num, githost.LabelGoal, e.id("mallory"))
	g := e.gather()
	// The stranger's removal changes nothing for the factory.
	if !e.approved(num) || g.Goals.State(num) != GoalStateApproved {
		t.Fatalf("a stranger ended the approval: %+v", g.Goals)
	}
	// The label is off on the host now, so the list by label no longer holds
	// the issue. The next removal by a person must still be seen.
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, e.id("bob"))
	g = e.gather()
	if e.approved(num) || g.Goals.State(num) != GoalStateNotApproved {
		t.Fatalf("the approval outlived its end: %+v", g.Goals)
	}
}

func TestApprovalIsKeptButStillWatchedWhenTheAuthorLosesWriteAccess(t *testing.T) {
	e := newEnv(t, false)
	e.h.SetPermission("carol", "write")
	e.h.SetUserID("carol", 1003)
	num := approvedGoal(t, e, "carol")
	e.h.SetPermission("carol", "read") // the issue drops out of the host's list
	g := e.gather()
	if g.Goals.State(num) != GoalStateApproved || !e.approved(num) {
		t.Fatalf("%+v", g.Goals)
	}
	// An edit of the body is still seen, though the issue is in no list.
	e.h.EditIssueBody(num, "## How we will know it works\n1. Other.\n")
	g = e.gather()
	if e.approved(num) || g.Goals.State(num) != GoalStateNotApproved {
		t.Fatalf("the edit was not seen: %+v", g.Goals)
	}
}

func TestApprovalEndsWhenTheListIsCutShort(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, e.id("alice"))
	fh := newFlaky(e.h, "ListOpenIssues", &githost.TruncatedError{Read: 0, Reason: "x"})
	e.src.Host = fh
	g := e.gather()
	if !g.Goals.ListCut || e.approved(num) || g.Goals.State(num) != GoalStateNotApproved {
		t.Fatalf("%+v", g.Goals)
	}
	// The list failing outright does not stop the stored goals either.
	e.h.SimulateLabelAs(num, githost.LabelApproved, e.id("alice"))
	g = e.gather()
	_ = g
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, e.id("alice"))
	e.src.Host = newFlaky(e.h, "ListOpenIssues", errBoom)
	g = e.gather()
	if g.Goals.ListErr != GoalListFailed {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestStoredApprovedGoalThatCannotBeReadIsUnknown(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	e.src.Host = newFlaky(e.h, "IssueFacts", errBoom)
	g := e.gather()
	if g.Goals.State(num) != GoalStateUnknown || !e.approved(num) {
		t.Fatalf("%+v", g.Goals)
	}
	// A goal that is not approved and cannot be read is unknown too: only a
	// complete read of this cycle says "not approved".
	other := e.h.SeedIssue("Goal 2", goodBody, "alice", "MEMBER")
	e.h.SimulateLabelAs(other, githost.LabelGoal, e.id("alice"))
	if g = e.gather(); g.Goals.State(other) != GoalStateUnknown {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestStoredApprovedGoalWithACutHistoryIsUnknown(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	for i := 0; i < 3; i++ { // events that are not about the labels of the goal
		e.h.SimulateLabel(num, githost.LabelAgent, "bob")
	}
	e.h.SetTimelineWindow(2)
	g := e.gather()
	if g.Goals.State(num) != GoalStateUnknown || !e.approved(num) {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestEveryGoalIsUnknownWhenTheApprovedListCannotBeRead(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	e.src.Store = &storeFails{StateStore: e.s, listApproved: func() ([]int, error) { return nil, errBoom }}
	g := e.gather()
	if !g.Goals.AllUnknown || g.Goals.State(num) != GoalStateUnknown || g.Goals.State(99) != GoalStateUnknown {
		t.Fatalf("%+v", g.Goals)
	}
	// A cycle where the step did not run says nothing either.
	e2 := newEnv(t, false)
	if g := e2.gather(); g.Goals.Ran || g.Goals.State(1) != GoalStateUnknown {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestGoalStateOfAGoalThatWasNeverApproved(t *testing.T) {
	e := newEnv(t, false)
	if err := e.s.SetPaused(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	g := e.gather()
	if !g.Goals.Ran || g.Goals.AllUnknown || g.Goals.State(5) != GoalStateNotApproved {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestApprovalByAListedPersonWithoutWritePermissionDoesNotCount(t *testing.T) {
	e := newEnv(t, false)
	ctx := context.Background()
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	e.h.SetPermission("alice", "read")
	num := e.h.SeedIssue("Goal", goodBody, "bob", "MEMBER")
	e.h.SimulateLabelAs(num, githost.LabelGoal, e.id("bob"))
	e.h.SimulateLabelAs(num, githost.LabelApproved, e.id("alice"))
	g := e.gather()
	if _, err := e.s.GetGoal(ctx, num); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a goal was recorded: %v", err)
	}
	if g.Goals.State(num) != GoalStateNotApproved {
		t.Fatalf("%+v", g.Goals)
	}
	if cs, _ := e.h.ListComments(ctx, num, time.Time{}); len(cs) != 0 {
		t.Fatalf("a comment was posted: %d", len(cs))
	}
}

func TestApprovalHoldsWhenThePermissionCannotBeRead(t *testing.T) {
	e := newEnv(t, false)
	ctx := context.Background()
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	num := e.h.SeedIssue("Goal", goodBody, "bob", "MEMBER")
	e.h.SimulateLabelAs(num, githost.LabelGoal, e.id("bob"))
	e.h.SimulateLabelAs(num, githost.LabelApproved, e.id("alice"))
	e.src.Host = newFlaky(e.h, "WritePermission", errBoom)
	g := e.gather()
	if _, err := e.s.GetGoal(ctx, num); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a goal was recorded: %v", err)
	}
	if len(g.Goals.Results) != 1 || g.Goals.Results[0].Kind != GoalKindUnknown || g.Goals.Results[0].Err != "" {
		t.Fatalf("%+v", g.Goals)
	}
	if cs, _ := e.h.ListComments(ctx, num, time.Time{}); len(cs) != 0 {
		t.Fatalf("a comment was posted: %d", len(cs))
	}
	// A refusal comment is never posted on an unknown permission either.
	e.h.EditIssueBody(num, "nothing")
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, e.id("alice"))
	e.h.SimulateLabelAs(num, githost.LabelApproved, e.id("alice"))
	e.gather()
	if cs, _ := e.h.ListComments(ctx, num, time.Time{}); len(cs) != 0 {
		t.Fatalf("a comment was posted: %d", len(cs))
	}
}

// countingHost counts the permission reads.
type countingHost struct {
	*githost.Fake
	calls map[string]int
}

func (h *countingHost) WritePermission(ctx context.Context, login string) (bool, error) {
	h.calls[login]++
	return h.Fake.WritePermission(ctx, login)
}

func TestPermissionIsReadOncePerPersonPerCycle(t *testing.T) {
	e := newEnv(t, false)
	if err := e.s.SetPaused(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		n := e.h.SeedIssue("Goal", goodBody, "alice", "MEMBER")
		e.h.SimulateLabelAs(n, githost.LabelGoal, e.id("alice"))
		e.h.SimulateLabelAs(n, githost.LabelApproved, e.id("bob"))
	}
	ch := &countingHost{Fake: e.h, calls: map[string]int{}}
	e.src.Host = ch
	e.gather()
	if ch.calls["bob"] != 1 || ch.calls["alice"] != 1 || len(ch.calls) != 2 {
		t.Fatalf("%v", ch.calls)
	}
}

func TestTrustPerson(t *testing.T) {
	ctx := context.Background()
	h := newHost(t)
	h.SetPermission("bob", "read")
	ch := &countingHost{Fake: h, calls: map[string]int{}}
	tr := mustTrust(t)
	user := githost.AccountUser
	// No reader: a listed person is not known.
	if ok, known := tr.Person(ctx, alice, user); ok || known {
		t.Fatalf("%v %v", ok, known)
	}
	tr.UsePermissions(ch)
	if ok, known := tr.Person(ctx, alice, user); !ok || !known {
		t.Fatalf("writer: %v %v", ok, known)
	}
	if ok, known := tr.Person(ctx, bob, user); ok || !known {
		t.Fatalf("reader: %v %v", ok, known)
	}
	// Not listed, the factory, a bot, a wrong id: no host call, known no.
	for _, a := range []struct {
		id githost.Identity
		k  githost.AccountKind
	}{{mallory, user}, {factory, user}, {alice, githost.AccountBot}, {githost.Identity{Login: "alice", ID: 5}, user}} {
		if ok, known := tr.Person(ctx, a.id, a.k); ok || !known {
			t.Errorf("%v: %v %v", a.id, ok, known)
		}
	}
	tr.Person(ctx, alice, user)
	tr.Person(ctx, bob, user)
	if ch.calls["alice"] != 1 || ch.calls["bob"] != 1 || len(ch.calls) != 2 {
		t.Fatalf("calls %v", ch.calls)
	}
	// A failing read is not known, and is not asked again in the cycle.
	n := 0
	tr.UsePermissions(failingReader{n: &n})
	for i := 0; i < 3; i++ {
		if ok, known := tr.Person(ctx, alice, user); ok || known {
			t.Fatalf("%v %v", ok, known)
		}
	}
	if n != 1 {
		t.Fatalf("%d reads", n)
	}
	var nilTrust *Trust
	if ok, known := nilTrust.Person(ctx, alice, user); ok || !known {
		t.Fatalf("%v %v", ok, known)
	}
}

type failingReader struct{ n *int }

func (f failingReader) WritePermission(context.Context, string) (bool, error) {
	*f.n++
	return true, errBoom // a value with an error must never count as write
}

func TestStateIsUnknownWhenTheUnapproveWriteFails(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, e.id("bob"))
	e.src.Store = &storeFails{StateStore: e.s, unapprove: func() error { return errBoom }}
	g := e.gather()
	if !e.approved(num) {
		t.Fatal("setup: the write should have failed")
	}
	if got := g.Goals.State(num); got != GoalStateUnknown {
		t.Fatalf("state %d: %+v", got, g.Goals)
	}
	if len(g.Goals.Results) != 1 || g.Goals.Results[0].Err != GoalErrApply {
		t.Fatalf("%+v", g.Goals)
	}
	// With the store back, the next cycle ends the approval.
	e.src.Store = e.s
	if g = e.gather(); g.Goals.State(num) != GoalStateNotApproved || e.approved(num) {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestStateIsUnknownWhenARefusalCannotUnapprove(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, e.id("alice"))
	e.h.EditIssueBody(num, "## How we will know it works\nwords\n")
	e.h.SimulateLabelAs(num, githost.LabelApproved, e.id("alice"))
	e.src.Store = &storeFails{StateStore: e.s, unapprove: func() error { return errBoom }}
	g := e.gather()
	if len(g.Goals.Results) != 1 || g.Goals.Results[0].Kind != GoalRefuseUnreadable {
		t.Fatalf("%+v", g.Goals)
	}
	if !e.approved(num) || g.Goals.State(num) != GoalStateUnknown {
		t.Fatalf("approved %v: %+v", e.approved(num), g.Goals)
	}
}

func TestStateIsUnknownUntilTheEchoIsStored(t *testing.T) {
	e := newEnv(t, false)
	ctx := context.Background()
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	num := e.h.SeedIssue("Goal", goodBody, "alice", "MEMBER")
	e.h.SimulateLabelAs(num, githost.LabelGoal, alice)
	e.h.SimulateLabelAs(num, githost.LabelApproved, alice)
	e.h.FailNext("PostComment", false)
	g := e.gather()
	if goal, err := e.s.GetGoal(ctx, num); err != nil || !goal.Approved || goal.EchoComment != 0 {
		t.Fatalf("setup: %+v %v", goal, err)
	}
	if got := g.Goals.State(num); got != GoalStateUnknown {
		t.Fatalf("approved before the person was shown the lines: %d %+v", got, g.Goals)
	}
	g = e.gather()
	if got := g.Goals.State(num); got != GoalStateApproved {
		t.Fatalf("state %d: %+v", got, g.Goals)
	}
}

func TestStateIsUnknownWhenTheReadBackFails(t *testing.T) {
	e := newEnv(t, false)
	num := approvedGoal(t, e, "alice")
	// The first read of the goal works, the read back does not.
	e.src.Store = &storeFails{StateStore: e.s, getGoalFrom: 2}
	if g := e.gather(); g.Goals.State(num) != GoalStateUnknown {
		t.Fatalf("%+v", g.Goals)
	}
	// And after an un-approve whose read back fails.
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, e.id("bob"))
	e.src.Store = &storeFails{StateStore: e.s, getGoalFrom: 2}
	if g := e.gather(); g.Goals.State(num) != GoalStateUnknown {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestStoredApprovedGoalsBeyondTheCapAreUnknownAndSaid(t *testing.T) {
	old := approvedGoalCap
	approvedGoalCap = 2
	defer func() { approvedGoalCap = old }()
	e := newEnv(t, false)
	ctx := context.Background()
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	var nums []int
	for i := 0; i < 4; i++ {
		n := e.h.SeedIssue("Goal", goodBody, "alice", "MEMBER")
		e.h.SimulateLabelAs(n, githost.LabelGoal, alice)
		e.h.SimulateLabelAs(n, githost.LabelApproved, alice)
		nums = append(nums, n)
	}
	// Approve all four in the store without the cap.
	approvedGoalCap = 100
	e.gather()
	approvedGoalCap = 2
	// Take the goal label off the host so none is in the list: only the store pass reads them.
	for _, n := range nums {
		e.h.SimulateUnlabelAs(n, githost.LabelGoal, e.id("bob"))
	}
	g := e.gather()
	if !g.Goals.CapHit || len(g.Goals.Unread) != 2 || g.Goals.Unread[0] != nums[2] || g.Goals.Unread[1] != nums[3] {
		t.Fatalf("%+v", g.Goals)
	}
	for i, n := range nums {
		want := GoalStateNotApproved // read: the goal label is off
		if i >= 2 {
			want = GoalStateUnknown
		}
		if got := g.Goals.State(n); got != want {
			t.Errorf("goal %d: state %d, want %d", n, got, want)
		}
	}
	for _, n := range nums[2:] {
		if !e.approved(n) {
			t.Errorf("goal %d was changed without being read", n)
		}
	}
	// A cycle under the cap does not say so.
	approvedGoalCap = 100
	if g = e.gather(); g.Goals.CapHit || len(g.Goals.Unread) != 0 {
		t.Fatalf("%+v", g.Goals)
	}
}
