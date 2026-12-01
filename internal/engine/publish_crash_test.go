package engine

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// assertPassedOnce says that the one run of the ticket ended with exactly one
// branch, one pull request and one comment, and that no step is done without
// a host id.
func assertPassedOnce(t *testing.T, w *driveWorld, n int, commit string) {
	t.Helper()
	r := w.only(n)
	if r.Phase != api.PhaseSucceeded || r.Claim == nil || !r.Claim.Released || w.liveClaims(n) != 0 {
		t.Fatalf("run %+v live claims %d", r, w.liveClaims(n))
	}
	prs := w.pulls()
	cs := w.factoryComments(n)
	if len(prs) != 1 || len(cs) != 1 || w.branchOf(r.ID) != commit {
		t.Fatalf("pull requests %d comments %d branch %q", len(prs), len(cs), w.branchOf(r.ID))
	}
	steps := w.stepsOf(r.ID)
	if len(steps) != 3 {
		t.Fatalf("steps %+v", steps)
	}
	refs := []string{commit, strconv.Itoa(prs[0].Number), itoa64(cs[0].ID)}
	for i, s := range steps {
		if s.State != store.StepDone || s.HostRef != refs[i] {
			t.Errorf("step %+v want ref %q", s, refs[i])
		}
	}
	if r.Outputs.PullRequest != strconv.Itoa(prs[0].Number) || r.Outputs.Branch != "factory/"+r.ID {
		t.Errorf("outputs %+v", r.Outputs)
	}
	if len(w.fake.Started()) != 1 {
		t.Errorf("the runner was started %d times", len(w.fake.Started()))
	}
}

// A crash at every store write and between every side effect and the record
// of it: a new driver, Recover and cycles end in one branch, one pull request,
// one comment, and never a step done without a host id.
func TestPublishCrashAtEveryStep(t *testing.T) {
	steps := []string{
		"verify.stored", "verify.planned",
		"publish.push.effect", "publish.push.done",
		"publish.pr.effect", "publish.pr.done",
		"publish.comment.effect", "publish.comment.done",
		"publish.ended",
	}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", buildCheck)
			n := w.readyTicket()
			commit := w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
			w.crashCycle(w.driver(step), step)
			d2 := w.driver("")
			w.cycle(d2)
			w.cycle(d2)
			assertPassedOnce(t, w, n, commit)
		})
	}
}

func TestPublishCrashAtEveryStepOfAQuestion(t *testing.T) {
	steps := []string{"verify.stored", "verify.planned", "publish.comment.effect", "publish.comment.done", "publish.label.effect", "publish.label.done", "publish.ended"}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", "")
			n := w.readyTicket()
			w.fake.Outcome = runner.Outcome{Status: runner.StatusNeedsHuman, Result: &api.Result{
				SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: "Need an answer.", Questions: []string{"Keep the old endpoint?"}}}
			w.crashCycle(w.driver(step), step)
			d2 := w.driver("")
			w.cycle(d2)
			w.cycle(d2)
			r := w.onlyWorked(n)
			cs := w.factoryComments(n)
			iss, _ := w.e.h.GetIssue(context.Background(), n)
			if r.Phase != api.PhaseNeedsHuman || !r.Claim.Released || len(cs) != 1 || !iss.HasLabel(githost.LabelNeedsHuman) || w.liveClaims(n) != 0 {
				t.Fatalf("run %+v comments %d labels %v", r, len(cs), iss.Labels)
			}
			for _, s := range w.stepsOf(r.ID) {
				if s.State != store.StepDone || s.HostRef == "" {
					t.Errorf("step %+v", s)
				}
			}
			if len(w.fake.Started()) != 1 {
				t.Errorf("started %d", len(w.fake.Started()))
			}
		})
	}
}

