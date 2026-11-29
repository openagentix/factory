package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// storeFails is a store where chosen reads fail or give odd answers.
type storeFails struct {
	StateStore
	listRuns     func() ([]*api.Run, []string, error)
	listEnded    func() ([]store.EndedDamaged, error)
	getLevel     func(task string) (api.Level, bool, error)
	countStarted func(task string, since time.Time) (int, []string, error)
	getPaused    func() (bool, bool, error)
	since        *time.Time
	listApproved func() ([]int, error)
	unapprove    func() error
	// getGoalFrom makes GetGoal fail from this call on (1 is the first). 0 is never.
	getGoalFrom int
	getGoalN    int
}

func (s *storeFails) ListRuns(ctx context.Context, f store.RunFilter) ([]*api.Run, []string, error) {
	if s.listRuns != nil {
		return s.listRuns()
	}
	return s.StateStore.ListRuns(ctx, f)
}
func (s *storeFails) ListEndedDamaged(ctx context.Context) ([]store.EndedDamaged, error) {
	if s.listEnded != nil {
		return s.listEnded()
	}
	return s.StateStore.ListEndedDamaged(ctx)
}
func (s *storeFails) GetLevel(ctx context.Context, task string) (api.Level, bool, error) {
	if s.getLevel != nil {
		return s.getLevel(task)
	}
	return s.StateStore.GetLevel(ctx, task)
}
func (s *storeFails) CountStartedSince(ctx context.Context, task string, since time.Time) (int, []string, error) {
	if s.since != nil {
		*s.since = since
	}
	if s.countStarted != nil {
		return s.countStarted(task, since)
	}
	return s.StateStore.CountStartedSince(ctx, task, since)
}
func (s *storeFails) GetPaused(ctx context.Context) (bool, bool, error) {
	if s.getPaused != nil {
		return s.getPaused()
	}
	return s.StateStore.GetPaused(ctx)
}

func TestGatherHostTime(t *testing.T) {
	e := newEnv(t, true)
	e.src.Host = newFlaky(e.h, "HostTime", errBoom)
	s := e.gather().Snapshot
	if s.Host.Good() || s.Host.Err != CodeHostTime {
		t.Fatalf("%+v", s.Host)
	}
	// The window of the daily limit needs the host's time.
	if n := s.StartedToday["implement"]; n.Good() || n.Err != CodeHostTime {
		t.Fatalf("%+v", n)
	}
	noSecrets(t, s.Host.Err)
}

func TestGatherPaused(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, false)
	if p := e.gather().Snapshot.Paused; p.Good() || p.Err != CodePauseUnset {
		t.Fatalf("an unset flag must be a failed read: %+v", p)
	}
	if err := e.s.SetPaused(ctx, true); err != nil {
		t.Fatal(err)
	}
	if p := e.gather().Snapshot.Paused; !p.Good() || !p.V {
		t.Fatalf("%+v", p)
	}
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	if p := e.gather().Snapshot.Paused; !p.Good() || p.V {
		t.Fatalf("%+v", p)
	}
	e.src.Store = &storeFails{StateStore: e.s, getPaused: func() (bool, bool, error) { return false, true, store.ErrDamaged }}
	if p := e.gather().Snapshot.Paused; p.Good() || p.Err != CodePauseRead {
		t.Fatalf("%+v", p)
	}
	// A set flag that reads "not paused" with an error is still failed.
	e.src.Store = &storeFails{StateStore: e.s, getPaused: func() (bool, bool, error) { return false, true, errBoom }}
	if p := e.gather().Snapshot.Paused; p.Good() {
		t.Fatalf("%+v", p)
	}
}

