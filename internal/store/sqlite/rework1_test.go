package sqlite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// --- 1. A held run takes the key once -------------------------------------

func heldRun(id string, ticket int) *api.Run {
	r := newRun(id, ticket)
	r.Phase = api.PhaseHeld
	r.HeldReason = api.HeldKeyBusy
	return r
}

// takeKey is the update a held run makes when it starts: the held reason goes,
// the key comes.
func takeKey(r *api.Run, key string) *api.Run {
	c := *r
	c.Phase, c.HeldReason, c.ConcurrencyKey = api.PhaseWorking, "", key
	st := t0.Add(time.Minute)
	c.StartedAt = &st
	return &c
}

func TestHeldRunTakesTheKeyOnce(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	holder := newRun("holder", 1)
	holder.ConcurrencyKey = "ticket:1"
	if err := s.CreateRun(ctx, holder); err != nil {
		t.Fatal(err)
	}
	w := heldRun("waiter", 1)
	if err := s.CreateRun(ctx, w); err != nil {
		t.Fatal(err)
	}
	// The holder is unfinished: the key is busy, and nothing changed.
	if err := s.UpdateRun(ctx, takeKey(w, "ticket:1")); !errors.Is(err, store.ErrKeyBusy) {
		t.Fatalf("take a busy key: %v, want ErrKeyBusy", err)
	}
	if got, _ := s.GetRun(ctx, "waiter"); got.Phase != api.PhaseHeld || got.ConcurrencyKey != "" {
		t.Errorf("a refused take changed the run: %+v", got)
	}
	// The holder ends: the held run takes the key.
	holder.Phase = api.PhaseCancelled
	if err := s.UpdateRun(ctx, holder); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateRun(ctx, takeKey(w, "ticket:1")); err != nil {
		t.Fatalf("take a free key: %v", err)
	}
	got, _ := s.GetRun(ctx, "waiter")
	if got.ConcurrencyKey != "ticket:1" || got.Phase != api.PhaseWorking {
		t.Fatalf("stored %+v", got)
	}
	// Now it is the holder. Others are busy.
	other := newRun("other", 1)
	other.ConcurrencyKey = "ticket:1"
	if err := s.CreateRun(ctx, other); !errors.Is(err, store.ErrKeyBusy) {
		t.Errorf("after the take: %v", err)
	}
	// A set key never changes and is never cleared.
	for name, key := range map[string]string{"changed": "ticket:2", "cleared": ""} {
		edit := *got
		edit.ConcurrencyKey = key
		if err := s.UpdateRun(ctx, &edit); err == nil {
			t.Errorf("key %s: accepted", name)
		}
	}
	if again, _ := s.GetRun(ctx, "waiter"); again.ConcurrencyKey != "ticket:1" {
		t.Errorf("key is now %q", again.ConcurrencyKey)
	}
}

func TestHeldRunsRaceForTheKey(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	const n = 6
	waiters := make([]*api.Run, n)
	for i := range waiters {
		waiters[i] = heldRun(fmt.Sprintf("w%d", i), 1)
		if err := s.CreateRun(ctx, waiters[i]); err != nil {
			t.Fatal(err)
		}
	}
	errs := make(chan error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, w := range waiters {
		wg.Add(1)
		go func(w *api.Run) {
			defer wg.Done()
			<-start
			errs <- s.UpdateRun(ctx, takeKey(w, "ticket:1"))
		}(w)
	}
	close(start)
	wg.Wait()
	close(errs)
	won, busy := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, store.ErrKeyBusy):
			busy++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if won != 1 || busy != n-1 {
		t.Fatalf("%d won, %d busy; want 1 and %d", won, busy, n-1)
	}
}

// --- 2 and 5. The body must agree with the columns ------------------------

