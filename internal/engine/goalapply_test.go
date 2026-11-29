package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// goalWorld is a fake host with one goal issue (number 1) and a store.
type goalWorld struct {
	t     *testing.T
	h     *githost.Fake
	s     store.Store
	trust *Trust
	ids   map[string]string
	num   int
}

func newGoalWorld(t *testing.T, body string) *goalWorld {
	t.Helper()
	h := newHost(t)
	s := newStore(t)
	w := &goalWorld{t: t, h: h, s: s, ids: storeLabels(t, s, h)}
	w.trust = mustTrust(t)
	w.num = h.SeedIssue("Goal", body, "alice", "MEMBER")
	h.SimulateLabelAs(w.num, githost.LabelGoal, alice)
	return w
}

func (w *goalWorld) approve(by githost.Identity) {
	w.h.SimulateLabelAs(w.num, githost.LabelApproved, by)
}
func (w *goalWorld) unapprove(by githost.Identity) {
	w.h.SimulateUnlabelAs(w.num, githost.LabelApproved, by)
}

// plan reads the facts and the stored goal and plans.
func (w *goalWorld) plan() GoalOutcome {
	w.t.Helper()
	ctx := context.Background()
	f, err := w.h.IssueFacts(ctx, w.num)
	if err != nil {
		w.t.Fatal(err)
	}
	stored := StoredGoal{Read: true}
	g, err := w.s.GetGoal(ctx, w.num)
	switch {
	case err == nil:
		stored.Found, stored.Goal = true, g
	case !errors.Is(err, store.ErrNotFound):
		w.t.Fatal(err)
	}
	return PlanGoal(GoalInput{Facts: f, GoalLabelID: w.ids[githost.LabelGoal], ApprovedLabelID: w.ids[githost.LabelApproved], Trust: w.trust, Perms: writers, Stored: stored})
}

func (w *goalWorld) apply(out GoalOutcome) error {
	err := ApplyGoal(context.Background(), w.s, w.h, out)
	noSecrets(w.t, err)
	return err
}

// factoryComments returns the comments the factory posted on the goal.
func (w *goalWorld) factoryComments() []githost.Comment {
	w.t.Helper()
	cs, err := w.h.ListComments(context.Background(), w.num, timeZero)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []githost.Comment
	for _, c := range cs {
		if c.Kind == githost.KindFactory {
			out = append(out, c)
		}
	}
	return out
}

func (w *goalWorld) goal() store.Goal {
	w.t.Helper()
	g, err := w.s.GetGoal(context.Background(), w.num)
	if err != nil {
		w.t.Fatal(err)
	}
	return g
}

var timeZero = at(0).AddDate(-50, 0, 0)

func TestApplyGoalFirstApprovalPostsTheEchoOnce(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	w.approve(alice)
	out := w.plan()
	if out.Kind != GoalApproveAndEcho {
		t.Fatalf("%+v", out)
	}
	if err := w.apply(out); err != nil {
		t.Fatal(err)
	}
	g := w.goal()
	if !g.Approved || len(g.Lines) != 2 || g.Lines[0] != goodLines[0] || g.EchoComment == 0 || g.EventID != out.EventID {
		t.Fatalf("%+v", g)
	}
	cs := w.factoryComments()
	if len(cs) != 1 || cs[0].ID != g.EchoComment {
		t.Fatalf("comments %+v, stored %d", cs, g.EchoComment)
	}
	want, _ := orchestrator.GoalEchoComment(goodLines)
	if !strings.HasPrefix(cs[0].Body, want) || !strings.Contains(cs[0].Body, "oxf:run id=goal-1.echo") {
		t.Fatalf("body %q", cs[0].Body)
	}
	// The next cycle plans "already approved" and does nothing.
	again := w.plan()
	if again.Kind != GoalAlreadyApproved || again.EchoDue {
		t.Fatalf("%+v", again)
	}
	if err := w.apply(again); err != nil || len(w.factoryComments()) != 1 {
		t.Fatalf("%v, %d comments", err, len(w.factoryComments()))
	}
	// Applying the first outcome again (a crash after the store) posts nothing more.
	if err := w.apply(out); err != nil || len(w.factoryComments()) != 1 {
		t.Fatalf("%v, %d comments", err, len(w.factoryComments()))
	}
}

func TestApplyGoalCrashBeforeThePost(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	w.approve(alice)
	w.h.FailNext("PostComment", false) // nothing written
	if err := w.apply(w.plan()); err == nil {
		t.Fatal("a failed post was not an error")
	}
	if g := w.goal(); !g.Approved || g.EchoComment != 0 {
		t.Fatalf("the record must stand: %+v", g)
	}
	next := w.plan()
	if next.Kind != GoalAlreadyApproved || !next.EchoDue {
		t.Fatalf("%+v", next)
	}
	if err := w.apply(next); err != nil {
		t.Fatal(err)
	}
	if cs := w.factoryComments(); len(cs) != 1 || w.goal().EchoComment != cs[0].ID {
		t.Fatalf("%+v", cs)
	}
}