func TestGatherRuns(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, false)
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	mk := func(id string, ticket int, phase api.Phase) *api.Run {
		r := &api.Run{ID: id, Task: "implement", Attempt: 1, Goal: 40, Ticket: ticket, Mode: "autonomous", Method: "builtin", MethodUsed: "builtin",
			Trigger: api.TriggerRef{Kind: "issueLabeled", Ref: "#1"}, Phase: phase, CreatedAt: now, ConcurrencyKey: "issue-1"}
		return r
	}
	_ = ctx
	_ = mk
	runs := []*api.Run{
		{ID: "r_a", Task: "implement", Ticket: 5, Goal: 40, Attempt: 2, Phase: api.PhaseHeld, HeldReason: api.HeldCap, ConcurrencyKey: "k5"},
		{ID: "r_b", Task: "implement", Ticket: 6, Goal: 40, Attempt: 1, Phase: api.PhaseFailed, EndReason: api.EndClaimLost, Claim: &api.RunClaim{Comment: 77, Released: false}},
		{ID: "r_c", Task: "implement", Ticket: 7, Goal: 41, Attempt: 1, Phase: api.PhaseWorking},
	}
	e.src.Store = &storeFails{StateStore: e.s, listRuns: func() ([]*api.Run, []string, error) { return runs, []string{"r_bad"}, nil }}
	got := e.gather().Snapshot.Runs
	if !got.Good() || len(got.V.Runs) != 3 || len(got.V.Damaged) != 1 || got.V.Damaged[0] != "r_bad" {
		t.Fatalf("%+v", got)
	}
	want := []orchestrator.RunView{
		{ID: "r_a", Task: "implement", Ticket: 5, Goal: 40, Attempt: 2, Phase: api.PhaseHeld, HeldReason: api.HeldCap, Key: "k5"},
		{ID: "r_b", Task: "implement", Ticket: 6, Goal: 40, Attempt: 1, Phase: api.PhaseFailed, EndReason: api.EndClaimLost, HasClaim: true, ClaimComment: 77},
		{ID: "r_c", Task: "implement", Ticket: 7, Goal: 41, Attempt: 1, Phase: api.PhaseWorking},
	}
	for i, w := range want {
		if got.V.Runs[i] != w {
			t.Errorf("run %d: %+v, want %+v", i, got.V.Runs[i], w)
		}
	}
	// A failed list is a failed part, and a nil run is damage, never skipped.
	e.src.Store = &storeFails{StateStore: e.s, listRuns: func() ([]*api.Run, []string, error) { return nil, nil, errBoom }}
	if r := e.gather().Snapshot.Runs; r.Good() || r.Err != CodeRuns {
		t.Fatalf("%+v", r)
	}
	e.src.Store = &storeFails{StateStore: e.s, listRuns: func() ([]*api.Run, []string, error) { return []*api.Run{nil}, nil, nil }}
	if r := e.gather().Snapshot.Runs; r.Good() {
		t.Fatalf("a nil run read as good: %+v", r)
	}
}

func TestGatherEndedDamaged(t *testing.T) {
	e := newEnv(t, false)
	e.src.Store = &storeFails{StateStore: e.s, listEnded: func() ([]store.EndedDamaged, error) {
		return []store.EndedDamaged{{Run: "r_x", Task: "implement", Ticket: 9, ClaimComment: 5, ClaimOpen: true}}, nil
	}}
	got := e.gather().Snapshot.EndedDamaged
	if !got.Good() || len(got.V) != 1 || got.V[0] != (orchestrator.EndedDamaged{Run: "r_x", Task: "implement", Ticket: 9, ClaimComment: 5, ClaimOpen: true}) {
		t.Fatalf("%+v", got)
	}
	e.src.Store = &storeFails{StateStore: e.s, listEnded: func() ([]store.EndedDamaged, error) { return nil, errBoom }}
	if got := e.gather().Snapshot.EndedDamaged; got.Good() || got.Err != CodeEndedDamaged {
		t.Fatalf("%+v", got)
	}
}

func TestGatherLevels(t *testing.T) {
	e := newEnv(t, false)
	// Not set: Set is false and the value is off.
	l := e.gather().Snapshot.Levels["implement"]
	if !l.Good() || l.V.Set || l.V.Value != api.LevelOff || l.V.Ceiling != 2 {
		t.Fatalf("%+v", l)
	}
	e.setLevel(1)
	if l := e.gather().Snapshot.Levels["implement"]; !l.Good() || !l.V.Set || l.V.Value != 1 {
		t.Fatalf("%+v", l)
	}
	e.src.Store = &storeFails{StateStore: e.s, getLevel: func(string) (api.Level, bool, error) { return 2, true, store.ErrDamagedLevel }}
	if l := e.gather().Snapshot.Levels["implement"]; l.Good() || l.Err != CodeLevelDamaged {
		t.Fatalf("%+v", l)
	}
	e.src.Store = &storeFails{StateStore: e.s, getLevel: func(string) (api.Level, bool, error) { return 2, true, errBoom }}
	if l := e.gather().Snapshot.Levels["implement"]; l.Good() || l.Err != CodeLevelRead {
		t.Fatalf("%+v", l)
	}
	// A level that is not a level.
	e.src.Store = &storeFails{StateStore: e.s, getLevel: func(string) (api.Level, bool, error) { return 9, true, nil }}
	if l := e.gather().Snapshot.Levels["implement"]; l.Good() {
		t.Fatalf("%+v", l)
	}
}

