package engine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// split puts a character in the middle of the made-up token.
func split(sep string) string { return driveToken[:12] + sep + driveToken[12:] }

func noToken(t *testing.T, w *driveWorld, n int, what string) {
	t.Helper()
	// The token must be in no text, and no host text may hold it even after
	// its non-printable characters and spaces are taken out.
	if strings.Contains(w.everywhere(n), driveToken) || secretIn(w.filter, w.hostText(n)) {
		t.Errorf("%s: the token is on the host, in the store or in a log", what)
	}
}

// Item 1: a token split by a character that a later step takes out is joined
// again. The last redaction, at the last point before the host call, catches it.
func TestReworkSplitTokenNeverReachesTheHost(t *testing.T) {
	t.Run("question split by a zero width space", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "")
		n := w.readyTicket()
		w.fake.Outcome = runner.Outcome{Status: runner.StatusNeedsHuman, Result: &api.Result{
			SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: "Need an answer.", Questions: []string{"Which? " + split("​")}}}
		w.cycle(w.driver(""))
		noToken(t, w, n, "question")
	})
	t.Run("protected path split by a no-break space", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "")
		n := w.readyTicket()
		w.changes("Done.", map[string]string{".github/" + split(" "): "x\n"})
		w.cycle(w.driver(""))
		noToken(t, w, n, "path")
	})
	t.Run("summary and claim split by a zero width space", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "")
		n := w.readyTicket()
		w.changes("Done. "+split("​"), map[string]string{"feature.txt": "x\n"})
		w.fake.Outcome.Result.Claims = []api.Claim{{Text: "Claim " + split("​"), Files: []string{"feature.txt"}}}
		w.cycle(w.driver(""))
		noToken(t, w, n, "summary and claim")
	})
	t.Run("summary split by a space is refused", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "")
		n := w.readyTicket()
		w.changes("Done. "+split(" "), map[string]string{"feature.txt": "x\n"})
		w.cycle(w.driver(""))
		noToken(t, w, n, "summary")
		if r := w.only(n); r.Phase != api.PhaseFailed || r.EndReason != "bad_result" || len(w.pulls()) != 0 {
			t.Errorf("run %+v pulls %d: a body that holds a joinable secret must not be sent", r, len(w.pulls()))
		}
	})
	t.Run("check name split by a zero width space", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "  checks:\n    - { name: \""+split("​")+"\", run: \"true\" }\n")
		n := w.readyTicket()
		w.changes("Done.", map[string]string{"feature.txt": "x\n"})
		w.cycle(w.driver(""))
		noToken(t, w, n, "check name")
	})
	t.Run("file name split by a space", func(t *testing.T) {
		w := newPubWorld(t, "claude-code", "")
		n := w.readyTicket()
		w.changes("Done.", map[string]string{split(" ") + ".txt": "x\n"})
		w.cycle(w.driver(""))
		noToken(t, w, n, "file name")
		if len(w.pulls()) != 0 {
			t.Error("a change with a secret in a file name was pushed")
		}
	})
}

// Item 3: a commit that holds a known value is not pushed.
func TestReworkCommitWithASecretIsNotPushed(t *testing.T) {
	cases := map[string]map[string]string{
		"in a file":              {"feature.txt": "key = " + driveToken + "\n"},
		"in a file name":         {driveToken + ".txt": "x\n"},
		"in a binary file":       {"blob.bin": "\x00\x01\x02" + driveToken + "\xff\xfe"},
		"split by a space":       {"feature.txt": "key = " + split(" ") + "\n"},
		"in a file of a subpath": {"a/b/c.txt": driveToken},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", "")
			n := w.readyTicket()
			w.changes("Done.", files)
			w.cycle(w.driver(""))
			r := w.only(n)
			if r.Phase != api.PhaseFailed || r.EndReason != "bad_result" || w.branchOf(r.ID) != "" || len(w.pulls()) != 0 {
				t.Fatalf("run %+v branch %q", r, w.branchOf(r.ID))
			}
			cs := w.factoryComments(n)
			if len(cs) != 1 || cs[0].Body != expectFailure(t, "bad_result", r.ID, 1) {
				t.Fatalf("comments %+v", cs)
			}
			noToken(t, w, n, name)
		})
	}
}

// Item 2: a pull request that was opened and never recorded, then closed by a
// person, is not opened again.
func TestReworkClosedUnrecordedPullRequestIsNotReopened(t *testing.T) {
	for _, closeIt := range []string{"close", "merge"} {
		t.Run(closeIt, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", buildCheck)
			n := w.readyTicket()
			w.changes("Done.", map[string]string{"feature.txt": "the feature\n"})
			w.crashCycle(w.driver("publish.pr.effect"), "publish.pr.effect")
			prs := w.pulls()
			if len(prs) != 1 {
				t.Fatalf("pull requests %+v", prs)
			}
			if closeIt == "close" {
				w.e.h.SimulateClose(prs[0].Number)
			} else {
				w.e.h.SimulateMerge(prs[0].Number, "alice")
			}
			w.cycle(w.driver(""))
			r := w.workedRuns(n)[0]
			if r.Phase != api.PhaseFailed || r.EndReason != "pull_request_closed" || len(w.pulls()) != 1 {
				t.Fatalf("run %+v pull requests %d", r, len(w.pulls()))
			}
		})
	}
}

