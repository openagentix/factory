package engine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
)

func heldRows(runs []*api.Run) []*api.Run {
	var out []*api.Run
	for _, r := range runs {
		if r.Phase == api.PhaseHeld {
			out = append(out, r)
		}
	}
	return out
}

// One held row for each ticket: created once, its reason updated, never a
// second row. When the hold ends, the start takes that very row.
func TestDriveOneHeldRowPerTicketAndTheStartReusesIt(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	d := w.driver("")

	w.e.setLevel(0)
	rep := w.cycle(d)
	if len(rep.Holds) != 1 || rep.Started != nil {
		t.Fatalf("report %+v", rep)
	}
	held := heldRows(w.runsOf(n))
	if len(held) != 1 || held[0].HeldReason != api.HeldLevelOff || held[0].ConcurrencyKey != "" || held[0].Claim != nil {
		t.Fatalf("held %+v", held)
	}
	id := held[0].ID

	// The same reason again changes nothing.
	rep = w.cycle(d)
	if len(rep.Holds) != 0 || len(heldRows(w.runsOf(n))) != 1 {
		t.Fatalf("report %+v", rep)
	}
	// Another reason updates the same row.
	w.e.setLevel(1)
	rep = w.cycle(d)
	held = heldRows(w.runsOf(n))
	if len(rep.Holds) != 1 || len(held) != 1 || held[0].ID != id || held[0].HeldReason != api.HeldLevelGuided {
		t.Fatalf("report %+v held %+v", rep, held)
	}
	// The level allows work: the start reuses the row.
	w.e.setLevel(2)
	rep = w.cycle(d)
	if rep.Started == nil || rep.Started.Run != id || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v", rep)
	}
	runs := w.runsOf(n)
	if len(runs) != 1 || runs[0].ID != id || runs[0].Phase != api.PhaseVerifying || runs[0].HeldReason != "" || runs[0].ConcurrencyKey == "" {
		t.Fatalf("runs %+v", runs)
	}
	if c, _ := w.claims(n); c != 1 || w.liveClaims(n) != 1 {
		t.Fatalf("claims %d live %d", c, w.liveClaims(n))
	}
}

// A person's removal of factory:needs-human resets the cut-off and claim-lost
// counts, once. A removal by anyone else resets nothing.
func TestDriveResetRuleOnlyForATrustedRemoval(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	h := w.e.h
	h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	// Two runs that were cut off, and a stranger who takes the label off.
	for _, id := range []string{"r_0000000000000000000000cut1", "r_0000000000000000000000cut2"} {
		r := w.runOf(n, id, api.PhaseWorking)
		fin := r.CreatedAt.Add(2 * 60 * 1e9)
		r.Phase, r.EndReason, r.FinishedAt = api.PhaseFailed, api.EndCutOff, &fin
		if err := w.e.s.UpdateRun(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("carol"))
	d := w.driver("")
	rep := w.cycle(d)
	if len(rep.Reset) != 0 {
		t.Fatalf("a stranger's removal must not reset: %+v", rep)
	}
	if c, _, _ := w.e.s.CountCutOffs(context.Background(), n); c != 2 {
		t.Fatalf("cut-offs %d", c)
	}
	// A trusted person puts it back and takes it off.
	h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	rep = w.cycle(d)
	if len(rep.Reset) != 1 || rep.Reset[0] != n || rep.Started != nil {
		t.Fatalf("report %+v", rep)
	}
	if c, _, _ := w.e.s.CountCutOffs(context.Background(), n); c != 0 {
		t.Fatalf("cut-offs %d", c)
	}
	if got, _ := w.e.s.CountsResetFor(context.Background(), n); got != 1 {
		t.Fatalf("reset for %d", got)
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
		t.Fatalf("attempts are never reset: %d", a)
	}
	// The next cycle decides on fresh counts, and starts.
	rep = w.cycle(d)
	if len(rep.Reset) != 0 || rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v", rep)
	}
}

// A held run whose ticket lost the ready label ends only when a trusted
// person took the label off. A stranger's removal leaves the run alone.
func TestDriveHeldRunEndsOnlyWhenAPersonRemovedTheLabel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		by      string
		wantEnd bool
	}{{"a trusted person", "alice", true}, {"a writer who is not on the list", "carol", false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDriveWorld(t)
			n := w.readyTicket()
			w.e.setLevel(0)
			d := w.driver("")
			w.cycle(d)
			held := heldRows(w.runsOf(n))
			if len(held) != 1 {
				t.Fatalf("held %+v", held)
			}
			w.e.h.SimulateUnlabelAs(n, githost.LabelReady, w.id(tc.by))
			rep := w.cycle(d)
			runs := w.runsOf(n)
			if tc.wantEnd {
				if runs[0].Phase != api.PhaseCancelled || len(rep.Ended) != 1 {
					t.Fatalf("runs %+v report %+v", runs, rep)
				}
			} else if runs[0].Phase != api.PhaseHeld || len(rep.Ended) != 0 {
				t.Fatalf("runs %+v report %+v", runs, rep)
			}
		})
	}
}