func TestGatherOpenAgentPullRequests(t *testing.T) {
	e := newEnv(t, false)
	for i, head := range []string{"factory/r_1", "factory/r_2"} {
		_ = i
		if err := e.h.PushBranch(context.Background(), "", e.c2, head); err != nil {
			t.Fatal(err)
		}
		if _, err := e.h.SeedPullRequest("factory-bot", head, "main"); err != nil {
			t.Fatal(err)
		}
	}
	if p := e.gather().Snapshot.OpenAgentPRs; !p.Good() || p.V.N != 2 || p.V.Truncated {
		t.Fatalf("%+v", p)
	}
	// A cut list: the count is unknown and says so.
	fh := newFlaky(e.h, "ListAgentPullRequests", &githost.TruncatedError{Read: 1, Reason: "x"})
	fh.prs = []githost.PullRequest{{Number: 1}}
	e.src.Host = fh
	if p := e.gather().Snapshot.OpenAgentPRs; !p.Good() || !p.V.Truncated {
		t.Fatalf("%+v", p)
	}
	e.src.Host = newFlaky(e.h, "ListAgentPullRequests", errBoom)
	if p := e.gather().Snapshot.OpenAgentPRs; p.Good() || p.Err != CodeAgentPRs {
		t.Fatalf("%+v", p)
	}
	e.src.Host = newFlaky(e.h, "ListAgentPullRequests", githost.ErrRepositoryMoved)
	if p := e.gather().Snapshot.OpenAgentPRs; p.Good() {
		t.Fatalf("%+v", p)
	}
}

func TestGatherStartedToday(t *testing.T) {
	e := newEnv(t, true)
	var since time.Time
	e.src.Store = &storeFails{StateStore: e.s, since: &since, countStarted: func(task string, _ time.Time) (int, []string, error) {
		if task != "implement" {
			t.Errorf("task %q", task)
		}
		return 3, nil, nil
	}}
	g := e.gather()
	n := g.Snapshot.StartedToday["implement"]
	if !n.Good() || n.V != 3 {
		t.Fatalf("%+v", n)
	}
	if want := g.Snapshot.Host.V.Add(-24 * time.Hour); !since.Equal(want) {
		t.Fatalf("since %v, want host time minus 24 hours %v", since, want)
	}
	// Damaged rows make it a failed read.
	e.src.Store = &storeFails{StateStore: e.s, countStarted: func(string, time.Time) (int, []string, error) { return 1, []string{"r_bad"}, nil }}
	if n := e.gather().Snapshot.StartedToday["implement"]; n.Good() || n.Err != CodeStartedDamaged {
		t.Fatalf("%+v", n)
	}
	e.src.Store = &storeFails{StateStore: e.s, countStarted: func(string, time.Time) (int, []string, error) { return 0, nil, errBoom }}
	if n := e.gather().Snapshot.StartedToday["implement"]; n.Good() || n.Err != CodeStartedRead {
		t.Fatalf("%+v", n)
	}
	e.src.Store = &storeFails{StateStore: e.s, countStarted: func(string, time.Time) (int, []string, error) { return -1, nil, nil }}
	if n := e.gather().Snapshot.StartedToday["implement"]; n.Good() {
		t.Fatalf("a negative count: %+v", n)
	}
	// A task with no throttle has no entry, and no read is made.
	e2 := newEnv(t, false)
	var called bool
	e2.src.Store = &storeFails{StateStore: e2.s, countStarted: func(string, time.Time) (int, []string, error) { called = true; return 0, nil, nil }}
	if m := e2.gather().Snapshot.StartedToday; len(m) != 0 || called {
		t.Fatalf("%v %v", m, called)
	}
}

func TestGatherRunIDs(t *testing.T) {
	e := newEnv(t, false)
	e.src.RunIDs = func() (string, error) { return "r_dup", nil }
	if ids := e.gather().Snapshot.NewRunIDs; len(ids) != 1 || ids[0] != "r_dup" {
		t.Fatalf("a repeated id must be dropped: %v", ids)
	}
	e.src.RunIDs = func() (string, error) { return "bad id", nil }
	if ids := e.gather().Snapshot.NewRunIDs; len(ids) != 0 {
		t.Fatalf("%v", ids)
	}
	e.src.RunIDs = func() (string, error) { return "", errors.New("no randomness") }
	if ids := e.gather().Snapshot.NewRunIDs; len(ids) != 0 {
		t.Fatalf("%v", ids)
	}
	e.src.RunIDs = nil
	if ids := e.gather().Snapshot.NewRunIDs; len(ids) != 0 {
		t.Fatalf("%v", ids)
	}
}

