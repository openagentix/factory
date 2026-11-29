package orchestrator

import (
	"math/rand"
	"reflect"
	"strconv"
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

// questionRun is the run that asked the question.
var questionRun = RunView{ID: rid, Task: "implement", Ticket: 42, Attempt: 2, Phase: api.PhaseNeedsHuman, Key: "issue-42"}

// withQuestion makes a snapshot for ticket 42 with a question state.
func withQuestion(q QuestionState, removal int64, mut func(*Ticket), runs ...RunView) Snapshot {
	tk := goodTicket(42)
	tk.Question = Ok(q)
	tk.LatestRemoval = removal
	tk.CountsResetFor = removal
	if mut != nil {
		mut(&tk)
	}
	s := good(tk)
	if runs == nil {
		runs = []RunView{questionRun}
	}
	s.Runs = Ok(RunSet{Runs: runs})
	return s
}

// 1. A question that was never answered.
func TestUnansweredQuestionPutsTheLabelBack(t *testing.T) {
	q := QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2}
	mk := func(q QuestionState, removal int64) Snapshot { return withQuestion(q, removal, nil) }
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
		r := Plan(withQuestion(q, 50, func(t *Ticket) { t.NeedsHuman = true }))
		if len(actionsOf[PutBackNeedsHuman](r)) != 0 || heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("an answer counts: the ticket starts with its id", func(t *testing.T) {
		q2 := q
		q2.AnswerIDs = []int64{901, 905}
		r := Plan(mk(q2, 50))
		ss := starts(r)
		if len(ss) != 1 || len(actionsOf[PutBackNeedsHuman](r)) != 0 || !reflect.DeepEqual(ss[0].AnswerIDs, []int64{901, 905}) {
			t.Fatalf("%+v", r)
		}
		q2.AnswerIDs[0] = 7 // the start must not share the snapshot's slice
		if ss[0].AnswerIDs[0] != 901 {
			t.Fatal("the start shares the snapshot's slice")
		}
	})
	t.Run("no open question", func(t *testing.T) {
		r := Plan(withQuestion(QuestionState{}, 50, nil, RunView{ID: "r_old", Task: "implement", Ticket: 42, Attempt: 1, Phase: api.PhaseFailed, EndReason: "check_failed"}))
		if ss := starts(r); len(ss) != 1 || ss[0].AnswerIDs != nil {
			t.Fatalf("%+v", r)
		}
	})
	bad := map[string]Read[QuestionState]{
		"unreadable":           Failed[QuestionState]("graphql"),
		"missing":              {},
		"answer id zero":       Ok(QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, AnswerIDs: []int64{0}}),
		"answer before ask":    Ok(QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, AnswerIDs: []int64{899}}),
		"answers not in order": Ok(QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, AnswerIDs: []int64{902, 901}}),
		"answer twice":         Ok(QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, AnswerIDs: []int64{901, 901}}),
		"too many answers":     Ok(QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, AnswerIDs: manyIDs(MaxAnswers + 1)}),
		"answers, not open":    Ok(QuestionState{AnswerIDs: []int64{901}}),
		"no comment id":        Ok(QuestionState{Open: true, Run: rid, Attempt: 2}),
		"bad run":              Ok(QuestionState{Open: true, Comment: 9, Run: "a.b", Attempt: 2}),
		"no attempt":           Ok(QuestionState{Open: true, Comment: 9, Run: rid}),
		"negative put back":    Ok(QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, PutBackFor: -1}),
		"another run":          Ok(QuestionState{Open: true, Comment: 900, Run: "r_other", Attempt: 2}),
		"another attempt":      Ok(QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 1}),
	}
	for name, st := range bad {
		t.Run(name, func(t *testing.T) {
			s := withQuestion(QuestionState{}, 0, func(tk *Ticket) { tk.Question = st })
			s.Runs = Ok(RunSet{Runs: []RunView{questionRun}})
			r := Plan(s)
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed || len(actionsOf[PutBackNeedsHuman](r)) != 0 {
				t.Fatalf("%+v", r)
			}
		})
	}
	t.Run("the run did not end with the needs-human ending", func(t *testing.T) {
		run := questionRun
		run.Phase = api.PhaseFailed
		run.EndReason = "check_failed"
		r := Plan(withQuestion(q, 50, nil, run))
		if len(starts(r)) != 0 || len(actionsOf[PutBackNeedsHuman](r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a later run exists", func(t *testing.T) {
		later := RunView{ID: "r_zzzz", Task: "implement", Ticket: 42, Attempt: 3, Phase: api.PhaseFailed, EndReason: "check_failed"}
		r := Plan(withQuestion(q, 50, nil, questionRun, later))
		if len(starts(r)) != 0 || len(actionsOf[PutBackNeedsHuman](r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a held row is not a run that worked", func(t *testing.T) {
		held := RunView{ID: "r_zzzz", Task: "implement", Ticket: 42, Phase: api.PhaseHeld, HeldReason: api.HeldNeedsHuman}
		r := Plan(withQuestion(q, 50, nil, questionRun, held))
		if len(actionsOf[PutBackNeedsHuman](r)) != 1 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("no attempt left: the attempts path, not the put-back", func(t *testing.T) {
		r := Plan(withQuestion(q, 50, func(tk *Ticket) {
			tk.Counts.Attempts = Ok(Count{N: 3})
		}))
		if len(actionsOf[PutBackNeedsHuman](r)) != 0 {
			t.Fatalf("put back with no attempt left: %+v", r.Actions)
		}
		m := actionsOf[MarkNeedsHuman](r)
		if len(m) != 1 || m[0].Why != WhyAttempts || !m[0].AddLabel {
			t.Fatalf("%+v", r.Actions)
		}
	})
}

func manyIDs(n int) []int64 {
	var out []int64
	for i := 0; i < n; i++ {
		out = append(out, int64(1000+i))
	}
	return out
}

// 2 and 7. A removal whose counts were not reset yet, and bad ids.
func TestRemovalNotResetYet(t *testing.T) {
	counts := func(tk *Ticket) {
		tk.Counts = TicketCounts{Attempts: Ok(Count{}), CutOffs: Ok(Count{N: 3}), ClaimLost: Ok(Count{N: 3})}
	}
	last := RunView{ID: "r_last", Task: "implement", Ticket: 42, Attempt: 1, Phase: api.PhaseFailed, EndReason: "cut_off"}
	mk := func(removal, reset int64, mut func(*Ticket)) Snapshot {
		return withQuestion(QuestionState{}, 0, func(tk *Ticket) {
			counts(tk)
			tk.LatestRemoval, tk.CountsResetFor = removal, reset
			if mut != nil {
				mut(tk)
			}
		}, last)
	}
	t.Run("removal newer than the reset", func(t *testing.T) {
		r := Plan(mk(50, 40, nil))
		if len(starts(r)) != 0 || len(actionsOf[MarkNeedsHuman](r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("removal newer than the reset, counts fine", func(t *testing.T) {
		r := Plan(mk(50, 40, func(tk *Ticket) { tk.Counts.CutOffs, tk.Counts.ClaimLost = Ok(Count{}), Ok(Count{}) }))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("reset caught up: the limit applies", func(t *testing.T) {
		r := Plan(mk(50, 50, nil))
		m := actionsOf[MarkNeedsHuman](r)
		if len(m) != 1 || m[0].Why != WhyCutOffs || heldReason(r, 42) != api.HeldTooManyCutOffs {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("label on and removal not reset", func(t *testing.T) {
		r := Plan(mk(50, 40, func(tk *Ticket) { tk.NeedsHuman = true }))
		if len(starts(r)) != 0 || len(actionsOf[MarkNeedsHuman](r)) != 0 {
			t.Fatalf("%+v", r)
		}
	})
	for name, mut := range map[string]func(*Ticket){
		"negative removal": func(tk *Ticket) { tk.LatestRemoval, tk.CountsResetFor = -1, -1 },
		"negative reset":   func(tk *Ticket) { tk.CountsResetFor = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			r := Plan(mk(0, 0, mut))
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed || len(actionsOf[MarkNeedsHuman](r)) != 0 {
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
	} {
		t.Run(name, func(t *testing.T) {
			tk := goodTicket(42)
			mut(&tk)
			r := Plan(good(tk))
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldWaitingDependency {
				t.Fatalf("%+v", r)
			}
		})
	}
	t.Run("one unreadable and one not met is unreadable", func(t *testing.T) {
		tk := goodTicket(42)
		tk.DepsInStaging = Ok(false)
		tk.ManifestInStaging = Failed[bool]("x")
		if r := Plan(good(tk)); heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	for name, mut := range map[string]func(*Ticket){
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
				case ResumeRun, FailRun, CutOffRun, ReleaseClaim:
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
	back := exhaust(func(t *Ticket) { t.NeedsHumanComment = true; t.LatestRemoval = 77; t.CountsResetFor = 77 })
	if !back.AddLabel || back.PostComment || back.Key() != "needs_human/42/77/attempts/label" {
		t.Fatalf("%+v %s", back, back.Key())
	}
	again := exhaust(func(t *Ticket) { t.NeedsHumanComment = true; t.LatestRemoval = 90; t.CountsResetFor = 90 })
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

// Queued runs lost no work (record 0003): Plan never cancels one and a queued
// run never makes the machine busy.
func TestQueuedRuns(t *testing.T) {
	queued := func(id, task string, ticket int) RunView {
		return RunView{ID: id, Task: task, Ticket: ticket, Phase: api.PhaseQueued, Key: "issue-" + strconv.Itoa(ticket)}
	}
	noCancel := func(t *testing.T, r Result) {
		t.Helper()
		for _, a := range r.Actions {
			if a.Kind() == "cancel_run" {
				t.Fatalf("a queued run was cancelled: %v", a.Key())
			}
		}
	}
	snap := func(live Read[map[string]bool], runs ...RunView) Snapshot {
		s := good()
		s.Runs = Ok(RunSet{Runs: runs})
		s.Live = live
		return s
	}
	for _, start := range []bool{true, false} {
		t.Run("no handle: the row is reused", func(t *testing.T) {
			s := snap(Ok(map[string]bool{}), queued("r_q", "implement", 42))
			s.Start = start
			r := Plan(s)
			noCancel(t, r)
			ss := starts(r)
			if len(ss) != 1 || ss[0].RunID != "r_q" || !ss[0].Reuse || ss[0].Base != c40 || ss[0].BodyHash != h64 || ss[0].Attempt != 1 {
				t.Fatalf("%+v", r)
			}
		})
	}
	t.Run("a stale row is not trusted", func(t *testing.T) {
		old := queued("r_q", "implement", 42)
		old.Attempt = 9
		r := Plan(snap(Ok(map[string]bool{}), old))
		if ss := starts(r); len(ss) != 1 || ss[0].Attempt != 1 || ss[0].Base != c40 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("with a handle: no second start", func(t *testing.T) {
		r := Plan(snap(Ok(map[string]bool{"r_q": true}), queued("r_q", "implement", 42)))
		noCancel(t, r)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldKeyBusy {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("handles unknown", func(t *testing.T) {
		r := Plan(snap(Failed[map[string]bool]("x"), queued("r_q", "implement", 42)))
		noCancel(t, r)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	for _, task := range []string{"implement", "review"} {
		t.Run("a queued "+task+" run with a handle is a start in progress", func(t *testing.T) {
			s := snap(Ok(map[string]bool{"r_q": true}), queued("r_q", task, 7))
			s.Tickets = Ok([]Ticket{goodTicket(43)})
			r := Plan(s)
			noCancel(t, r)
			if len(starts(r)) != 0 || heldReason(r, 43) != api.HeldMachineBusy {
				t.Fatalf("%+v", r)
			}
		})
		t.Run("a queued "+task+" run with no handle is not busy", func(t *testing.T) {
			s := snap(Ok(map[string]bool{}), queued("r_q", task, 7))
			s.Tickets = Ok([]Ticket{goodTicket(43)})
			r := Plan(s)
			noCancel(t, r)
			if len(starts(r)) != 1 {
				t.Fatalf("%+v", r)
			}
		})
		t.Run("a queued "+task+" run, handles unknown, is busy", func(t *testing.T) {
			s := snap(Failed[map[string]bool]("x"), queued("r_q", task, 7))
			s.Tickets = Ok([]Ticket{goodTicket(43)})
			if r := Plan(s); len(starts(r)) != 0 {
				t.Fatalf("%+v", r)
			}
		})
	}
	t.Run("other tasks are ignored", func(t *testing.T) {
		other := queued("r_q", "review", 42)
		other.Key = "review-42"
		r := Plan(snap(Ok(map[string]bool{}), other))
		noCancel(t, r)
		ss := starts(r)
		if len(ss) != 1 || ss[0].Reuse || ss[0].RunID != rid {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("two reusable rows", func(t *testing.T) {
		held := RunView{ID: "r_h", Task: "implement", Ticket: 42, Phase: api.PhaseHeld, HeldReason: api.HeldCap}
		for _, rows := range [][]RunView{{queued("r_q", "implement", 42), held}, {queued("r_q1", "implement", 42), queued("r_q2", "implement", 42)}} {
			r := Plan(snap(Ok(map[string]bool{}), rows...))
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
				t.Fatalf("%+v", r)
			}
		}
	})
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

// 5. A hold is written only for a readable, valid, undamaged run list.
func TestNoHoldWithDamagedRunList(t *testing.T) {
	for name, rs := range map[string]RunSet{
		"damaged ids":  {Damaged: []string{"r_bad"}},
		"invalid view": {Runs: []RunView{{ID: "r_a", Task: "implement", Ticket: 1}}},
	} {
		s := good()
		s.Runs = Ok(rs)
		r := Plan(s)
		if len(actionsOf[Hold](r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

// A retry after an answer that is cut off must keep the answers.
func TestAnsweredRetryThatWasCutOff(t *testing.T) {
	a := RunView{ID: "r_01A", Task: "implement", Ticket: 42, Attempt: 1, Phase: api.PhaseNeedsHuman}
	end := func(id string, attempt int, reason string) RunView {
		return RunView{ID: id, Task: "implement", Ticket: 42, Attempt: attempt, Phase: api.PhaseFailed, EndReason: reason}
	}
	q := QuestionState{Open: true, Comment: 900, Run: "r_01A", Attempt: 1, AnswerIDs: []int64{901, 902}}
	mk := func(cutoffs, claimLost, attempts int, runs ...RunView) Snapshot {
		return withQuestion(q, 50, func(tk *Ticket) {
			tk.Counts = TicketCounts{Attempts: Ok(Count{N: attempts}), CutOffs: Ok(Count{N: cutoffs}), ClaimLost: Ok(Count{N: claimLost})}
		}, runs...)
	}
	for _, reason := range []string{api.EndCutOff, api.EndClaimLost, api.EndGoalNotApproved} {
		t.Run("after "+reason, func(t *testing.T) {
			cut, lost := 0, 0
			if reason == api.EndCutOff {
				cut = 1
			} else if reason == api.EndClaimLost {
				lost = 1
			}
			r := Plan(mk(cut, lost, 1, a, end("r_02B", 2, reason)))
			ss := starts(r)
			if len(ss) != 1 || !reflect.DeepEqual(ss[0].AnswerIDs, []int64{901, 902}) || ss[0].Attempt != 2 {
				t.Fatalf("%+v", r)
			}
		})
	}
	t.Run("two cut-offs in a row", func(t *testing.T) {
		r := Plan(mk(2, 0, 1, a, end("r_02B", 2, api.EndCutOff), end("r_03C", 2, api.EndCutOff)))
		if ss := starts(r); len(ss) != 1 || len(ss[0].AnswerIDs) != 2 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a mix of the three", func(t *testing.T) {
		r := Plan(mk(1, 1, 1, a, end("r_02B", 2, api.EndCutOff), end("r_03C", 2, api.EndClaimLost), end("r_04D", 2, api.EndGoalNotApproved)))
		if len(starts(r)) != 1 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("three cut-offs: the limit applies as before", func(t *testing.T) {
		r := Plan(mk(3, 0, 1, a, end("r_02B", 2, api.EndCutOff), end("r_03C", 2, api.EndCutOff), end("r_04D", 2, api.EndCutOff)))
		m := actionsOf[MarkNeedsHuman](r)
		if len(starts(r)) != 0 || len(m) != 1 || m[0].Why != WhyCutOffs || heldReason(r, 42) != api.HeldTooManyCutOffs {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a later run that used an attempt closes the question", func(t *testing.T) {
		for _, later := range []RunView{end("r_02B", 2, "check_failed"), end("r_02B", 2, api.EndNoProcess),
			{ID: "r_02B", Task: "implement", Ticket: 42, Attempt: 2, Phase: api.PhaseSucceeded},
			{ID: "r_02B", Task: "implement", Ticket: 42, Attempt: 2, Phase: api.PhaseNeedsHuman}} {
			r := Plan(mk(0, 0, 2, a, later))
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
				t.Fatalf("%+v: %+v", later, r)
			}
		}
	})
	t.Run("a cut-off, then a run that used an attempt", func(t *testing.T) {
		r := Plan(mk(1, 0, 2, a, end("r_02B", 2, api.EndCutOff), end("r_03C", 2, "check_failed")))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
}

// An open question with answers starts only after a removal was seen.
func TestAnswersNeedARemoval(t *testing.T) {
	q := QuestionState{Open: true, Comment: 900, Run: rid, Attempt: 2, AnswerIDs: []int64{901}}
	r := Plan(withQuestion(q, 0, nil))
	if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldNeedsHuman || len(actionsOf[PutBackNeedsHuman](r)) != 0 {
		t.Fatalf("%+v", r)
	}
	if len(starts(Plan(withQuestion(q, 1, nil)))) != 1 {
		t.Fatal("want a start once a removal was seen")
	}
}

// 3. A run id in the runs and in a damaged list.
func TestRunIDInBothListsDamagesTheSnapshot(t *testing.T) {
	s := good()
	s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_a", Task: "implement", Ticket: 7, Phase: api.PhaseSucceeded}}})
	s.EndedDamaged = Ok([]EndedDamaged{{Run: "r_a", Task: "implement", Ticket: 9}})
	r := Plan(s)
	if len(starts(r)) != 0 || r.Global != api.HeldReadFailed {
		t.Fatalf("%+v", r)
	}
	s = good()
	s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_a", Task: "implement", Ticket: 7, Phase: api.PhaseSucceeded}}, Damaged: []string{"r_a"}})
	if r := Plan(s); len(starts(r)) != 0 || r.Global != api.HeldReadFailed {
		t.Fatalf("%+v", r)
	}
}
