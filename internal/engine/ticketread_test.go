package engine

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// ticketWorld is a world with one approved goal, level 2, and the real ticket
// reader wired in.
type ticketWorld struct {
	t    *testing.T
	e    *env
	goal int
	// heldReason is the reason runOf gives a held run. Empty means cap.
	heldReason string
}

func newTicketWorld(t *testing.T) *ticketWorld {
	t.Helper()
	e := newEnv(t, false)
	e.setLevel(2)
	goal := approvedGoal(t, e, "alice")
	e.h.SetUserID("carol", 7777)
	e.h.SetPermission("carol", "write") // may write, is not on the list
	e.src.Tickets = NewTicketReader(e.h, e.s)
	return &ticketWorld{t: t, e: e, goal: goal}
}

// ticket makes a sub-issue of the goal by author, with no label yet.
func (w *ticketWorld) ticket(author string) int {
	return w.e.h.SeedSubIssue(w.goal, "Add the thing", "Please add the thing.", author, "MEMBER")
}

func (w *ticketWorld) ready(n int, by githost.Identity) {
	w.e.h.SimulateLabelAs(n, githost.LabelReady, by)
}

func (w *ticketWorld) id(login string) githost.Identity { return w.e.id(login) }

func (w *ticketWorld) gather() (Gathered, orchestrator.Result) {
	w.t.Helper()
	g := w.e.gather()
	return g, orchestrator.Plan(g.Snapshot)
}

func starts(r orchestrator.Result) []orchestrator.StartWork {
	var out []orchestrator.StartWork
	for _, a := range r.Actions {
		if s, ok := a.(orchestrator.StartWork); ok {
			out = append(out, s)
		}
	}
	return out
}

func heldReason(r orchestrator.Result, n int) string {
	for _, h := range r.Held {
		if h.Ticket == n {
			return h.Reason
		}
	}
	return ""
}

func ticketOf(t *testing.T, g Gathered, n int) orchestrator.Ticket {
	t.Helper()
	if !g.Snapshot.Tickets.Good() {
		t.Fatalf("tickets part failed: %+v", g.Snapshot.Tickets)
	}
	for _, tk := range g.Snapshot.Tickets.V {
		if tk.Number == n {
			return tk
		}
	}
	t.Fatalf("ticket %d is not in the list", n)
	return orchestrator.Ticket{}
}

func TestTicketByTrustedPersonUnderApprovedGoalStartsOnce(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	g, r := w.gather()
	if r.Global != "" {
		t.Fatalf("global %q", r.Global)
	}
	st := starts(r)
	if len(st) != 1 || st[0].Ticket != n || st[0].Goal != w.goal {
		t.Fatalf("starts %+v held %+v", st, r.Held)
	}
	tk := ticketOf(t, g, n)
	if !tk.Open || !tk.Ready || tk.Goal != w.goal || tk.NeedsHuman || tk.NeedsHumanComment {
		t.Fatalf("%+v", tk)
	}
	if !tk.LabelActor.Good() || !tk.LabelActor.V.Known || !tk.LabelActor.V.CanWrite {
		t.Fatalf("label actor %+v", tk.LabelActor)
	}
	for name, v := range map[string]orchestrator.Read[bool]{
		"ActorTrusted": tk.ActorTrusted, "TicketTrusted": tk.TicketTrusted, "GoalKnown": tk.GoalKnown, "GoalApproved": tk.GoalApproved,
		"DepsInStaging": tk.DepsInStaging, "ManifestInStaging": tk.ManifestInStaging,
	} {
		if !v.Good() || !v.V {
			t.Errorf("%s = %+v", name, v)
		}
	}
	if st[0].BodyHash != TicketTextHash("Add the thing", "Please add the thing.") || tk.BodyHash != st[0].BodyHash {
		t.Errorf("hash %q", tk.BodyHash)
	}
	q := tk.Question
	if !q.Good() || q.V.Open || len(q.V.AnswerIDs) != 0 {
		t.Errorf("question %+v", q)
	}
	for name, c := range map[string]orchestrator.Read[orchestrator.Count]{"attempts": tk.Counts.Attempts, "cutoffs": tk.Counts.CutOffs, "lost": tk.Counts.ClaimLost} {
		if !c.Good() || c.V.N != 0 || len(c.V.Damaged) != 0 {
			t.Errorf("%s %+v", name, c)
		}
	}
}

