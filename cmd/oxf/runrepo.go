package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/engine"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

const runUsage = "Usage: oxf run --repo owner/name [--once]   or   oxf run --demo [--once]"

// parseRepoFlags reads --repo and the flags in allowed. It accepts both
// "--repo x" and "--repo=x". Anything else is an error.
func parseRepoFlags(args []string, boolFlags ...string) (repoArg string, bools map[string]bool, ok bool) {
	bools = map[string]bool{}
	allowed := map[string]bool{}
	for _, b := range boolFlags {
		allowed[b] = true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--repo":
			if i+1 >= len(args) || repoArg != "" {
				return "", nil, false
			}
			i++
			repoArg = args[i]
		case strings.HasPrefix(a, "--repo="):
			if repoArg != "" {
				return "", nil, false
			}
			repoArg = strings.TrimPrefix(a, "--repo=")
		case allowed[a]:
			bools[a] = true
		default:
			return "", nil, false
		}
	}
	return repoArg, bools, true
}

// runRepo is "oxf run --repo owner/name [--once]".
//
// Exit codes: 0 for a clean stop (the first signal), or for a --once that read
// cleanly in every cycle and in which no run ended failed or was cut off. 1 for
// a refusal at start, a --once that was not clean or was stopped, or a second
// signal that cut the work short. 2 for a usage error.
func runRepo(args []string, stdout, stderr io.Writer, env realEnv) (code int) {
	repoArg, flags, ok := parseRepoFlags(args, "--once")
	if !ok || repoArg == "" {
		fmt.Fprintln(stderr, "oxf run: bad arguments. "+runUsage)
		return 2
	}
	r, ok := parseRepo(repoArg)
	if !ok {
		fmt.Fprintln(stderr, "oxf run: --repo must be owner/name. "+runUsage)
		return 2
	}
	once := flags["--once"]
	var s *session
	var ctl *control
	// This runs last. It covers a panic before the session exists. The one
	// below runs first and covers the rest, with the locks still held.
	defer func() {
		rec, stack := recover(), debug.Stack()
		if rec == nil && ctl != nil {
			rec, stack = ctl.takePanic()
		}
		if rec != nil {
			code = panicExit(s, env, rec, stack, stderr)
		}
	}()
	lo, le := &lockedWriter{w: stdout}, &lockedWriter{w: stderr}
	co, ce := newCleanWriter(lo), newCleanWriter(le)
	defer co.Close()
	defer ce.Close()
	ctl = newControl(env, co)
	defer ctl.close()
	ctx := ctl.ctx

	s, sentence := openSessionFor(ctx, env, repoArg, r, lo, le, true)
	if s == nil {
		if ctx.Err() != nil {
			fmt.Fprintln(ce, "Stopped before the start finished. Nothing was started.")
		} else {
			fmt.Fprintln(ce, sentence)
		}
		return 1
	}
	defer s.Close()
	// This runs before the locks are released.
	defer func() {
		rec, stack := recover(), debug.Stack()
		if rec == nil {
			rec, stack = ctl.takePanic()
		}
		if rec != nil {
			code = panicExit(s, env, rec, stack, stderr)
		}
	}()
	say := func(format string, a ...any) { fmt.Fprintf(s.out, format+"\n", a...) }
	refuse := func(format string, a ...any) int { fmt.Fprintf(s.err, format+"\n", a...); return 1 }
	stoppedEarly := func() int {
		say("Stopped before the start finished. Nothing was started.")
		return 1
	}

	reading := s.runChecks(ctx)
	if ctx.Err() != nil {
		return stoppedEarly()
	}
	if failed := reading.failed(); len(failed) > 0 {
		for _, o := range failed {
			fmt.Fprintln(s.err, o.Sentence)
		}
		return 1
	}
	if reading.Public {
		say("Warning: %s is %s. Only a person on spec.trustedLogins with write access can start work, approve or answer. A flood of comments from anyone can still hold a ticket. Everything the factory posts there is public, so use an API key for the harness.", s.name, visibilityWords(reading.Visibility))
	}
	cfg := reading.Config.C

	gate := &startGate{s: s, startVis: reading.Visibility}
	dcfg := engine.DriverConfig{
		Repository: s.name, Store: s.st, Host: s.world.Host, Repo: s.mirror, Fetcher: s.world.Fetcher,
		Harnesses: s.harness, Programs: s.programs, MachineID: s.machine.Settings.MachineID,
		Demo: env.Demo, DataDir: s.machine.Settings.DataDir,
		Author: repo.Author{Name: factoryAuthor, Email: factoryEmail},
		Filter: s.filter, Log: func(l string) { fmt.Fprintln(s.err, "log: "+oneLine(l)) },
		StubScript: env.StubScript, ReadVersion: env.ReadVersion, Environ: env.Environ,
		Runner: env.Runner, StartGate: gate.check,
	}
	if dcfg.Runner == nil {
		dcfg.Runner = runner.NewLocal()
	}
	if env.OnDriverConfig != nil {
		env.OnDriverConfig(dcfg)
	}
	if ctx.Err() != nil {
		return stoppedEarly()
	}
	drv, err := engine.NewDriver(dcfg)
	if err != nil {
		return refuse("oxf run: the driver could not be made. The parts of this machine are not ready.")
	}
	ctl.setDriver(drv)

	rep, err := drv.Recover(ctx)
	if err != nil {
		if ctx.Err() != nil {
			say("Stopped at once during the start-up recovery. The next start goes on from the record.")
			return 1
		}
		return refuse("oxf run: the start-up recovery did not finish, so nothing was started.")
	}
	printRecover(say, rep, s.machine.Settings.DataDir)

	interval, fixed := env.Interval, env.Interval != 0
	if !fixed {
		interval = pollInterval(cfg.Factory())
	}
	after := env.After
	if after == nil {
		after = time.After
	}
	say("Running on %s. One cycle every %s.%s", s.name, interval, map[bool]string{true: " It stops when no run is in flight.", false: " Press Ctrl-C once to stop."}[once])

	pr := &printer{say: say, s: s, held: map[int]string{}, gate: gate}
	for {
		asked := gate.calls
		rep, err := drv.Cycle(ctx)
		if err == nil && rep.Config != nil && rep.GateRefused == "" && gate.calls == asked {
			// No start was planned, so the engine did not ask. The checks are
			// still read, so that drift is said and a --once is not called
			// clean over it. This read guards nothing: the gate in the
			// driver does.
			if ok, code := gate.safeCheck(ctx, rep.Config); !ok && code != "stopped" {
				rep.GateRefused = code
			}
		}
		switch {
		case errors.Is(err, engine.ErrStopped):
			if once {
				say("Stopped before the work was done.")
				return 1
			}
			say("Stopped.")
			return 0
		case ctx.Err() != nil:
			pr.cycle(ctx, rep)
			say("Stopped at once. A run in flight was cut off. The next start records it.")
			return 1
		case errors.Is(err, engine.ErrBusy):
			say("A cycle is already running.")
			pr.readFailed = true
		case err != nil:
			say("The cycle did not finish. It is tried again at the next cycle.")
			pr.readFailed = true
		default:
			pr.cycle(ctx, rep)
			if !fixed && rep.Config != nil {
				interval = pollInterval(rep.Config.Factory())
			}
		}
		if once {
			busy, err := inFlight(ctx, s.st)
			if err != nil {
				say("Cannot tell whether a run is in flight. Stopping.")
				return 1
			}
			if !busy {
				return pr.finish()
			}
		}
		select {
		case <-after(interval):
		case <-ctl.stopped:
		case <-ctl.forced:
		}
	}
}