func TestBodyThatDisagreesWithColumnsIsDamaged(t *testing.T) {
	ctx := context.Background()
	host := t0.Add(5 * time.Second)
	tweaks := map[string]string{
		"phase":       "UPDATE runs SET phase = 'verifying' WHERE id = 'x'",
		"ticket":      "UPDATE runs SET ticket = 99 WHERE id = 'x'",
		"goal":        "UPDATE runs SET goal = 1 WHERE id = 'x'",
		"task":        "UPDATE runs SET task = 'review' WHERE id = 'x'",
		"key":         "UPDATE runs SET conc_lock = 'zz' WHERE id = 'x'",
		"held reason": "UPDATE runs SET held_reason = 'cap' WHERE id = 'x'",
		"end reason":  "UPDATE runs SET end_reason = 'deadline' WHERE id = 'x'",
		"cut off":     "UPDATE runs SET cut_off = 1 WHERE id = 'x'",
		"claim open":  "UPDATE runs SET claim_open = 0 WHERE id = 'x'",
		"created":     "UPDATE runs SET created_at = '2020-01-01T00:00:00.000000000Z' WHERE id = 'x'",
		"started":     "UPDATE runs SET started_at = NULL WHERE id = 'x'",
		"finished":    "UPDATE runs SET finished_at = NULL WHERE id = 'x'",
		"worked":      "UPDATE runs SET worked = 0 WHERE id = 'x'",
		"reset flag":  "UPDATE runs SET count_reset = 1 WHERE id = 'x'",
	}
	for name, q := range tweaks {
		t.Run(name, func(t *testing.T) {
			s := openTemp(t)
			r := newRun("x", 1)
			r.ConcurrencyKey = "k"
			r.Claim = &api.RunClaim{Comment: 5}
			r.StartedOnHost = &host
			r.Phase = api.PhaseWorking
			st := t0.Add(time.Minute)
			r.StartedAt = &st
			if err := s.CreateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
			end := t0.Add(2 * time.Minute)
			r.Phase, r.EndReason, r.FinishedAt = api.PhaseFailed, api.EndClaimLost, &end
			if err := s.UpdateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(q); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetRun(ctx, "x"); !errors.Is(err, store.ErrDamaged) {
				t.Errorf("GetRun: %v, want ErrDamaged", err)
			}
			if runs, damaged, _ := s.ListRuns(ctx, store.RunFilter{}); len(runs) != 0 || len(damaged) != 1 {
				t.Errorf("ListRuns: %v, %v", ids(runs), damaged)
			}
			if err := s.UpdateRun(ctx, r); !errors.Is(err, store.ErrDamaged) {
				t.Errorf("UpdateRun: %v, want ErrDamaged", err)
			}
			if err := s.MarkClaimReleased(ctx, "x"); !errors.Is(err, store.ErrDamaged) {
				t.Errorf("MarkClaimReleased: %v, want ErrDamaged", err)
			}
			if n, d, _ := s.CountClaimLost(ctx, 1); len(d) != 1 && name != "ticket" {
				t.Errorf("CountClaimLost = %d, %v: not reported damaged", n, d)
			}
		})
	}
}

func TestFailInterruptedDoesNotTrustTheBody(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	mk := func(id string, phase api.Phase) {
		r := newRun(id, 1)
		r.Phase = phase
		st := t0.Add(time.Minute)
		r.StartedAt = &st
		if err := s.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	mk("good", api.PhaseWorking)
	mk("asfailed", api.PhaseWorking)
	mk("asqueued", api.PhaseVerifying)
	// Column working, body failed. Column verifying, body queued.
	f := newRun("asfailed", 1)
	f.Phase, f.EndReason = api.PhaseFailed, api.EndCutOff
	st := t0.Add(time.Minute)
	f.StartedAt = &st
	fb, _, _ := encodeRun(f)
	q := newRun("asqueued", 1)
	qb, _, _ := encodeRun(q)
	if _, err := s.db.Exec("UPDATE runs SET body = ? WHERE id = 'asfailed'", string(fb)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE runs SET body = ? WHERE id = 'asqueued'", string(qb)); err != nil {
		t.Fatal(err)
	}
	got, err := s.FailInterrupted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.CutOff) != 1 || got.CutOff[0] != "good" || len(got.Resume) != 0 || len(got.Damaged) != 2 {
		t.Fatalf("FailInterrupted = %+v; want good cut off, nothing to resume, two damaged", got)
	}
}

