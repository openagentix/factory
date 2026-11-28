package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

const (
	cA = "0123456789abcdef0123456789abcdef01234567"
	cB = "fedcba9876543210fedcba9876543210fedcba98"
)

// endRun makes a run that has ended with the given reason.
func endRun(t *testing.T, s *Store, id string, ticket int, task, reason string) *api.Run {
	t.Helper()
	ctx := context.Background()
	r := newRun(id, ticket)
	r.Task = task
	r.Phase = api.PhaseWorking
	start := t0.Add(time.Minute)
	r.StartedAt = &start
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	end := t0.Add(2 * time.Minute)
	r.Phase, r.EndReason, r.FinishedAt = api.PhaseFailed, reason, &end
	if err := s.UpdateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestKeyIsUniqueForUnfinishedRuns(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	a := newRun("a", 1)
	a.ConcurrencyKey = "ticket:1"
	if err := s.CreateRun(ctx, a); err != nil {
		t.Fatal(err)
	}
	b := newRun("b", 1)
	b.ConcurrencyKey = "ticket:1"
	err := s.CreateRun(ctx, b)
	if !errors.Is(err, store.ErrKeyBusy) || errors.Is(err, store.ErrExists) {
		t.Fatalf("second run with the key: %v, want ErrKeyBusy only", err)
	}
	if _, err := s.GetRun(ctx, "b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the refused run was stored: %v", err)
	}
	// The same id is still ErrExists, not ErrKeyBusy.
	dup := *a
	dup.ConcurrencyKey = ""
	if err := s.CreateRun(ctx, &dup); !errors.Is(err, store.ErrExists) || errors.Is(err, store.ErrKeyBusy) {
		t.Errorf("same id: %v, want ErrExists only", err)
	}
	// Other keys and empty keys hold nothing.
	for i, key := range []string{"ticket:2", "", ""} {
		r := newRun(fmt.Sprintf("o%d", i), 2)
		r.ConcurrencyKey = key
		if err := s.CreateRun(ctx, r); err != nil {
			t.Errorf("key %q: %v", key, err)
		}
	}
	// A key is free once its run has ended, whatever way.
	for _, phase := range []api.Phase{api.PhaseCancelled, api.PhaseFailed} {
		a.Phase = phase
		settle(a)
		if err := s.UpdateRun(ctx, a); err != nil {
			t.Fatal(err)
		}
		c := newRun("c-"+string(phase), 1)
		c.ConcurrencyKey = "ticket:1"
		if err := s.CreateRun(ctx, c); err != nil {
			t.Fatalf("after %s: %v", phase, err)
		}
		c.Phase = api.PhaseCancelled
		if err := s.UpdateRun(ctx, c); err != nil {
			t.Fatal(err)
		}
		a = newRun("a2", 1) // the next round ends another run
		a.ConcurrencyKey = "ticket:1"
		if phase == api.PhaseCancelled {
			if err := s.CreateRun(ctx, a); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestKeyHeldByQueuedHeldAndWorkingRuns(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []api.Phase{api.PhaseQueued, api.PhaseHeld, api.PhaseWorking, api.PhaseVerifying, api.PhasePublishing} {
		s := openTemp(t)
		a := newRun("a", 1)
		a.Phase, a.ConcurrencyKey = phase, "k"
		settle(a)
		if err := s.CreateRun(ctx, a); err != nil {
			t.Fatal(err)
		}
		b := newRun("b", 1)
		b.ConcurrencyKey = "k"
		if err := s.CreateRun(ctx, b); !errors.Is(err, store.ErrKeyBusy) {
			t.Errorf("%s holds the key, got %v", phase, err)
		}
	}
}

func TestKeyRaceUnderRace(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := newRun(fmt.Sprintf("race%d", i), 9)
			r.ConcurrencyKey = "ticket:9"
			<-start
			errs <- s.CreateRun(ctx, r)
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	ok, busy := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, store.ErrKeyBusy):
			busy++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 || busy != n-1 {
		t.Fatalf("%d runs got the key, %d were busy; want 1 and %d", ok, busy, n-1)
	}
	runs, _, _ := s.ListRuns(ctx, store.RunFilter{Ticket: 9})
	if len(runs) != 1 {
		t.Errorf("%d rows stored, want 1", len(runs))
	}
}

func TestNewFieldsRoundTripAndAreKept(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	host := t0.Add(3 * time.Second)
	r := newRun("r1", 1)
	r.ConcurrencyKey = "ticket:1"
	r.Claim = &api.RunClaim{Comment: 55}
	r.Input.Base = cA
	r.Phase = api.PhaseWorking
	r.StartedOnHost = &host
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(ctx, "r1")
	if err != nil || !reflect.DeepEqual(got, r) {
		t.Fatalf("GetRun = %+v, %v; want %+v", got, err, r)
	}
	rv := newRun("rv", 1)
	rv.Task = api.TaskReview
	rv.Input.Subject = &api.RunSubject{Run: "r1", Commit: cB, Attempt: 2}
	if err := s.CreateRun(ctx, rv); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetRun(ctx, "rv"); !reflect.DeepEqual(got.Input.Subject, rv.Input.Subject) {
		t.Errorf("subject = %+v", got.Input.Subject)
	}
	// A run that fails validation is not stored.
	bad := newRun("bad", 1)
	bad.Phase = api.PhaseFailed
	if err := s.CreateRun(ctx, bad); err == nil {
		t.Error("a failed run with no end reason was stored")
	}
}

func TestOnceSetFieldsCannotChange(t *testing.T) {
	ctx := context.Background()
	host := t0.Add(3 * time.Second)
	tests := []struct {
		name   string
		mutate func(*api.Run)
	}{
		{"key", func(r *api.Run) { r.ConcurrencyKey = "other" }},
		{"key removed", func(r *api.Run) { r.ConcurrencyKey = "" }},
		{"base", func(r *api.Run) { r.Input.Base = cB }},
		{"base removed", func(r *api.Run) { r.Input.Base = "" }},
		{"host time", func(r *api.Run) { x := host.Add(time.Second); r.StartedOnHost = &x }},
		{"host time removed", func(r *api.Run) { r.StartedOnHost = nil }},
		{"claim removed", func(r *api.Run) { r.Claim = nil }},
		{"claim comment", func(r *api.Run) { r.Claim.Comment = 56 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := openTemp(t)
			r := newRun("r1", 1)
			r.Phase = api.PhaseWorking
			r.ConcurrencyKey, r.Input.Base, r.StartedOnHost = "k", cA, &host
			r.Claim = &api.RunClaim{Comment: 55}
			if err := s.CreateRun(ctx, r); err != nil {
				t.Fatal(err)
			}
			edit, _ := s.GetRun(ctx, "r1")
			tc.mutate(edit)
			if err := s.UpdateRun(ctx, edit); err == nil {
				t.Fatal("the change was accepted")
			}
			if got, _ := s.GetRun(ctx, "r1"); !reflect.DeepEqual(got, r) {
				t.Errorf("run changed: %+v", got)
			}
		})
	}
	// A release is recorded, and never taken back.
	s := openTemp(t)
	r := newRun("r1", 1)
	r.Claim = &api.RunClaim{Comment: 55}
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Claim.Released = true
	if err := s.UpdateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Claim.Released = false
	if err := s.UpdateRun(ctx, r); err == nil {
		t.Error("a release was taken back")
	}
}

func TestCountsFollowTheEndReason(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	// Every reason, one run each, all on ticket 3.
	for i, reason := range []string{"check_failed", "no_change", api.EndNoProcess, api.EndCutOff, api.EndCutOff, api.EndClaimLost, api.EndGoalNotApproved} {
		endRun(t, s, fmt.Sprintf("e%d", i), 3, api.TaskImplement, reason)
	}
	// A review run that was cut off counts as a cut-off, not as an attempt.
	rv := newRun("rv", 3)
	rv.Task = api.TaskReview
	rv.Input.Subject = &api.RunSubject{Run: "e0", Commit: cA, Attempt: 1}
	rv.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	rv.StartedAt = &st
	if err := s.CreateRun(ctx, rv); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FailInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(name string, f func(context.Context, int) (int, []string, error), want int) {
		t.Helper()
		got, damaged, err := f(ctx, 3)
		if err != nil || len(damaged) != 0 || got != want {
			t.Errorf("%s = %d, %v, %v; want %d", name, got, damaged, err, want)
		}
	}
	check("CountAttempts", s.CountAttempts, 3) // check_failed, no_change, no_process
	check("CountCutOffs", s.CountCutOffs, 3)
	check("CountClaimLost", s.CountClaimLost, 1)
}

func TestCountAttemptsUsesNoProcess(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndNoProcess)
	endRun(t, s, "b", 3, api.TaskImplement, api.EndCutOff)
	endRun(t, s, "c", 3, api.TaskFixCI, api.EndClaimLost)
	endRun(t, s, "d", 3, api.TaskImplement, api.EndGoalNotApproved)
	endRun(t, s, "e", 3, api.TaskFixCI, "deadline")
	if n, _, _ := s.CountAttempts(ctx, 3); n != 2 {
		t.Errorf("attempts = %d, want 2 (no_process and deadline)", n)
	}
}

func TestResetCountsNeverTouchesAttempts(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	endRun(t, s, "b", 3, api.TaskImplement, api.EndCutOff)
	endRun(t, s, "c", 3, api.TaskImplement, api.EndClaimLost)
	endRun(t, s, "d", 3, api.TaskImplement, "check_failed")
	endRun(t, s, "o", 4, api.TaskImplement, api.EndCutOff) // another ticket
	attemptsBefore, _, _ := s.CountAttempts(ctx, 3)
	n, err := s.ResetCounts(ctx, 3)
	if err != nil || n != 3 {
		t.Fatalf("ResetCounts = %d, %v; want 3", n, err)
	}
	if c, _, _ := s.CountCutOffs(ctx, 3); c != 0 {
		t.Errorf("cut-offs after reset = %d", c)
	}
	if c, _, _ := s.CountClaimLost(ctx, 3); c != 0 {
		t.Errorf("claim lost after reset = %d", c)
	}
	if a, _, _ := s.CountAttempts(ctx, 3); a != attemptsBefore || a != 1 {
		t.Errorf("attempts changed: %d, was %d", a, attemptsBefore)
	}
	if c, _, _ := s.CountCutOffs(ctx, 4); c != 1 {
		t.Errorf("another ticket was reset: %d", c)
	}
	// New cut-offs after the reset count again.
	endRun(t, s, "e", 3, api.TaskImplement, api.EndCutOff)
	if c, _, _ := s.CountCutOffs(ctx, 3); c != 1 {
		t.Errorf("cut-offs after a new one = %d, want 1", c)
	}
	// The run records are not rewritten by a reset.
	if r, _ := s.GetRun(ctx, "a"); r.EndReason != api.EndCutOff {
		t.Errorf("a reset rewrote the record: %+v", r)
	}
	if _, err := s.ResetCounts(ctx, 0); err == nil {
		t.Error("reset of ticket 0 was accepted")
	}
}

func TestCountGoalAttempts(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	add := func(id string, goal int, task, reason string) {
		r := newRun(id, 0)
		r.Goal, r.Task = goal, task
		r.Phase = api.PhaseWorking
		st := t0.Add(time.Minute)
		r.StartedAt = &st
		if err := s.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		end := t0.Add(2 * time.Minute)
		r.Phase, r.EndReason, r.FinishedAt = api.PhaseFailed, reason, &end
		if err := s.UpdateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	add("a1", 40, api.TaskAcceptance, "check_failed")
	add("a2", 40, api.TaskAcceptance, api.EndNoProcess)
	add("a3", 40, api.TaskAcceptance, api.EndCutOff)
	add("a4", 40, api.TaskAcceptance, api.EndClaimLost)
	add("a5", 40, api.TaskAcceptance, api.EndGoalNotApproved)
	add("i1", 40, api.TaskImplement, "check_failed")
	add("z1", 41, api.TaskAcceptance, "check_failed")
	if n, d, err := s.CountGoalAttempts(ctx, 40, api.TaskAcceptance); err != nil || len(d) != 0 || n != 2 {
		t.Errorf("CountGoalAttempts = %d, %v, %v; want 2", n, d, err)
	}
	if n, _, _ := s.CountGoalAttempts(ctx, 42, api.TaskAcceptance); n != 0 {
		t.Errorf("unknown goal = %d", n)
	}
	if _, _, err := s.CountGoalAttempts(ctx, 0, api.TaskAcceptance); err == nil {
		t.Error("goal 0 was accepted")
	}
	if _, _, err := s.CountGoalAttempts(ctx, 40, ""); err == nil {
		t.Error("an empty task was accepted")
	}
}

// A damaged row is counted by its columns and its id is returned, so a count
// is never silently lower.
func TestCountsShowDamagedRows(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "good", 3, api.TaskImplement, "check_failed")
	endRun(t, s, "cut", 3, api.TaskImplement, api.EndCutOff)
	endRun(t, s, "lost", 3, api.TaskImplement, api.EndClaimLost)
	corrupt(t, s, "good")
	corrupt(t, s, "cut")
	if _, err := s.db.Exec("UPDATE runs SET body = 'not json' WHERE id = 'lost'"); err != nil {
		t.Fatal(err)
	}
	if n, d, err := s.CountAttempts(ctx, 3); err != nil || n != 1 || !reflect.DeepEqual(d, []string{"cut", "good", "lost"}) && len(d) != 3 {
		t.Errorf("CountAttempts = %d, %v, %v", n, d, err)
	}
	if n, d, _ := s.CountCutOffs(ctx, 3); n != 1 || len(d) != 3 {
		t.Errorf("CountCutOffs = %d, %v", n, d)
	}
	if n, d, _ := s.CountClaimLost(ctx, 3); n != 1 || len(d) != 3 {
		t.Errorf("CountClaimLost = %d, %v", n, d)
	}
	// A body that is valid but says something else than its columns is damaged.
	s2 := openTemp(t)
	endRun(t, s2, "x", 3, api.TaskImplement, api.EndCutOff)
	r, _ := s2.GetRun(ctx, "x")
	r.EndReason = "check_failed"
	body, _ := json.Marshal(r)
	if _, err := s2.db.Exec("UPDATE runs SET body = ? WHERE id = 'x'", string(body)); err != nil {
		t.Fatal(err)
	}
	if n, d, _ := s2.CountCutOffs(ctx, 3); n != 1 || !reflect.DeepEqual(d, []string{"x"}) {
		t.Errorf("a body that disagrees with its columns: %d, %v", n, d)
	}
	// A clean ticket reports no damage.
	if _, d, _ := s2.CountAttempts(ctx, 99); len(d) != 0 {
		t.Errorf("damaged = %v", d)
	}
}

func TestMarkClaimReleasedOnAnEndedRun(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	r := endRunWithClaim(t, s, "a", 55)
	s2 := newRun("noclaim", 2)
	if err := s.CreateRun(ctx, s2); err != nil {
		t.Fatal(err)
	}
	live := newRun("live", 3)
	live.Claim = &api.RunClaim{Comment: 7}
	if err := s.CreateRun(ctx, live); err != nil {
		t.Fatal(err)
	}
	runs, damaged, err := s.ListUnreleasedClaims(ctx)
	if err != nil || len(damaged) != 0 || len(runs) != 1 || runs[0].ID != "a" {
		t.Fatalf("ListUnreleasedClaims = %v, %v, %v; want only the ended run a", ids(runs), damaged, err)
	}
	if err := s.MarkClaimReleased(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetRun(ctx, "a")
	want := *r
	want.Claim = &api.RunClaim{Comment: 55, Released: true}
	if !reflect.DeepEqual(got, &want) {
		t.Errorf("only claim.released may change:\n got %+v\nwant %+v", got, &want)
	}
	if runs, _, _ := s.ListUnreleasedClaims(ctx); len(runs) != 0 {
		t.Errorf("still listed: %v", ids(runs))
	}
	if err := s.MarkClaimReleased(ctx, "a"); err != nil {
		t.Errorf("repeat: %v", err)
	}
	if err := s.MarkClaimReleased(ctx, "noclaim"); !errors.Is(err, store.ErrNoClaim) {
		t.Errorf("no claim: %v", err)
	}
	if err := s.MarkClaimReleased(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	// UpdateRun still refuses every change of an ended run.
	edit := *got
	edit.Outputs.Branch = "rewritten"
	if err := s.UpdateRun(ctx, &edit); !errors.Is(err, store.ErrBadTransition) {
		t.Errorf("UpdateRun of an ended run: %v", err)
	}
	// A damaged ended run with an open claim is listed as damaged.
	endRunWithClaim(t, s, "d", 56)
	corrupt(t, s, "d")
	if runs, damaged, _ := s.ListUnreleasedClaims(ctx); len(runs) != 0 || !reflect.DeepEqual(damaged, []string{"d"}) {
		t.Errorf("ListUnreleasedClaims = %v, %v", ids(runs), damaged)
	}
}

func endRunWithClaim(t *testing.T, s *Store, id string, comment int64) *api.Run {
	t.Helper()
	ctx := context.Background()
	r := newRun(id, 1)
	r.Claim = &api.RunClaim{Comment: comment}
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
	return r
}

func TestFailInterruptedClaimStaysFindable(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	r := newRun("w", 1)
	r.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	r.Claim = &api.RunClaim{Comment: 9}
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FailInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _, _ := s.ListUnreleasedClaims(ctx)
	if len(runs) != 1 || runs[0].ID != "w" || runs[0].EndReason != api.EndCutOff {
		t.Errorf("cut-off run with a claim: %v", ids(runs))
	}
}

func TestSteps(t *testing.T) {
	ctx := context.Background()
	path := tempPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	r := newRun("r1", 1)
	r.Phase = api.PhasePublishing
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	plan := []store.PlannedStep{{Slot: "push", Kind: store.StepPush}, {Slot: "pr", Kind: store.StepPullRequest}, {Slot: "note", Kind: store.StepComment}, {Slot: "ready", Kind: store.StepLabel}}
	if err := s.PlanSteps(ctx, "r1", plan); err != nil {
		t.Fatal(err)
	}
	if err := s.PlanSteps(ctx, "r1", plan); err != nil {
		t.Errorf("planning the same list again: %v", err)
	}
	if err := s.PlanSteps(ctx, "r1", plan[:3]); !errors.Is(err, store.ErrStepConflict) {
		t.Errorf("a shorter list: %v", err)
	}
	other := append([]store.PlannedStep{}, plan...)
	other[1].Kind = store.StepComment
	if err := s.PlanSteps(ctx, "r1", other); !errors.Is(err, store.ErrStepConflict) {
		t.Errorf("another kind: %v", err)
	}
	other = append([]store.PlannedStep{}, plan...)
	other[0], other[1] = other[1], other[0]
	if err := s.PlanSteps(ctx, "r1", other); !errors.Is(err, store.ErrStepConflict) {
		t.Errorf("another order: %v", err)
	}
	// Done needs a host reference.
	for _, ref := range []string{"", " ", "a b", "x\n", strings.Repeat("r", 201), "‮1"} {
		if err := s.MarkStepDone(ctx, "r1", "push", ref); !errors.Is(err, store.ErrBadStep) {
			t.Errorf("host ref %q: %v", ref, err)
		}
	}
	if err := s.MarkStepDone(ctx, "nope", "push", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	if err := s.MarkStepDone(ctx, "r1", "nope", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown slot: %v", err)
	}
	if err := s.MarkStepDone(ctx, "r1", "pr", "#7"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkStepDone(ctx, "r1", "pr", "#7"); err != nil {
		t.Errorf("same ref again: %v", err)
	}
	if err := s.MarkStepDone(ctx, "r1", "pr", "#8"); !errors.Is(err, store.ErrStepConflict) {
		t.Errorf("another ref: %v", err)
	}
	// Planning again after a step is done changes nothing.
	if err := s.PlanSteps(ctx, "r1", plan); err != nil {
		t.Errorf("re-plan after done: %v", err)
	}
	// Steps survive close and reopen, in order.
	s.Close()
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.ListSteps(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	step := func(slot string, kind store.StepKind, state store.StepState, ref string, ord int) store.PublishStep {
		return store.PublishStep{Run: "r1", Slot: slot, Kind: kind, State: state, HostRef: ref, Order: ord}
	}
	want := []store.PublishStep{
		step("push", store.StepPush, store.StepPlanned, "", 1),
		step("pr", store.StepPullRequest, store.StepDone, "#7", 2),
		step("note", store.StepComment, store.StepPlanned, "", 3),
		step("ready", store.StepLabel, store.StepPlanned, "", 4),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps after reopen:\n got %+v\nwant %+v", got, want)
	}
	if _, err := s.ListSteps(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
}

func TestPlanStepsRefusals(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	live := newRun("live", 1)
	if err := s.CreateRun(ctx, live); err != nil {
		t.Fatal(err)
	}
	ended := endRun(t, s, "ended", 2, api.TaskImplement, "check_failed")
	ok := []store.PlannedStep{{Slot: "push", Kind: store.StepPush}}
	tests := []struct {
		name  string
		run   string
		steps []store.PlannedStep
		want  error
	}{
		{"unknown run", "nope", ok, store.ErrNotFound},
		{"no steps", "live", nil, store.ErrBadStep},
		{"too many", "live", make([]store.PlannedStep, 33), store.ErrBadStep},
		{"bad kind", "live", []store.PlannedStep{{Slot: "a", Kind: "email"}}, store.ErrBadStep},
		{"empty slot", "live", []store.PlannedStep{{Slot: "", Kind: store.StepPush}}, store.ErrBadStep},
		{"slot with a dot", "live", []store.PlannedStep{{Slot: "a.b", Kind: store.StepPush}}, store.ErrBadStep},
		{"slot too long", "live", []store.PlannedStep{{Slot: strings.Repeat("s", 33), Kind: store.StepPush}}, store.ErrBadStep},
		{"slot twice", "live", []store.PlannedStep{{Slot: "a", Kind: store.StepPush}, {Slot: "a", Kind: store.StepLabel}}, store.ErrBadStep},
		{"ended run", ended.ID, ok, store.ErrBadStep},
	}
	for _, tc := range tests {
		if err := s.PlanSteps(ctx, tc.run, tc.steps); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if got, _ := s.ListSteps(ctx, "live"); len(got) != 0 {
		t.Errorf("a refused plan left steps: %v", got)
	}
	// A step can be recorded done after its run ended.
	if err := s.PlanSteps(ctx, "live", ok); err != nil {
		t.Fatal(err)
	}
	live.Phase = api.PhaseCancelled
	if err := s.UpdateRun(ctx, live); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkStepDone(ctx, "live", "push", "factory/live"); err != nil {
		t.Errorf("done after the run ended: %v", err)
	}
}

// The database itself refuses a done step with no reference.
func TestDatabaseRefusesDoneWithoutReference(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.CreateRun(ctx, newRun("r1", 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.PlanSteps(ctx, "r1", []store.PlannedStep{{Slot: "a", Kind: store.StepPush}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE publish_steps SET state = 'done' WHERE run = 'r1'"); err == nil {
		t.Error("a done step with an empty reference was stored")
	}
	if _, err := s.db.Exec("INSERT INTO publish_steps (run, slot, ord, kind, state) VALUES ('ghost', 'a', 1, 'push', 'planned')"); err == nil {
		t.Error("a step of an unknown run was stored")
	}
}

// A step slot must be accepted by the run marker rule of the git host.
func TestSlotsMatchTheMarkerRule(t *testing.T) {
	for _, slot := range []string{"push", "a-b_c", strings.Repeat("s", 32), "a.b", "", strings.Repeat("s", 33), "a b", "a/b", "é"} {
		want := githost.MarkerIDBelongsToRun("run1."+slot, "run1")
		if got := slotRE.MatchString(slot); got != want {
			t.Errorf("slot %q: store says %v, marker rule says %v", slot, got, want)
		}
	}
}

func TestAcceptanceSource(t *testing.T) {
	ctx := context.Background()
	path := tempPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetAcceptanceSource(ctx, 40); !errors.Is(err, store.ErrNotFound) || got != (store.AcceptanceSource{}) {
		t.Fatalf("missing source = %+v, %v; want ErrNotFound", got, err)
	}
	run := newRun("acc1", 0)
	run.Goal, run.Task = 40, api.TaskAcceptance
	if err := s.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	other := newRun("other", 0)
	other.Goal = 41
	if err := s.CreateRun(ctx, other); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"short commit":  func() error { return s.SetAcceptanceSource(ctx, 40, "abc", "acc1") },
		"empty commit":  func() error { return s.SetAcceptanceSource(ctx, 40, "", "acc1") },
		"upper commit":  func() error { return s.SetAcceptanceSource(ctx, 40, strings.ToUpper(cA), "acc1") },
		"goal zero":     func() error { return s.SetAcceptanceSource(ctx, 0, cA, "acc1") },
		"unknown run":   func() error { return s.SetAcceptanceSource(ctx, 40, cA, "nope") },
		"run of a goal": func() error { return s.SetAcceptanceSource(ctx, 40, cA, "other") },
	} {
		if err := call(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := s.GetAcceptanceSource(ctx, 40); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused set left a row: %v", err)
	}
	if err := s.SetAcceptanceSource(ctx, 40, cA, "acc1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAcceptanceSource(ctx, 40, cB, "acc1"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetAcceptanceSource(ctx, 40)
	if want := (store.AcceptanceSource{Goal: 40, Commit: cB, Run: "acc1"}); err != nil || got != want {
		t.Errorf("source = %+v, %v; want %+v", got, err, want)
	}
	if _, err := s.GetAcceptanceSource(ctx, 41); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("another goal: %v", err)
	}
	// A damaged row is an error, never a zero value.
	if _, err := s.db.Exec("UPDATE acceptance_sources SET commit_id = ? WHERE goal = 40", strings.Repeat("Z", 40)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetAcceptanceSource(ctx, 40); err == nil || got != (store.AcceptanceSource{}) {
		t.Errorf("damaged source = %+v, %v", got, err)
	}
}

func TestDamagedLevelIsAnError(t *testing.T) {
	ctx := context.Background()
	for name, v := range map[string]string{"too high": "9", "negative": "-1", "text": "'x'", "real": "1.5", "blob": "x'00'"} {
		t.Run(name, func(t *testing.T) {
			s := openTemp(t)
			if _, err := s.db.Exec("INSERT INTO dial_levels (task, level) VALUES ('implement', " + v + ")"); err != nil {
				t.Fatal(err)
			}
			got, set, err := s.GetLevel(ctx, "implement")
			if !errors.Is(err, store.ErrDamagedLevel) || set || got != api.LevelOff {
				t.Errorf("GetLevel = %v, %v, %v; want off, false, ErrDamagedLevel", got, set, err)
			}
			// SetLevel repairs it.
			if err := s.SetLevel(ctx, "implement", api.LevelGuided, api.LevelAutopilot); err != nil {
				t.Fatal(err)
			}
			if got, set, err := s.GetLevel(ctx, "implement"); err != nil || !set || got != api.LevelGuided {
				t.Errorf("after repair: %v, %v, %v", got, set, err)
			}
		})
	}
}

// oldDB builds a database from the old migrations, with old rows, and returns
// its path. Rows are written by raw SQL, as the old program wrote them.
func oldDB(t *testing.T) string {
	t.Helper()
	path := tempPath(t)
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, m := range migrations[:2] {
		if _, err := db.Exec(m.sql); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id string, ticket int, phase api.Phase, worked, cutOff int, mutate func(*api.Run)) {
		r := newRun(id, ticket)
		r.Phase = phase
		if worked == 1 {
			st := t0.Add(time.Minute)
			r.StartedAt = &st
		}
		if mutate != nil {
			mutate(r)
		}
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var started any
		if r.StartedAt != nil {
			started = formatTime(*r.StartedAt)
		}
		if _, err := db.Exec(`INSERT INTO runs (id, task, ticket, goal, phase, created_at, started_at, finished_at, worked, cut_off, body)
			VALUES (?, ?, ?, 40, ?, '2026-11-26T10:00:00.000000000Z', ?, NULL, ?, ?, ?)`,
			id, r.Task, ticket, string(phase), started, worked, cutOff, string(body)); err != nil {
			t.Fatal(err)
		}
	}
	add("q", 1, api.PhaseQueued, 0, 0, nil)
	add("w", 1, api.PhaseWorking, 1, 0, nil)
	add("cut", 1, api.PhaseFailed, 1, 1, nil)
	add("cut2", 1, api.PhaseFailed, 1, 1, nil)
	add("fail", 1, api.PhaseFailed, 1, 0, nil)
	add("failq", 1, api.PhaseFailed, 0, 0, nil)
	add("held", 2, api.PhaseHeld, 0, 0, nil)
	add("ok", 2, api.PhaseSucceeded, 1, 0, nil)
	add("review", 2, api.PhaseSucceeded, 1, 0, func(r *api.Run) { r.Task = api.TaskReview })
	if _, err := db.Exec(`INSERT INTO runs (id, task, ticket, goal, phase, created_at, worked, cut_off, body)
		VALUES ('junk', 'implement', 1, 40, 'failed', '2026-11-26T10:00:00.000000000Z', 1, 1, 'not json at all'),
		       ('arr', 'implement', 1, 40, 'failed', '2026-11-26T10:00:00.000000000Z', 1, 0, '[1,2]'),
		       ('empty', 'implement', 5, 40, 'held', '2026-11-26T10:00:00.000000000Z', 0, 0, '{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO dial_levels (task, level) VALUES ('implement', 2)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOldDatabaseOpensAndMigrates(t *testing.T) {
	ctx := context.Background()
	path := oldDB(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open of an old database: %v", err)
	}
	defer s.Close()
	if v := userVersion(t, path); v != latestVersion || latestVersion < 3 {
		t.Errorf("user_version = %d, latest %d", v, latestVersion)
	}
	runs, damaged, err := s.ListRuns(ctx, store.RunFilter{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*api.Run{}
	for _, r := range runs {
		byID[r.ID] = r
	}
	for id, want := range map[string]string{"cut": api.EndCutOff, "cut2": api.EndCutOff, "fail": "bad_result", "failq": "bad_result"} {
		if r := byID[id]; r == nil || r.Phase != api.PhaseFailed || r.EndReason != want {
			t.Errorf("%s after migration = %+v, want end reason %s", id, r, want)
		}
	}
	if r := byID["held"]; r == nil || r.HeldReason != api.HeldReadFailed {
		t.Errorf("held after migration = %+v", r)
	}
	for _, id := range []string{"q", "w", "ok"} {
		if byID[id] == nil {
			t.Errorf("%s lost or damaged", id)
		}
	}
	// Rows that were already damaged stay damaged and are listed. The
	// old review row has no subject, so it cannot be read either.
	for _, id := range []string{"junk", "arr", "empty", "review"} {
		found := false
		for _, d := range damaged {
			found = found || d == id
		}
		if !found {
			t.Errorf("%s should be listed as damaged, got %v", id, damaged)
		}
	}
	// The cut-off marker maps onto the end reason in counts.
	if n, d, err := s.CountCutOffs(ctx, 1); err != nil || n != 3 || len(d) == 0 { // cut, cut2, junk
		t.Errorf("CountCutOffs = %d, %v, %v; want 3 and the damaged ids", n, d, err)
	}
	// Attempts: w, fail, arr (damaged, worked) count. cut, cut2, junk do not. failq did not work.
	if n, _, _ := s.CountAttempts(ctx, 1); n != 3 {
		t.Errorf("CountAttempts = %d, want 3", n)
	}
	// The old level row is still read, and a missing one is not a level.
	if lv, set, err := s.GetLevel(ctx, "implement"); err != nil || !set || lv != 2 {
		t.Errorf("old level = %v, %v, %v", lv, set, err)
	}
	if _, set, _ := s.GetLevel(ctx, "review"); set {
		t.Error("a missing level reads as set")
	}
	// An old run can go on: update a queued row, and the key rule works.
	q := byID["q"]
	q.ConcurrencyKey = "" // a key cannot be added later
	q.Phase = api.PhaseWorking
	if err := s.UpdateRun(ctx, q); err != nil {
		t.Errorf("update of an old row: %v", err)
	}
	k := newRun("newk", 8)
	k.ConcurrencyKey = "k"
	if err := s.CreateRun(ctx, k); err != nil {
		t.Fatal(err)
	}
	k2 := newRun("newk2", 8)
	k2.ConcurrencyKey = "k"
	if err := s.CreateRun(ctx, k2); !errors.Is(err, store.ErrKeyBusy) {
		t.Errorf("key rule after migration: %v", err)
	}
	// The next open does not migrate again.
	s.Close()
	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
}

func TestMigratedCutOffRunsStayCutOffAfterFailInterrupted(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, oldDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.FailInterrupted(ctx)
	if err != nil || !reflect.DeepEqual(got.CutOff, []string{"w"}) {
		t.Fatalf("FailInterrupted = %+v, %v", got, err)
	}
	if n, _, _ := s.CountCutOffs(ctx, 1); n != 4 {
		t.Errorf("cut-offs = %d, want 4", n)
	}
}