func visibilityWords(v githost.Visibility) string {
	switch v {
	case githost.VisibilityPublic:
		return "public"
	case githost.VisibilityInternal:
		return "internal"
	}
	return "not known to be private"
}

// startGate is the check that every start passes. It runs the checks of the
// start again on the configuration of the cycle, and on the host as it is now.
// A change of visibility since the start of the command stops new work until
// the next start, also when the visibility changes back.
type startGate struct {
	s        *session
	startVis githost.Visibility
	latched  bool
	calls    int
	readFail bool   // the last check could not read the visibility
	sentence string // what to say about the last refusal
}

// safeCheck is check for the read after a cycle: a panic is a refusal, as it
// is inside the driver.
func (g *startGate) safeCheck(ctx context.Context, cfg *config.Config) (ok bool, code string) {
	defer func() {
		if r := recover(); r != nil {
			ok, code = false, "gate_panic"
		}
	}()
	return g.check(ctx, cfg)
}

func (g *startGate) check(ctx context.Context, cfg *config.Config) (bool, string) {
	g.calls++
	r := g.s.checksFor(ctx, cfg, "")
	if ctx.Err() != nil {
		g.sentence = ""
		return false, "stopped"
	}
	g.readFail = !r.VisibilityRead
	// Only a good read that differs from the start latches. A failed read
	// refuses this start (check 6) and is tried again at the next cycle.
	if r.VisibilityRead && r.Visibility != g.startVis {
		g.latched = true
	}
	if f := r.failed(); len(f) > 0 {
		g.sentence = "Nothing new starts. " + f[0].Sentence
		return false, fmt.Sprintf("check_%d", f[0].N)
	}
	if g.latched {
		g.sentence = fmt.Sprintf("The visibility of %s changed since oxf started. No new work starts until oxf is started again.", g.s.name)
		return false, "visibility_changed"
	}
	return true, ""
}