func TestResetFlagNeedsALogLine(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	// A flag set by hand, with no reset in the log: counted, and shown.
	if _, err := s.db.Exec("UPDATE runs SET count_reset = 1 WHERE id = 'a'"); err != nil {
		t.Fatal(err)
	}
	n, d, err := s.CountCutOffs(ctx, 3)
	if err != nil || n != 1 || len(d) != 1 || d[0] != "a" {
		t.Errorf("CountCutOffs = %d, %v, %v; want 1 and [a]", n, d, err)
	}
	// A real reset leaves no damage.
	s2 := openTemp(t)
	endRun(t, s2, "a", 3, api.TaskImplement, api.EndCutOff)
	if _, err := s2.ResetCounts(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if n, d, _ := s2.CountCutOffs(ctx, 3); n != 0 || len(d) != 0 {
		t.Errorf("after a real reset: %d, %v", n, d)
	}
	if _, err := s2.GetRun(ctx, "a"); err != nil {
		t.Errorf("a reset run must still read fine: %v", err)
	}
}

func TestWorkedColumnMustShowAStart(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	r := newRun("w", 3)
	r.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE runs SET worked = 0 WHERE id = 'w'"); err != nil {
		t.Fatal(err)
	}
	if n, d, _ := s.CountAttempts(ctx, 3); len(d) != 1 || d[0] != "w" {
		t.Errorf("CountAttempts = %d, %v; want the id reported", n, d)
	}
	// A start time on the host cannot be carried by a run still queued.
	r2 := newRun("q", 4)
	h := t0.Add(time.Second)
	r2.StartedOnHost = &h
	if err := s.CreateRun(ctx, r2); err == nil {
		t.Error("a queued run with startedOnHost was stored")
	}
}

// --- 3. Subject and prompt hash are set once ------------------------------

func TestSubjectAndPromptHashAreSetOnce(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	rv := newRun("rv", 1)
	rv.Task = api.TaskReview
	rv.Input.Subject = &api.RunSubject{Run: "r_one", Commit: cA, Attempt: 1}
	if err := s.CreateRun(ctx, rv); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*api.Run){
		"subject run":     func(r *api.Run) { r.Input.Subject.Run = "r_two" },
		"subject commit":  func(r *api.Run) { r.Input.Subject.Commit = cB },
		"subject attempt": func(r *api.Run) { r.Input.Subject.Attempt = 2 },
	} {
		edit, _ := s.GetRun(ctx, "rv")
		mut(edit)
		if err := s.UpdateRun(ctx, edit); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if got, _ := s.GetRun(ctx, "rv"); *got.Input.Subject != *rv.Input.Subject {
		t.Errorf("subject is now %+v", got.Input.Subject)
	}
	// The prompt hash goes from empty to a value once, then stays.
	edit, _ := s.GetRun(ctx, "rv")
	edit.Input.PromptHash = "sha256:aaa"
	if err := s.UpdateRun(ctx, edit); err != nil {
		t.Fatalf("empty to a value: %v", err)
	}
	same, _ := s.GetRun(ctx, "rv")
	if err := s.UpdateRun(ctx, same); err != nil {
		t.Errorf("same hash again: %v", err)
	}
	same.Input.PromptHash = "sha256:bbb"
	if err := s.UpdateRun(ctx, same); err == nil {
		t.Error("a prompt hash was changed")
	}
	same.Input.PromptHash = ""
	if err := s.UpdateRun(ctx, same); err == nil {
		t.Error("a prompt hash was cleared")
	}
}

// --- 4. Ending a damaged row ----------------------------------------------