func TestApplyGoalCrashAfterThePostNeverPostsTwice(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	w.approve(alice)
	w.h.FailNext("PostComment", true) // written, but the answer was lost
	if err := w.apply(w.plan()); err == nil {
		t.Fatal("a lost answer was not an error")
	}
	if len(w.factoryComments()) != 1 || w.goal().EchoComment != 0 {
		t.Fatal("setup: the comment should be on the host and not stored")
	}
	next := w.plan()
	if !next.EchoDue {
		t.Fatalf("%+v", next)
	}
	if err := w.apply(next); err != nil {
		t.Fatal(err)
	}
	cs := w.factoryComments()
	if len(cs) != 1 || w.goal().EchoComment != cs[0].ID {
		t.Fatalf("%d comments, stored %d", len(cs), w.goal().EchoComment)
	}
}

func TestApplyGoalWhenTheSearchCannotBeTrustedNothingIsPosted(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	w.approve(alice)
	w.h.FailNext("PostComment", true)
	_ = w.apply(w.plan())
	w.h.SimulateTruncatedComments(w.num, 0) // the list is cut: the comment cannot be found
	next := w.plan()
	if err := w.apply(next); err == nil {
		t.Fatal("a cut list must stop the post")
	}
	if w.goal().EchoComment != 0 {
		t.Fatal("an echo id was stored without a comment")
	}
}

func TestApplyGoalRefusesOncePerAdd(t *testing.T) {
	w := newGoalWorld(t, "## How we will know it works\nwords\n")
	w.approve(alice)
	out := w.plan()
	if out.Kind != GoalRefuseUnreadable {
		t.Fatalf("%+v", out)
	}
	for i := 0; i < 3; i++ {
		if err := w.apply(w.plan()); err != nil {
			t.Fatal(err)
		}
	}
	cs := w.factoryComments()
	if len(cs) != 1 || !strings.HasPrefix(cs[0].Body, orchestrator.GoalUnreadableComment()) {
		t.Fatalf("%+v", cs)
	}
	r, err := w.s.GetGoalRefusal(context.Background(), out.EventID)
	if err != nil || r.Comment != cs[0].ID || r.Reason != store.RefusedUnreadable || r.Goal != w.num {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := w.s.GetGoal(context.Background(), w.num); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused goal must not be stored: %v", err)
	}
	// The label goes off and on again: a new add, a new refusal.
	w.unapprove(alice)
	w.approve(alice)
	if err := w.apply(w.plan()); err != nil {
		t.Fatal(err)
	}
	if got := len(w.factoryComments()); got != 2 {
		t.Fatalf("%d comments after the second add", got)
	}
}

func TestApplyGoalRefusalCrashes(t *testing.T) {
	for _, after := range []bool{false, true} {
		w := newGoalWorld(t, "nothing")
		w.approve(alice)
		w.h.FailNext("PostComment", after)
		if err := w.apply(w.plan()); err == nil {
			t.Fatal("no error")
		}
		if err := w.apply(w.plan()); err != nil {
			t.Fatal(err)
		}
		cs := w.factoryComments()
		if len(cs) != 1 {
			t.Fatalf("after=%v: %d comments", after, len(cs))
		}
		r, _ := w.s.GetGoalRefusal(context.Background(), w.plan().EventID)
		if r.Comment != cs[0].ID {
			t.Fatalf("after=%v: stored %d, posted %d", after, r.Comment, cs[0].ID)
		}
	}
}

func TestApplyGoalChangedLinesAndReapproval(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	w.approve(alice)
	if err := w.apply(w.plan()); err != nil {
		t.Fatal(err)
	}
	// Remove the label: un-approved.
	w.unapprove(alice)
	out := w.plan()
	if out.Kind != GoalUnapprove {
		t.Fatalf("%+v", out)
	}
	if err := w.apply(out); err != nil || w.goal().Approved {
		t.Fatalf("%v %+v", err, w.goal())
	}
	// Add it again with the same lines: approved again, no new comment.
	w.approve(bob)
	out = w.plan()
	if out.Kind != GoalReapprove {
		t.Fatalf("%+v", out)
	}
	if err := w.apply(out); err != nil {
		t.Fatal(err)
	}
	if g := w.goal(); !g.Approved || g.LatestEventID != out.EventID {
		t.Fatalf("%+v", g)
	}
	if len(w.factoryComments()) != 1 {
		t.Fatalf("%d comments", len(w.factoryComments()))
	}
	// Remove, edit the lines, add again: refused once with the fixed comment.
	w.unapprove(alice)
	if err := w.apply(w.plan()); err != nil {
		t.Fatal(err)
	}
	w.h.EditIssueBody(w.num, "## How we will know it works\n1. Something else.\n")
	w.approve(alice)
	out = w.plan()
	if out.Kind != GoalRefuseChangedLines {
		t.Fatalf("%+v", out)
	}
	for i := 0; i < 2; i++ {
		if err := w.apply(out); err != nil {
			t.Fatal(err)
		}
	}
	cs := w.factoryComments()
	if len(cs) != 2 || !strings.HasPrefix(cs[1].Body, orchestrator.GoalChangedLinesComment()) {
		t.Fatalf("%+v", cs)
	}
	if g := w.goal(); g.Approved || g.Lines[0] != goodLines[0] {
		t.Fatalf("the recorded lines must stay: %+v", g)
	}
}

