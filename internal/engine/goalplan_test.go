package engine

import (
	"reflect"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

const (
	lGoal     = "label-goal"
	lApproved = "label-approved"
	goodBody  = "## How we will know it works\n\n1. A customer can move a booking.\n2. The customer gets an email.\n"
)

var goodLines = []string{"A customer can move a booking.", "The customer gets an email."}

// goalFacts is a goal issue: the goal label added by alice at second 1.
func goalFacts(body string, events ...githost.LabelEvent) githost.IssueFacts {
	all := append([]githost.LabelEvent{ev("g1", lGoal, true, alice, 1)}, events...)
	f := factsWith(all...)
	f.Body = body
	f.Created = at(0)
	f.BodyEditedAt = at(0)
	return f
}

func plan(t *testing.T, f githost.IssueFacts, stored StoredGoal) GoalOutcome {
	t.Helper()
	return PlanGoal(GoalInput{Facts: f, GoalLabelID: lGoal, ApprovedLabelID: lApproved, Trust: mustTrust(t), Perms: writers, Stored: stored})
}

var noStored = StoredGoal{Read: true}

func storedGoal(approved bool, latest string, lines []string) StoredGoal {
	return StoredGoal{Read: true, Found: true, Goal: store.Goal{
		Number: 40, Lines: lines, Approved: approved, EventID: "a1", EventAt: at(2), LatestEventID: latest, LatestEventAt: at(2),
	}}
}

func TestPlanGoalFirstApproval(t *testing.T) {
	f := goalFacts(goodBody, ev("a1", lApproved, true, alice, 2))
	got := plan(t, f, noStored)
	if got.Kind != GoalApproveAndEcho || got.Number != 40 || !reflect.DeepEqual(got.Lines, goodLines) || got.EventID != "a1" || !got.EventAt.Equal(at(2)) {
		t.Fatalf("%+v", got)
	}
}

func TestPlanGoalEditTimes(t *testing.T) {
	approved := ev("a1", lApproved, true, alice, 10)
	cases := []struct {
		name   string
		edited bool
		editAt int
		want   GoalKind
	}{
		{"never edited", false, 0, GoalApproveAndEcho},
		{"edited before the add", true, 5, GoalApproveAndEcho},
		{"edited in the same second as the add counts as after", true, 10, GoalIdle},
		{"edited after the add", true, 11, GoalIdle},
	}
	for _, c := range cases {
		f := goalFacts(goodBody, approved)
		f.BodyEdited, f.BodyEditedAt = c.edited, at(c.editAt)
		if c.edited == false {
			f.BodyEditedAt = f.Created
		}
		if got := plan(t, f, noStored); got.Kind != c.want {
			t.Errorf("%s: %+v, want kind %d", c.name, got, c.want)
		}
	}
	// A stored approval whose body was edited afterwards lapses.
	f := goalFacts(goodBody, approved)
	f.BodyEdited, f.BodyEditedAt = true, at(11)
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove {
		t.Fatalf("%+v", got)
	}
}

func TestPlanGoalWhoseLabelCounts(t *testing.T) {
	cases := []struct {
		name   string
		events []githost.LabelEvent
		want   GoalKind
	}{
		{"a stranger added the label", []githost.LabelEvent{ev("a1", lApproved, true, mallory, 2)}, GoalIdle},
		{"the factory added the label", []githost.LabelEvent{ev("a1", lApproved, true, factory, 2)}, GoalIdle},
		{"a person added it and a stranger removed it", []githost.LabelEvent{ev("a1", lApproved, true, alice, 2), ev("a2", lApproved, false, mallory, 3)}, GoalApproveAndEcho},
		{"a person added it and a person removed it", []githost.LabelEvent{ev("a1", lApproved, true, alice, 2), ev("a2", lApproved, false, bob, 3)}, GoalIdle},
		{"the label was renamed: the event is of another id", []githost.LabelEvent{ev("a1", "label-x", true, alice, 2)}, GoalIdle},
		{"the label of the event is unknown", []githost.LabelEvent{func() githost.LabelEvent {
			e := ev("a1", "", true, alice, 2)
			e.LabelKnown = false
			return e
		}()}, GoalIdle},
	}
	for _, c := range cases {
		if got := plan(t, goalFacts(goodBody, c.events...), noStored); got.Kind != c.want {
			t.Errorf("%s: %+v, want kind %d", c.name, got, c.want)
		}
	}
}

func TestPlanGoalNotAGoal(t *testing.T) {
	f := factsWith(ev("a1", lApproved, true, alice, 2))
	f.Body = goodBody
	if got := plan(t, f, noStored); got.Kind != GoalNotAGoal {
		t.Fatalf("no goal label: %+v", got)
	}
	f = factsWith(ev("g1", lGoal, true, mallory, 1), ev("a1", lApproved, true, alice, 2))
	f.Body = goodBody
	if got := plan(t, f, noStored); got.Kind != GoalNotAGoal {
		t.Fatalf("goal label by a stranger: %+v", got)
	}
	// A person removes the goal label: the approval stops.
	f = goalFacts(goodBody, ev("a1", lApproved, true, alice, 2), ev("g2", lGoal, false, bob, 3))
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove {
		t.Fatalf("goal label removed with an approval stored: %+v", got)
	}
	if got := plan(t, f, noStored); got.Kind != GoalNotAGoal {
		t.Fatalf("goal label removed: %+v", got)
	}
}

func TestPlanGoalClosed(t *testing.T) {
	f := goalFacts(goodBody, ev("a1", lApproved, true, alice, 2))
	f.State = "closed"
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove {
		t.Fatalf("closed with an approval: %+v", got)
	}
	if got := plan(t, f, noStored); got.Kind != GoalIdle {
		t.Fatalf("closed, nothing stored: %+v", got)
	}
	if got := plan(t, f, storedGoal(false, "a1", goodLines)); got.Kind != GoalIdle {
		t.Fatalf("closed, stored not approved: %+v", got)
	}
	// Closed while the history is cut is still closed.
	f.EventsCut = true
	f.LabelEvents = nil
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove {
		t.Fatalf("closed and cut: %+v", got)
	}
}

func TestPlanGoalRemovedApprovalUnapproves(t *testing.T) {
	f := goalFacts(goodBody, ev("a1", lApproved, true, alice, 2), ev("a2", lApproved, false, alice, 3))
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove || got.Number != 40 {
		t.Fatalf("%+v", got)
	}
	// Nothing to change when the store agrees.
	if got := plan(t, f, storedGoal(false, "a1", goodLines)); got.Kind != GoalIdle {
		t.Fatalf("%+v", got)
	}
}

func TestPlanGoalCutHistory(t *testing.T) {
	// The tail holds no event of the approval label: unknown, even when the store says approved.
	f := goalFacts(goodBody)
	f.EventsCut = true
	f.LabelEvents = []githost.LabelEvent{ev("g1", lGoal, true, alice, 1)}
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalKindUnknown {
		t.Fatalf("%+v", got)
	}
	// The tail holds neither label: the goal label is unknown too.
	f.LabelEvents = nil
	if got := plan(t, f, noStored); got.Kind != GoalKindUnknown {
		t.Fatalf("%+v", got)
	}
	// The approval event is in the tail, and so is the goal label's.
	f.LabelEvents = []githost.LabelEvent{ev("g1", lGoal, true, alice, 1), ev("a1", lApproved, true, alice, 2)}
	if got := plan(t, f, noStored); got.Kind != GoalApproveAndEcho {
		t.Fatalf("%+v", got)
	}
	// A definite "no" wins over an unknown: the goal label was removed in the tail.
	f.LabelEvents = []githost.LabelEvent{ev("g2", lGoal, false, alice, 2)}
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove {
		t.Fatalf("%+v", got)
	}
}

func TestPlanGoalUnreadableLines(t *testing.T) {
	bad := "## How we will know it works\nsome words\n"
	approved := ev("a1", lApproved, true, alice, 2)
	got := plan(t, goalFacts(bad, approved), noStored)
	if got.Kind != GoalRefuseUnreadable || got.EventID != "a1" || got.Unapprove {
		t.Fatalf("first add: %+v", got)
	}
	// A stored approval and a new add with unreadable lines: refuse and unapprove.
	got = plan(t, goalFacts(bad, ev("a9", lApproved, true, alice, 5)), storedGoal(true, "a1", goodLines))
	if got.Kind != GoalRefuseUnreadable || !got.Unapprove || got.EventID != "a9" {
		t.Fatalf("stored approved: %+v", got)
	}
	got = plan(t, goalFacts(bad, ev("a9", lApproved, true, alice, 5)), storedGoal(false, "a1", goodLines))
	if got.Kind != GoalRefuseUnreadable || got.Unapprove {
		t.Fatalf("stored not approved: %+v", got)
	}
}

func TestPlanGoalReapprovalAndChangedLines(t *testing.T) {
	newAdd := ev("a2", lApproved, true, alice, 6)
	// The label was removed and put back with the same lines.
	got := plan(t, goalFacts(goodBody, newAdd), storedGoal(false, "a1", goodLines))
	if got.Kind != GoalReapprove || got.EventID != "a2" || !reflect.DeepEqual(got.Lines, goodLines) || !got.EventAt.Equal(at(6)) {
		t.Fatalf("%+v", got)
	}
	if got.EchoDue != true {
		t.Fatalf("a goal with no echo stored: %+v", got)
	}
	// The same, with the store still saying approved (the removal was missed).
	got = plan(t, goalFacts(goodBody, newAdd), storedGoal(true, "a1", goodLines))
	if got.Kind != GoalReapprove {
		t.Fatalf("%+v", got)
	}
	// Other lines.
	other := "## How we will know it works\n1. Something else.\n"
	got = plan(t, goalFacts(other, newAdd), storedGoal(false, "a1", goodLines))
	if got.Kind != GoalRefuseChangedLines || got.EventID != "a2" || got.Unapprove {
		t.Fatalf("%+v", got)
	}
	got = plan(t, goalFacts(other, newAdd), storedGoal(true, "a1", goodLines))
	if got.Kind != GoalRefuseChangedLines || !got.Unapprove {
		t.Fatalf("%+v", got)
	}
	// Fewer lines are other lines.
	one := "## How we will know it works\n1. A customer can move a booking.\n"
	if got = plan(t, goalFacts(one, newAdd), storedGoal(false, "a1", goodLines)); got.Kind != GoalRefuseChangedLines {
		t.Fatalf("%+v", got)
	}
}

func TestPlanGoalAlreadyApproved(t *testing.T) {
	f := goalFacts(goodBody, ev("a1", lApproved, true, alice, 2))
	if got := plan(t, f, storedGoal(true, "a1", goodLines)); got.Kind != GoalAlreadyApproved {
		t.Fatalf("%+v", got)
	}
	// The echo comment is not stored: a crash came before the post.
	due := storedGoal(true, "a1", goodLines)
	if got := plan(t, f, due); got.Kind != GoalAlreadyApproved || !got.EchoDue || !reflect.DeepEqual(got.Lines, goodLines) {
		t.Fatalf("%+v", got)
	}
	due.Goal.EchoComment = 77
	if got := plan(t, f, due); got.EchoDue {
		t.Fatalf("%+v", got)
	}
	// Stored not approved, and the latest add is the one that approved it: the
	// goal was closed and opened again. It stays held.
	if got := plan(t, f, storedGoal(false, "a1", goodLines)); got.Kind != GoalIdle {
		t.Fatalf("%+v", got)
	}
	// The body no longer says what is stored: not approved.
	other := goalFacts("## How we will know it works\n1. Something else.\n", ev("a1", lApproved, true, alice, 2))
	if got := plan(t, other, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove {
		t.Fatalf("%+v", got)
	}
	unreadable := goalFacts("nothing", ev("a1", lApproved, true, alice, 2))
	if got := plan(t, unreadable, storedGoal(true, "a1", goodLines)); got.Kind != GoalUnapprove {
		t.Fatalf("%+v", got)
	}
}

func TestPlanGoalHoldsOnMissingFacts(t *testing.T) {
	f := goalFacts(goodBody, ev("a1", lApproved, true, alice, 2))
	in := GoalInput{Facts: f, GoalLabelID: lGoal, ApprovedLabelID: lApproved, Trust: mustTrust(t), Perms: writers, Stored: noStored}
	if got := PlanGoal(in); got.Kind != GoalApproveAndEcho {
		t.Fatalf("control: %+v", got)
	}
	mut := map[string]func(*GoalInput){
		"stored read failed": func(i *GoalInput) { i.Stored = StoredGoal{} },
		"no trust":           func(i *GoalInput) { i.Trust = nil },
		"no goal label id":   func(i *GoalInput) { i.GoalLabelID = "" },
		"no approval id":     func(i *GoalInput) { i.ApprovedLabelID = "" },
		"same id twice":      func(i *GoalInput) { i.ApprovedLabelID = i.GoalLabelID },
		"facts not complete": func(i *GoalInput) { i.Facts.Complete = false },
		"number 0":           func(i *GoalInput) { i.Facts.Number = 0 },
		"state not known":    func(i *GoalInput) { i.Facts.State = "" },
		"state odd":          func(i *GoalInput) { i.Facts.State = "OPEN" },
	}
	for name, m := range mut {
		c := in
		m(&c)
		if got := PlanGoal(c); got.Kind != GoalKindUnknown {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A stored goal of another number is a mix up: hold.
	c := in
	c.Stored = storedGoal(true, "a1", goodLines)
	c.Stored.Goal.Number = 41
	if got := PlanGoal(c); got.Kind != GoalKindUnknown {
		t.Errorf("another number: %+v", got)
	}
}

func TestPlanGoalEventWithoutTime(t *testing.T) {
	zero := ev("a1", lApproved, true, alice, 2)
	zero.At = time.Time{}
	if got := plan(t, goalFacts(goodBody, zero), noStored); got.Kind != GoalKindUnknown {
		t.Fatalf("zero time: %+v", got)
	}
}
