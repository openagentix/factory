package orchestrator

import (
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
)

func actionsOf[T Action](r Result) []T {
	var out []T
	for _, a := range r.Actions {
		if x, ok := a.(T); ok {
			out = append(out, x)
		}
	}
	return out
}

// 1. A question that was never answered.
func TestUnansweredQuestionPutsTheLabelBack(t *testing.T) {
	q := QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, Answers: 0}
	mk := func(q QuestionState, removal int64) Snapshot {
		tk := goodTicket(42)
		tk.Question = Ok(q)
		tk.LatestRemoval = removal
		return good(tk)
	}
	t.Run("label removed, no answer, first time", func(t *testing.T) {
		r := Plan(mk(q, 50))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("%+v", r)
		}
		pb := actionsOf[PutBackNeedsHuman](r)
		if len(pb) != 1 || !pb[0].PostComment || pb[0].Question != 900 || pb[0].Removal != 50 || pb[0].Run != rid || pb[0].Attempt != 2 {
			t.Fatalf("%+v", pb)
		}
		if pb[0].Key() != "put_back/42/50/label+comment" {
			t.Fatalf("key %q", pb[0].Key())
		}
	})
	t.Run("same removal already has its comment", func(t *testing.T) {
		q2 := q
		q2.PutBackFor = 50
		pb := actionsOf[PutBackNeedsHuman](Plan(mk(q2, 50)))
		if len(pb) != 1 || pb[0].PostComment || pb[0].Key() != "put_back/42/50/label" {
			t.Fatalf("%+v", pb)
		}
	})
	t.Run("a later removal is a new decision", func(t *testing.T) {
		q2 := q
		q2.PutBackFor = 50
		pb := actionsOf[PutBackNeedsHuman](Plan(mk(q2, 60)))
		if len(pb) != 1 || !pb[0].PostComment || pb[0].Key() != "put_back/42/60/label+comment" {
			t.Fatalf("%+v", pb)
		}
	})
	t.Run("no removal on record: label only", func(t *testing.T) {
		pb := actionsOf[PutBackNeedsHuman](Plan(mk(q, 0)))
		if len(pb) != 1 || pb[0].PostComment {
			t.Fatalf("%+v", pb)
		}
	})
	t.Run("label is on: nothing to put back", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Question = Ok(q)
		tk.NeedsHuman = true
		r := Plan(good(tk))
		if len(actionsOf[PutBackNeedsHuman](r)) != 0 || heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("an answer counts: the ticket starts", func(t *testing.T) {
		q2 := q
		q2.Answers = 1
		r := Plan(mk(q2, 50))
		if len(starts(r)) != 1 || len(actionsOf[PutBackNeedsHuman](r)) != 0 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("no open question", func(t *testing.T) {
		if len(starts(Plan(mk(QuestionState{}, 50)))) != 1 {
			t.Fatal("want a start")
		}
	})
	for name, st := range map[string]Read[QuestionState]{
		"unreadable":       Failed[QuestionState]("graphql"),
		"missing":          {},
		"negative answers": Ok(QuestionState{Open: true, Comment: 9, Run: rid, Attempt: 1, Answers: -1}),
		"no comment id":    Ok(QuestionState{Open: true, Run: rid, Attempt: 1}),
		"bad run":          Ok(QuestionState{Open: true, Comment: 9, Run: "a.b", Attempt: 1}),
		"no attempt":       Ok(QuestionState{Open: true, Comment: 9, Run: rid}),
	} {
		t.Run(name, func(t *testing.T) {
			tk := goodTicket(42)
			tk.Question = st
			r := Plan(good(tk))
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestNoAnswerComment(t *testing.T) {
	got, err := NoAnswerComment(rid, 2, "noanswer")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "No answer was found") || !strings.HasSuffix(got, "<!-- oxf:run id="+rid+".noanswer -->") ||
		!strings.Contains(got, "Run `"+rid+"`, attempt `2`.") || strings.Count(got, "<!--") != 1 {
		t.Fatalf("%q", got)
	}
	if _, err := NoAnswerComment("a.b", 2, "noanswer"); err == nil {
		t.Fatal("bad run accepted")
	}
}

// 2. Dependencies and the manifest at claim time.
func TestDependenciesAndManifest(t *testing.T) {
	for name, mut := range map[string]func(*Ticket){
		"dependencies not met":    func(t *Ticket) { t.DepsInStaging = Ok(false) },
		"manifest not in staging": func(t *Ticket) { t.ManifestInStaging = Ok(false) },
		"dependencies unreadable": func(t *Ticket) { t.DepsInStaging = Failed[bool]("x") },
		"manifest unreadable":     func(t *Ticket) { t.ManifestInStaging = Failed[bool]("x") },
		"dependencies missing":    func(t *Ticket) { t.DepsInStaging = Read[bool]{} },
		"manifest missing":        func(t *Ticket) { t.ManifestInStaging = Read[bool]{} },
	} {
		t.Run(name, func(t *testing.T) {
			tk := goodTicket(42)
			mut(&tk)
			r := Plan(good(tk))
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// 3. Holds only when they can be trusted.
func TestNoHoldWithoutAReadableRunList(t *testing.T) {
	s := good()
	s.Runs = Failed[RunSet]("sql")
	r := Plan(s)
	if len(actionsOf[Hold](r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
		t.Fatalf("%+v", r)
	}
	s = good()
	s.Runs = Read[RunSet]{}
	if len(actionsOf[Hold](Plan(s))) != 0 {
		t.Fatal("hold with a missing run list")
	}
}

func TestNoHoldForBadTicketNumbers(t *testing.T) {
	for name, tks := range map[string][]Ticket{
		"zero":      {goodTicket(0)},
		"negative":  {goodTicket(-3)},
		"duplicate": {goodTicket(42), goodTicket(42)},
	} {
		t.Run(name, func(t *testing.T) {
			r := Plan(good(tks...))
			if len(r.Actions) != 0 {
				t.Fatalf("actions %v", r.Actions)
			}
			if len(r.Held) != len(tks) || r.Global != api.HeldReadFailed {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// 4. A damaged run list.
func TestInvalidRunViewsDamageTheSnapshot(t *testing.T) {
	ok := RunView{ID: "r_a", Task: "implement", Ticket: 7, Phase: api.PhaseSucceeded}
	for name, bad := range map[string]RunView{
		"empty phase":         {ID: "r_b", Task: "implement", Ticket: 7},
		"unknown phase":       {ID: "r_b", Task: "implement", Ticket: 7, Phase: "sleeping"},
		"empty id":            {Task: "implement", Ticket: 7, Phase: api.PhaseSucceeded},
		"empty task":          {ID: "r_b", Ticket: 7, Phase: api.PhaseSucceeded},
		"negative":            {ID: "r_b", Task: "implement", Ticket: -1, Phase: api.PhaseSucceeded},
		"implement no ticket": {ID: "r_b", Task: "implement", Phase: api.PhaseSucceeded},
		"same id twice":       {ID: "r_a", Task: "implement", Ticket: 8, Phase: api.PhaseSucceeded},
		"id with a dot":       {ID: "r_b.x", Task: "implement", Ticket: 7, Phase: api.PhaseSucceeded},
	} {
		t.Run(name, func(t *testing.T) {
			s := good()
			s.Runs = Ok(RunSet{Runs: []RunView{ok, bad}})
			r := Plan(s)
			if len(starts(r)) != 0 || r.Global != api.HeldReadFailed || heldReason(r, 42) != api.HeldReadFailed {
				t.Fatalf("%+v", r)
			}
			for _, a := range r.Actions {
				switch a.(type) {
				case ResumeRun, FailRun, CutOffRun, CancelRun, ReleaseClaim:
					t.Fatalf("acted on a damaged run list: %v", a.Key())
				}
			}
		})
	}
	t.Run("a task with no ticket is fine", func(t *testing.T) {
		s := good()
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_g", Task: "acceptance", Goal: 40, Phase: api.PhaseSucceeded}}})
		if len(starts(Plan(s))) != 1 {
			t.Fatal("want a start")
		}
	})
}

// 5. Used ids.
func TestDamagedAndEndedDamagedIdsAreUsed(t *testing.T) {
	s := good()
	s.NewRunIDs = []string{"r_end", rid}
	s.EndedDamaged = Ok([]EndedDamaged{{Run: "r_end", Task: "implement", Ticket: 9}})
	ss := starts(Plan(s))
	if len(ss) != 1 || ss[0].RunID != rid {
		t.Fatalf("%+v", ss)
	}
}

// 6. The needs-human key.
func TestMarkNeedsHumanKey(t *testing.T) {
	exhaust := func(mut func(*Ticket)) MarkNeedsHuman {
		tk := goodTicket(42)
		tk.Counts = TicketCounts{Attempts: Ok(Count{N: 3}), CutOffs: Ok(Count{}), ClaimLost: Ok(Count{})}
		mut(&tk)
		s := good(tk)
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_last", Task: "implement", Ticket: 42, Attempt: 3, Phase: api.PhaseFailed, EndReason: "check_failed"}}})
		m := actionsOf[MarkNeedsHuman](Plan(s))
		if len(m) != 1 {
			t.Fatalf("marks %v", m)
		}
		return m[0]
	}
	first := exhaust(func(*Ticket) {})
	if !first.AddLabel || !first.PostComment || first.Key() != "needs_human/42/0/attempts/label+comment" {
		t.Fatalf("%+v %s", first, first.Key())
	}
	commentOnly := exhaust(func(t *Ticket) { t.NeedsHuman = true })
	if commentOnly.AddLabel || !commentOnly.PostComment || commentOnly.Key() != "needs_human/42/0/attempts/comment" {
		t.Fatalf("%+v %s", commentOnly, commentOnly.Key())
	}
	// A person removed the label. The comment is already there: label only.
	back := exhaust(func(t *Ticket) { t.NeedsHumanComment = true; t.LatestRemoval = 77 })
	if !back.AddLabel || back.PostComment || back.Key() != "needs_human/42/77/attempts/label" {
		t.Fatalf("%+v %s", back, back.Key())
	}
	again := exhaust(func(t *Ticket) { t.NeedsHumanComment = true; t.LatestRemoval = 90 })
	if again.Key() == back.Key() {
		t.Fatal("a later removal must be a new key")
	}
	keys := map[string]bool{first.Key(): true, commentOnly.Key(): true, back.Key(): true}
	if len(keys) != 3 {
		t.Fatal("different actions share a key")
	}
}

// 7. Attempt arithmetic. The store's count is the number of started runs.
func TestAttemptArithmetic(t *testing.T) {
	for used, wantStart := range map[int]bool{0: true, 1: true, 2: true, 3: false, 4: false} {
		tk := goodTicket(42)
		tk.Counts.Attempts = Ok(Count{N: used})
		s := good(tk)
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_last", Task: "implement", Ticket: 42, Attempt: used, Phase: api.PhaseFailed, EndReason: "check_failed"}}})
		r := Plan(s)
		ss := starts(r)
		if wantStart {
			if len(ss) != 1 || ss[0].Attempt != used+1 {
				t.Fatalf("used %d: %+v", used, r)
			}
		} else if len(ss) != 0 || heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("used %d: %+v", used, r)
		}
	}
}

// 8. A limit below 1.
func TestLimitBelowOneNeverPostsUsedAllAttempts(t *testing.T) {
	for _, labelled := range []bool{false, true} {
		tk := goodTicket(42)
		tk.NeedsHuman = labelled
		s := good(tk)
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Limits.MaxAttempts = 0
		s.Config = Ok(c)
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_last", Task: "implement", Ticket: 42, Attempt: 1, Phase: api.PhaseFailed, EndReason: "check_failed"}}})
		r := Plan(s)
		if len(actionsOf[MarkNeedsHuman](r)) != 0 || len(starts(r)) != 0 {
			t.Fatalf("labelled %v: %+v", labelled, r)
		}
		if heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("labelled %v: reason %q", labelled, heldReason(r, 42))
		}
	}
}

// 9. A stranded queued run.
func TestQueuedRunWithoutHandleIsCancelled(t *testing.T) {
	q := RunView{ID: "r_q", Task: "implement", Ticket: 5, Phase: api.PhaseQueued, Key: "issue-5"}
	if !api.CanTransition(api.PhaseQueued, api.PhaseCancelled) {
		t.Fatal("queued cannot go to cancelled")
	}
	for _, start := range []bool{true, false} {
		s := good()
		s.Start = start
		s.Runs = Ok(RunSet{Runs: []RunView{q}})
		s.Live = Ok(map[string]bool{})
		r := Plan(s)
		c := actionsOf[CancelRun](r)
		if len(c) != 1 || c[0].RunID != "r_q" || c[0].Key() != "cancel/r_q" {
			t.Fatalf("start=%v: %+v", start, r.Actions)
		}
		if len(starts(r)) != 0 {
			t.Fatal("must not start in the same cycle")
		}
	}
	s := good()
	s.Runs = Ok(RunSet{Runs: []RunView{q}})
	s.Live = Ok(map[string]bool{"r_q": true})
	if len(actionsOf[CancelRun](Plan(s))) != 0 {
		t.Fatal("a queued run with a live handle must be left alone")
	}
	s.Live = Failed[map[string]bool]("x")
	if len(actionsOf[CancelRun](Plan(s))) != 0 {
		t.Fatal("live unknown: no action")
	}
}

// 12. Whole results are the same for every order of the same facts.
func TestPlanIsTheSameForEveryOrder(t *testing.T) {
	build := func(tickets []Ticket, runs []RunView, order []string) Snapshot {
		s := good(tickets...)
		s.Runs = Ok(RunSet{Runs: runs})
		s.Levels = map[string]Read[Level]{}
		for _, k := range order {
			s.Levels[k] = Ok(Level{Value: 2, Set: true, Ceiling: 2})
		}
		s.StartedToday = map[string]Read[int]{}
		for _, k := range order {
			s.StartedToday[k] = Ok(1)
		}
		s.Live = Ok(map[string]bool{})
		s.EndedDamaged = Ok([]EndedDamaged{{Run: "r_z9", Task: "implement", Ticket: 90, ClaimComment: 5, ClaimOpen: true}, {Run: "r_a1", Task: "implement", Ticket: 91, ClaimComment: 6, ClaimOpen: true}})
		return s
	}
	t1 := goodTicket(42)
	t2 := goodTicket(43)
	t2.GoalApproved = Ok(false)
	t3 := goodTicket(44)
	t3.NeedsHuman = true
	t4 := goodTicket(45)
	t4.LabelActor = Ok(LabelActor{})
	tickets := []Ticket{t1, t2, t3, t4}
	runs := []RunView{
		{ID: "r_c", Task: "implement", Ticket: 7, Phase: api.PhaseVerifying},
		{ID: "r_a", Task: "implement", Ticket: 8, Phase: api.PhaseFailed, EndReason: "check_failed", HasClaim: true, ClaimComment: 3},
		{ID: "r_b", Task: "implement", Ticket: 9, Phase: api.PhaseQueued},
		{ID: "r_d", Task: "implement", Ticket: 10, Phase: api.PhaseWorking},
	}
	want := Plan(build(tickets, runs, []string{"implement", "review", "acceptance"}))
	if len(want.Actions) < 5 {
		t.Fatalf("scenario too thin: %+v", want)
	}
	rng := rand.New(rand.NewSource(1))
	orders := [][]string{{"implement", "review", "acceptance"}, {"acceptance", "review", "implement"}, {"review", "implement", "acceptance"}}
	for i := 0; i < 50; i++ {
		ts := append([]Ticket(nil), tickets...)
		rs := append([]RunView(nil), runs...)
		rng.Shuffle(len(ts), func(a, b int) { ts[a], ts[b] = ts[b], ts[a] })
		rng.Shuffle(len(rs), func(a, b int) { rs[a], rs[b] = rs[b], rs[a] })
		got := Plan(build(ts, rs, orders[i%len(orders)]))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d differs:\n got %+v\nwant %+v", i, got, want)
		}
	}
}

// Every reason a plan can give is a stored held reason, and every action key
// is made of fixed parts.
func TestEveryReasonIsAStoredReason(t *testing.T) {
	var snaps []Snapshot
	base := good()
	snaps = append(snaps, base)
	for _, mut := range []func(*Snapshot){
		func(s *Snapshot) { s.Paused = Ok(true) },
		func(s *Snapshot) { s.Config = Failed[ConfigFacts]("x") },
		func(s *Snapshot) { s.OpenAgentPRs = Ok(OpenPRs{N: 9}) },
		func(s *Snapshot) { s.Levels["implement"] = Ok(Level{Value: 1, Set: true, Ceiling: 2}) },
		func(s *Snapshot) { s.Levels["implement"] = Ok(Level{Value: 0, Set: true, Ceiling: 2}) },
		func(s *Snapshot) { s.Levels = nil },
		func(s *Snapshot) {
			s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_x", Task: "implement", Ticket: 9, Phase: api.PhaseWorking}}})
		},
	} {
		s := good()
		mut(&s)
		snaps = append(snaps, s)
	}
	seen := map[string]bool{}
	for _, s := range snaps {
		r := Plan(s)
		for _, h := range r.Held {
			if !api.ValidHeldReason(h.Reason) {
				t.Errorf("reason %q is not a stored held reason", h.Reason)
			}
			seen[h.Reason] = true
		}
		for _, a := range r.Actions {
			if h, ok := a.(Hold); ok && !api.ValidHeldReason(h.Reason) {
				t.Errorf("hold %q", h.Reason)
			}
			if k := a.Key(); k == "" || strings.ContainsAny(k, " <>@\n") {
				t.Errorf("odd key %q", k)
			}
		}
	}
	for _, want := range []string{api.HeldPaused, api.HeldReadFailed, api.HeldCap, api.HeldLevelGuided, api.HeldLevelOff, api.HeldLevelUnset, api.HeldMachineBusy} {
		if !seen[want] {
			t.Errorf("scenarios never gave %q", want)
		}
	}
	if api.ValidHeldReason("bogus") || api.ValidHeldReason("") {
		t.Error("the check itself accepts nonsense")
	}
}