func TestPublishCrashAtEveryStepOfAFailure(t *testing.T) {
	for _, step := range []string{"verify.stored", "verify.planned", "publish.comment.effect", "publish.comment.done", "publish.ended"} {
		t.Run(step, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", "")
			n := w.readyTicket()
			w.changes("Done.", map[string]string{".github/workflows/ci.yml": "on: push\n"})
			w.crashCycle(w.driver(step), step)
			d2 := w.driver("")
			w.cycle(d2)
			r := w.workedRuns(n)[0]
			var cs []githost.Comment
			for _, c := range w.factoryComments(n) {
				if strings.HasPrefix(c.RunID, r.ID+".") {
					cs = append(cs, c)
				}
			}
			if r.Phase != api.PhaseFailed || r.EndReason != "protected_path" || !r.Claim.Released || len(cs) != 1 || len(w.pulls()) != 0 {
				t.Fatalf("run %+v comments %d", r, len(cs))
			}
			if cs[0].Body != expectFailure(t, "protected_path", r.ID, 1, ".github/workflows/ci.yml") {
				t.Errorf("comment %q", cs[0].Body)
			}
		})
	}
}

// The host fails after it wrote, or before, for each step. The next cycle
// finishes the run with nothing doubled.
func TestPublishHostFailsAtEachStep(t *testing.T) {
	for _, op := range []string{"PushBranch", "OpenPullRequest", "PostComment"} {
		for _, after := range []bool{true, false} {
			t.Run(op+"/after="+strconv.FormatBool(after), func(t *testing.T) {
				w := newPubWorld(t, "claude-code", buildCheck)
				n := w.readyTicket()
				commit := w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
				w.e.h.FailNext(op, after)
				d := w.driver("")
				rep := w.cycle(d)
				if len(rep.Failures) == 0 {
					t.Fatal("the failure was not reported")
				}
				r := w.only(n)
				if r.Phase != api.PhasePublishing {
					t.Fatalf("the run is %s, it must wait in publishing", r.Phase)
				}
				for _, s := range w.stepsOf(r.ID) {
					if s.State == store.StepDone && s.HostRef == "" {
						t.Fatalf("step %+v is done without a host id", s)
					}
				}
				w.cycle(d)
				assertPassedOnce(t, w, n, commit)
			})
		}
	}
}

func TestPublishHostFailsAtTheLabelStep(t *testing.T) {
	for _, after := range []bool{true, false} {
		w := newPubWorld(t, "claude-code", "")
		n := w.readyTicket()
		w.fake.Outcome = runner.Outcome{Status: runner.StatusNeedsHuman, Result: &api.Result{
			SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: "Need an answer.", Questions: []string{"Which day?"}}}
		w.e.h.FailAfter("AddLabel", 1, after) // the first call is the claim label
		d := w.driver("")
		w.cycle(d)
		if r := w.only(n); r.Phase != api.PhasePublishing {
			t.Fatalf("after=%v: run is %s", after, r.Phase)
		}
		w.cycle(d)
		r := w.only(n)
		iss, _ := w.e.h.GetIssue(context.Background(), n)
		if r.Phase != api.PhaseNeedsHuman || !iss.HasLabel(githost.LabelNeedsHuman) || len(w.factoryComments(n)) != 1 {
			t.Fatalf("after=%v: run %+v labels %v", after, r, iss.Labels)
		}
	}
}

