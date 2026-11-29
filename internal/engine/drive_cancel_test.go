package engine

import (
	"context"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
)

// Every fact the decision stood on is read again just before the start. A
// change ends the run cancelled, with no attempt, the claim released, and the
// agent never started.
func TestDriveCancelBeforeStart(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(w *driveWorld, n int)
	}{
		{"the body was edited", func(w *driveWorld, n int) { w.e.h.EditIssueBody(n, "Do something else.") }},
		{"the ready label was removed", func(w *driveWorld, n int) {
			w.e.h.SimulateUnlabelAs(n, githost.LabelReady, w.id("alice"))
		}},
		{"the goal lost its approval", func(w *driveWorld, n int) {
			w.e.h.SimulateUnlabelAs(w.goal, githost.LabelApproved, w.id("alice"))
		}},
		{"the ticket was closed", func(w *driveWorld, n int) { w.e.h.CloseIssue(n) }},
		{"a person put needs-human on it", func(w *driveWorld, n int) {
			w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("bob"))
		}},
		{"the claim was edited, so it is void", func(w *driveWorld, n int) {
			w.e.h.EditComment(n, w.claimIndex(n), "Claimed by nobody.")
		}},
		{"the claim expired", func(w *driveWorld, n int) { w.e.h.SetHostOffset(3 * time.Hour) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newDriveWorld(t)
			n := w.readyTicket()
			w.succeeds()
			d := w.driverWithHook(func(step string) {
				if step == "start.claim_stored" {
					tt.mutate(w, n)
				}
			})
			rep := w.cycle(d)
			if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled {
				t.Fatalf("report %+v", rep)
			}
			runs := w.runsOf(n)
			if len(runs) != 1 || runs[0].Phase != api.PhaseCancelled || runs[0].StartedAt != nil || runs[0].StartedOnHost != nil {
				t.Fatalf("runs %+v", runs)
			}
			if len(w.fake.Started()) != 0 {
				t.Fatal("the agent must not start")
			}
			if cnt, _, err := w.e.s.CountAttempts(context.Background(), n); err != nil || cnt != 0 {
				t.Fatalf("attempts %d %v", cnt, err)
			}
			if !runs[0].Claim.Released || w.liveClaims(n) != 0 {
				t.Fatalf("the claim must be released: %+v live %d", runs[0].Claim, w.liveClaims(n))
			}
		})
	}
}

func TestDriveCancelWhenTheDefaultBranchMoved(t *testing.T) {
	w := newDriveWorld(t)
	mh := &movingHost{Fake: w.e.h}
	w.host = mh
	n := w.readyTicket()
	w.succeeds()
	d := w.driverWithHook(func(step string) {
		if step == "start.claim_stored" {
			mh.move(w.e.c1)
		}
	})
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled || len(w.fake.Started()) != 0 {
		t.Fatalf("report %+v", rep)
	}
	runs := w.runsOf(n)
	if runs[0].Phase != api.PhaseCancelled || !runs[0].Claim.Released || w.liveClaims(n) != 0 {
		t.Fatalf("run %+v", runs[0])
	}
}

// Another machine holds the ticket: this run loses the claim, ends failed with
// claim_lost, uses no attempt, and starts nothing.
func TestDriveLostClaimAtStart(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	// A live claim of another machine by the same login, with a lower id.
	w.e.h.SeedComment(n, "factory-bot", "MEMBER", "Claimed by a factory run.\n\n<!-- oxf:claim machine=bob-laptop run=r_other -->")
	d := w.driver("")
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeClaimLost {
		t.Fatalf("report %+v (a held ticket would show in %+v)", rep.Started, rep.Held)
	}
	runs := w.runsOf(n)
	if len(runs) != 1 || runs[0].Phase != api.PhaseFailed || runs[0].EndReason != api.EndClaimLost || len(w.fake.Started()) != 0 {
		t.Fatalf("runs %+v", runs)
	}
	if cnt, _, _ := w.e.s.CountAttempts(context.Background(), n); cnt != 0 {
		t.Fatalf("attempts %d", cnt)
	}
	if c, _, _ := w.e.s.CountClaimLost(context.Background(), n); c != 1 {
		t.Fatalf("claim lost count %d", c)
	}
	// Our own claim is released. The other machine's claim stays live.
	if w.liveClaims(n) != 1 {
		t.Fatalf("live claims %d", w.liveClaims(n))
	}
}