// Each way the work stage can end is stored as the factory saw it, and the
// run waits in verifying. Nothing is published.
func TestDriveEndingsAreStoredForTheNextPiece(t *testing.T) {
	tests := []struct {
		name       string
		out        func(w *driveWorld) runner.Outcome
		ending     string
		wantCommit bool
	}{
		{"no change", func(w *driveWorld) runner.Outcome {
			return runner.Outcome{Status: runner.StatusSucceededNoChange, Commit: w.e.c2, Result: &api.Result{SchemaVersion: 1, Status: api.StatusNoChange, Summary: "Nothing.", Harness: api.HarnessInfo{Name: "x"}}}
		}, api.WorkNoChange, false},
		{"question", func(w *driveWorld) runner.Outcome {
			return runner.Outcome{Status: runner.StatusNeedsHuman, Result: &api.Result{SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: "Ask.", Questions: []string{"Which?"}, Harness: api.HarnessInfo{Name: "x"}}}
		}, api.WorkQuestion, false},
		{"timed out", func(w *driveWorld) runner.Outcome {
			return runner.Outcome{Status: runner.StatusTimedOut, TimedOut: true, Reason: "the deadline passed " + driveToken}
		}, api.WorkTimedOut, false},
		{"cancelled", func(w *driveWorld) runner.Outcome {
			return runner.Outcome{Status: runner.StatusCancelled, Cancelled: true}
		}, api.WorkCancelled, false},
		{"failed", func(w *driveWorld) runner.Outcome {
			return runner.Outcome{Status: runner.StatusFailed, Reason: "the agent exited with code 3", ExitCode: 3}
		}, api.WorkFailed, false},
		{"succeeded with no commit id", func(w *driveWorld) runner.Outcome {
			return runner.Outcome{Status: runner.StatusSucceeded, Changed: true, Commit: "abc"}
		}, api.WorkFailed, false},
		{"a question with no question", func(w *driveWorld) runner.Outcome {
			return runner.Outcome{Status: runner.StatusNeedsHuman}
		}, api.WorkFailed, false},
		{"the zero outcome", func(w *driveWorld) runner.Outcome { return runner.Outcome{} }, api.WorkFailed, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newDriveWorld(t)
			n := w.readyTicket()
			w.fake.Outcome = tt.out(w)
			rep := w.cycle(w.driver(""))
			if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying || rep.Started.Ending != tt.ending {
				t.Fatalf("report %+v %v", rep.Started, rep.Failures)
			}
			r := w.runsOf(n)[0]
			if r.Phase != api.PhaseVerifying || r.Work.Ending != tt.ending || r.Outputs.Commit != "" || r.Usage == nil || r.Usage.Source != "harness" {
				t.Fatalf("run %+v work %+v", r, r.Work)
			}
			if w.refCommit(r.ID) != "" {
				t.Fatal("no ref without a commit")
			}
			if b, _ := json.Marshal(r); len(b) > 0 && jsonHas(b, driveToken) {
				t.Fatal("outcome text with a token reached the row")
			}
			if w.liveClaims(n) != 1 {
				t.Fatalf("the claim stays until the run ends: %d", w.liveClaims(n))
			}
		})
	}
}

func jsonHas(b []byte, s string) bool { return len(s) > 0 && string(b) != "" && contains(string(b), s) }

func contains(a, b string) bool {
	for i := 0; i+len(b) <= len(a); i++ {
		if a[i:i+len(b)] == b {
			return true
		}
	}
	return false
}

// A branch ref that cannot be set means the work cannot be used: the ending is
// failed, no commit is stored, and nothing is moved.
func TestDriveRefConflictMakesTheWorkFailed(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	other := w.commit("other.txt")
	d := w.driverWithHook(func(step string) {
		if step == "start.runner_started" {
			id := w.runsOf(n)[0].ID
			if err := w.e.mirror.SetRef(context.Background(), "refs/heads/factory/"+id, other, repo.ZeroID); err != nil {
				t.Error(err)
			}
		}
	})
	rep := w.cycle(d)
	r := w.runsOf(n)[0]
	if rep.Started == nil || rep.Started.Ending != api.WorkFailed || r.Phase != api.PhaseVerifying || r.Outputs.Commit != "" {
		t.Fatalf("report %+v run %+v", rep.Started, r)
	}
	if w.refCommit(r.ID) != other {
		t.Fatal("the ref must not be moved")
	}
}

// A second signal (the cancel of the context) stops the agent through the
// runner and ends the run as cut off: no attempt, the claim released, and no
// live handle left.
func TestDriveHardStopCutsTheRunOff(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.fake.Hold = true
	ctx, cancel := context.WithCancel(context.Background())
	d := w.driverWithHook(func(step string) {
		if step == "start.runner_started" {
			cancel()
		}
	})
	_, err := d.Cycle(ctx)
	if err != context.Canceled {
		t.Fatalf("cycle error %v", err)
	}
	runs := w.runsOf(n)
	if len(runs) != 1 || runs[0].Phase != api.PhaseFailed || runs[0].EndReason != api.EndCutOff || !runs[0].Claim.Released {
		t.Fatalf("runs %+v", runs)
	}
	if w.liveClaims(n) != 0 || len(d.liveSet()) != 0 {
		t.Fatalf("live claims %d handles %v", w.liveClaims(n), d.liveSet())
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
		t.Fatalf("attempts %d", a)
	}
}

