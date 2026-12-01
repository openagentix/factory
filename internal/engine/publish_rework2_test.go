package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
)

// cutLists is a host whose lists of closed and merged pull requests into the
// default branch are always cut short, as on a repository with a long history.
type cutLists struct{ *githost.Fake }

func (h cutLists) ListAgentPullRequests(ctx context.Context, st githost.PRState) ([]githost.PullRequest, error) {
	if st != githost.PROpen {
		return nil, &githost.TruncatedError{Read: 100, Reason: "page limit reached"}
	}
	return h.Fake.ListAgentPullRequests(ctx, st)
}

// Item 1: the pull request step reads only its own branch, so a cut list of
// every closed pull request does not stop it.
func TestRework2CutClosedListDoesNotStopThePullRequest(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	w.host = cutLists{w.e.h}
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	rep := w.cycle(w.driver(""))
	r := w.only(n)
	if r.Phase != api.PhaseSucceeded || len(w.pulls()) != 1 {
		t.Fatalf("run %+v failures %v", r, rep.Failures)
	}
}

// downOps is a host where chosen writes fail for as long as the test wants.
type downOps struct {
	*githost.Fake
	pr, comment atomic.Bool
}

func (h *downOps) OpenPullRequest(ctx context.Context, s githost.PRSpec) (githost.PullRequest, error) {
	if h.pr.Load() {
		return githost.PullRequest{}, errors.New("the host is down")
	}
	return h.Fake.OpenPullRequest(ctx, s)
}

func (h *downOps) PostComment(ctx context.Context, n int, run, body string) (int64, error) {
	if h.comment.Load() {
		return 0, errors.New("the host is down")
	}
	return h.Fake.PostComment(ctx, n, run, body)
}

// Item 2: a run that ends without publishing further names what was made.
func TestRework2EndingsNameTheBranchAndThePullRequest(t *testing.T) {
	t.Run("own side bound after the push", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "")
		h := &downOps{Fake: w.e.h}
		h.pr.Store(true)
		w.host = h
		n := w.readyTicket()
		w.changes("Done.", map[string]string{"feature.txt": "x\n"})
		d := w.driver("")
		for i := 0; i < ownSideLimit; i++ {
			w.cycle(d)
		}
		r := w.onlyWorked(n)
		if r.Phase != api.PhaseFailed || r.EndReason != api.EndCutOff || r.Outputs.Branch != "factory/"+r.ID || r.Outputs.PullRequest != "" {
			t.Fatalf("run %+v", r)
		}
	})
	t.Run("own side bound after the pull request", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "")
		h := &downOps{Fake: w.e.h}
		h.comment.Store(true)
		w.host = h
		n := w.readyTicket()
		w.changes("Done.", map[string]string{"feature.txt": "x\n"})
		d := w.driver("")
		for i := 0; i < ownSideLimit; i++ {
			w.cycle(d)
		}
		r := w.onlyWorked(n)
		prs := w.pulls()
		if r.Phase != api.PhaseFailed || r.EndReason != api.EndCutOff || r.Outputs.Branch != "factory/"+r.ID || len(prs) != 1 || r.Outputs.PullRequest != itoa(prs[0].Number) {
			t.Fatalf("run %+v pulls %+v", r, prs)
		}
	})
	for _, hook := range []string{"publish.push.done", "publish.pr.done"} {
		t.Run("closed ticket after "+hook, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", "")
			n := w.readyTicket()
			w.changes("Done.", map[string]string{"feature.txt": "x\n"})
			d := w.driverWithHook(func(step string) {
				if step == hook {
					w.e.h.CloseIssue(n)
				}
			})
			w.cycle(d)
			r := w.onlyWorked(n)
			wantPR := hook == "publish.pr.done"
			if r.Phase != api.PhaseFailed || r.EndReason != api.EndGoalNotApproved || r.Outputs.Branch != "factory/"+r.ID || (r.Outputs.PullRequest != "") != wantPR {
				t.Fatalf("run %+v", r)
			}
		})
	}
}

// Item 3: a trusted re-add of the ready label while the run is in flight does
// not ask for another try. One that comes after the end does.
func TestRework2ReAddDuringTheRunDoesNotBuildTwice(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	d := w.driverWithHook(func(step string) {
		if step == "publish.pr.done" {
			w.e.h.SimulateUnlabelAs(n, githost.LabelReady, w.id("alice"))
			w.e.h.SimulateLabelAs(n, githost.LabelReady, w.id("alice"))
		}
	})
	w.cycle(d)
	for i := 0; i < 4; i++ {
		w.cycle(d)
	}
	if len(w.fake.Started()) != 1 || len(w.pulls()) != 1 {
		t.Fatalf("started %d, draft pull requests %d", len(w.fake.Started()), len(w.pulls()))
	}
	if r := w.onlyWorked(n); r.Phase != api.PhaseSucceeded {
		t.Fatalf("run %+v", r)
	}
	w.e.h.SimulateUnlabelAs(n, githost.LabelReady, w.id("alice"))
	w.e.h.SimulateLabelAs(n, githost.LabelReady, w.id("alice"))
	w.cycle(d)
	if len(w.fake.Started()) != 2 {
		t.Fatalf("a re-add after the end did not start the ticket again: %d", len(w.fake.Started()))
	}
}
