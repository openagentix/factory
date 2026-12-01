package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/engine"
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
// Exit codes: 0 for a clean stop (the first signal, or --once that finished),
// 1 for a refusal at start, a failed read at the end of --once, or a second
// signal that cut the work short, 2 for a usage error.
func runRepo(args []string, stdout, stderr io.Writer, env realEnv) int {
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s, sentence := openSession(ctx, env, repoArg, r, stdout, stderr)
	if s == nil {
		fmt.Fprintln(stderr, sentence)
		return 1
	}
	defer s.Close()
	say := func(format string, a ...any) { fmt.Fprintf(s.out, format+"\n", a...) }
	refuse := func(format string, a ...any) int { fmt.Fprintf(s.err, format+"\n", a...); return 1 }

	reading := s.runChecks(ctx)
	if failed := reading.failed(); len(failed) > 0 {
		for _, o := range failed {
			fmt.Fprintln(s.err, o.Sentence)
		}
		return 1
	}
	if reading.Public {
		say("Warning: %s is public, or the host did not say. Only a person on spec.trustedLogins with write access can start work, approve or answer. A flood of comments from anyone can still hold a ticket. Everything the factory posts there is public, so use an API key for the harness.", s.name)
	}
	cfg := reading.Config.C

	dcfg := engine.DriverConfig{
		Repository: s.name, Store: s.st, Host: s.world.Host, Repo: s.mirror, Fetcher: s.world.Fetcher,
		Harnesses: s.harness, Programs: s.programs, MachineID: s.machine.Settings.MachineID,
		Demo: env.Demo, DataDir: s.machine.Settings.DataDir,
		Author: repo.Author{Name: factoryAuthor, Email: factoryEmail},
		Filter: s.filter, Log: func(l string) { fmt.Fprintln(s.err, "log: "+oneLine(l)) },
		StubScript: env.StubScript, ReadVersion: env.ReadVersion, Environ: env.Environ,
		Runner: env.Runner,
	}
	if dcfg.Runner == nil {
		dcfg.Runner = runner.NewLocal()
	}
	drv, err := engine.NewDriver(dcfg)
	if err != nil {
		return refuse("oxf run: the driver could not be made. The parts of this machine are not ready.")
	}

	// The stop signals. The first one stops new work and lets the stage of the
	// run in flight end. The second one ends the context, so the run is cut off.
	sigs := env.Signals
	if sigs == nil {
		c := make(chan os.Signal, 2)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(c)
		sigs = c
	}
	stopped := make(chan struct{})
	forced := make(chan struct{})
	done := make(chan struct{})
	defer close(done)
	go func() {
		n := 0
		for {
			select {
			case <-sigs:
				n++
				if n == 1 {
					drv.Stop()
					close(stopped)
					say("Stopping. Nothing new starts. The run in flight ends its stage first. Send the signal again to stop at once.")
				} else {
					close(forced)
					cancel()
					return
				}
			case <-done:
				return
			}
		}
	}()

	rep, err := drv.Recover(ctx)
	if err != nil {
		return refuse("oxf run: the start-up recovery did not finish, so nothing was started.")
	}
	printRecover(say, rep, s.machine.Settings.DataDir)

	interval := env.Interval
	if interval == 0 {
		interval = pollInterval(cfg.Factory())
	}
	say("Running on %s. One cycle every %s.%s", s.name, interval, map[bool]string{true: " It stops when no run is in flight.", false: " Press Ctrl-C once to stop."}[once])

	pr := &printer{say: say, s: s, held: map[int]string{}}
	cycleFailed := false
	for {
		rep, err := drv.Cycle(ctx)
		switch {
		case errors.Is(err, engine.ErrStopped):
			say("Stopped.")
			return 0
		case ctx.Err() != nil:
			pr.cycle(ctx, rep)
			say("Stopped at once. A run in flight was cut off. The next start records it.")
			return 1
		case errors.Is(err, engine.ErrBusy):
			say("A cycle is already running.")
			cycleFailed = true
		case err != nil:
			say("The cycle did not finish. It is tried again at the next cycle.")
			cycleFailed = true
		default:
			cycleFailed = false
			pr.cycle(ctx, rep)
		}
		if once {
			busy, err := inFlight(ctx, s.st)
			if err != nil {
				say("Cannot tell whether a run is in flight. Stopping.")
				return 1
			}
			if !busy {
				if cycleFailed {
					return 1
				}
				say("No run is in flight. Done.")
				return 0
			}
		}
		select {
		case <-time.After(interval):
		case <-stopped:
		case <-forced:
		}
	}
}

// pollInterval is the wait between cycles from factory.yaml. It is never less
// than minInterval.
func pollInterval(f *api.Factory) time.Duration {
	d := defaultInterval
	if f != nil {
		if p, err := time.ParseDuration(f.Spec.PollInterval); err == nil && p > 0 {
			d = p
		}
	}
	return max(d, minInterval)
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

// printer prints one short line for each thing that changed.
type printer struct {
	say    func(string, ...any)
	s      *session
	held   map[int]string
	global string
	fails  map[string]bool
}

func (p *printer) cycle(ctx context.Context, rep engine.CycleReport) {
	if rep.Global != p.global {
		p.global = rep.Global
		if rep.Global != "" {
			p.say("Nothing starts now: %s.", rep.Global)
		}
	}
	seen := map[int]bool{}
	for _, h := range rep.Held {
		seen[h.Ticket] = true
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
		p.say("Run %s ended: %s %s.", e.Run, e.Phase, e.Reason)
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

func (p *printer) finished(ctx context.Context, f engine.FinishedRun) {
	run, err := p.s.st.GetRun(ctx, f.Run)
	ticket := 0
	if err == nil && run != nil {
		ticket = run.Ticket
	}
	switch {
	case f.Outcome == "succeeded":
		if n := p.prNumber(ctx, f.Run); n != "" {
			p.say("Run %s finished: draft pull request #%s opened for ticket #%d. A person reviews it, approves it and merges it.", f.Run, n, ticket)
		} else {
			p.say("Run %s finished for ticket #%d.", f.Run, ticket)
		}
	case f.Outcome == "needs_human":
		p.say("Run %s asked a question on ticket #%d. The ticket has factory:needs-human.", f.Run, ticket)
	case strings.HasPrefix(f.Outcome, "failed:"):
		p.say("Run %s failed on ticket #%d: %s. A fixed comment was posted.", f.Run, ticket, strings.TrimPrefix(f.Outcome, "failed:"))
	case strings.HasPrefix(f.Outcome, "waiting:"):
		p.say("Run %s waits to go on (%s).", f.Run, strings.TrimPrefix(f.Outcome, "waiting:"))
	default:
		p.say("Run %s: %s.", f.Run, f.Outcome)
	}
}

func (p *printer) prNumber(ctx context.Context, run string) string {
	steps, err := p.s.st.ListSteps(ctx, run)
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
