package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
)

const (
	c40 = "0123456789abcdef0123456789abcdef01234567"
	c41 = "fedcba9876543210fedcba9876543210fedcba98"
	h64 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rid = "r_01JDQ8Z3K4M5N6P7Q8R9S0T1V2"
)

func lvl(l api.Level) *api.Level { return &l }

func implementTask() *api.Task {
	return &api.Task{
		Metadata: api.ObjectMeta{Name: "implement"},
		Spec: api.TaskSpec{
			Trigger:        api.Trigger{IssueLabeled: &api.IssueLabeledTrigger{Label: "factory:ready"}},
			Worker:         api.Worker{Harness: "claude-code"},
			Limits:         api.Limits{MaxAttempts: 3},
			ConcurrencyKey: "issue-{{ .Number }}",
			Autonomy:       api.Autonomy{Ceiling: lvl(2)},
		},
	}
}

func goodTicket(n int) Ticket {
	return Ticket{
		Number: n, Goal: 40, Open: true, Ready: true, BodyHash: h64,
		LabelActor:      Ok(LabelActor{Known: true, CanWrite: true}),
		ActorTrusted:    Ok(true),
		FactoryAuthored: Ok(true),
		GoalKnown:       Ok(true),
		GoalApproved:    Ok(true),
		Counts: TicketCounts{
			Attempts: Ok(Count{}), CutOffs: Ok(Count{}), ClaimLost: Ok(Count{}),
		},
	}
}

func good(tickets ...Ticket) Snapshot {
	if len(tickets) == 0 {
		tickets = []Ticket{goodTicket(42)}
	}
	return Snapshot{
		Host:       Ok(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)),
		Repository: "Acme/Widgets",
		Default:    Ok(DefaultBranch{Name: "main", Commit: c40, HostHead: c40}),
		Config: Ok(ConfigFacts{
			Commit: c40, Repository: "acme/widgets", MaxOpenAgentPullRequests: 3,
			Tasks: []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}},
		}),
		Machine:      Ok(Machine{ID: "alice-laptop", Harnesses: []string{"claude-code"}}),
		Paused:       Ok(false),
		Tickets:      Ok(tickets),
		Runs:         Ok(RunSet{}),
		EndedDamaged: Ok([]EndedDamaged(nil)),
		Levels:       map[string]Read[Level]{"implement": Ok(Level{Value: 2, Set: true, Ceiling: 2})},
		OpenAgentPRs: Ok(OpenPRs{}),
		Live:         Ok(map[string]bool{}),
		NewRunIDs:    []string{rid, "r_01JDQ8Z3K4M5N6P7Q8R9S0T1V3", "r_01JDQ8Z3K4M5N6P7Q8R9S0T1V4"},
	}
}

func starts(r Result) []StartWork {
	var out []StartWork
	for _, a := range r.Actions {
		if s, ok := a.(StartWork); ok {
			out = append(out, s)
		}
	}
	return out
}

func heldReason(r Result, ticket int) string {
	for _, h := range r.Held {
		if h.Ticket == ticket {
			return h.Reason
		}
	}
	return ""
}

func hold(r Result, ticket int) (Hold, bool) {
	for _, a := range r.Actions {
		if h, ok := a.(Hold); ok && h.Ticket == ticket {
			return h, true
		}
	}
	return Hold{}, false
}

func TestHappyPathStartsOneRun(t *testing.T) {
	r := Plan(good())
	ss := starts(r)
	if len(ss) != 1 {
		t.Fatalf("starts = %d, want 1; result %+v", len(ss), r)
	}
	s := ss[0]
	want := StartWork{Ticket: 42, Goal: 40, Attempt: 1, Task: "implement", RunID: rid, Base: c40, BodyHash: h64,
		ConcurrencyKey: "issue-42", MaxAttempts: 3, TriggerKind: "issueLabeled", TriggerRef: "#42"}
	if s != want {
		t.Fatalf("start = %+v, want %+v", s, want)
	}
	if s.Key() != "start/"+rid {
		t.Fatalf("key = %q", s.Key())
	}
	if len(r.Refused) != 0 || r.Global != "" {
		t.Fatalf("unexpected %+v", r)
	}
}

