package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
)

func TestGatherFillsEveryPart(t *testing.T) {
	e := newEnv(t, true)
	e.setLevel(2)
	if err := e.s.SetPaused(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	g := e.gather()
	s := g.Snapshot

	if !s.Host.Good() || s.Host.V.IsZero() {
		t.Fatalf("host %+v", s.Host)
	}
	if s.Repository != "demo/demo" || s.Start {
		t.Fatalf("repository %q start %v", s.Repository, s.Start)
	}
	if !s.Default.Good() || s.Default.V != (orchestrator.DefaultBranch{Name: "main", Commit: e.c2, HostHead: e.c2}) {
		t.Fatalf("default %+v", s.Default)
	}
	head, err := e.mirror.MirrorHead(context.Background())
	if err != nil || head != e.c2 {
		t.Fatalf("mirror %q %v", head, err)
	}
	if !s.Config.Good() || s.Config.V.Commit != e.c2 || s.Config.V.Repository != "Demo/Demo" || len(s.Config.V.Tasks) != 1 || !s.Config.V.Tasks[0].Runnable {
		t.Fatalf("config %+v", s.Config)
	}
	if g.Config == nil || g.Config.Commit() != e.c2 {
		t.Fatal("the loaded configuration is not returned")
	}
	if !s.Machine.Good() || s.Machine.V.ID != "alice-laptop" || len(s.Machine.V.Harnesses) != 1 || s.Machine.V.Harnesses[0] != "claude-code" || s.Machine.V.Demo {
		t.Fatalf("machine %+v", s.Machine)
	}
	if !s.Paused.Good() || s.Paused.V {
		t.Fatalf("paused %+v", s.Paused)
	}
	if !s.Runs.Good() || len(s.Runs.V.Runs) != 0 || len(s.Runs.V.Damaged) != 0 {
		t.Fatalf("runs %+v", s.Runs)
	}
	if !s.EndedDamaged.Good() || len(s.EndedDamaged.V) != 0 {
		t.Fatalf("ended damaged %+v", s.EndedDamaged)
	}
	if l := s.Levels["implement"]; !l.Good() || l.V != (orchestrator.Level{Value: 2, Set: true, Ceiling: 2}) {
		t.Fatalf("level %+v", l)
	}
	if !s.OpenAgentPRs.Good() || s.OpenAgentPRs.V.N != 0 || s.OpenAgentPRs.V.Truncated {
		t.Fatalf("prs %+v", s.OpenAgentPRs)
	}
	if n := s.StartedToday["implement"]; !n.Good() || n.V != 0 {
		t.Fatalf("started today %+v", n)
	}
	if len(s.NewRunIDs) != 3 {
		t.Fatalf("run ids %v", s.NewRunIDs)
	}
	if !s.Live.Good() {
		t.Fatalf("live %+v", s.Live)
	}
	if !g.Labels.Good() || !g.Trust.Good() {
		t.Fatalf("labels %+v trust %+v", g.Labels, g.Trust)
	}
	if s.Tickets.Good() || s.Tickets.Err != CodeTicketsUnset {
		t.Fatalf("tickets must stay failed without a reader: %+v", s.Tickets)
	}
	if *e.closed != 1 {
		t.Fatalf("the fetched repository was closed %d times", *e.closed)
	}
}

func TestGatherPassesStartAndLive(t *testing.T) {
	e := newEnv(t, false)
	live := orchestrator.Ok(map[string]bool{"r_x": true})
	g := Gather(context.Background(), e.src, Input{Start: true, Live: live})
	if !g.Snapshot.Start || !g.Snapshot.Live.Good() || !g.Snapshot.Live.V["r_x"] {
		t.Fatalf("%+v", g.Snapshot)
	}
	// Live not given is a failed read, not an empty map.
	g = Gather(context.Background(), e.src, Input{})
	if g.Snapshot.Live.Good() {
		t.Fatalf("a missing Live read as good: %+v", g.Snapshot.Live)
	}
}

// The snapshot is fit to decide on: with a stub ticket reader the plan has no
// global hold and starts the run.
func TestGatherFeedsPlan(t *testing.T) {
	e := newEnv(t, false)
	e.setLevel(2)
	if err := e.s.SetPaused(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	e.src.Tickets = stubTickets{list: []orchestrator.Ticket{readyTicket(42)}}
	g := e.gather()
	r := orchestrator.Plan(g.Snapshot)
	if r.Global != "" || len(r.Refused) != 0 {
		t.Fatalf("global %q refused %v held %+v", r.Global, r.Refused, r.Held)
	}
	var started []orchestrator.StartWork
	for _, a := range r.Actions {
		if s, ok := a.(orchestrator.StartWork); ok {
			started = append(started, s)
		}
	}
	if len(started) != 1 || started[0].Base != e.c2 || started[0].Ticket != 42 {
		t.Fatalf("%+v", r)
	}
}

type stubTickets struct {
	list  []orchestrator.Ticket
	calls *[]TicketEnv
}

func (s stubTickets) ReadTickets(_ context.Context, env TicketEnv) orchestrator.Read[[]orchestrator.Ticket] {
	if s.calls != nil {
		*s.calls = append(*s.calls, env)
	}
	return orchestrator.Ok(s.list)
}

func readyTicket(n int) orchestrator.Ticket {
	return orchestrator.Ticket{
		Number: n, Goal: 40, Open: true, Ready: true, BodyHash: strings.Repeat("a", 64),
		LabelActor:        orchestrator.Ok(orchestrator.LabelActor{Known: true, CanWrite: true}),
		ActorTrusted:      orchestrator.Ok(true),
		TicketTrusted:     orchestrator.Ok(true),
		GoalKnown:         orchestrator.Ok(true),
		GoalApproved:      orchestrator.Ok(true),
		Question:          orchestrator.Ok(orchestrator.QuestionState{}),
		DepsInStaging:     orchestrator.Ok(true),
		ManifestInStaging: orchestrator.Ok(true),
		Counts: orchestrator.TicketCounts{
			Attempts: orchestrator.Ok(orchestrator.Count{}), CutOffs: orchestrator.Ok(orchestrator.Count{}), ClaimLost: orchestrator.Ok(orchestrator.Count{}),
		},
	}
}

func TestGatherTicketReaderGetsTheEnvironment(t *testing.T) {
	e := newEnv(t, false)
	var calls []TicketEnv
	e.src.Tickets = stubTickets{list: []orchestrator.Ticket{readyTicket(7)}, calls: &calls}
	g := e.gather()
	if len(calls) != 1 || !g.Snapshot.Tickets.Good() || len(g.Snapshot.Tickets.V) != 1 {
		t.Fatalf("calls %d tickets %+v", len(calls), g.Snapshot.Tickets)
	}
	env := calls[0]
	if env.Config == nil || env.Trust == nil || env.Labels.ID(githost.LabelReady) == "" || !env.Snapshot.Host.Good() || !env.Snapshot.Default.Good() {
		t.Fatalf("%+v", env)
	}
}

func TestGatherDefaultBranchFailures(t *testing.T) {
	type tc struct {
		name string
		prep func(e *env)
		code string
	}
	cases := []tc{
		{"the fetch fails", func(e *env) { e.src.Fetcher = fakeFetcher{err: errBoom} }, CodeFetch},
		{"the head moved during the fetch", func(e *env) {
			e.src.Fetcher = fakeFetcher{err: &githost.HeadMovedError{Reported: e.c2, Fetched: e.c1}}
		}, CodeDefaultMoved},
		{"the host's head is not the fetched commit", func(e *env) {
			e.src.Fetcher = fakeFetcher{fetched: fakeFetched{name: "main", commit: e.c1, dir: e.srcDir, closed: e.closed}}
		}, CodeDefaultMoved},
		{"the branch has another name", func(e *env) {
			e.src.Fetcher = fakeFetcher{fetched: fakeFetched{name: "trunk", commit: e.c2, dir: e.srcDir, closed: e.closed}}
		}, CodeDefaultMoved},
		{"the commit is not a full id", func(e *env) {
			e.src.Fetcher = fakeFetcher{fetched: fakeFetched{name: "main", commit: "HEAD", dir: e.srcDir, closed: e.closed}}
		}, CodeFetch},
		{"the objects are not in the source", func(e *env) {
			e.src.Fetcher = fakeFetcher{fetched: fakeFetched{name: "main", commit: strings.Repeat("b", 40), dir: e.srcDir, closed: e.closed}}
		}, CodeAdopt},
		{"the mirror moved before the swap", func(e *env) { e.src.Mirror = &lyingMirror{Repo: e.mirror, firstHead: e.c1} }, CodeMirrorConflict},
		{"the mirror is not where it was put", func(e *env) { e.src.Mirror = &lyingMirror{Repo: e.mirror, laterHead: e.c1} }, CodeMirrorMoved},
		{"the mirror cannot be read", func(e *env) { e.src.Mirror = &lyingMirror{Repo: e.mirror, headErr: errBoom} }, CodeMirrorRead},
		{"the host cannot give the head", func(e *env) { e.src.Host = newFlaky(e.h, "DefaultBranch", errBoom) }, CodeHostHead},
	}
	for _, c := range cases {
		e := newEnv(t, true)
		e.setLevel(2)
		c.prep(e)
		g := e.gather()
		s := g.Snapshot
		if s.Default.Good() || s.Default.Err != c.code {
			t.Errorf("%s: default %+v, want code %q", c.name, s.Default, c.code)
		}
		noSecrets(t, s.Default.Err)
		// Everything that depends on the commit fails with it.
		if s.Config.Good() || g.Config != nil || g.Trust.Good() || s.Tickets.Good() || len(s.Levels) != 0 || len(s.StartedToday) != 0 {
			t.Errorf("%s: parts that need the commit are good: config %+v trust %+v tickets %+v levels %v", c.name, s.Config, g.Trust, s.Tickets, s.Levels)
		}
		// The fetched repository was closed on every path that got one.
		if c.name != "the fetch fails" && c.name != "the head moved during the fetch" && *e.closed != 1 {
			t.Errorf("%s: closed %d times", c.name, *e.closed)
		}
		if len(orchestrator.Plan(s).Actions) != 0 {
			t.Errorf("%s: a plan was made", c.name)
		}
	}
}

func TestGatherWithoutStoreOrHostReadsNothing(t *testing.T) {
	g := Gather(context.Background(), Sources{Repository: "demo/demo"}, Input{})
	s := g.Snapshot
	if s.Host.Good() || s.Default.Good() || s.Config.Good() || s.Paused.Good() || s.Runs.Good() || s.Tickets.Good() || g.Labels.Good() || g.Trust.Good() {
		t.Fatalf("%+v", g)
	}
	if r := orchestrator.Plan(s); r.Global != "read_failed" || len(r.Actions) != 0 {
		t.Fatalf("%+v", r)
	}
}