const maxInterval = 10 * time.Minute

// pollInterval is the wait between cycles from factory.yaml: the default when
// the text is missing, not a duration or not positive, and otherwise between
// minInterval and maxInterval.
func pollInterval(f *api.Factory) time.Duration {
	d := defaultInterval
	if f != nil {
		if p, err := time.ParseDuration(f.Spec.PollInterval); err == nil && p > 0 {
			d = p
		}
	}
	return min(max(d, minInterval), maxInterval)
}

// inFlight says whether a run of this machine is working, verifying or
// publishing. The rule of --once: it goes on while one is.
func inFlight(ctx context.Context, st store.Store) (bool, error) {
	for _, ph := range []api.Phase{api.PhaseWorking, api.PhaseVerifying, api.PhasePublishing} {
		runs, damaged, err := st.ListRuns(ctx, store.RunFilter{Phase: ph})
		if err != nil || len(damaged) > 0 {
			return false, errors.New("unreadable")
		}
		if len(runs) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func printRecover(say func(string, ...any), r engine.RecoverReport, data string) {
	for _, id := range r.Survivors {
		say("Run %s may still have an agent process. The factory never ends a process itself. End that process yourself, or delete %s. No new work starts until then. %s", id, filepath.Join(data, "procs", id+".json"), engine.SurvivorSentence)
	}
	for _, id := range r.Bystanders {
		say("Run %s: its recorded process id now names another process. It was left alone.", id)
	}
	for _, id := range r.CutOff {
		say("Run %s was cut off by the last stop. It is ended, and its ticket may start again.", id)
	}
	for _, id := range r.Resume {
		say("Run %s was in verify or publish at the last stop. It goes on now.", id)
	}
	for _, id := range r.Damaged {
		say("Run %s has a damaged record. It is left as it is.", id)
	}
}

// printer prints one short line for each thing that changed. It also keeps
// what a --once needs to say whether it was clean.
type printer struct {
	say    func(string, ...any)
	s      *session
	gate   *startGate
	held   map[int]string
	global string
	fails  map[string]bool
	// lastGate and noCfg stop a line from being printed in every cycle.
	lastGate string
	noCfg    bool

	readFailed bool
	runFailed  bool
	gateFailed bool
}

// finish prints the last line of a --once that has nothing in flight and
// returns its exit code. 0 means every cycle read cleanly, no run ended failed
// or was cut off, and no start check failed.
func (p *printer) finish() int {
	var why []string
	if p.readFailed {
		why = append(why, "a read of the host or the store failed")
	}
	if p.runFailed {
		why = append(why, "a run ended failed or was cut off")
	}
	if p.gateFailed {
		why = append(why, "a start check failed")
	}
	if len(why) > 0 {
		p.say("Finished, but not clean: %s. The exit code is 1.", strings.Join(why, "; "))
		return 1
	}
	p.say("No run is in flight. Done.")
	return 0
}

func (p *printer) cycle(ctx context.Context, rep engine.CycleReport) {
	if rep.Global != p.global {
		p.global = rep.Global
		if rep.Global != "" {
			p.say("Nothing starts now: %s.", rep.Global)
		}
	}
	if rep.Global == api.HeldReadFailed {
		p.readFailed = true
	}
	if rep.Config == nil {
		p.readFailed = true
		if !p.noCfg {
			p.noCfg = true
			p.say("Check 3 failed in this cycle: the configuration of the default branch could not be read or loaded. Nothing new starts.")
		}
	} else {
		p.noCfg = false
	}
	if rep.GateRefused != "" {
		p.gateFailed = true
		sentence := ""
		switch {
		case rep.GateRefused == "gate_panic":
			sentence = "A start check failed unexpectedly. Nothing new starts. It is tried again at the next cycle."
			p.readFailed = true
		case p.gate != nil:
			sentence = p.gate.sentence
			if p.gate.readFail {
				p.readFailed = true
			}
		}
		if sentence != "" && sentence != p.lastGate {
			p.lastGate = sentence
			p.say("%s", sentence)
		}
	} else {
		p.lastGate = ""
	}
	seen := map[int]bool{}
	for _, h := range rep.Held {
		seen[h.Ticket] = true
		if h.Reason == api.HeldReadFailed {
			p.readFailed = true
		}
		if p.held[h.Ticket] != h.Reason {
			p.held[h.Ticket] = h.Reason
			p.say("Ticket #%d is held: %s.", h.Ticket, h.Reason)
		}
	}
	for t := range p.held {
		if !seen[t] {
			delete(p.held, t)
		}
	}
	if st := rep.Started; st != nil {
		switch st.Outcome {
		case engine.OutcomeVerifying:
			p.say("Run %s did its work on ticket #%d (%s).", st.Run, st.Ticket, st.Ending)
		default:
			if st.Outcome != engine.OutcomeHeld && st.Outcome != engine.OutcomeKeyBusy {
				p.runFailed = true
			}
			p.say("Run %s on ticket #%d did not go on: %s.", st.Run, st.Ticket, st.Outcome)
		}
	}
	finished := map[string]bool{}
	for _, f := range rep.Finished {
		finished[f.Run] = true
	}
	for _, e := range rep.Ended {
		if finished[e.Run] {
			continue
		}
		if e.Phase == api.PhaseFailed {
			p.runFailed = true
			p.say("%s", failureLine(e.Run, p.ticketOf(ctx, e.Run), e.Reason))
		} else {
			p.say("Run %s ended: %s %s.", e.Run, e.Phase, e.Reason)
		}
	}
	for _, f := range rep.Finished {
		p.finished(ctx, f)
	}
	for _, t := range rep.Awaiting {
		p.say("Ticket #%d: its run is done and waits for a person to review the pull request.", t)
	}
	for _, w := range rep.Waiting {
		p.say("Ticket #%d waits %d more cycles after repeated cancels.", w.Ticket, w.CyclesLeft)
	}
	if len(rep.Failures) > 0 {
		p.readFailed = true
		fs := append([]string(nil), rep.Failures...)
		sort.Strings(fs)
		key := strings.Join(fs, ",")
		if !p.fails[key] {
			p.fails = map[string]bool{key: true}
			p.say("A step failed on the factory's side: %s. It is tried again at the next cycle.", key)
		}
	} else {
		p.fails = nil
	}
}

// ticketOf reads the ticket of a run with a context of its own, so that it
// works after the second signal. It gives 0 when the store does not answer.
func (p *printer) ticketOf(ctx context.Context, run string) int {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	r, err := p.s.st.GetRun(c, run)
	if err != nil || r == nil {
		return 0
	}
	return r.Ticket
}

// failureLine says what happened to a run that ended failed. The comment is
// claimed only for the ends that post one: a run that ends with claim_lost,
// goal_not_approved, cut_off or no_process posts nothing but the release of
// its claim.
func failureLine(run string, ticket int, reason string) string {
	where := ""
	if ticket > 0 {
		where = fmt.Sprintf(" on ticket #%d", ticket)
	}
	switch reason {
	case api.EndClaimLost:
		return fmt.Sprintf("Run %s%s ended: its claim was lost to another run or machine. Nothing was posted except the release of the claim.", run, where)
	case api.EndGoalNotApproved:
		return fmt.Sprintf("Run %s%s ended: the goal is no longer approved, or the visibility of the repository changed since the run started. Nothing was posted except the release of the claim.", run, where)
	case api.EndCutOff:
		return fmt.Sprintf("Run %s%s was cut off before it finished. Nothing was posted except the release of the claim. The ticket may start again.", run, where)
	case api.EndNoProcess:
		return fmt.Sprintf("Run %s%s ended: the agent process could not be started. Nothing was posted except the release of the claim.", run, where)
	}
	return fmt.Sprintf("Run %s failed%s: %s. A fixed comment was posted.", run, where, reason)
}

func (p *printer) finished(ctx context.Context, f engine.FinishedRun) {
	ticket := p.ticketOf(ctx, f.Run)
	where := ""
	if ticket > 0 {
		where = fmt.Sprintf(" for ticket #%d", ticket)
	}
	switch {
	case f.Outcome == "succeeded":
		if n := p.prNumber(ctx, f.Run); n != "" {
			p.say("Run %s finished: draft pull request #%s opened%s. A person reviews it, approves it and merges it.", f.Run, n, where)
		} else {
			p.say("Run %s finished%s.", f.Run, where)
		}
	case f.Outcome == "needs_human":
		p.say("Run %s asked a question%s. The ticket has factory:needs-human.", f.Run, where)
	case strings.HasPrefix(f.Outcome, "failed:"):
		p.runFailed = true
		p.say("%s", failureLine(f.Run, ticket, strings.TrimPrefix(f.Outcome, "failed:")))
	case strings.HasPrefix(f.Outcome, "waiting:"):
		p.say("Run %s waits to go on (%s).", f.Run, strings.TrimPrefix(f.Outcome, "waiting:"))
	default:
		p.say("Run %s: %s.", f.Run, f.Outcome)
	}
}

func (p *printer) prNumber(ctx context.Context, run string) string {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	steps, err := p.s.st.ListSteps(c, run)
	if err != nil {
		return ""
	}
	for _, st := range steps {
		if st.Kind == store.StepPullRequest && st.HostRef != "" {
			return st.HostRef
		}
	}
	return ""
}