// Every single wrong fact holds the ticket with the record's reason and
// starts nothing.
func TestTicketWrongFactHoldsAndNeverStarts(t *testing.T) {
	type tc struct {
		name string
		// prep makes the ticket and returns its number.
		prep func(w *ticketWorld) int
		want string // held reason; "" means no hold and no start
		// global is the whole plan's hold when the tickets part fails.
		global string
	}
	good := func(w *ticketWorld, author string, by string) int {
		n := w.ticket(author)
		w.ready(n, w.id(by))
		return n
	}
	cases := []tc{
		{name: "author is a writer who is not on the list (left out before the cap)", want: "", prep: func(w *ticketWorld) int { return good(w, "carol", "alice") }},
		{name: "ready by a writer who is not on the list", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int { return good(w, "alice", "carol") }},
		{name: "ready by the factory account", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int { return good(w, "alice", "factory-bot") }},
		{name: "ready by a listed person without write", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			w.e.h.SetPermission("bob", "read")
			return good(w, "alice", "bob")
		}},
		{name: "ready by a listed login with another id", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			n := w.ticket("alice")
			w.e.h.SimulateLabelAs(n, githost.LabelReady, githost.Identity{Login: "alice", ID: 5555})
			return n
		}},
		{name: "body edited after ready", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.EditIssueBody(n, "Please add another thing.")
			return n
		}},
		{name: "title changed after ready", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.RenameIssue(n, "Add the other thing")
			return n
		}},
		{name: "body edited in the same second as ready", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.clock.freeze(true)
			w.e.h.EditIssueBody(n, "Please add another thing.")
			return n
		}},
		{name: "title changed in the same second as ready", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.clock.freeze(true)
			w.e.h.RenameIssue(n, "Add the other thing")
			return n
		}},
		{name: "no parent", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			n := w.e.h.SeedIssue("Alone", "Text.", "alice", "MEMBER")
			w.ready(n, w.id("alice"))
			return n
		}},
		{name: "parent is not an approved goal", want: api.HeldGoalNotApproved, prep: func(w *ticketWorld) int {
			other := w.e.h.SeedIssue("Plain issue", "Text.", "alice", "MEMBER")
			n := w.e.h.SeedSubIssue(other, "Child", "Text.", "alice", "MEMBER")
			w.ready(n, w.id("alice"))
			return n
		}},
		{name: "parent goal cannot be read", want: api.HeldReadFailed, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.SimulateCutIssueFacts(w.goal, "events")
			return n
		}},
		{name: "parent is in another repository", want: api.HeldUntrustedTrigger, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.SetParentRef(n, githost.IssueRef{Owner: "other", Name: "elsewhere", Number: w.goal})
			return n
		}},
		{name: "needs-human is on", want: api.HeldNeedsHuman, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
			return n
		}},
		{name: "needs-human added by a person", want: api.HeldNeedsHuman, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("bob"))
			return n
		}},
		{name: "the events of the ticket are cut", want: api.HeldReadFailed, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.SimulateCutIssueFacts(n, "events")
			return n
		}},
		{name: "the ready add is outside the window of events", want: api.HeldReadFailed, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.SimulateLabelAs(n, "docs", w.id("alice"))
			w.e.h.SetTimelineWindow(1)
			return n
		}},
		{name: "the facts read fails", want: api.HeldReadFailed, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.src.Tickets = NewTicketReader(newFlaky(w.e.h, "IssueFacts", errBoom), w.e.s)
			return n
		}},
		{name: "the permission read fails", want: api.HeldReadFailed, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.src.Host = newFlaky(w.e.h, "WritePermission", errBoom)
			return n
		}},
		{name: "the ticket is closed", want: "", prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.h.CloseIssue(n)
			return n
		}},
		{name: "the label ids are missing", global: api.HeldReadFailed, prep: func(w *ticketWorld) int {
			n := good(w, "alice", "alice")
			w.e.src.Store = newStore(t)
			w.e.src.Tickets = NewTicketReader(w.e.h, w.e.src.Store.(TicketStore))
			return n
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newTicketWorld(t)
			n := c.prep(w)
			g, r := w.gather()
			if got := starts(r); len(got) != 0 {
				t.Fatalf("a run starts: %+v", got)
			}
			if r.Global != c.global {
				t.Fatalf("global %q, want %q", r.Global, c.global)
			}
			if c.global != "" {
				return
			}
			if got := heldReason(r, n); got != c.want {
				t.Fatalf("held %q, want %q (tickets %+v, held %+v)", got, c.want, g.Snapshot.Tickets, r.Held)
			}
			noSecrets(t, g.Snapshot.Tickets)
		})
	}
}

// Plan is made again after the plan: a ticket never starts from a hold.
func TestTicketFactoryRemovalOfNeedsHumanNeverCounts(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	g, r := w.gather()
	tk := ticketOf(t, g, n)
	if !tk.NeedsHuman || tk.LatestRemoval != 0 {
		t.Fatalf("the factory's own removal counted: %+v", tk)
	}
	if len(starts(r)) != 0 || heldReason(r, n) != api.HeldNeedsHuman {
		t.Fatalf("%+v", r)
	}
	if latest, err := w.e.s.LatestRemoval(context.Background(), n); err != nil || latest != 0 {
		t.Fatalf("the factory's removal was noted: %d %v", latest, err)
	}
}

