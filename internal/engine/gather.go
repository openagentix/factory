package engine

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/store"
)

// Sources is everything the gatherer reads from. Nothing is global, and there
// is no clock: time comes from the host.
type Sources struct {
	// Repository is the --repo value, as owner/name.
	Repository string
	Store      StateStore
	Host       Host
	Mirror     Mirror
	Fetcher    Fetcher
	// Harnesses is the set of harnesses installed on this machine.
	Harnesses *harness.Set
	MachineID string
	Demo      bool
	// RunIDs makes a fresh run id. The driver passes api.NewRunID.
	RunIDs      func() (string, error)
	AdoptLimits repo.Limits
	// Tickets fills the tickets part. Nil means UnsetTickets.
	Tickets TicketReader
}

// Input is what only the caller knows.
type Input struct {
	// Start is true in the first cycle after the process started.
	Start bool
	// Live holds the ids of runs with a live handle in this process.
	Live orchestrator.Read[map[string]bool]
}

// Gathered is the result of one gather.
type Gathered struct {
	Snapshot orchestrator.Snapshot
	// Config is the loaded configuration, nil unless Snapshot.Config is good.
	Config *config.Config
	// Labels are the stored fixed label ids, checked against the host.
	Labels orchestrator.Read[LabelIDs]
	// Trust is the trusted list with the factory's identity.
	Trust orchestrator.Read[*Trust]
	// Goals is what the goal step did.
	Goals GoalReport
	// TicketReport is what the ticket step did, when the reader reports it.
	TicketReport TicketReport
}

// Gather reads everything one cycle needs and fills the snapshot, except the
// tickets, which a TicketReader fills. The order is fixed: the host time, the
// default branch (fetch, adopt into the mirror with a compare and swap, read
// the host's head again), the configuration from exactly that commit, the
// machine, the pause flag, the runs, the levels, the open agent pull requests,
// the daily counts, the label ids, the trusted list, the run ids, the goal
// step, and last the tickets.
//
// Every part that could not be read in full is a failed Read with a code.
// When the label ids or the trusted list cannot be read, the tickets are not
// read and are failed too, so the plan holds everything. The goal step is the
// only part that writes (the goal record and its fixed comments). It runs only
// when the host time, the configuration, the label ids and the trusted list
// are good and the pause flag is read and not set.
func Gather(ctx context.Context, src Sources, in Input) Gathered {
	var g Gathered
	s := &g.Snapshot
	if src.Store == nil || src.Host == nil {
		// Nothing can be read. Every part of the zero snapshot is failed.
		return g
	}
	s.Start, s.Live, s.Repository = in.Start, in.Live, src.Repository
	if !in.Live.Good() {
		s.Live = orchestrator.Failed[map[string]bool](CodeLiveMissing)
	}

	s.Host = readHostTime(ctx, src.Host)
	s.Default = readDefault(ctx, src)
	s.Config, g.Config = readConfig(ctx, src, s.Default)
	s.Machine = readMachine(src)
	s.Paused = readPaused(ctx, src.Store)
	s.Runs = readRuns(ctx, src.Store)
	s.EndedDamaged = readEndedDamaged(ctx, src.Store)
	s.Levels = readLevels(ctx, src.Store, s.Config)
	s.OpenAgentPRs = readOpenPRs(ctx, src.Host)
	s.StartedToday = readStartedToday(ctx, src.Store, s.Config, s.Host)
	s.NewRunIDs = newRunIDs(src.RunIDs)

	g.Labels = ReadLabelIDs(ctx, src.Store, src.Host)
	g.Trust = readTrust(ctx, src.Host, g.Config, s.Config)

	ready := s.Host.Good() && s.Config.Good() && g.Labels.Good() && g.Trust.Good()
	if ready && s.Paused.Good() && !s.Paused.V {
		g.Goals = RunGoalStep(ctx, src.Host, src.Store, g.Labels.V, g.Trust.V)
	} else {
		g.Goals = GoalReport{Skip: GoalSkipNotReady}
	}

	switch {
	case !ready || !s.Runs.Good():
		s.Tickets = orchestrator.Failed[[]orchestrator.Ticket](CodeTicketsPrereq)
	default:
		reader := src.Tickets
		if reader == nil {
			reader = UnsetTickets{}
		}
		env := TicketEnv{Snapshot: *s, Config: g.Config, Labels: g.Labels.V, Trust: g.Trust.V, Goals: g.Goals}
		s.Tickets = reader.ReadTickets(ctx, env)
		if rep, ok := reader.(TicketReporter); ok {
			g.TicketReport = rep.Report()
		}
	}
	return g
}

