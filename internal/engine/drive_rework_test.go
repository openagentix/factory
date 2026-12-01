package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
)

func TestDriveCycleBeforeRecoverIsRefused(t *testing.T) {
	w := newDriveWorld(t)
	w.readyTicket()
	w.succeeds()
	d := w.driver("")
	if _, err := d.Cycle(context.Background()); !errors.Is(err, ErrNotRecovered) {
		t.Fatalf("got %v", err)
	}
	if len(w.fake.Started()) != 0 {
		t.Fatal("nothing may start before Recover")
	}
	w.recover(d)
	if _, err := d.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Only the first cycle after Recover treats a working run with no handle as a
// cut-off. Later it is a run with no process, which uses an attempt.
func TestDriveStartFlagIsOnlyForTheFirstCycle(t *testing.T) {
	w := newDriveWorld(t)
	n := w.ticket("alice") // not ready: nothing starts
	d := w.driver("")
	w.recover(d)
	w.runOf(n, "r_0000000000000000000000first", api.PhaseWorking)
	rep := w.cycle(d)
	if len(rep.Ended) != 1 || rep.Ended[0].Reason != api.EndCutOff {
		t.Fatalf("first cycle %+v", rep.Ended)
	}
	w.runOf(n, "r_0000000000000000000000later", api.PhaseWorking)
	rep = w.cycle(d)
	if len(rep.Ended) != 1 || rep.Ended[0].Reason != api.EndNoProcess {
		t.Fatalf("later cycle %+v", rep.Ended)
	}
}

// The stop flag is read again just before the row moves to working.
func TestDriveStopDuringAStartCancelsIt(t *testing.T) {
	for _, step := range []string{"start.row_stored", "start.claim_posted", "start.claim_stored", "start.rechecked"} {
		t.Run(step, func(t *testing.T) {
			w := newDriveWorld(t)
			n := w.readyTicket()
			w.succeeds()
			var d *Driver
			d = w.driverWithHook(func(s string) {
				if s == step {
					d.Stop()
				}
			})
			rep := w.cycle(d)
			if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled || len(w.fake.Started()) != 0 {
				t.Fatalf("report %+v", rep.Started)
			}
			r := w.runsOf(n)[0]
			if r.Phase != api.PhaseCancelled || r.StartedAt != nil || w.liveClaims(n) != 0 {
				t.Fatalf("run %+v live %d", r, w.liveClaims(n))
			}
			if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
				t.Fatalf("attempts %d", a)
			}
		})
	}
}

// The context ends after the row is working and before the runner returns:
// a cut-off, which uses no attempt, not a run with no process.
func TestDriveContextEndsBeforeTheRunnerReturns(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.fake.StartErr = context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	d := w.driverWithHook(func(s string) {
		if s == "start.working" {
			cancel()
		}
	})
	w.recover(d)
	if _, err := d.Cycle(ctx); err == nil {
		t.Fatal("the cycle must report the cancelled context")
	}
	r := w.runsOf(n)[0]
	if r.Phase != api.PhaseFailed || r.EndReason != api.EndCutOff || !r.Claim.Released {
		t.Fatalf("run %+v", r)
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
		t.Fatalf("attempts %d", a)
	}
}