func TestTicketTrustedRemovalIsNotedOnceWithHostTime(t *testing.T) {
	ctx := context.Background()
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	// A stranger's and a factory's removals come first, a person's last.
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("carol"))
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("bob"))
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	for i := 0; i < 2; i++ { // a second read notes nothing new
		g, _ := w.gather()
		tk := ticketOf(t, g, n)
		if tk.LatestRemoval != 2 || tk.CountsResetFor != 0 || tk.NeedsHuman {
			t.Fatalf("cycle %d: %+v", i, tk)
		}
	}
	f, err := w.e.h.IssueFacts(ctx, n)
	if err != nil {
		t.Fatal(err)
	}
	var times []time.Time
	for _, ev := range f.LabelEvents {
		if ev.Is(w.e.ids[githost.LabelNeedsHuman]) && !ev.Added && (ev.Actor.Login == "bob" || ev.Actor.Login == "alice") {
			times = append(times, ev.At)
		}
	}
	for seq, at := range times {
		rm, err := w.e.s.GetRemoval(ctx, n, int64(seq+1))
		if err != nil || !rm.At.Equal(at) {
			t.Fatalf("removal %d: %+v %v, want time %v", seq+1, rm, err, at)
		}
	}
}

func TestTicketRemovalNoteFailureHoldsTheTicket(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	w.e.src.Tickets = NewTicketReader(w.e.h, &failingTicketStore{TicketStore: w.e.s.(TicketStore), noteErr: errBoom})
	g, r := w.gather()
	if len(starts(r)) != 0 || heldReason(r, n) != api.HeldReadFailed {
		t.Fatalf("held %+v starts %+v", r.Held, starts(r))
	}
	noSecrets(t, g.Snapshot.Tickets)
}

type failingTicketStore struct {
	TicketStore
	noteErr, countErr, doneErr error
}

func (s *failingTicketStore) NoteRemoval(ctx context.Context, n int, id string, at time.Time) (int64, error) {
	if s.noteErr != nil {
		return 0, s.noteErr
	}
	return s.TicketStore.NoteRemoval(ctx, n, id, at)
}

func (s *failingTicketStore) CountAttempts(ctx context.Context, n int) (int, []string, error) {
	if s.countErr != nil {
		return 0, nil, s.countErr
	}
	return s.TicketStore.CountAttempts(ctx, n)
}

func (s *failingTicketStore) LatestDoneRemoval(ctx context.Context, n int, kind string) (int64, bool, error) {
	if s.doneErr != nil {
		return 0, false, s.doneErr
	}
	return s.TicketStore.LatestDoneRemoval(ctx, n, kind)
}

func TestTicketStoreFailuresHold(t *testing.T) {
	for name, fs := range map[string]func(TicketStore) TicketStore{
		"count":  func(s TicketStore) TicketStore { return &failingTicketStore{TicketStore: s, countErr: errBoom} },
		"action": func(s TicketStore) TicketStore { return &failingTicketStore{TicketStore: s, doneErr: errBoom} },
	} {
		t.Run(name, func(t *testing.T) {
			w := newTicketWorld(t)
			n := w.ticket("alice")
			w.ready(n, w.id("alice"))
			w.e.src.Tickets = NewTicketReader(w.e.h, fs(w.e.s.(TicketStore)))
			g, r := w.gather()
			if len(starts(r)) != 0 || heldReason(r, n) != api.HeldReadFailed {
				t.Fatalf("held %+v", r.Held)
			}
			noSecrets(t, g.Snapshot.Tickets)
		})
	}
}