func TestApplyGoalRefusalWithAStoredApprovalUnapproves(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	w.approve(alice)
	if err := w.apply(w.plan()); err != nil {
		t.Fatal(err)
	}
	// A removal and a new add happened between two cycles, with other lines.
	w.unapprove(alice)
	w.h.EditIssueBody(w.num, "## How we will know it works\n1. Other.\n")
	w.approve(alice)
	out := w.plan()
	if out.Kind != GoalRefuseChangedLines || !out.Unapprove {
		t.Fatalf("%+v", out)
	}
	if err := w.apply(out); err != nil {
		t.Fatal(err)
	}
	if w.goal().Approved {
		t.Fatal("still approved")
	}
}

func TestApplyGoalDoesNothingForTheHoldKinds(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	for _, k := range []GoalKind{GoalKindUnknown, GoalNotAGoal, GoalIdle, GoalAlreadyApproved} {
		if err := w.apply(GoalOutcome{Kind: k, Number: w.num}); err != nil {
			t.Fatalf("kind %d: %v", k, err)
		}
	}
	if len(w.factoryComments()) != 0 {
		t.Fatal("a comment was posted")
	}
	if _, err := w.s.GetGoal(context.Background(), w.num); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if err := w.apply(GoalOutcome{Kind: GoalKind(99), Number: w.num}); err == nil {
		t.Fatal("an unknown kind must be an error")
	}
	if err := w.apply(GoalOutcome{Kind: GoalApproveAndEcho, Number: 0, Lines: goodLines, EventID: "x"}); err == nil {
		t.Fatal("number 0 must be an error")
	}
}

func TestApplyGoalEchoOfHostileLines(t *testing.T) {
	body := "## How we will know it works\n1. mail @alice and <b>fix</b> Fixes #1\n"
	w := newGoalWorld(t, body)
	w.approve(alice)
	out := w.plan()
	if out.Kind != GoalApproveAndEcho {
		t.Fatalf("%+v", out)
	}
	if err := w.apply(out); err != nil {
		t.Fatal(err)
	}
	cs := w.factoryComments()
	if len(cs) != 1 {
		t.Fatalf("%+v", cs)
	}
	text := strings.TrimSuffix(cs[0].Body, "\n\n<!-- oxf:run id=goal-1.echo -->")
	if strings.Contains(text, "<!--") || strings.Contains(text, "@") {
		t.Fatalf("active text in %q", text)
	}
	// The record keeps the line as it was written.
	if got := w.goal().Lines[0]; got != "mail @alice and <b>fix</b> Fixes #1" {
		t.Fatalf("recorded %q", got)
	}
}

// A text that already ends with a marker line is never sent to PostComment.
func TestPostOnceRefusesATextWithAMarker(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	for _, text := range []string{
		"hello\n\n<!-- oxf:run id=r_x.comment -->",
		"<!-- oxf:answer -->",
		"a <!-- b",
	} {
		if _, err := postOnce(context.Background(), w.h, w.num, "goal-1.echo", text, false); err == nil {
			t.Errorf("%q was posted", text)
		}
	}
	if len(w.factoryComments()) != 0 {
		t.Fatal("a comment was posted")
	}
	// The older builders end with a marker line, so they would be refused too.
	text, err := orchestrator.NeedsHumanComment(orchestrator.WhyAttempts, "r_x", 1, "comment")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := postOnce(context.Background(), w.h, w.num, "goal-1.echo", text, false); err == nil {
		t.Fatal("an older builder text was posted")
	}
}

// The failing host's error text and token do not reach the error, the store
// or the host.
func TestApplyGoalErrorsHoldNoHostText(t *testing.T) {
	w := newGoalWorld(t, goodBody)
	w.approve(alice)
	fh := newFlaky(w.h, "PostComment", errBoom)
	out := w.plan()
	err := ApplyGoal(context.Background(), w.s, fh, out)
	if err == nil {
		t.Fatal("no error")
	}
	noSecrets(t, err, w.goal(), w.factoryComments())
	fh = newFlaky(w.h, "ListComments", errBoom)
	err = ApplyGoal(context.Background(), w.s, fh, w.plan())
	noSecrets(t, err)
}

func TestTheLeakCheckSeesTheToken(t *testing.T) {
	if !leaks(errBoom) || !leaks("x "+testToken) || !leaks(struct{ A string }{"secret host text"}) || leaks("fine", errors.New("fine")) {
		t.Fatal("the helper does not see what it must")
	}
}