// A crash after the claim was posted leaves a queued row and a live claim. When
// the ticket is no longer ready, Recover releases by machine and run, and the
// cycle ends the queued row cancelled. A stranger's removal changes nothing.
func TestDriveQueuedRowOfANotReadyTicketIsEnded(t *testing.T) {
	for _, tc := range []struct {
		by      string
		wantEnd bool
	}{{"alice", true}, {"carol", false}} {
		t.Run(tc.by, func(t *testing.T) {
			w := newDriveWorld(t)
			n := w.readyTicket()
			w.succeeds()
			w.crashCycle(w.driver("start.claim_posted"), "start.claim_posted")
			if w.liveClaims(n) != 1 {
				t.Fatalf("setup: live %d", w.liveClaims(n))
			}
			w.e.h.SimulateUnlabelAs(n, githost.LabelReady, w.id(tc.by))
			d2 := w.driver("")
			rec, err := d2.Recover(context.Background())
			if err != nil || rec.OrphanReleases != 1 {
				t.Fatalf("recover %+v %v", rec, err)
			}
			if w.liveClaims(n) != 0 {
				t.Fatalf("Recover must release the claim that has no stored id: %d", w.liveClaims(n))
			}
			rep := w.cycle(d2)
			r := w.runsOf(n)[0]
			if tc.wantEnd {
				if r.Phase != api.PhaseCancelled || len(rep.Ended) != 1 {
					t.Fatalf("run %+v report %+v", r, rep)
				}
			} else if r.Phase != api.PhaseQueued && r.Phase != api.PhaseVerifying {
				t.Fatalf("run %+v", r)
			}
		})
	}
}

// Three cancels in a row: the ticket waits 8 cycles with no claim and no
// release, then is tried again. A start that reaches working clears the count.
func TestDriveRepeatedCancelsStopClaiming(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	cancelling := true
	// The mirror head is moved after each claim. The next gather puts it back.
	d := w.driverWithHook(func(s string) {
		if s == "start.claim_stored" && cancelling {
			head, _ := w.e.mirror.MirrorHead(context.Background())
			if err := w.e.mirror.SetDefaultMirror(context.Background(), w.e.c1, head); err != nil {
				t.Error(err)
			}
		}
	})
	for i := 0; i < 3; i++ {
		rep := w.cycle(d)
		if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled {
			t.Fatalf("cycle %d: %+v", i, rep.Started)
		}
	}
	c0, r0 := w.claims(n)
	if c0 != 3 || r0 < 3 {
		t.Fatalf("claims %d releases %d", c0, r0)
	}
	for i := 0; i < 8; i++ {
		rep := w.cycle(d)
		if rep.Started == nil || rep.Started.Outcome != OutcomeHeld {
			t.Fatalf("waiting cycle %d: %+v", i, rep.Started)
		}
		found := false
		for _, f := range rep.Failures {
			found = found || strings.HasPrefix(f, "start_cancel_loop")
		}
		if !found {
			t.Fatalf("the wait is reported each time: %v", rep.Failures)
		}
	}
	if c, r := w.claims(n); c != c0 || r != r0 {
		t.Fatalf("a waiting ticket must not post: %d %d", c, r)
	}
	held := heldRows(w.runsOf(n))
	if len(held) != 1 || held[0].HeldReason != api.HeldReadFailed {
		t.Fatalf("held %+v", held)
	}
	// The wait is over: it is tried, and cancelled again, and waits longer.
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled {
		t.Fatalf("after the wait: %+v", rep.Started)
	}
	d.mu.Lock()
	if e := d.cancels[n]; e == nil || e.n != 4 || e.skip != 16 {
		t.Fatalf("record %+v", e)
	}
	d.cancels[n].skip = 0
	d.mu.Unlock()
	cancelling = false
	rep = w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("a start that works: %+v %v", rep.Started, rep.Failures)
	}
	d.mu.Lock()
	_, left := d.cancels[n]
	d.mu.Unlock()
	if left {
		t.Fatal("a start that reached working clears the count")
	}
}

// Only the mirror head moves. The host still says the base.
func TestDriveMirrorHeadMovedAloneCancelsTheStart(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	d := w.driverWithHook(func(s string) {
		if s == "start.claim_stored" {
			if err := w.e.mirror.SetDefaultMirror(context.Background(), w.e.c1, w.e.c2); err != nil {
				t.Error(err)
			}
		}
	})
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeCancelled || len(w.fake.Started()) != 0 {
		t.Fatalf("report %+v", rep.Started)
	}
	if r := w.runsOf(n)[0]; r.Phase != api.PhaseCancelled || w.liveClaims(n) != 0 {
		t.Fatalf("run %+v", r)
	}
}