var codeRE = regexp.MustCompile(`\A[a-z0-9_]{1,40}\z`)

func readHostTime(ctx context.Context, h Host) orchestrator.Read[time.Time] {
	t, err := h.HostTime(ctx)
	if err != nil || t.IsZero() {
		return orchestrator.Failed[time.Time](CodeHostTime)
	}
	return orchestrator.Ok(t)
}

// readDefault fetches the default branch, copies it into the mirror with a
// compare and swap on the mirror ref, and reads the host's head again. The
// part is good only when the mirror now names the fetched commit and the host
// still reports that commit under that name.
func readDefault(ctx context.Context, src Sources) orchestrator.Read[orchestrator.DefaultBranch] {
	fail := orchestrator.Failed[orchestrator.DefaultBranch]
	if src.Fetcher == nil || src.Mirror == nil || src.Host == nil {
		return fail(CodeFetch)
	}
	fb, err := src.Fetcher.Fetch(ctx)
	if err != nil || fb == nil {
		var moved *githost.HeadMovedError
		if errors.As(err, &moved) {
			return fail(CodeDefaultMoved)
		}
		return fail(CodeFetch)
	}
	defer fb.Close()
	name, commit := fb.Name(), fb.Commit()
	if name == "" || !api.ValidCommitID(commit) {
		return fail(CodeFetch)
	}
	old, err := src.Mirror.MirrorHead(ctx)
	if err != nil {
		return fail(CodeMirrorRead)
	}
	if err := src.Mirror.AdoptMirror(ctx, fb.GitDir(), commit, old, src.AdoptLimits); err != nil {
		var conflict *repo.RefConflictError
		var unknown *repo.RefStateUnknownError
		switch {
		case errors.As(err, &conflict):
			return fail(CodeMirrorConflict)
		case errors.As(err, &unknown):
			return fail(CodeMirrorUnknown)
		}
		return fail(CodeAdopt)
	}
	head, err := src.Mirror.MirrorHead(ctx)
	if err != nil {
		return fail(CodeMirrorRead)
	}
	if head != commit {
		return fail(CodeMirrorMoved)
	}
	info, err := src.Host.DefaultBranch(ctx)
	if err != nil {
		return fail(CodeHostHead)
	}
	if info.Name != name || info.Commit != commit {
		return fail(CodeDefaultMoved)
	}
	return orchestrator.Ok(orchestrator.DefaultBranch{Name: name, Commit: commit, HostHead: info.Commit})
}

// readConfig loads the configuration from exactly the adopted commit.
func readConfig(ctx context.Context, src Sources, d orchestrator.Read[orchestrator.DefaultBranch]) (orchestrator.Read[orchestrator.ConfigFacts], *config.Config) {
	fail := orchestrator.Failed[orchestrator.ConfigFacts]
	if !d.Good() {
		return fail(CodeNoDefault), nil
	}
	cfg, err := config.Load(ctx, src.Mirror, config.Request{Commit: d.V.Commit, Repository: src.Repository, Harnesses: src.Harnesses})
	if err != nil {
		code := "config_" + string(config.ReasonOf(err))
		if !codeRE.MatchString(code) {
			code = "config"
		}
		return fail(code), nil
	}
	facts := orchestrator.FromConfig(cfg)
	if !facts.Good() || facts.V.Commit != d.V.Commit {
		return fail("config"), nil
	}
	return facts, cfg
}