// Item 4: a ticket whose run succeeded waits for a new trusted add of the
// ready label.
func TestReworkSucceededTicketWaitsForANewReadyAdd(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	d := w.driver("")
	w.cycle(d)
	if r := w.only(n); r.Phase != api.PhaseSucceeded || r.Start == nil || r.Start.ReadyEvent == "" {
		t.Fatalf("run %+v", r)
	}
	for i := 0; i < 5; i++ {
		w.cycle(d)
	}
	if len(w.fake.Started()) != 1 {
		t.Fatalf("a built ticket was started again: %d", len(w.fake.Started()))
	}
	// An untrusted writer adds the label again: nothing changes.
	w.e.h.SimulateLabelAs(n, githost.LabelReady, w.id("carol"))
	for i := 0; i < 2; i++ {
		w.cycle(d)
	}
	if len(w.fake.Started()) != 1 {
		t.Fatalf("an untrusted add started a run: %d", len(w.fake.Started()))
	}
	// A trusted person takes the label off and puts it on again.
	w.e.h.SimulateUnlabelAs(n, githost.LabelReady, w.id("alice"))
	w.e.h.SimulateLabelAs(n, githost.LabelReady, w.id("alice"))
	w.cycle(d)
	if len(w.fake.Started()) != 2 {
		t.Fatalf("a new trusted add did not start the ticket again: %d", len(w.fake.Started()))
	}
	if rs := w.workedRuns(n); len(rs) != 2 || rs[1].Attempt != 2 {
		t.Errorf("runs %+v: attempts keep counting", rs)
	}
}

// Item 5: the visibility of the run is the one at its start, not the one of
// the process.
func TestReworkVisibilityIsTheOneAtTheStartOfTheRun(t *testing.T) {
	w := newPubWorldWith(t, "claude-code", "", "  lockTickets: false\n")
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	w.crashCycle(w.driver("verify.planned"), "verify.planned")
	w.e.h.SetVisibility(githost.VisibilityPublic)
	w.cycle(w.driver(""))
	r := w.workedRuns(n)[0]
	if r.Phase != api.PhaseFailed || r.EndReason != api.EndGoalNotApproved || len(w.pulls()) != 0 || w.branchOf(r.ID) != "" || len(w.factoryComments(n)) != 0 {
		t.Fatalf("run %+v", r)
	}
	if r.Start == nil || r.Start.Visibility != "private" {
		t.Errorf("start facts %+v", r.Start)
	}
}

type goalFailStore struct {
	store.Store
	fail *atomic.Bool
}

func (s goalFailStore) GetGoal(ctx context.Context, n int) (store.Goal, error) {
	if s.fail.Load() {
		return store.Goal{}, errors.New("the store failed")
	}
	return s.Store.GetGoal(ctx, n)
}

// Item 6: a failure on the factory's own side uses no attempt and posts no
// comment. After ten cycles in a row the run ends as a cut-off.
func TestReworkOwnSideFailureEndsAsACutOffAfterTenCycles(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	var fail atomic.Bool
	w.store = goalFailStore{w.e.s, &fail}
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	d := w.driverWithHook(func(step string) {
		if step == "start.verifying" {
			fail.Store(true)
		}
	})
	for i := 1; i <= 9; i++ {
		w.cycle(d)
		r := w.onlyWorked(n)
		if r.Phase != api.PhaseVerifying || len(w.factoryComments(n)) != 0 || len(w.pulls()) != 0 {
			t.Fatalf("cycle %d: run %+v", i, r)
		}
	}
	w.cycle(d)
	r := w.onlyWorked(n)
	if r.Phase != api.PhaseFailed || r.EndReason != api.EndCutOff || !r.Claim.Released || len(w.factoryComments(n)) != 0 {
		t.Fatalf("after ten cycles: run %+v", r)
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
		t.Errorf("attempts %d", a)
	}
}

// Item 7: a ticket that was closed gets nothing more.
func TestReworkClosedTicketStopsThePublication(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	d := w.driverWithHook(func(step string) {
		if step == "verify.planned" {
			w.e.h.CloseIssue(n)
		}
	})
	w.cycle(d)
	r := w.onlyWorked(n)
	if r.Phase != api.PhaseFailed || r.EndReason != api.EndGoalNotApproved || len(w.pulls()) != 0 || w.branchOf(r.ID) != "" {
		t.Fatalf("run %+v", r)
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
		t.Errorf("attempts %d", a)
	}
}

// Item 7: an edited comment of the factory is not taken as the done comment,
// and no second one is posted.
func TestReworkEditedCommentIsNotTakenAndNotPostedAgain(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	w.crashCycle(w.driver("publish.comment.effect"), "publish.comment.effect")
	all, _ := w.e.h.ListComments(context.Background(), n, time.Time{})
	idx := -1
	for i, c := range all {
		if c.Kind == githost.KindFactory && c.Claim == nil && c.Release == nil && c.RunID != "" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("no comment to edit")
	}
	w.e.h.EditComment(n, idx, "edited. "+all[idx].Body)
	d := w.driver("")
	rep := w.cycle(d)
	if len(w.factoryComments(n)) != 1 {
		t.Fatalf("comments %d", len(w.factoryComments(n)))
	}
	found := false
	for _, f := range rep.Failures {
		if strings.HasPrefix(f, "publish_comment_edited:") {
			found = true
		}
	}
	if !found {
		t.Errorf("failures %v", rep.Failures)
	}
	if r := w.onlyWorked(n); r.Phase != api.PhasePublishing {
		t.Errorf("run is %s", r.Phase)
	}
}