func TestGatherMachine(t *testing.T) {
	e := newEnv(t, false)
	e.src.Demo = true
	if m := e.gather().Snapshot.Machine; !m.Good() || !m.V.Demo {
		t.Fatalf("%+v", m)
	}
	for _, id := range []string{"", "has space", strings.Repeat("a", 65), "a/b"} {
		e.src.MachineID = id
		if m := e.gather().Snapshot.Machine; m.Good() || m.Err != CodeMachine {
			t.Errorf("id %q: %+v", id, m)
		}
	}
	e.src.MachineID = "ok"
	e.src.Harnesses = nil
	if m := e.gather().Snapshot.Machine; m.Good() {
		t.Fatalf("no harness set: %+v", m)
	}
}

func TestGatherConfigFailures(t *testing.T) {
	e := newEnv(t, false)
	e.src.Repository = "other/repo"
	g := e.gather()
	s := g.Snapshot
	if s.Config.Good() || !strings.HasPrefix(s.Config.Err, "config_") || g.Config != nil {
		t.Fatalf("%+v", s.Config)
	}
	noSecrets(t, s.Config.Err)
	if !s.Default.Good() {
		t.Fatalf("the default branch was read fine: %+v", s.Default)
	}
	if g.Trust.Good() || s.Tickets.Good() || len(s.Levels) != 0 {
		t.Fatalf("parts that need the configuration are good")
	}
	e.src.Repository = "not a repo"
	if c := e.gather().Snapshot.Config; c.Good() {
		t.Fatalf("%+v", c)
	}
}

func TestGatherLabelsAndTrustFailuresHoldTheTickets(t *testing.T) {
	var calls []TicketEnv
	// No stored label ids.
	e := newEnv(t, false)
	e.src.Store = &storeFails{StateStore: e.s}
	if _, err := e.s.GetFixedLabelIDs(context.Background(), githost.FixedLabels()); err != nil {
		t.Fatal(err)
	}
	if err := e.s.ReplaceFixedLabelIDs(context.Background(), map[string]string{githost.LabelGoal: e.ids[githost.LabelApproved], githost.LabelApproved: e.ids[githost.LabelGoal]}); err != nil {
		t.Fatal(err)
	}
	e.src.Tickets = stubTickets{list: []orchestrator.Ticket{readyTicket(1)}, calls: &calls}
	g := e.gather()
	if g.Labels.Good() || g.Snapshot.Tickets.Good() || g.Snapshot.Tickets.Err != CodeTicketsPrereq || len(calls) != 0 {
		t.Fatalf("labels %+v tickets %+v calls %d", g.Labels, g.Snapshot.Tickets, len(calls))
	}
	if r := orchestrator.Plan(g.Snapshot); r.Global != api.HeldReadFailed {
		t.Fatalf("global %q", r.Global)
	}
	// The host cannot say who the factory is.
	e = newEnv(t, false)
	e.src.Host = newFlaky(e.h, "Self", errBoom)
	e.src.Tickets = stubTickets{list: []orchestrator.Ticket{readyTicket(1)}, calls: &calls}
	g = e.gather()
	if g.Trust.Good() || g.Trust.Err != CodeTrustSelf || g.Snapshot.Tickets.Good() {
		t.Fatalf("trust %+v tickets %+v", g.Trust, g.Snapshot.Tickets)
	}
	// The factory's own account is not on the list.
	e = newEnv(t, false)
	e.h.SetUserID("factory-bot", 12345)
	g = e.gather()
	if g.Trust.Good() || g.Trust.Err != CodeTrust {
		t.Fatalf("trust %+v", g.Trust)
	}
}