func TestTicketCountsAndCountsResetFromTheStore(t *testing.T) {
	ctx := context.Background()
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	for i, end := range []string{api.EndCutOff, api.EndClaimLost, api.EndClaimLost, "check_failed"} {
		r := &api.Run{ID: "r_00000000000000000000000000" + string(rune('a'+i)), Task: "implement", Attempt: i + 1, Goal: w.goal, Ticket: n,
			Mode: api.ModeUnattended, Method: api.MethodBuiltin, MethodUsed: api.MethodBuiltin,
			Trigger: api.TriggerRef{Kind: "issueLabeled", Ref: "#1"}, Phase: api.PhaseFailed, EndReason: end,
			CreatedAt: time.Date(2026, 11, 29, 8, 0, i, 0, time.UTC)}
		started := r.CreatedAt.Add(time.Second)
		r.StartedAt = &started
		if err := w.e.s.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	g, _ := w.gather()
	tk := ticketOf(t, g, n)
	if tk.Counts.Attempts.V.N != 1 || tk.Counts.CutOffs.V.N != 1 || tk.Counts.ClaimLost.V.N != 2 {
		t.Fatalf("%+v", tk.Counts)
	}
}

func TestTicketNeedsHumanCommentFromTheStoreActions(t *testing.T) {
	ctx := context.Background()
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	g, _ := w.gather()
	if ticketOf(t, g, n).NeedsHumanComment {
		t.Fatal("a comment that was never posted reads as posted")
	}
	plan := store.TicketActionPlan{Key: "k1", Ticket: n, Kind: store.ActionNeedsHumanComment}
	if err := w.e.s.PlanTicketAction(ctx, plan); err != nil {
		t.Fatal(err)
	}
	g, _ = w.gather()
	if ticketOf(t, g, n).NeedsHumanComment {
		t.Fatal("a planned comment reads as posted")
	}
	if err := w.e.s.MarkTicketActionDone(ctx, "k1", "1234"); err != nil {
		t.Fatal(err)
	}
	g, _ = w.gather()
	if !ticketOf(t, g, n).NeedsHumanComment {
		t.Fatal("a posted comment reads as not posted")
	}
}

// ticketCountingHost counts the requests of the reader.
type ticketCountingHost struct {
	TicketHost
	mu    sync.Mutex
	calls map[string]int
}

func (c *ticketCountingHost) bump(op string) {
	c.mu.Lock()
	if c.calls == nil {
		c.calls = map[string]int{}
	}
	c.calls[op]++
	c.mu.Unlock()
}

func (c *ticketCountingHost) ListOpenIssues(ctx context.Context, l string) ([]githost.Issue, error) {
	c.bump("list")
	return c.TicketHost.ListOpenIssues(ctx, l)
}

func (c *ticketCountingHost) IssueFacts(ctx context.Context, n int) (githost.IssueFacts, error) {
	c.bump("facts")
	return c.TicketHost.IssueFacts(ctx, n)
}

func (c *ticketCountingHost) ListComments(ctx context.Context, n int, since time.Time) ([]githost.Comment, error) {
	c.bump("comments")
	return c.TicketHost.ListComments(ctx, n, since)
}

func TestTicketRequestsPerCycle(t *testing.T) {
	w := newTicketWorld(t)
	const N = 4
	for i := 0; i < N; i++ {
		w.ready(w.ticket("alice"), w.id("alice"))
	}
	ch := &ticketCountingHost{TicketHost: w.e.h}
	w.e.src.Tickets = NewTicketReader(ch, w.e.s.(TicketStore))
	w.gather()
	if ch.calls["list"] != 1 || ch.calls["facts"] != N || ch.calls["comments"] != 0 {
		t.Fatalf("%v", ch.calls)
	}
}

func TestTicketCapIsVisibleAndSkipsTheHighestNumbers(t *testing.T) {
	ctx := context.Background()
	w := newTicketWorld(t)
	r := NewTicketReader(w.e.h, w.e.s.(TicketStore))
	r.SetCap(2)
	w.e.src.Tickets = r
	var nums []int
	for i := 0; i < 4; i++ {
		n := w.ticket("alice")
		w.ready(n, w.id("alice"))
		nums = append(nums, n)
	}
	// A held run gives its ticket no priority: the newest ticket is left out.
	held := &api.Run{ID: "r_0000000000000000000000000h", Task: "implement", Attempt: 1, Goal: w.goal, Ticket: nums[3],
		Mode: api.ModeUnattended, Method: api.MethodBuiltin, MethodUsed: api.MethodBuiltin,
		Trigger: api.TriggerRef{Kind: "issueLabeled", Ref: "#1"}, Phase: api.PhaseHeld, HeldReason: api.HeldCap,
		CreatedAt: time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)}
	if err := w.e.s.CreateRun(ctx, held); err != nil {
		t.Fatal(err)
	}
	g, _ := w.gather()
	rep := g.TicketReport
	if !rep.CapHit || rep.Candidates != 4 || len(rep.Unread) != 2 || rep.Unread[0] != nums[2] || rep.Unread[1] != nums[3] {
		t.Fatalf("%+v nums %v", rep, nums)
	}
	got := map[int]bool{}
	for _, tk := range g.Snapshot.Tickets.V {
		got[tk.Number] = true
	}
	if len(got) != 2 || !got[nums[0]] || !got[nums[1]] {
		t.Fatalf("read %v", got)
	}
}

func (w *ticketWorld) runOf(n int, id string, phase api.Phase) *api.Run {
	r := &api.Run{ID: id, Task: "implement", Attempt: 1, Goal: w.goal, Ticket: n,
		Mode: api.ModeUnattended, Method: api.MethodBuiltin, MethodUsed: api.MethodBuiltin,
		Trigger: api.TriggerRef{Kind: "issueLabeled", Ref: "#1"}, Phase: phase,
		CreatedAt: time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)}
	if phase == api.PhaseHeld {
		r.HeldReason = api.HeldCap
		if w.heldReason != "" {
			r.HeldReason = w.heldReason
		}
	}
	if phase == api.PhaseWorking {
		st := r.CreatedAt.Add(time.Second)
		r.StartedAt = &st
	}
	if err := w.e.s.CreateRun(context.Background(), r); err != nil {
		w.t.Fatal(err)
	}
	return r
}

