package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
)

// startedRuns lists the run ids the fake runner was started for.
func (w *driveWorld) startedRuns() []string {
	w.t.Helper()
	var out []string
	for _, s := range w.fake.Started() {
		var tr struct {
			Run string `json:"run"`
		}
		if err := json.Unmarshal(s.TriggerJSON, &tr); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, tr.Run)
	}
	return out
}

// liveClaimRuns lists the run ids of the claims on a ticket that have no later
// release.
func (w *driveWorld) liveClaimRuns(n int) []string {
	w.t.Helper()
	cs, err := w.e.h.ListComments(context.Background(), n, time.Time{})
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for i, c := range cs {
		if c.Claim == nil {
			continue
		}
		released := false
		for _, r := range cs[i+1:] {
			if r.Release != nil && *r.Release == *c.Claim {
				released = true
			}
		}
		if !released {
			out = append(out, c.Claim.Run)
		}
	}
	return out
}

// A crash at each persist step, then a new Driver, Recover and Cycle. The
// store, the host and the runner agree afterwards: at most one live claim, it
// belongs to the run that goes on, and no run is started twice.
func TestDriveCrashAtEachPersistStep(t *testing.T) {
	steps := []string{
		"start.row_stored", "start.claim_posted", "start.claim_stored", "start.rechecked",
		"start.working", "start.runner_started", "start.waited", "start.verifying",
	}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			w := newDriveWorld(t)
			n := w.readyTicket()
			w.succeeds()
			w.crashCycle(w.driver(step), step)

			d2 := w.driver("")
			rec, err := d2.Recover(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			rep := w.cycle(d2)

			runs := w.runsOf(n)
			var verifying, working []*api.Run
			for _, r := range runs {
				switch r.Phase {
				case api.PhaseVerifying:
					verifying = append(verifying, r)
				case api.PhaseWorking, api.PhasePublishing:
					working = append(working, r)
				}
			}
			if len(working) != 0 || len(verifying) != 1 {
				t.Fatalf("runs after recovery: %+v", runs)
			}
			// Nothing was started twice.
			seen := map[string]bool{}
			for _, id := range w.startedRuns() {
				if seen[id] {
					t.Fatalf("run %s was started twice", id)
				}
				seen[id] = true
			}
			live := w.liveClaimRuns(n)
			if len(live) != 1 || live[0] != verifying[0].ID {
				t.Fatalf("live claims %v, the run that goes on is %s (%+v)", live, verifying[0].ID, runs)
			}
			// A run that was working when the process died is cut off and
			// uses no attempt.
			for _, r := range runs {
				if r.Phase == api.PhaseFailed {
					if r.EndReason != api.EndCutOff || !r.Claim.Released {
						t.Fatalf("cut-off run %+v", r)
					}
				}
			}
			if cnt, _, _ := w.e.s.CountAttempts(context.Background(), n); cnt != 1 {
				t.Fatalf("attempts %d, the one run that worked", cnt)
			}
			switch step {
			case "start.working", "start.runner_started", "start.waited":
				if len(rec.CutOff) != 1 {
					t.Fatalf("recover %+v", rec)
				}
			case "start.verifying":
				if len(rec.Resume) != 1 || rep.Started != nil {
					t.Fatalf("recover %+v report %+v", rec, rep)
				}
				found := false
				for _, s := range rep.NotCarriedOut {
					found = found || s == "resume_run:"+verifying[0].ID
				}
				if !found {
					t.Fatalf("the resume is reported, not carried out: %v", rep.NotCarriedOut)
				}
			}
		})
	}
}

// Recover alone starts nothing, and releases the claim of every ended run.
func TestDriveRecoverReleasesClaimsAndStartsNothing(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	w.crashCycle(w.driver("start.runner_started"), "start.runner_started")
	before := len(w.fake.Started())
	d2 := w.driver("")
	rec, err := d2.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.CutOff) != 1 || len(rec.Released) != 1 || rec.Deferred != 0 {
		t.Fatalf("recover %+v", rec)
	}
	if len(w.fake.Started()) != before {
		t.Fatal("Recover must start nothing")
	}
	if w.liveClaims(n) != 0 {
		t.Fatalf("live claims %d", w.liveClaims(n))
	}
	runs := w.runsOf(n)
	if len(runs) != 1 || runs[0].EndReason != api.EndCutOff || !runs[0].Claim.Released {
		t.Fatalf("%+v", runs)
	}
	// A second Recover has nothing left to do.
	rec2, err := d2.Recover(context.Background())
	if err != nil || len(rec2.CutOff) != 0 || len(rec2.Released) != 0 {
		t.Fatalf("again %+v %v", rec2, err)
	}
	// A cut-off is not an attempt, and it counts toward the three.
	if cnt, _, _ := w.e.s.CountAttempts(context.Background(), n); cnt != 0 {
		t.Fatalf("attempts %d", cnt)
	}
	if c, _, _ := w.e.s.CountCutOffs(context.Background(), n); c != 1 {
		t.Fatalf("cut-offs %d", c)
	}
}

// Without Recover, the first cycle cuts off a working run once, and Recover
// after it finds nothing more to cut off: nothing is done twice.
func TestDriveCutOffIsNotDoubled(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	w.crashCycle(w.driver("start.runner_started"), "start.runner_started")
	d2 := w.driver("")
	rep := w.cycle(d2)
	if len(rep.Ended) < 1 || rep.Ended[0].Reason != api.EndCutOff {
		t.Fatalf("report %+v", rep)
	}
	rec, err := d2.Recover(context.Background())
	if err != nil || len(rec.CutOff) != 0 {
		t.Fatalf("recover %+v %v", rec, err)
	}
	if c, _, _ := w.e.s.CountCutOffs(context.Background(), n); c != 1 {
		t.Fatalf("cut-offs %d", c)
	}
}