func TestEndDamagedFreesTheKeyAndKeepsTheAttempt(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	r := newRun("bad", 3)
	r.ConcurrencyKey = "ticket:3"
	r.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	corrupt(t, s, "bad")
	next := newRun("next", 3)
	next.ConcurrencyKey = "ticket:3"
	if err := s.CreateRun(ctx, next); !errors.Is(err, store.ErrKeyBusy) {
		t.Fatalf("a damaged run must hold its key: %v", err)
	}
	if err := s.EndDamaged(ctx, "bad"); err != nil {
		t.Fatalf("EndDamaged: %v", err)
	}
	if err := s.CreateRun(ctx, next); err != nil {
		t.Fatalf("the key is not free: %v", err)
	}
	// The attempt still counts, and the row is no longer live damage.
	n, d, _ := s.CountAttempts(ctx, 3)
	if n != 1 || len(d) != 0 {
		t.Errorf("CountAttempts = %d, %v; want 1 and no damage", n, d)
	}
	if runs, damaged, _ := s.ListRuns(ctx, store.RunFilter{Ticket: 3}); len(damaged) != 0 || len(runs) != 1 || runs[0].ID != "next" {
		t.Errorf("ListRuns = %v, %v", ids(runs), damaged)
	}
	if got, _ := s.FailInterrupted(ctx); len(got.Damaged) != 0 {
		t.Errorf("an ended row is not listed again: %+v", got)
	}
	var phase, was, problem, at string
	if err := s.db.QueryRow("SELECT r.phase, d.was_phase, d.problem, d.at FROM runs r JOIN damaged_ends d ON d.run = r.id WHERE r.id = 'bad'").
		Scan(&phase, &was, &problem, &at); err != nil {
		t.Fatalf("no log row: %v", err)
	}
	if phase != "failed" || was != "working" || problem == "" || at == "" {
		t.Errorf("log row: %q %q %q %q", phase, was, problem, at)
	}
	if err := s.EndDamaged(ctx, "bad"); !errors.Is(err, store.ErrBadTransition) {
		t.Errorf("second call: %v, want ErrBadTransition", err)
	}
}

func TestEndDamagedRefusals(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	w := newRun("good", 1)
	w.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	w.StartedAt = &st
	if err := s.CreateRun(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := s.EndDamaged(ctx, "good"); !errors.Is(err, store.ErrNotDamaged) {
		t.Errorf("healthy row: %v", err)
	}
	if got, _ := s.GetRun(ctx, "good"); got.Phase != api.PhaseWorking {
		t.Errorf("a refused call changed the row: %+v", got)
	}
	if err := s.EndDamaged(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown row: %v", err)
	}
	endRun(t, s, "ended", 2, api.TaskImplement, "check_failed")
	corrupt(t, s, "ended")
	if err := s.EndDamaged(ctx, "ended"); !errors.Is(err, store.ErrBadTransition) {
		t.Errorf("ended damaged row: %v", err)
	}
	// A body that disagrees with the columns is damaged too.
	m := newRun("mismatch", 5)
	m.Phase = api.PhaseVerifying
	m.StartedAt = &st
	if err := s.CreateRun(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE runs SET phase = 'publishing' WHERE id = 'mismatch'"); err != nil {
		t.Fatal(err)
	}
	if err := s.EndDamaged(ctx, "mismatch"); err != nil {
		t.Errorf("mismatch row: %v", err)
	}
}

// A row that was ended by EndDamaged stays damaged even if its body and
// columns come to agree. A log line makes it so.
func TestEndedDamagedRowStaysDamaged(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "x", 1, api.TaskImplement, "check_failed")
	if _, err := s.GetRun(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO damaged_ends (run, at, was_phase, problem) VALUES ('x', 'then', 'working', 'test')"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRun(ctx, "x"); !errors.Is(err, store.ErrDamaged) {
		t.Errorf("GetRun: %v, want ErrDamaged", err)
	}
	if n, d, _ := s.CountAttempts(ctx, 1); n != 1 || len(d) != 0 {
		t.Errorf("CountAttempts = %d, %v; want 1 and no live damage", n, d)
	}
}

var _ = strings.Repeat

// --- Round 2 ----------------------------------------------------------------