// A working run keeps its ticket in view without the label. A held run does
// not: its ticket is left out and the run is reported, so the driver can end it.
func TestTicketRunsMakeACandidateOnlyWhenTheyShouldNot(t *testing.T) {
	w := newTicketWorld(t)
	nWork := w.ticket("alice")
	nHeld := w.ticket("alice")
	nHeldLabeled := w.ticket("alice")
	for _, n := range []int{nWork, nHeld, nHeldLabeled} {
		w.ready(n, w.id("alice"))
	}
	w.runOf(nWork, "r_0000000000000000000000000w", api.PhaseWorking)
	w.runOf(nHeld, "r_0000000000000000000000000h", api.PhaseHeld)
	w.runOf(nHeldLabeled, "r_0000000000000000000000000i", api.PhaseHeld)
	w.e.h.SimulateUnlabelAs(nWork, githost.LabelReady, w.id("alice"))
	w.e.h.SimulateUnlabelAs(nHeld, githost.LabelReady, w.id("alice"))
	g, r := w.gather()
	got := map[int]bool{}
	for _, tk := range g.Snapshot.Tickets.V {
		got[tk.Number] = true
	}
	if !got[nWork] || got[nHeld] || !got[nHeldLabeled] || len(got) != 2 {
		t.Fatalf("read %v", got)
	}
	if tk := ticketOf(t, g, nWork); tk.Ready || !tk.Open {
		t.Fatalf("%+v", tk)
	}
	if rep := g.TicketReport; len(rep.HeldWithoutLabel) != 1 || rep.HeldWithoutLabel[0] != "r_0000000000000000000000000h" {
		t.Fatalf("%+v", rep)
	}
	_ = r
}

// A ticket whose author is not on the trusted list can never start. It takes
// no slot and is not in the snapshot. The count is reported.
func TestTicketUntrustedAuthorsTakeNoSlot(t *testing.T) {
	w := newTicketWorld(t)
	rd := NewTicketReader(w.e.h, w.e.s.(TicketStore))
	rd.SetCap(1)
	w.e.src.Tickets = rd
	n1 := w.ticket("carol") // a writer, not on the list
	n2 := w.ticket("factory-bot")
	n3 := w.ticket("alice")
	for _, n := range []int{n1, n2, n3} {
		w.ready(n, w.id("alice"))
	}
	g, r := w.gather()
	rep := g.TicketReport
	if rep.CapHit || rep.Candidates != 1 || rep.DroppedUntrustedAuthor != 2 {
		t.Fatalf("%+v", rep)
	}
	if len(g.Snapshot.Tickets.V) != 1 || g.Snapshot.Tickets.V[0].Number != n3 || len(starts(r)) != 1 {
		t.Fatalf("%+v", g.Snapshot.Tickets)
	}
}

// The factory's token can edit the question after the answer. The question
// then cannot be trusted, and nothing starts.
func TestTicketEditedQuestionHoldsTheTicket(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.questionRunFor(n, questionRunID)
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SeedComment(n, "alice", "MEMBER", "blue")
	w.e.h.EditComment(n, 0, "1. Something else?\n\n<!-- oxf:run id="+questionRunID+".comment -->")
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	w.gather()
	if _, err := w.e.s.ResetCountsFor(context.Background(), n, 1); err != nil {
		t.Fatal(err)
	}
	g, r := w.gather()
	if q := ticketOf(t, g, n).Question; q.Good() {
		t.Fatalf("an edited question reads as good: %+v", q)
	}
	if len(starts(r)) != 0 || heldReason(r, n) != api.HeldReadFailed {
		t.Fatalf("%+v", r)
	}
	for _, a := range r.Actions {
		if _, ok := a.(orchestrator.PutBackNeedsHuman); ok {
			t.Fatal("a put-back for an edited question")
		}
	}
}

// A listed person's old removal becomes trusted later (a permission change).
// It is older than the removal the store already holds, so it is skipped and
// never turns into a hold.
func TestTicketSupersededRemovalNeverHoldsTheTicket(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.e.h.SetPermission("bob", "read")
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("bob")) // no write: not trusted yet
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	if g, _ := w.gather(); ticketOf(t, g, n).LatestRemoval != 1 {
		t.Fatal("setup")
	}
	if _, err := w.e.s.ResetCountsFor(context.Background(), n, 1); err != nil {
		t.Fatal(err)
	}
	w.e.h.SetPermission("bob", "write")
	g, r := w.gather()
	tk := ticketOf(t, g, n)
	if !tk.Question.Good() || tk.LatestRemoval != 1 || len(starts(r)) != 1 {
		t.Fatalf("%+v held %+v", tk, r.Held)
	}
}

// A removal from an earlier question is not the removal of this one. The
// ticket waits for a person: no put-back, no comment, no start.
func TestTicketRemovalBeforeTheQuestionIsNotRemovedYet(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.questionRunFor(n, questionRunID)
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SeedComment(n, "alice", "MEMBER", "blue")
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	w.gather()
	if _, err := w.e.s.ResetCountsFor(context.Background(), n, 1); err != nil {
		t.Fatal(err)
	}
	// A second try asked a new question. The label is not on again yet.
	w.questionRun(n, "r_000000000000000000000000q2", 2)
	g, r := w.gather()
	tk := ticketOf(t, g, n)
	if !tk.Question.Good() || !tk.Question.V.Open || len(tk.Question.V.AnswerIDs) != 0 || tk.Question.V.Run != "r_000000000000000000000000q2" {
		t.Fatalf("%+v", tk.Question)
	}
	if len(starts(r)) != 0 || heldReason(r, n) != api.HeldNeedsHuman {
		t.Fatalf("held %+v", r.Held)
	}
	for _, a := range r.Actions {
		switch a.(type) {
		case orchestrator.PutBackNeedsHuman, orchestrator.StartWork, orchestrator.MarkNeedsHuman:
			t.Fatalf("action %T", a)
		}
	}
}