func TestDecideIsDeterministic(t *testing.T) {
	s := good(goodTicket(44), goodTicket(42), goodTicket(43))
	a, b := Decide(s), Decide(s)
	if len(a) != len(b) {
		t.Fatal("different length")
	}
	for i := range a {
		if a[i].Key() != b[i].Key() {
			t.Fatalf("action %d differs: %s vs %s", i, a[i].Key(), b[i].Key())
		}
	}
	if len(a) == 0 || a[0].Key() != "start/"+rid {
		t.Fatalf("first action %v", a)
	}
	if st := starts(Plan(s)); len(st) != 1 || st[0].Ticket != 42 {
		t.Fatalf("lowest ticket must start first: %+v", st)
	}
}

// Level rules (attack 1 to 3).
func TestLevelRules(t *testing.T) {
	tests := []struct {
		name   string
		level  Read[Level]
		task   *api.Level // ceiling in the task file
		reason string
	}{
		{"off", Ok(Level{Value: 0, Set: true, Ceiling: 2}), lvl(2), api.HeldLevelOff},
		{"guided", Ok(Level{Value: 1, Set: true, Ceiling: 2}), lvl(2), api.HeldLevelGuided},
		{"autopilot", Ok(Level{Value: 2, Set: true, Ceiling: 2}), lvl(2), ""},
		{"three clamps to ceiling 2", Ok(Level{Value: 3, Set: true, Ceiling: 2}), lvl(2), ""},
		{"three with ceiling 3 is not served", Ok(Level{Value: 3, Set: true, Ceiling: 3}), lvl(3), api.HeldLevelUnset},
		{"clamped down to guided", Ok(Level{Value: 2, Set: true, Ceiling: 1}), lvl(3), api.HeldLevelGuided},
		{"task ceiling lower than stored ceiling", Ok(Level{Value: 2, Set: true, Ceiling: 2}), lvl(1), api.HeldLevelGuided},
		{"not set", Ok(Level{Value: 2, Set: false, Ceiling: 2}), lvl(2), api.HeldLevelUnset},
		{"unreadable", Failed[Level]("sql"), lvl(2), api.HeldLevelUnset},
		{"zero read", Read[Level]{}, lvl(2), api.HeldLevelUnset},
		{"ok with error code", Read[Level]{V: Level{Value: 2, Set: true, Ceiling: 2}, OK: true, Err: "x"}, lvl(2), api.HeldLevelUnset},
		{"negative value", Ok(Level{Value: -1, Set: true, Ceiling: 2}), lvl(2), api.HeldLevelUnset},
		{"value above three", Ok(Level{Value: 4, Set: true, Ceiling: 3}), lvl(3), api.HeldLevelUnset},
		{"ceiling not a level", Ok(Level{Value: 2, Set: true, Ceiling: 9}), lvl(2), api.HeldLevelUnset},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := good()
			s.Levels["implement"] = tc.level
			c := s.Config.V
			c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
			c.Tasks[0].Task.Spec.Autonomy.Ceiling = tc.task
			s.Config = Ok(c)
			r := Plan(s)
			if tc.reason == "" {
				if len(starts(r)) != 1 {
					t.Fatalf("want a start, got %+v", r)
				}
				return
			}
			if len(starts(r)) != 0 {
				t.Fatalf("must not start: %+v", r)
			}
			if got := heldReason(r, 42); got != tc.reason {
				t.Fatalf("reason = %q, want %q", got, tc.reason)
			}
			if h, ok := hold(r, 42); !ok || h.Reason != tc.reason {
				t.Fatalf("no Hold action with %q: %+v", tc.reason, r.Actions)
			}
		})
	}
	t.Run("no entry for the task", func(t *testing.T) {
		s := good()
		s.Levels = nil
		r := Plan(s)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldLevelUnset {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("task ceiling nil", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Autonomy.Ceiling = nil
		s.Config = Ok(c)
		if r := Plan(s); len(starts(r)) != 0 || heldReason(r, 42) != api.HeldLevelUnset {
			t.Fatalf("%+v", r)
		}
	})
}

// Cap (attack 4 to 6).
func TestCap(t *testing.T) {
	t.Run("count with starts in one cycle", func(t *testing.T) {
		s := good(goodTicket(42), goodTicket(43), goodTicket(44))
		c := s.Config.V
		c.MaxOpenAgentPullRequests = 1
		s.Config = Ok(c)
		r := Plan(s)
		if len(starts(r)) != 1 {
			t.Fatalf("starts = %d", len(starts(r)))
		}
		for _, n := range []int{43, 44} {
			if heldReason(r, n) != api.HeldCap {
				t.Fatalf("ticket %d reason %q", n, heldReason(r, n))
			}
		}
	})
	t.Run("open pull requests fill the cap", func(t *testing.T) {
		s := good()
		s.OpenAgentPRs = Ok(OpenPRs{N: 3})
		r := Plan(s)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldCap {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("one below the cap starts", func(t *testing.T) {
		s := good()
		s.OpenAgentPRs = Ok(OpenPRs{N: 2})
		if len(starts(Plan(s))) != 1 {
			t.Fatal("want a start")
		}
	})
	t.Run("truncated count", func(t *testing.T) {
		s := good()
		s.OpenAgentPRs = Ok(OpenPRs{N: 0, Truncated: true})
		r := Plan(s)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("failed count", func(t *testing.T) {
		s := good()
		s.OpenAgentPRs = Failed[OpenPRs]("host")
		r := Plan(s)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("negative count", func(t *testing.T) {
		s := good()
		s.OpenAgentPRs = Ok(OpenPRs{N: -1})
		if len(starts(Plan(s))) != 0 {
			t.Fatal("must not start")
		}
	})
	t.Run("cap zero or negative", func(t *testing.T) {
		for _, v := range []int{0, -1} {
			s := good()
			c := s.Config.V
			c.MaxOpenAgentPullRequests = v
			s.Config = Ok(c)
			if len(starts(Plan(s))) != 0 {
				t.Fatalf("cap %d must not start", v)
			}
		}
	})
	t.Run("runs in flight count", func(t *testing.T) {
		s := good(goodTicket(43))
		s.OpenAgentPRs = Ok(OpenPRs{N: 2})
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_x1", Task: "implement", Ticket: 42, Phase: api.PhasePublishing, Key: "issue-42"}}})
		r := Plan(s)
		if len(starts(r)) != 0 {
			t.Fatalf("%+v", r)
		}
		if heldReason(r, 43) != api.HeldCap {
			t.Fatalf("reason %q", heldReason(r, 43))
		}
	})
}

func TestOneRunAtATimePerMachine(t *testing.T) {
	for _, ph := range []api.Phase{api.PhaseQueued, api.PhaseWorking, api.PhaseVerifying, api.PhasePublishing} {
		t.Run(string(ph), func(t *testing.T) {
			s := good(goodTicket(43))
			s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_x1", Task: "implement", Ticket: 42, Phase: ph, Key: "issue-42"}}})
			s.Live = Ok(map[string]bool{"r_x1": true})
			r := Plan(s)
			if len(starts(r)) != 0 {
				t.Fatalf("started while a run is %s: %+v", ph, r)
			}
		})
	}
}

func TestKeyBusy(t *testing.T) {
	t.Run("another ticket with the same key", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.ConcurrencyKey = "goal"
		s.Config = Ok(c)
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_x1", Task: "implement", Ticket: 7, Phase: api.PhaseHeld, HeldReason: api.HeldCap, Key: "goal"}}})
		r := Plan(s)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldKeyBusy {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a finished run does not hold the key", func(t *testing.T) {
		s := good()
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_x1", Task: "implement", Ticket: 42, Attempt: 1, Phase: api.PhaseFailed, EndReason: "check_failed", Key: "issue-42"}}})
		if len(starts(Plan(s))) != 1 {
			t.Fatal("want a start")
		}
	})
	t.Run("own held run is reused", func(t *testing.T) {
		s := good()
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_held", Task: "implement", Ticket: 42, Phase: api.PhaseHeld, HeldReason: api.HeldCap, Key: "issue-42"}}})
		ss := starts(Plan(s))
		if len(ss) != 1 || ss[0].RunID != "r_held" || !ss[0].FromHeld {
			t.Fatalf("%+v", ss)
		}
	})
	t.Run("template with another variable", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.ConcurrencyKey = "{{ .Title }}"
		s.Config = Ok(c)
		r := Plan(s)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("default template", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.ConcurrencyKey = api.DefaultConcurrencyKey
		s.Config = Ok(c)
		ss := starts(Plan(s))
		if len(ss) != 1 || ss[0].ConcurrencyKey != "issue-42" {
			t.Fatalf("%+v", ss)
		}
	})
	t.Run("empty template", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.ConcurrencyKey = ""
		s.Config = Ok(c)
		if len(starts(Plan(s))) != 0 {
			t.Fatal("an empty key must not start")
		}
	})
}

// Attempts, cut-offs, lost claims (attack 15 to 17, 42).
func TestAttemptsAndLimits(t *testing.T) {
	counts := func(a, c, l int) TicketCounts {
		return TicketCounts{Attempts: Ok(Count{N: a}), CutOffs: Ok(Count{N: c}), ClaimLost: Ok(Count{N: l})}
	}
	withRun := func(s Snapshot) Snapshot {
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_last", Task: "implement", Ticket: 42, Attempt: 3, Phase: api.PhaseFailed, EndReason: "check_failed", Key: "issue-42"}}})
		return s
	}
	t.Run("attempt number comes from the store", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(2, 0, 0)
		ss := starts(Plan(withRun(good(tk))))
		if len(ss) != 1 || ss[0].Attempt != 3 {
			t.Fatalf("%+v", ss)
		}
	})
	t.Run("attempts used up", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(3, 0, 0)
		r := Plan(withRun(good(tk)))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("%+v", r)
		}
		var m *MarkNeedsHuman
		for _, a := range r.Actions {
			if x, ok := a.(MarkNeedsHuman); ok {
				m = &x
			}
		}
		if m == nil || m.Why != WhyAttempts || m.Run != "r_last" || !m.AddLabel || !m.PostComment || m.Ticket != 42 {
			t.Fatalf("mark = %+v", m)
		}
	})
	t.Run("max attempts of the task is used", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(2, 0, 0)
		s := withRun(good(tk))
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Limits.MaxAttempts = 2
		s.Config = Ok(c)
		if r := Plan(s); len(starts(r)) != 0 || heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("max attempts zero is a failure", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Limits.MaxAttempts = 0
		s.Config = Ok(c)
		if len(starts(Plan(s))) != 0 {
			t.Fatal("must not start")
		}
	})
	t.Run("label and comment already there: no repeat", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(3, 0, 0)
		tk.NeedsHuman, tk.NeedsHumanComment = true, true
		r := Plan(withRun(good(tk)))
		for _, a := range r.Actions {
			if _, ok := a.(MarkNeedsHuman); ok {
				t.Fatalf("repeated: %+v", a)
			}
		}
		if heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("label there, comment missing", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(3, 0, 0)
		tk.NeedsHuman = true
		r := Plan(withRun(good(tk)))
		var m *MarkNeedsHuman
		for _, a := range r.Actions {
			if x, ok := a.(MarkNeedsHuman); ok {
				m = &x
			}
		}
		if m == nil || m.AddLabel || !m.PostComment {
			t.Fatalf("%+v", m)
		}
	})
	t.Run("three cut-offs", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(0, 3, 0)
		r := Plan(withRun(good(tk)))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldTooManyCutOffs {
			t.Fatalf("%+v", r)
		}
		found := false
		for _, a := range r.Actions {
			if m, ok := a.(MarkNeedsHuman); ok && m.Why == WhyCutOffs {
				found = true
			}
		}
		if !found {
			t.Fatal("no needs-human mark for cut-offs")
		}
	})
	t.Run("two cut-offs still start", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(0, 2, 0)
		if len(starts(Plan(good(tk)))) != 1 {
			t.Fatal("want a start")
		}
	})
	t.Run("three lost claims", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts = counts(0, 0, 3)
		r := Plan(withRun(good(tk)))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldTooManyCutOffs {
			t.Fatalf("%+v", r)
		}
		found := false
		for _, a := range r.Actions {
			if m, ok := a.(MarkNeedsHuman); ok && m.Why == WhyClaimLost {
				found = true
			}
		}
		if !found {
			t.Fatal("no needs-human mark for lost claims")
		}
	})
	t.Run("a needs-human ticket is held", func(t *testing.T) {
		tk := goodTicket(42)
		tk.NeedsHuman = true
		r := Plan(good(tk))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldNeedsHuman {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("damaged rows hold the ticket", func(t *testing.T) {
		tk := goodTicket(42)
		tk.Counts.Attempts = Ok(Count{N: 0, Damaged: []string{"r_bad"}})
		r := Plan(good(tk))
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a failed count holds", func(t *testing.T) {
		for _, mut := range []func(*Ticket){
			func(t *Ticket) { t.Counts.Attempts = Failed[Count]("sql") },
			func(t *Ticket) { t.Counts.CutOffs = Failed[Count]("sql") },
			func(t *Ticket) { t.Counts.ClaimLost = Read[Count]{} },
			func(t *Ticket) { t.Counts.CutOffs = Ok(Count{Damaged: []string{"x"}}) },
			func(t *Ticket) { t.Counts.ClaimLost = Ok(Count{N: -1}) },
		} {
			tk := goodTicket(42)
			mut(&tk)
			r := Plan(good(tk))
			if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
				t.Fatalf("%+v", r)
			}
		}
	})
	t.Run("ended damaged row holds its ticket only", func(t *testing.T) {
		s := good(goodTicket(42), goodTicket(43))
		s.EndedDamaged = Ok([]EndedDamaged{{Run: "r_bad", Task: "implement", Ticket: 42}})
		r := Plan(s)
		if heldReason(r, 42) != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
		ss := starts(r)
		if len(ss) != 1 || ss[0].Ticket != 43 {
			t.Fatalf("%+v", ss)
		}
	})
	t.Run("ended damaged read failed", func(t *testing.T) {
		s := good()
		s.EndedDamaged = Failed[[]EndedDamaged]("sql")
		if len(starts(Plan(s))) != 0 {
			t.Fatal("must not start")
		}
	})
	t.Run("damaged unfinished row holds everything", func(t *testing.T) {
		s := good()
		s.Runs = Ok(RunSet{Damaged: []string{"r_bad"}})
		r := Plan(s)
		if len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed || r.Global != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
}

// Trust (attack 10, 11).
func TestTrust(t *testing.T) {
	tests := []struct {
		name   string
		mut    func(*Ticket)
		reason string
	}{
		{"label actor cannot write", func(t *Ticket) { t.LabelActor = Ok(LabelActor{Known: true, CanWrite: false}) }, api.HeldUntrustedTrigger},
		{"label actor unknown", func(t *Ticket) { t.LabelActor = Ok(LabelActor{}) }, api.HeldUntrustedTrigger},
		{"label actor read failed", func(t *Ticket) { t.LabelActor = Failed[LabelActor]("host") }, api.HeldReadFailed},
		{"actor not on the list", func(t *Ticket) { t.ActorTrusted = Ok(false) }, api.HeldUntrustedTrigger},
		{"trusted verdict missing", func(t *Ticket) { t.ActorTrusted = Read[bool]{} }, api.HeldReadFailed},
		{"not authored by the factory", func(t *Ticket) { t.FactoryAuthored = Ok(false) }, api.HeldUntrustedTrigger},
		{"author verdict failed", func(t *Ticket) { t.FactoryAuthored = Failed[bool]("host") }, api.HeldReadFailed},
		{"goal unknown", func(t *Ticket) { t.GoalKnown = Ok(false) }, api.HeldUntrustedTrigger},
		{"no parent goal", func(t *Ticket) { t.Goal = 0 }, api.HeldUntrustedTrigger},
		{"goal not approved", func(t *Ticket) { t.GoalApproved = Ok(false) }, api.HeldGoalNotApproved},
		{"goal verdict failed", func(t *Ticket) { t.GoalApproved = Failed[bool]("graphql") }, api.HeldReadFailed},
		{"body hash empty", func(t *Ticket) { t.BodyHash = "" }, api.HeldReadFailed},
		{"body hash not a hash", func(t *Ticket) { t.BodyHash = "abc" }, api.HeldReadFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tk := goodTicket(42)
			tc.mut(&tk)
			r := Plan(good(tk))
			if len(starts(r)) != 0 || heldReason(r, 42) != tc.reason {
				t.Fatalf("reason %q, want %q: %+v", heldReason(r, 42), tc.reason, r)
			}
		})
	}
	t.Run("closed ticket or no ready label is ignored", func(t *testing.T) {
		a, b := goodTicket(42), goodTicket(43)
		a.Open = false
		b.Ready = false
		r := Plan(good(a, b))
		if len(r.Actions) != 0 || len(r.Held) != 0 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("duplicate ticket numbers", func(t *testing.T) {
		r := Plan(good(goodTicket(42), goodTicket(42)))
		if len(starts(r)) != 0 {
			t.Fatalf("%+v", r)
		}
	})
}

// Global reads.
func TestGlobalBlocks(t *testing.T) {
	tests := []struct {
		name   string
		mut    func(*Snapshot)
		reason string
	}{
		{"paused", func(s *Snapshot) { s.Paused = Ok(true) }, api.HeldPaused},
		{"pause unreadable", func(s *Snapshot) { s.Paused = Failed[bool]("db") }, api.HeldReadFailed},
		{"pause missing", func(s *Snapshot) { s.Paused = Read[bool]{} }, api.HeldReadFailed},
		{"host time failed", func(s *Snapshot) { s.Host = Failed[time.Time]("header") }, api.HeldReadFailed},
		{"host time zero", func(s *Snapshot) { s.Host = Ok(time.Time{}) }, api.HeldReadFailed},
		{"default branch failed", func(s *Snapshot) { s.Default = Failed[DefaultBranch]("fetch") }, api.HeldReadFailed},
		{"stale base", func(s *Snapshot) { s.Default = Ok(DefaultBranch{Name: "main", Commit: c40, HostHead: c41}) }, api.HeldReadFailed},
		{"fetched commit invalid", func(s *Snapshot) { s.Default = Ok(DefaultBranch{Name: "main", Commit: "abc", HostHead: "abc"}) }, api.HeldReadFailed},
		{"branch name empty", func(s *Snapshot) { s.Default = Ok(DefaultBranch{Commit: c40, HostHead: c40}) }, api.HeldReadFailed},
		{"config failed", func(s *Snapshot) { s.Config = Failed[ConfigFacts]("parse") }, api.HeldReadFailed},
		{"config from another commit", func(s *Snapshot) {
			c := s.Config.V
			c.Commit = c41
			s.Config = Ok(c)
		}, api.HeldReadFailed},
		{"repository mismatch", func(s *Snapshot) { s.Repository = "acme/other" }, api.HeldReadFailed},
		{"repository empty", func(s *Snapshot) { s.Repository = "" }, api.HeldReadFailed},
		{"implement missing", func(s *Snapshot) {
			c := s.Config.V
			c.Tasks = nil
			s.Config = Ok(c)
		}, api.HeldReadFailed},
		{"implement not runnable", func(s *Snapshot) {
			c := s.Config.V
			c.Tasks = []TaskFacts{{Name: "implement", Runnable: false, Task: implementTask()}}
			s.Config = Ok(c)
		}, api.HeldReadFailed},
		{"implement task nil", func(s *Snapshot) {
			c := s.Config.V
			c.Tasks = []TaskFacts{{Name: "implement", Runnable: true}}
			s.Config = Ok(c)
		}, api.HeldReadFailed},
		{"machine failed", func(s *Snapshot) { s.Machine = Failed[Machine]("settings") }, api.HeldReadFailed},
		{"machine id empty", func(s *Snapshot) { s.Machine = Ok(Machine{Harnesses: []string{"claude-code"}}) }, api.HeldReadFailed},
		{"harness not installed", func(s *Snapshot) { s.Machine = Ok(Machine{ID: "m1", Harnesses: []string{"codex"}}) }, api.HeldReadFailed},
		{"runs failed", func(s *Snapshot) { s.Runs = Failed[RunSet]("sql") }, api.HeldReadFailed},
		{"no run id", func(s *Snapshot) { s.NewRunIDs = nil }, api.HeldReadFailed},
		{"bad run id", func(s *Snapshot) { s.NewRunIDs = []string{"x", "r_a.b", "", "r_" + strings.Repeat("A", 40)} }, api.HeldReadFailed},
		{"run id in use", func(s *Snapshot) {
			s.NewRunIDs = []string{"r_used"}
			s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_used", Task: "implement", Ticket: 9, Phase: api.PhaseSucceeded}}})
		}, api.HeldReadFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := good()
			tc.mut(&s)
			r := Plan(s)
			if len(starts(r)) != 0 {
				t.Fatalf("must not start: %+v", r)
			}
			if heldReason(r, 42) != tc.reason {
				t.Fatalf("reason %q, want %q", heldReason(r, 42), tc.reason)
			}
			if h, ok := hold(r, 42); !ok || h.Reason != tc.reason {
				t.Fatalf("no hold action: %+v", r.Actions)
			}
		})
	}
	t.Run("tickets failed", func(t *testing.T) {
		s := good()
		s.Tickets = Failed[[]Ticket]("host")
		r := Plan(s)
		if len(r.Actions) != 0 || r.Global != api.HeldReadFailed {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("stub only in demo", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Worker.Harness = "stub"
		s.Config = Ok(c)
		s.Machine = Ok(Machine{ID: "m1", Harnesses: []string{"stub"}})
		if len(starts(Plan(s))) != 0 {
			t.Fatal("stub must not run outside demo")
		}
		s.Machine = Ok(Machine{ID: "m1", Harnesses: []string{"stub"}, Demo: true})
		if len(starts(Plan(s))) != 1 {
			t.Fatal("stub must run in demo")
		}
	})
	t.Run("case of the repository", func(t *testing.T) {
		s := good()
		s.Repository = "ACME/WIDGETS"
		if len(starts(Plan(s))) != 1 {
			t.Fatal("ASCII case must not matter")
		}
	})
	t.Run("unicode case folding is not used", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Repository = "acme/widgets"
		s.Config = Ok(c)
		s.Repository = "acme/wıdgets" // dotless i
		if len(starts(Plan(s))) != 0 {
			t.Fatal("must not start")
		}
	})
	t.Run("hold is not repeated when stored", func(t *testing.T) {
		s := good()
		s.Paused = Ok(true)
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_h", Task: "implement", Ticket: 42, Phase: api.PhaseHeld, HeldReason: api.HeldPaused}}})
		r := Plan(s)
		if len(r.Actions) != 0 || heldReason(r, 42) != api.HeldPaused {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("hold changes when the reason changes", func(t *testing.T) {
		s := good()
		s.Paused = Ok(true)
		s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_h", Task: "implement", Ticket: 42, Phase: api.PhaseHeld, HeldReason: api.HeldCap}}})
		if _, ok := hold(Plan(s), 42); !ok {
			t.Fatal("want a new hold")
		}
	})
}

func TestThrottle(t *testing.T) {
	mk := func() Snapshot {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Trigger.Throttle = &api.Throttle{MaxPerDay: 2}
		s.Config = Ok(c)
		return s
	}
	s := mk()
	s.StartedToday = map[string]Read[int]{"implement": Ok(1)}
	if len(starts(Plan(s))) != 1 {
		t.Fatal("below the throttle must start")
	}
	s = mk()
	s.StartedToday = map[string]Read[int]{"implement": Ok(2)}
	if r := Plan(s); len(starts(r)) != 0 || heldReason(r, 42) != api.HeldThrottle {
		t.Fatalf("%+v", r)
	}
	s = mk()
	if r := Plan(s); len(starts(r)) != 0 || heldReason(r, 42) != api.HeldReadFailed {
		t.Fatalf("missing count: %+v", r)
	}
	s = mk()
	s.StartedToday = map[string]Read[int]{"implement": Failed[int]("sql")}
	if len(starts(Plan(s))) != 0 {
		t.Fatal("failed count must not start")
	}
}

// Recovery actions (attack 18, record 0003 "Run record additions").
func TestRecoveryActions(t *testing.T) {
	runs := []RunView{
		{ID: "r_b_work", Task: "implement", Ticket: 5, Phase: api.PhaseWorking},
		{ID: "r_a_ver", Task: "implement", Ticket: 6, Phase: api.PhaseVerifying},
		{ID: "r_c_pub", Task: "implement", Ticket: 7, Phase: api.PhasePublishing},
		{ID: "r_d_live", Task: "implement", Ticket: 8, Phase: api.PhaseWorking},
		{ID: "r_e_end", Task: "implement", Ticket: 9, Phase: api.PhaseFailed, EndReason: "check_failed", HasClaim: true, ClaimComment: 77},
		{ID: "r_f_done", Task: "implement", Ticket: 10, Phase: api.PhaseSucceeded, HasClaim: true, ClaimComment: 78, ClaimReleased: true},
		{ID: "r_g_noclaim", Task: "implement", Ticket: 11, Phase: api.PhaseFailed, EndReason: "check_failed"},
	}
	t.Run("running process", func(t *testing.T) {
		s := good()
		s.Runs = Ok(RunSet{Runs: runs})
		s.Live = Ok(map[string]bool{"r_d_live": true})
		var keys []string
		for _, a := range Decide(s) {
			keys = append(keys, a.Key())
		}
		want := []string{
			"resume/r_a_ver/verifying",
			"fail/r_b_work/no_process",
			"resume/r_c_pub/publishing",
			"release/r_e_end",
		}
		if len(keys) < len(want) {
			t.Fatalf("keys %v", keys)
		}
		for i, k := range want {
			if keys[i] != k {
				t.Fatalf("keys %v, want prefix %v", keys, want)
			}
		}
		for _, k := range keys {
			if strings.HasPrefix(k, "start/") {
				t.Fatal("must not start while runs are in flight")
			}
		}
	})
	t.Run("first cycle", func(t *testing.T) {
		s := good()
		s.Start = true
		s.Runs = Ok(RunSet{Runs: runs[:1]})
		as := Decide(s)
		if len(as) == 0 || as[0].Key() != "cutoff/r_b_work" {
			t.Fatalf("%v", as)
		}
	})
	t.Run("live unknown does nothing to runs", func(t *testing.T) {
		s := good()
		s.Runs = Ok(RunSet{Runs: runs[:3]})
		s.Live = Failed[map[string]bool]("x")
		for _, a := range Decide(s) {
			switch a.(type) {
			case FailRun, CutOffRun, ResumeRun:
				t.Fatalf("acted on a run with live unknown: %v", a.Key())
			}
		}
	})
	t.Run("claim of an ended damaged run", func(t *testing.T) {
		s := good()
		s.EndedDamaged = Ok([]EndedDamaged{
			{Run: "r_dm1", Task: "implement", Ticket: 3, ClaimComment: 90, ClaimOpen: true},
			{Run: "r_dm2", Task: "implement", Ticket: 4, ClaimComment: 91, ClaimOpen: false},
			{Run: "r_dm3", Task: "implement", Ticket: 4, ClaimOpen: true},
		})
		var got []ReleaseClaim
		for _, a := range Decide(s) {
			if r, ok := a.(ReleaseClaim); ok {
				got = append(got, r)
			}
		}
		if len(got) != 1 || got[0].RunID != "r_dm1" || !got[0].Damaged || got[0].Comment != 90 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("runs failed", func(t *testing.T) {
		s := good()
		s.Runs = Failed[RunSet]("sql")
		if len(Decide(s)) != 1 { // only the hold
			t.Fatalf("%v", Decide(s))
		}
	})
	t.Run("paused still resumes", func(t *testing.T) {
		s := good()
		s.Paused = Ok(true)
		s.Runs = Ok(RunSet{Runs: runs[1:2]})
		if as := Decide(s); len(as) == 0 || as[0].Key() != "resume/r_a_ver/verifying" {
			t.Fatalf("%v", as)
		}
	})
}

func TestRefusals(t *testing.T) {
	s := good()
	c := s.Config.V
	fix := implementTask()
	fix.Spec.Trigger = api.Trigger{CheckFailed: &api.CheckFailedTrigger{}}
	c.Tasks = append(c.Tasks,
		TaskFacts{Name: "fix-ci", Runnable: true, Task: fix},
		TaskFacts{Name: "review", Runnable: true, Task: implementTask()},
	)
	s.Config = Ok(c)
	r := Plan(s)
	if len(starts(r)) != 1 {
		t.Fatalf("implement must still run: %+v", r)
	}
	want := []Refusal{{"fix-ci", RefusedTask}, {"review", RefusedTask}}
	if len(r.Refused) != 2 || r.Refused[0] != want[0] || r.Refused[1] != want[1] {
		t.Fatalf("refused %+v", r.Refused)
	}
	t.Run("implement with another trigger", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Trigger = api.Trigger{CheckFailed: &api.CheckFailedTrigger{}}
		s.Config = Ok(c)
		r := Plan(s)
		if len(starts(r)) != 0 || len(r.Refused) != 1 || r.Refused[0] != (Refusal{"implement", RefusedTrigger}) {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("implement with another label", func(t *testing.T) {
		s := good()
		c := s.Config.V
		c.Tasks = []TaskFacts{{Name: "implement", Runnable: true, Task: implementTask()}}
		c.Tasks[0].Task.Spec.Trigger.IssueLabeled.Label = "factory:go"
		s.Config = Ok(c)
		r := Plan(s)
		if len(starts(r)) != 0 || len(r.Refused) != 1 {
			t.Fatalf("%+v", r)
		}
	})
}

// Decide must not change the snapshot the caller gave it.
func TestPlanDoesNotChangeTheSnapshot(t *testing.T) {
	s := good(goodTicket(44), goodTicket(42), goodTicket(43))
	s.Runs = Ok(RunSet{Runs: []RunView{{ID: "r_z", Task: "implement", Ticket: 1, Phase: api.PhaseFailed, EndReason: "check_failed"}, {ID: "r_a", Task: "implement", Ticket: 2, Phase: api.PhaseFailed, EndReason: "check_failed"}}})
	Plan(s)
	if s.Tickets.V[0].Number != 44 || s.Tickets.V[1].Number != 42 || s.Runs.V.Runs[0].ID != "r_z" {
		t.Fatal("the snapshot was reordered")
	}
}

// A hostile ticket cannot change an action key or a held reason.
func TestKeysAreMadeOfFixedParts(t *testing.T) {
	r := Plan(good())
	for _, a := range r.Actions {
		if strings.ContainsAny(a.Key(), " <>@\n") {
			t.Fatalf("odd key %q", a.Key())
		}
	}
	for _, reason := range api.HeldReasons() {
		if !api.ValidHeldReason(reason) {
			t.Fatal("unreachable")
		}
	}
}