// A harness that gives no version cannot make evidence: nothing is claimed or
// written but the one held row.
func TestDriveNoVersionHoldsTheTicketBeforeAnyClaim(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	for _, bad := range []string{"", "   \n", "café 1.0", "1.0\x00", string(make([]byte, 65))} {
		w.version = func(context.Context, string) (string, error) { return bad, nil }
		d := w.driver("")
		rep := w.cycle(d)
		if rep.Started == nil || rep.Started.Outcome != OutcomeHeld {
			t.Fatalf("version %q: %+v", bad, rep)
		}
		if len(w.fake.Started()) != 0 {
			t.Fatal("no start")
		}
		if c, _ := w.claims(n); c != 0 {
			t.Fatalf("a claim was posted: %d", c)
		}
	}
	runs := w.runsOf(n)
	if len(runs) != 1 || runs[0].Phase != api.PhaseHeld || runs[0].HeldReason != api.HeldReadFailed {
		t.Fatalf("one held row, read_failed: %+v", runs)
	}
}

func TestDriveVersionFromTheProgramOnly(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	var asked []string
	w.version = func(_ context.Context, program string) (string, error) {
		asked = append(asked, program)
		return "9.8.7\nsecond line", nil
	}
	w.cycle(w.driver(""))
	if len(asked) != 1 || asked[0] != "/a/claude" {
		t.Fatalf("asked %v", asked)
	}
	runs := w.runsOf(n)
	if len(runs) != 1 || runs[0].Work == nil || runs[0].Work.Harness.Version != "9.8.7" {
		t.Fatalf("the first line, trimmed, is the version: %+v", runs)
	}
}

// alteringHost changes the facts of an issue after a switch is on, with no
// edit time, as a host that serves a changed body would.
type alteringHost struct {
	*githost.Fake
	// only is the one issue that is altered: the ticket, never its goal.
	only  int
	on    bool
	alter func(*githost.IssueFacts)
}

func (h *alteringHost) IssueFacts(ctx context.Context, n int) (githost.IssueFacts, error) {
	f, err := h.Fake.IssueFacts(ctx, n)
	if err == nil && h.on && h.alter != nil && n == h.only {
		h.alter(&f)
	}
	return f, err
}

// The hash alone, with no sign of an edit in the facts, cancels the start. So
// does a parent that is not the goal of the decision.
func TestDriveHashDriftAndParentDriftCancelTheStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(w *driveWorld, f *githost.IssueFacts)
	}{
		{"the body differs", func(w *driveWorld, f *githost.IssueFacts) { f.Body += " (and more)" }},
		{"the title differs", func(w *driveWorld, f *githost.IssueFacts) { f.Title = "Another title" }},
		{"another parent", func(w *driveWorld, f *githost.IssueFacts) {
			f.Parent = &githost.IssueRef{Owner: "demo", Name: "demo", Number: w.goal + 77}
		}},
		{"a parent in another repository", func(w *driveWorld, f *githost.IssueFacts) {
			f.Parent = &githost.IssueRef{Owner: "other", Name: "repo", Number: w.goal}
		}},
		{"no parent", func(w *driveWorld, f *githost.IssueFacts) { f.Parent = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDriveWorld(t)
			ah := &alteringHost{Fake: w.e.h}
			ah.alter = func(f *githost.IssueFacts) { tc.alter(w, f) }
			w.host = ah
			n := w.readyTicket()
			ah.only = n
			w.succeeds()
			d := w.driverWithHook(func(step string) {
				if step == "start.claim_stored" {
					ah.on = true
				}
			})
			rep := w.cycle(d)
			if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled || len(w.fake.Started()) != 0 {
				t.Fatalf("report %+v", rep.Started)
			}
			runs := w.runsOf(n)
			if runs[0].Phase != api.PhaseCancelled || w.liveClaims(n) != 0 {
				t.Fatalf("run %+v", runs[0])
			}
			if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
				t.Fatalf("attempts %d", a)
			}
		})
	}
}