func TestTicketListFailureFailsThePart(t *testing.T) {
	w := newTicketWorld(t)
	w.ready(w.ticket("alice"), w.id("alice"))
	w.e.src.Tickets = NewTicketReader(newFlaky(w.e.h, "ListOpenIssues", errBoom), w.e.s.(TicketStore))
	g, r := w.gather()
	if g.Snapshot.Tickets.Good() || r.Global != api.HeldReadFailed || len(starts(r)) != 0 {
		t.Fatalf("%+v %+v", g.Snapshot.Tickets, r)
	}
	if strings.Contains(g.Snapshot.Tickets.Err, "boom") {
		t.Fatal("host text in the code")
	}
}

// questionRunFor makes an implement run of the ticket that ended with a
// question, with its question comment posted and recorded.
func (w *ticketWorld) questionRunFor(n int, runID string) int64 { return w.questionRun(n, runID, 1) }

func (w *ticketWorld) questionRun(n int, runID string, attempt int) int64 {
	w.t.Helper()
	ctx := context.Background()
	start := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	r := &api.Run{ID: runID, Task: "implement", Attempt: attempt, Goal: w.goal, Ticket: n,
		Mode: api.ModeUnattended, Method: api.MethodBuiltin, MethodUsed: api.MethodBuiltin,
		Trigger: api.TriggerRef{Kind: "issueLabeled", Ref: "#1"}, Phase: api.PhaseWorking, CreatedAt: start, StartedAt: &start}
	if err := w.e.s.CreateRun(ctx, r); err != nil {
		w.t.Fatal(err)
	}
	if err := w.e.s.PlanSteps(ctx, runID, orchestrator.QuestionPlan()); err != nil {
		w.t.Fatal(err)
	}
	id, err := w.e.h.PostComment(ctx, n, runID+"."+orchestrator.SlotComment, "1. Which colour?")
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.e.s.MarkStepDone(ctx, runID, orchestrator.SlotComment, strconv.FormatInt(id, 10)); err != nil {
		w.t.Fatal(err)
	}
	end := start.Add(time.Minute)
	r.Phase, r.FinishedAt = api.PhaseNeedsHuman, &end
	if err := w.e.s.UpdateRun(ctx, r); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *ticketWorld) commentID(n int, body string) int64 {
	w.t.Helper()
	cs, err := w.e.h.ListComments(context.Background(), n, time.Time{})
	if err != nil {
		w.t.Fatal(err)
	}
	for _, c := range cs {
		if strings.HasPrefix(c.Body, body) {
			return c.ID
		}
	}
	w.t.Fatalf("no comment %q", body)
	return 0
}

const questionRunID = "r_000000000000000000000000q1"

func TestTicketQuestionStateAndAnswers(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	qid := w.questionRunFor(n, questionRunID)
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))

	// The label is on, nobody answered: the question is open, nothing starts.
	g, r := w.gather()
	q := ticketOf(t, g, n).Question
	if !q.Good() || !q.V.Open || q.V.Comment != qid || q.V.Run != questionRunID || q.V.Attempt != 1 || len(q.V.AnswerIDs) != 0 {
		t.Fatalf("%+v", q)
	}
	if len(starts(r)) != 0 || heldReason(r, n) != api.HeldNeedsHuman {
		t.Fatalf("%+v", r)
	}

	h := w.e.h
	h.SetPermission("bob", "write")
	h.SeedComment(n, "alice", "MEMBER", "blue")
	h.SeedComment(n, "carol", "MEMBER", "red, not on the list")
	h.SeedComment(n, "bob", "MEMBER", "green, then edited")
	h.EditComment(n, 3, "green, edited")
	h.SeedComment(n, "bob", "MEMBER", "yellow")
	h.SeedComment(n, "alice", "MEMBER", "I am a marker\n<!-- oxf:run id=r_x.comment -->")
	if _, err := h.PostComment(context.Background(), n, "r_000000000000000000000000z9.comment", "factory text"); err != nil {
		t.Fatal(err)
	}
	h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	h.SeedComment(n, "alice", "MEMBER", "too late")

	g, r = w.gather()
	tk := ticketOf(t, g, n)
	want := []int64{w.commentID(n, "blue"), w.commentID(n, "yellow")}
	q = tk.Question
	if !q.Good() || !q.V.Open || len(q.V.AnswerIDs) != 2 || q.V.AnswerIDs[0] != want[0] || q.V.AnswerIDs[1] != want[1] {
		t.Fatalf("answers %+v, want %v", q, want)
	}
	if tk.LatestRemoval != 1 {
		t.Fatalf("removal %d", tk.LatestRemoval)
	}
	// The counts are not reset for this removal yet, so the plan waits.
	if len(starts(r)) != 0 {
		t.Fatalf("a start before the counts were reset: %+v", r)
	}
	if _, err := w.e.s.ResetCountsFor(context.Background(), n, 1); err != nil {
		t.Fatal(err)
	}
	g, r = w.gather()
	st := starts(r)
	if len(st) != 1 || len(st[0].AnswerIDs) != 2 || st[0].Attempt != 2 {
		t.Fatalf("starts %+v held %+v", st, r.Held)
	}
	if tk := ticketOf(t, g, n); tk.CountsResetFor != 1 {
		t.Fatalf("%+v", tk)
	}
}