// Before each step the run checks its claim, its goal and the repository. When
// any of them fails, nothing more is published and the run ends with the fixed
// reason and no attempt.
func TestPublishNothingMoreAfterAFailedCheck(t *testing.T) {
	faults := map[string]struct {
		do     func(w *driveWorld)
		reason string
	}{
		"claim lost": {func(w *driveWorld) { w.e.h.SetHostOffset(3 * time.Hour) }, api.EndClaimLost},
		"goal no longer approved": {func(w *driveWorld) {
			w.e.h.SimulateUnlabelAs(w.goal, githost.LabelApproved, w.id("alice"))
		}, api.EndGoalNotApproved},
		"visibility changed": {func(w *driveWorld) { w.e.h.SetVisibility(githost.VisibilityPublic) }, api.EndGoalNotApproved},
	}
	// What exists on the host when the fault hits, by the step it comes before.
	boundaries := []struct {
		hook             string
		branch           bool
		pulls, comments  int
		wantPR, wantPush bool
	}{
		{"verify.planned", false, 0, 0, false, false},
		{"publish.push.done", true, 0, 0, false, true},
		{"publish.pr.done", true, 1, 0, true, true},
	}
	for name, f := range faults {
		for _, b := range boundaries {
			t.Run(name+" before "+b.hook, func(t *testing.T) {
				w := newPubWorld(t, "claude-code", buildCheck)
				n := w.readyTicket()
				commit := w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
				d := w.driverWithHook(func(step string) {
					if step == b.hook {
						f.do(w)
					}
				})
				w.cycle(d)
				r := w.only(n)
				if r.Phase != api.PhaseFailed || r.EndReason != f.reason || r.Claim == nil || !r.Claim.Released {
					t.Fatalf("run %+v", r)
				}
				if got := w.branchOf(r.ID) == commit; got != b.branch {
					t.Errorf("branch pushed = %v, want %v", got, b.branch)
				}
				if len(w.pulls()) != b.pulls || len(w.factoryComments(n)) != b.comments {
					t.Errorf("pull requests %d comments %d", len(w.pulls()), len(w.factoryComments(n)))
				}
				if (r.Outputs.Branch != "") != b.wantPush || (r.Outputs.PullRequest != "") != b.wantPR {
					t.Errorf("outputs %+v", r.Outputs)
				}
				if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
					t.Errorf("a run that lost its claim or goal uses no attempt: %d", a)
				}
				for _, s := range w.stepsOf(r.ID) {
					if s.State == store.StepDone && s.HostRef == "" {
						t.Errorf("step %+v", s)
					}
				}
			})
		}
	}
}

// A public repository with lockTickets on cannot be locked, so nothing is
// published, even when the visibility did not change.
func TestPublishRefusesAPublicRepositoryWithLockTicketsOn(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	w.e.h.SetVisibility(githost.VisibilityPublic)
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	w.cycle(w.driver(""))
	r := w.only(n)
	if r.Phase != api.PhaseFailed || r.EndReason != api.EndGoalNotApproved || len(w.pulls()) != 0 || len(w.factoryComments(n)) != 0 || w.branchOf(r.ID) != "" {
		t.Fatalf("run %+v", r)
	}
}

// The first stop signal: no more steps. The run stays in publishing, and the
// next driver finishes it.
func TestPublishStopLeavesTheRunForTheNextStart(t *testing.T) {
	for _, hook := range []string{"verify.planned", "publish.push.done", "publish.pr.done"} {
		t.Run(hook, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", buildCheck)
			n := w.readyTicket()
			commit := w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
			var d *Driver
			d = w.driverWithHook(func(step string) {
				if step == hook {
					d.Stop()
				}
			})
			w.cycle(d)
			if r := w.only(n); r.Phase != api.PhasePublishing {
				t.Fatalf("run is %s", r.Phase)
			}
			d2 := w.driver("")
			w.cycle(d2)
			assertPassedOnce(t, w, n, commit)
		})
	}
}

// The stored commit is what is pushed. A branch moved in the factory's own
// repository stops the push.
func TestPublishRefMovedAfterVerifyStopsThePush(t *testing.T) {
	w := newPubWorld(t, "claude-code", buildCheck)
	n := w.readyTicket()
	commit := w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
	other := w.workCommit(map[string]string{"feature.txt": "the feature\n", "evil.txt": "evil\n"})
	d := w.driverWithHook(func(step string) {
		if step == "verify.planned" {
			ids := w.startedRuns()
			if err := w.e.mirror.SetRef(context.Background(), "refs/heads/factory/"+ids[0], other, commit); err != nil {
				t.Error(err)
			}
		}
	})
	w.cycle(d)
	r := w.only(n)
	if r.Phase != api.PhaseFailed || r.EndReason != "bad_result" || w.branchOf(r.ID) != "" || len(w.pulls()) != 0 {
		t.Fatalf("run %+v branch %q", r, w.branchOf(r.ID))
	}
	cs := w.factoryComments(n)
	if len(cs) != 1 || cs[0].Body != expectFailure(t, "bad_result", r.ID, 1) {
		t.Fatalf("comments %+v", cs)
	}
}