func TestGatherGoalStep(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, false)
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	num := e.h.SeedIssue("Goal", goodBody, "alice", "MEMBER")
	e.h.SimulateLabelAs(num, githost.LabelGoal, alice)
	e.h.SimulateLabelAs(num, githost.LabelApproved, alice)
	g := e.gather()
	if !g.Goals.Ran || len(g.Goals.Results) != 1 || g.Goals.Results[0].Kind != GoalApproveAndEcho || g.Goals.Results[0].Err != "" {
		t.Fatalf("%+v", g.Goals)
	}
	goal, err := e.s.GetGoal(ctx, num)
	if err != nil || !goal.Approved || goal.EchoComment == 0 {
		t.Fatalf("%+v %v", goal, err)
	}
	// Next cycle: nothing more is posted.
	g = e.gather()
	if len(g.Goals.Results) != 1 || g.Goals.Results[0].Kind != GoalAlreadyApproved {
		t.Fatalf("%+v", g.Goals)
	}
	cs, _ := e.h.ListComments(ctx, num, time.Time{})
	if len(cs) != 1 {
		t.Fatalf("%d comments", len(cs))
	}
	// A person removes the label: un-approved.
	e.h.SimulateUnlabelAs(num, githost.LabelApproved, alice)
	g = e.gather()
	if g.Goals.Results[0].Kind != GoalUnapprove {
		t.Fatalf("%+v", g.Goals)
	}
	if goal, _ := e.s.GetGoal(ctx, num); goal.Approved {
		t.Fatal("still approved")
	}
	// A goal that is closed and approved in the store is un-approved too.
	e.h.SimulateLabelAs(num, githost.LabelApproved, bob)
	g = e.gather()
	if g.Goals.Results[0].Kind != GoalReapprove {
		t.Fatalf("%+v", g.Goals)
	}
	e.h.CloseIssue(num)
	g = e.gather()
	if g.Goals.Results[0].Kind != GoalUnapprove {
		t.Fatalf("%+v", g.Goals)
	}
	// A closed goal that is not approved is not even read.
	e.src.Host = newFlaky(e.h, "IssueFacts", errBoom)
	g = e.gather()
	if len(g.Goals.Results) != 0 {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestGatherGoalStepIsSkippedWhenNotSafe(t *testing.T) {
	ctx := context.Background()
	mkGoal := func(e *env) int {
		num := e.h.SeedIssue("Goal", goodBody, "alice", "MEMBER")
		e.h.SimulateLabelAs(num, githost.LabelGoal, alice)
		e.h.SimulateLabelAs(num, githost.LabelApproved, alice)
		return num
	}
	// Paused flag unset, then set.
	for _, paused := range []*bool{nil, ptr(true)} {
		e := newEnv(t, false)
		num := mkGoal(e)
		if paused != nil {
			if err := e.s.SetPaused(ctx, *paused); err != nil {
				t.Fatal(err)
			}
		}
		g := e.gather()
		if g.Goals.Ran || g.Goals.Skip != GoalSkipNotReady {
			t.Fatalf("%+v", g.Goals)
		}
		if _, err := e.s.GetGoal(ctx, num); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a goal was recorded: %v", err)
		}
	}
	// No config (wrong repository).
	e := newEnv(t, false)
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	mkGoal(e)
	e.src.Repository = "other/repo"
	if g := e.gather(); g.Goals.Ran {
		t.Fatalf("%+v", g.Goals)
	}
}

func TestGatherGoalStepListFailures(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, false)
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	e.src.Host = newFlaky(e.h, "ListOpenIssues", errBoom)
	g := e.gather()
	if !g.Goals.Ran || g.Goals.ListErr != GoalListFailed {
		t.Fatalf("%+v", g.Goals)
	}
	// A failed goal read does not stop the other goals.
	e = newEnv(t, false)
	if err := e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	a := e.h.SeedIssue("Goal A", goodBody, "alice", "MEMBER")
	b := e.h.SeedIssue("Goal B", goodBody, "alice", "MEMBER")
	for _, n := range []int{a, b} {
		e.h.SimulateLabelAs(n, githost.LabelGoal, alice)
		e.h.SimulateLabelAs(n, githost.LabelApproved, alice)
	}
	e.h.SimulateCutIssueFacts(a, "events")
	g = e.gather()
	if len(g.Goals.Results) != 2 || g.Goals.Results[0].Err != GoalErrFacts || g.Goals.Results[1].Err != "" || g.Goals.Results[1].Kind != GoalApproveAndEcho {
		t.Fatalf("%+v", g.Goals)
	}
}

func ptr[T any](v T) *T { return &v }

func (s *storeFails) ListApprovedGoals(ctx context.Context) ([]int, error) {
	if s.listApproved != nil {
		return s.listApproved()
	}
	return s.StateStore.ListApprovedGoals(ctx)
}

func (s *storeFails) UnapproveGoal(ctx context.Context, n int) error {
	if s.unapprove != nil {
		if err := s.unapprove(); err != nil {
			return err
		}
	}
	return s.StateStore.UnapproveGoal(ctx, n)
}

func (s *storeFails) GetGoal(ctx context.Context, n int) (store.Goal, error) {
	s.getGoalN++
	if s.getGoalFrom > 0 && s.getGoalN >= s.getGoalFrom {
		return store.Goal{}, errBoom
	}
	return s.StateStore.GetGoal(ctx, n)
}