func TestTicketQuestionAnswersNeedTheNoteOfARemovalByAPerson(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.questionRunFor(n, questionRunID)
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SeedComment(n, "alice", "MEMBER", "blue")
	// A stranger takes the label off: no removal counts, so no answer does.
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("carol"))
	g, r := w.gather()
	tk := ticketOf(t, g, n)
	if tk.LatestRemoval != 0 || len(tk.Question.V.AnswerIDs) != 0 || !tk.Question.V.Open {
		t.Fatalf("%+v", tk)
	}
	if len(starts(r)) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestTicketQuestionIsNotOpenAfterALaterRunUsedAnAttempt(t *testing.T) {
	ctx := context.Background()
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.questionRunFor(n, questionRunID)
	later := &api.Run{ID: "r_000000000000000000000000q2", Task: "implement", Attempt: 2, Goal: w.goal, Ticket: n,
		Mode: api.ModeUnattended, Method: api.MethodBuiltin, MethodUsed: api.MethodBuiltin,
		Trigger: api.TriggerRef{Kind: "issueLabeled", Ref: "#1"}, Phase: api.PhaseFailed, EndReason: "check_failed",
		CreatedAt: time.Date(2026, 11, 29, 8, 5, 0, 0, time.UTC)}
	start := later.CreatedAt
	later.StartedAt = &start
	if err := w.e.s.CreateRun(ctx, later); err != nil {
		t.Fatal(err)
	}
	g, _ := w.gather()
	if q := ticketOf(t, g, n).Question; !q.Good() || q.V.Open {
		t.Fatalf("%+v", q)
	}
	// A cut-off run after the question leaves it open.
	w2 := newTicketWorld(t)
	n2 := w2.ticket("alice")
	w2.ready(n2, w2.id("alice"))
	w2.questionRunFor(n2, questionRunID)
	cut := *later
	cut.Goal, cut.Ticket, cut.EndReason = w2.goal, n2, api.EndCutOff
	if err := w2.e.s.CreateRun(ctx, &cut); err != nil {
		t.Fatal(err)
	}
	g, _ = w2.gather()
	if q := ticketOf(t, g, n2).Question; !q.Good() || !q.V.Open || q.V.Run != questionRunID {
		t.Fatalf("%+v", q)
	}
}

func TestTicketQuestionWithoutARecordedCommentHolds(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	ctx := context.Background()
	start := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	r := &api.Run{ID: questionRunID, Task: "implement", Attempt: 1, Goal: w.goal, Ticket: n,
		Mode: api.ModeUnattended, Method: api.MethodBuiltin, MethodUsed: api.MethodBuiltin,
		Trigger: api.TriggerRef{Kind: "issueLabeled", Ref: "#1"}, Phase: api.PhaseWorking, CreatedAt: start, StartedAt: &start}
	if err := w.e.s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	end := start.Add(time.Minute)
	r.Phase, r.FinishedAt = api.PhaseNeedsHuman, &end
	if err := w.e.s.UpdateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	g, rs := w.gather()
	if q := ticketOf(t, g, n).Question; q.Good() {
		t.Fatalf("%+v", q)
	}
	if len(starts(rs)) != 0 || heldReason(rs, n) != api.HeldReadFailed {
		t.Fatalf("%+v", rs)
	}
}

func TestTicketPutBackForFromTheStoreActions(t *testing.T) {
	ctx := context.Background()
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.questionRunFor(n, questionRunID)
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("factory-bot"))
	w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
	w.gather() // notes removal 1
	if err := w.e.s.PlanTicketAction(ctx, store.TicketActionPlan{Key: "pb1", Ticket: n, Kind: store.ActionPutBackComment, Removal: 1}); err != nil {
		t.Fatal(err)
	}
	if err := w.e.s.MarkTicketActionDone(ctx, "pb1", "99"); err != nil {
		t.Fatal(err)
	}
	g, _ := w.gather()
	if q := ticketOf(t, g, n).Question; !q.Good() || q.V.PutBackFor != 1 {
		t.Fatalf("%+v", q)
	}
}

// A stranger's needs-human label changes nothing for the factory (record 0003,
// Labels). The ticket is not held by it.
func TestTicketStrangersNeedsHumanLabelChangesNothing(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	w.e.h.SimulateLabelAs(n, githost.LabelNeedsHuman, w.id("carol"))
	g, r := w.gather()
	if ticketOf(t, g, n).NeedsHuman || len(starts(r)) != 1 {
		t.Fatalf("%+v", r)
	}
}