// lyingHost reports another head for the pull request it made.
type lyingHost struct{ *githost.Fake }

func (h lyingHost) OpenPullRequest(ctx context.Context, spec githost.PRSpec) (githost.PullRequest, error) {
	pr, err := h.Fake.OpenPullRequest(ctx, spec)
	pr.HeadSHA = "1111111111111111111111111111111111111111"
	return pr, err
}

func TestPublishPullRequestAtAnotherHeadIsNotRecorded(t *testing.T) {
	w := newPubWorld(t, "claude-code", buildCheck)
	w.host = lyingHost{w.e.h}
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
	w.cycle(w.driver(""))
	r := w.only(n)
	if r.Phase != api.PhaseFailed || r.EndReason != "bad_result" || r.Outputs.PullRequest != "" {
		t.Fatalf("run %+v", r)
	}
	for _, s := range w.stepsOf(r.ID) {
		if s.Slot == "pr" && s.State == store.StepDone {
			t.Errorf("the pull request step is recorded: %+v", s)
		}
	}
	cs := w.factoryComments(n)
	if len(cs) != 1 || cs[0].Body != expectFailure(t, "bad_result", r.ID, 1) {
		t.Fatalf("comments %+v", cs)
	}
}

// Another account's pull request for the same branch is never taken over.
func TestPublishPullRequestTakenByAnotherAccount(t *testing.T) {
	w := newPubWorld(t, "claude-code", buildCheck)
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
	var seeded int
	d := w.driverWithHook(func(step string) {
		if step == "publish.push.done" {
			ids := w.startedRuns()
			num, err := w.e.h.SeedPullRequest("mallory", "factory/"+ids[0], "main")
			if err != nil {
				t.Error(err)
			}
			seeded = num
		}
	})
	w.cycle(d)
	r := w.only(n)
	if r.Phase != api.PhaseFailed || r.EndReason != "pull_request_closed" || r.Outputs.PullRequest != "" {
		t.Fatalf("run %+v", r)
	}
	other, err := w.e.h.GetPullRequest(context.Background(), seeded)
	if err != nil || other.Author != "mallory" || other.Title == "Run "+r.ID+" for ticket #"+strconv.Itoa(n) || len(w.pulls()) != 0 {
		t.Fatalf("the other pull request was changed or the factory made one: %+v %v %+v", other, err, w.pulls())
	}
	cs := w.factoryComments(n)
	if len(cs) != 1 || cs[0].Body != expectFailure(t, "pull_request_closed", r.ID, 1) {
		t.Fatalf("comments %+v", cs)
	}
}

// A recorded pull request that was closed in the meantime ends the run with
// pull_request_closed, and the comment says so.
func TestPublishRecordedPullRequestNowClosed(t *testing.T) {
	w := newPubWorld(t, "claude-code", buildCheck)
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
	w.crashCycle(w.driver("publish.pr.done"), "publish.pr.done")
	prs := w.pulls()
	if len(prs) != 1 {
		t.Fatalf("pull requests %+v", prs)
	}
	w.e.h.SimulateClose(prs[0].Number)
	d2 := w.driver("")
	w.cycle(d2)
	r := w.only(n)
	if r.Phase != api.PhaseFailed || r.EndReason != "pull_request_closed" || r.Outputs.PullRequest != strconv.Itoa(prs[0].Number) || !r.Claim.Released {
		t.Fatalf("run %+v", r)
	}
	cs := w.factoryComments(n)
	if len(cs) != 1 || cs[0].Body != expectFailure(t, "pull_request_closed", r.ID, 1) {
		t.Fatalf("comments %+v", cs)
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 1 {
		t.Errorf("a closed pull request uses the attempt: %d", a)
	}
	// The next attempt gets the fixed reason.
	w.changes("Again.", map[string]string{"feature.txt": "again\n"})
	w.cycle(d2)
	if len(w.fake.Started()) != 2 {
		t.Fatalf("started %d", len(w.fake.Started()))
	}
}

var _ = orchestrator.SlotComment