var machineIDRE = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,64}\z`)

func readMachine(src Sources) orchestrator.Read[orchestrator.Machine] {
	if !machineIDRE.MatchString(src.MachineID) || src.Harnesses == nil {
		return orchestrator.Failed[orchestrator.Machine](CodeMachine)
	}
	return orchestrator.Ok(orchestrator.Machine{ID: src.MachineID, Harnesses: src.Harnesses.Names(), Demo: src.Demo})
}

// readPaused reads the pause flag. A flag that was never written is a failed
// read, never "not paused".
func readPaused(ctx context.Context, st StateStore) orchestrator.Read[bool] {
	paused, set, err := st.GetPaused(ctx)
	switch {
	case err != nil:
		return orchestrator.Failed[bool](CodePauseRead)
	case !set:
		return orchestrator.Failed[bool](CodePauseUnset)
	}
	return orchestrator.Ok(paused)
}

// readRuns reads every run: the unfinished ones and the finished ones, so the
// finished runs of every ticket in view are among them. The ids of damaged
// rows come with them.
func readRuns(ctx context.Context, st StateStore) orchestrator.Read[orchestrator.RunSet] {
	runs, damaged, err := st.ListRuns(ctx, store.RunFilter{})
	if err != nil {
		return orchestrator.Failed[orchestrator.RunSet](CodeRuns)
	}
	set := orchestrator.RunSet{Runs: make([]orchestrator.RunView, 0, len(runs)), Damaged: slices.Clone(damaged)}
	for _, r := range runs {
		if r == nil {
			return orchestrator.Failed[orchestrator.RunSet](CodeRuns)
		}
		v := orchestrator.RunView{
			ID: r.ID, Task: r.Task, Ticket: r.Ticket, Goal: r.Goal, Attempt: r.Attempt, Phase: r.Phase,
			HeldReason: r.HeldReason, EndReason: r.EndReason, Key: r.ConcurrencyKey,
		}
		if r.Claim != nil {
			v.HasClaim, v.ClaimComment, v.ClaimReleased = true, r.Claim.Comment, r.Claim.Released
		}
		set.Runs = append(set.Runs, v)
	}
	return orchestrator.Ok(set)
}

func readEndedDamaged(ctx context.Context, st StateStore) orchestrator.Read[[]orchestrator.EndedDamaged] {
	list, err := st.ListEndedDamaged(ctx)
	if err != nil {
		return orchestrator.Failed[[]orchestrator.EndedDamaged](CodeEndedDamaged)
	}
	out := make([]orchestrator.EndedDamaged, 0, len(list))
	for _, d := range list {
		out = append(out, orchestrator.EndedDamaged{Run: d.Run, Task: d.Task, Ticket: d.Ticket, ClaimComment: d.ClaimComment, ClaimOpen: d.ClaimOpen})
	}
	return orchestrator.Ok(out)
}

// readLevels reads the stored level of each loaded task. The ceiling is the
// one in the task file. A level that was never set has Set false and the value
// off. A task with no ceiling is a failed read.
func readLevels(ctx context.Context, st StateStore, cfg orchestrator.Read[orchestrator.ConfigFacts]) map[string]orchestrator.Read[orchestrator.Level] {
	if !cfg.Good() {
		return nil
	}
	out := map[string]orchestrator.Read[orchestrator.Level]{}
	for _, t := range cfg.V.Tasks {
		if t.Task == nil || t.Task.Spec.Autonomy.Ceiling == nil || !t.Task.Spec.Autonomy.Ceiling.Valid() {
			out[t.Name] = orchestrator.Failed[orchestrator.Level](CodeCeiling)
			continue
		}
		v, set, err := st.GetLevel(ctx, t.Name)
		switch {
		case errors.Is(err, store.ErrDamagedLevel):
			out[t.Name] = orchestrator.Failed[orchestrator.Level](CodeLevelDamaged)
		case err != nil:
			out[t.Name] = orchestrator.Failed[orchestrator.Level](CodeLevelRead)
		case !v.Valid():
			out[t.Name] = orchestrator.Failed[orchestrator.Level](CodeLevelDamaged)
		case !set:
			out[t.Name] = orchestrator.Ok(orchestrator.Level{Value: api.LevelOff, Set: false, Ceiling: *t.Task.Spec.Autonomy.Ceiling})
		default:
			out[t.Name] = orchestrator.Ok(orchestrator.Level{Value: v, Set: true, Ceiling: *t.Task.Spec.Autonomy.Ceiling})
		}
	}
	return out
}

// readOpenPRs counts the open pull requests of the factory. A list that was
// cut short is a count that is unknown, and says so.
func readOpenPRs(ctx context.Context, h Host) orchestrator.Read[orchestrator.OpenPRs] {
	prs, err := h.ListAgentPullRequests(ctx, githost.PROpen)
	var cut *githost.TruncatedError
	switch {
	case errors.As(err, &cut):
		return orchestrator.Ok(orchestrator.OpenPRs{N: len(prs), Truncated: true})
	case err != nil:
		return orchestrator.Failed[orchestrator.OpenPRs](CodeAgentPRs)
	}
	return orchestrator.Ok(orchestrator.OpenPRs{N: len(prs)})
}

// readStartedToday counts, for each task that has a throttle, the runs that
// started in the last 24 hours of host time. Damaged rows or a negative count
// make it a failed read.
func readStartedToday(ctx context.Context, st StateStore, cfg orchestrator.Read[orchestrator.ConfigFacts], host orchestrator.Read[time.Time]) map[string]orchestrator.Read[int] {
	if !cfg.Good() {
		return nil
	}
	out := map[string]orchestrator.Read[int]{}
	for _, t := range cfg.V.Tasks {
		if t.Task == nil || t.Task.Spec.Trigger.Throttle == nil {
			continue
		}
		if !host.Good() {
			out[t.Name] = orchestrator.Failed[int](CodeHostTime)
			continue
		}
		n, damaged, err := st.CountStartedSince(ctx, t.Name, host.V.Add(-24*time.Hour))
		switch {
		case err != nil:
			out[t.Name] = orchestrator.Failed[int](CodeStartedRead)
		case len(damaged) > 0:
			out[t.Name] = orchestrator.Failed[int](CodeStartedDamaged)
		case n < 0:
			out[t.Name] = orchestrator.Failed[int](CodeStartedRead)
		default:
			out[t.Name] = orchestrator.Ok(n)
		}
	}
	return out
}

// newRunIDs makes a few fresh run ids. A failure, an id that is not valid and
// a repeat are left out, so the decision finds none and holds.
func newRunIDs(next func() (string, error)) []string {
	var out []string
	if next == nil {
		return out
	}
	for i := 0; i < 3; i++ {
		id, err := next()
		if err != nil {
			break
		}
		if !api.ValidRunID(id) || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

// readTrust joins the trusted list of the loaded configuration with the
// identity the propose token acts as.
func readTrust(ctx context.Context, h Host, cfg *config.Config, facts orchestrator.Read[orchestrator.ConfigFacts]) orchestrator.Read[*Trust] {
	if cfg == nil || !facts.Good() {
		return orchestrator.Failed[*Trust](CodeNoDefault)
	}
	f := cfg.Factory()
	if f == nil {
		return orchestrator.Failed[*Trust](CodeTrust)
	}
	self, err := h.Self(ctx)
	if err != nil {
		return orchestrator.Failed[*Trust](CodeTrustSelf)
	}
	t, err := NewTrust(f.Spec.TrustedLogins, self)
	if err != nil {
		return orchestrator.Failed[*Trust](CodeTrust)
	}
	t.UsePermissions(h)
	return orchestrator.Ok(t)
}

// Codes of a failed part.
const (
	CodeHostTime       = "host_time"
	CodeFetch          = "fetch"
	CodeDefaultMoved   = "default_moved"
	CodeAdopt          = "adopt"
	CodeMirrorConflict = "mirror_conflict"
	CodeMirrorMoved    = "mirror_moved"
	CodeMirrorRead     = "mirror_read"
	CodeMirrorUnknown  = "mirror_unknown"
	CodeHostHead       = "host_head"
	CodeNoDefault      = "no_default"
	CodeMachine        = "machine"
	CodePauseUnset     = "pause_unset"
	CodePauseRead      = "pause_read"
	CodeRuns           = "runs"
	CodeEndedDamaged   = "ended_damaged"
	CodeLevelRead      = "level_read"
	CodeLevelDamaged   = "level_damaged"
	CodeCeiling        = "ceiling"
	CodeAgentPRs       = "agent_prs"
	CodeStartedRead    = "started_read"
	CodeStartedDamaged = "started_damaged"
	CodeTrust          = "trust"
	CodeTrustSelf      = "trust_self"
	CodeLiveMissing    = "live_missing"
)