// A row ended by EndDamaged is counted by its columns, but it is not live
// damage: no list of damaged ids names it.
func TestEndedDamagedRowIsReportedApart(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	r := newRun("bad", 3)
	r.Goal = 40
	r.Phase = api.PhaseWorking
	r.Claim = &api.RunClaim{Comment: 55}
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	endRun(t, s, "cut", 3, api.TaskImplement, api.EndCutOff)
	endRun(t, s, "lost", 3, api.TaskImplement, api.EndClaimLost)
	corrupt(t, s, "bad")
	if _, d, _ := s.CountAttempts(ctx, 3); len(d) != 1 {
		t.Fatalf("live damage must be listed before the repair: %v", d)
	}
	if err := s.EndDamaged(ctx, "bad"); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(context.Context, int) (int, []string, error){
		"CountAttempts": s.CountAttempts, "CountCutOffs": s.CountCutOffs, "CountClaimLost": s.CountClaimLost,
	} {
		if n, d, err := f(ctx, 3); err != nil || len(d) != 0 {
			t.Errorf("%s = %d, %v, %v: an ended row is not live damage", name, n, d, err)
		}
	}
	if n, _, _ := s.CountAttempts(ctx, 3); n != 1 {
		t.Errorf("attempts = %d, want 1 (the ended row, by its columns)", n)
	}
	if n, d, err := s.CountGoalAttempts(ctx, 40, api.TaskImplement); err != nil || n != 1 || len(d) != 0 {
		t.Errorf("CountGoalAttempts = %d, %v, %v", n, d, err)
	}
	if runs, damaged, _ := s.ListRuns(ctx, store.RunFilter{}); len(damaged) != 0 || len(runs) != 2 {
		t.Errorf("ListRuns = %v, %v", ids(runs), damaged)
	}
	if runs, damaged, _ := s.ListUnreleasedClaims(ctx); len(damaged) != 0 || len(runs) != 0 {
		t.Errorf("ListUnreleasedClaims = %v, %v; the ended row belongs in ListEndedDamaged", ids(runs), damaged)
	}
	if got, _ := s.FailInterrupted(ctx); len(got.Damaged) != 0 || len(got.Resume) != 0 {
		t.Errorf("FailInterrupted = %+v", got)
	}
	// GetRun may still say damaged.
	if _, err := s.GetRun(ctx, "bad"); !errors.Is(err, store.ErrDamaged) {
		t.Errorf("GetRun: %v", err)
	}
	list, err := s.ListEndedDamaged(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListEndedDamaged = %+v, %v", list, err)
	}
	e := list[0]
	if e.Run != "bad" || e.Ticket != 3 || e.Goal != 40 || e.Task != api.TaskImplement || e.WasPhase != "working" ||
		e.Problem == "" || e.At.IsZero() || e.ClaimComment != 55 || !e.ClaimOpen {
		t.Errorf("entry = %+v", e)
	}
	// The release is owed, and can be recorded from the columns.
	if err := s.MarkClaimReleased(ctx, "bad"); err != nil {
		t.Fatalf("MarkClaimReleased on an ended damaged row: %v", err)
	}
	if err := s.MarkClaimReleased(ctx, "bad"); err != nil {
		t.Errorf("repeat: %v", err)
	}
	if list, _ := s.ListEndedDamaged(ctx); len(list) != 1 || list[0].ClaimOpen || list[0].ClaimComment != 55 {
		t.Errorf("after the release: %+v", list)
	}
}

func TestMarkClaimReleasedOnAnEndedDamagedRowWithNoClaim(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	r := newRun("bad", 3)
	r.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	corrupt(t, s, "bad")
	if err := s.EndDamaged(ctx, "bad"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkClaimReleased(ctx, "bad"); !errors.Is(err, store.ErrNoClaim) {
		t.Errorf("no claim: %v", err)
	}
}

func TestEndDamagedSetsWorkedFromThePhase(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		phase    api.Phase
		attempts int
	}{{api.PhaseWorking, 1}, {api.PhaseVerifying, 1}, {api.PhasePublishing, 1}, {api.PhaseQueued, 0}, {api.PhaseHeld, 0}} {
		t.Run(string(tc.phase), func(t *testing.T) {
			s := openTemp(t)
			r := newRun("bad", 3)
			r.Phase = tc.phase
			settle(r)
			if tc.attempts == 1 {
				st := t0.Add(time.Minute)
				r.StartedAt = &st
			}
			if err := s.CreateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
			corrupt(t, s, "bad")
			// The column of a row that read wrong is not to be trusted: set
			// it low by hand, as damage would.
			if _, err := s.db.Exec("UPDATE runs SET worked = 0 WHERE id = 'bad'"); err != nil {
				t.Fatal(err)
			}
			if err := s.EndDamaged(ctx, "bad"); err != nil {
				t.Fatal(err)
			}
			if n, d, _ := s.CountAttempts(ctx, 3); n != tc.attempts || len(d) != 0 {
				t.Errorf("attempts = %d, %v; want %d", n, d, tc.attempts)
			}
		})
	}
}