// The host cut the window of events, and no title change is in it. The ticket
// is held, because a title change before the window cannot be placed.
func TestTicketTitleChangeThatCannotBePlacedHolds(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.e.h.SimulateLabelAs(n, "docs", w.id("alice"))
	w.ready(n, w.id("alice"))
	w.e.h.SetTimelineWindow(1) // only the ready add is in the window, and the host cut the rest
	g, r := w.gather()
	tk := ticketOf(t, g, n)
	if tk.TicketTrusted.Good() || len(starts(r)) != 0 || heldReason(r, n) != api.HeldReadFailed {
		t.Fatalf("%+v %+v", tk.TicketTrusted, r.Held)
	}
}

func TestTicketReaderWithNoLabelIDsHoldsTheTicket(t *testing.T) {
	w := newTicketWorld(t)
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	var got TicketEnv
	rec := &envRecorder{out: &got}
	w.e.src.Tickets = rec
	w.gather()
	got.Labels = LabelIDs{}
	res := NewTicketReader(w.e.h, w.e.s.(TicketStore)).ReadTickets(context.Background(), got)
	if !res.Good() || len(res.V) != 1 {
		t.Fatalf("%+v", res)
	}
	tk := res.V[0]
	if tk.LabelActor.Good() || tk.ActorTrusted.Good() || tk.TicketTrusted.Good() || tk.Question.Good() {
		t.Fatalf("a ticket with no label ids has good verdicts: %+v", tk)
	}
	g := Gathered{Snapshot: got.Snapshot}
	g.Snapshot.Tickets = res
	if len(starts(orchestrator.Plan(g.Snapshot))) != 0 {
		t.Fatal("a start with no label ids")
	}
}

type envRecorder struct{ out *TicketEnv }

func (r *envRecorder) ReadTickets(_ context.Context, env TicketEnv) orchestrator.Read[[]orchestrator.Ticket] {
	*r.out = env
	return orchestrator.Failed[[]orchestrator.Ticket]("recorder")
}

func TestTicketReaderPrerequisites(t *testing.T) {
	w := newTicketWorld(t)
	var env TicketEnv
	w.e.src.Tickets = &envRecorder{out: &env}
	w.gather()
	r := NewTicketReader(w.e.h, w.e.s.(TicketStore))
	noTrust := env
	noTrust.Trust = nil
	noRuns := env
	noRuns.Snapshot.Runs = orchestrator.Failed[orchestrator.RunSet]("runs")
	for name, e := range map[string]TicketEnv{"no trust": noTrust, "no runs": noRuns} {
		if res := r.ReadTickets(context.Background(), e); res.Good() {
			t.Errorf("%s: %+v", name, res)
		}
	}
	if res := NewTicketReader(nil, nil).ReadTickets(context.Background(), env); res.Good() {
		t.Error("no host and no store")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := r.ReadTickets(ctx, env); res.Good() || res.Err != CodeCanceled {
		t.Errorf("%+v", res)
	}
}

func TestTicketHashCoversTitleAndBodyWithoutAmbiguity(t *testing.T) {
	a := TicketTextHash("ab", "c")
	if a == TicketTextHash("a", "bc") || a == TicketTextHash("ab", "d") || a == TicketTextHash("abc", "c") || a != TicketTextHash("ab", "c") {
		t.Fatal("the hash is ambiguous or not stable")
	}
	if len(a) != 64 || strings.ToLower(a) != a {
		t.Fatalf("%q", a)
	}
}

// Old tickets by a trusted author, made ready by an untrusted writer, hold
// untrusted_trigger rows. They have low numbers. They must not fill the cap.
func TestTicketJunkHeldTicketsDoNotFillTheCap(t *testing.T) {
	w := newTicketWorld(t)
	rd := NewTicketReader(w.e.h, w.e.s.(TicketStore))
	rd.SetCap(1)
	w.e.src.Tickets = rd
	w.heldReason = api.HeldUntrustedTrigger
	junk1, junk2 := w.ticket("alice"), w.ticket("alice")
	for i, n := range []int{junk1, junk2} {
		w.ready(n, w.id("carol")) // an untrusted writer
		w.runOf(n, "r_0000000000000000000000000"+string(rune('j'+i)), api.PhaseHeld)
	}
	w.heldReason = ""
	good := w.ticket("alice")
	w.ready(good, w.id("alice"))
	g, r := w.gather()
	if rep := g.TicketReport; !rep.CapHit || len(rep.Unread) != 2 {
		t.Fatalf("%+v", rep)
	}
	if len(g.Snapshot.Tickets.V) != 1 || g.Snapshot.Tickets.V[0].Number != good {
		t.Fatalf("%+v", g.Snapshot.Tickets)
	}
	if st := starts(r); len(st) != 1 || st[0].Ticket != good {
		t.Fatalf("%+v", r)
	}
}