// A working run with no live handle, in a process that did recover, ended with
// no_process and used an attempt.
func TestDriveWorkingRunWithNoProcessEndsAndUsesAnAttempt(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	w.crashCycle(w.driver("start.runner_started"), "start.runner_started")
	d2 := w.driver("")
	d2.recovered = true // it ran Recover before, and the row appeared later
	rep := w.cycle(d2)
	if len(rep.Ended) < 1 || rep.Ended[0].Reason != api.EndNoProcess {
		t.Fatalf("report %+v", rep)
	}
	runs := w.runsOf(n)
	if runs[0].Phase != api.PhaseFailed || runs[0].EndReason != api.EndNoProcess || !runs[0].Claim.Released {
		t.Fatalf("runs %+v", runs)
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 1 {
		t.Fatalf("attempts %d", a)
	}
}

// A start that the runner refused ends the run with no_process.
func TestDriveRunnerStartFailureEndsTheRun(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.fake.StartErr = context.DeadlineExceeded
	rep := w.cycle(w.driver(""))
	if rep.Started == nil || rep.Started.Outcome != OutcomeNoProcess {
		t.Fatalf("report %+v", rep.Started)
	}
	r := w.runsOf(n)[0]
	if r.Phase != api.PhaseFailed || r.EndReason != api.EndNoProcess || !r.Claim.Released || w.liveClaims(n) != 0 {
		t.Fatalf("run %+v", r)
	}
}

// The agent is told the answers that the start was decided on, and only those.
func TestDriveAnswersComeFromTheActionAndMustStayUnedited(t *testing.T) {
	setup := func(t *testing.T) (*driveWorld, int) {
		w := newDriveWorld(t)
		n := w.ticket("alice")
		w.ready(n, w.id("alice"))
		w.questionRunFor(n, questionRunID)
		h := w.e.h
		h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
		h.SeedComment(n, "alice", "MEMBER", "blue")
		h.SeedComment(n, "carol", "MEMBER", "red, not on the list")
		h.SeedComment(n, "alice", "MEMBER", "and sturdy "+driveToken)
		h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
		h.SeedComment(n, "alice", "MEMBER", "too late")
		w.succeeds()
		return w, n
	}
	t.Run("the answers reach the agent, redacted", func(t *testing.T) {
		w, n := setup(t)
		d := w.driver("")
		rep := w.cycle(d)
		if len(rep.Reset) != 1 || rep.Started != nil {
			t.Fatalf("the first cycle only resets: %+v", rep)
		}
		rep = w.cycle(d)
		if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
			t.Fatalf("report %+v %v", rep.Started, rep.Failures)
		}
		var trig struct {
			Attempt int `json:"attempt"`
			Answers []struct{ Question, Answer string }
		}
		if err := json.Unmarshal(w.fake.Started()[0].TriggerJSON, &trig); err != nil {
			t.Fatal(err)
		}
		if trig.Attempt != 2 || len(trig.Answers) != 2 || trig.Answers[0].Answer != "blue" || contains(trig.Answers[1].Answer, driveToken) || !contains(trig.Answers[1].Answer, "[redacted]") {
			t.Fatalf("trigger %s", w.fake.Started()[0].TriggerJSON)
		}
		_ = n
	})
	t.Run("an answer edited after the decision cancels the start", func(t *testing.T) {
		w, n := setup(t)
		d := w.driver("")
		w.cycle(d) // reset
		d = w.driverWithHook(func(step string) {
			if step == "start.claim_stored" {
				cs, _ := w.e.h.ListComments(context.Background(), n, timeZero)
				for i, c := range cs {
					if c.Body == "blue" {
						w.e.h.EditComment(n, i, "blue, no, red")
					}
				}
			}
		})
		rep := w.cycle(d)
		if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled || len(w.fake.Started()) != 0 {
			t.Fatalf("report %+v", rep.Started)
		}
		if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 1 {
			t.Fatalf("attempts %d, only the run that asked", a)
		}
		if w.liveClaims(n) != 0 {
			t.Fatal("the claim must be released")
		}
	})
	t.Run("an edited question cancels the start", func(t *testing.T) {
		w, n := setup(t)
		d := w.driver("")
		w.cycle(d)
		d = w.driverWithHook(func(step string) {
			if step == "start.claim_stored" {
				cs, _ := w.e.h.ListComments(context.Background(), n, timeZero)
				for i, c := range cs {
					if c.Body == "1. Which colour?\n\n<!-- oxf:run id="+questionRunID+".comment -->" || contains(c.Body, "Which colour") {
						w.e.h.EditComment(n, i, c.Body+" (changed)")
					}
				}
			}
		})
		rep := w.cycle(d)
		if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled {
			t.Fatalf("report %+v", rep.Started)
		}
	})
}

var _ = harness.Spec{}
