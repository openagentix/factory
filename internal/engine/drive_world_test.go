package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/redact"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// driveToken is a made-up token. It is planted in tickets and environments to
// prove that it never reaches a file, the store or a log.
const driveToken = "ghp_DRIVEONLY0123456789abcdefghijklmnopqrs"

const fakeVersion = "2.0.1 (Claude Code)"

// driveWorld is a ticket world with a Driver on the fake runner.
type driveWorld struct {
	*ticketWorld
	fake   *runner.Fake
	logs   *logSink
	filter *redact.Filter
	data   string
	temp   string
	// crashAt makes the next driver built by driver() panic at this step.
	version func(ctx context.Context, program string) (string, error)
	// environ is the factory's environment given to the driver.
	environ []string
	// host is what the driver talks to. Nil means the fake host.
	host DriveHost
	// harnesses, programs, runner, demo and stubScript replace the defaults
	// of driver() when set.
	harnesses  *harness.Set
	programs   map[string]string
	runner     runner.Runner
	fetcher    Fetcher
	demo       bool
	stubScript func(string) (string, error)
	// finish lets a run go on to verify and publish. The tests of the work
	// stage leave it false.
	finish bool
	// store replaces the store the driver gets.
	store     store.Store
	startGate func(context.Context, *config.Config) (bool, string)
}

type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) add(s string) {
	l.mu.Lock()
	l.lines = append(l.lines, s)
	l.mu.Unlock()
}

func (l *logSink) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

type crashed struct{ step string }

func newDriveWorld(t *testing.T) *driveWorld { return newDriveWorldFor(t, "claude-code") }

// newDriveWorldFor makes a world whose task names this harness.
func newDriveWorldFor(t *testing.T, worker string) *driveWorld {
	t.Helper()
	old := taskWorker
	taskWorker = worker
	defer func() { taskWorker = old }()
	tw := newTicketWorld(t)
	f, err := redact.New(driveToken)
	if err != nil {
		t.Fatal(err)
	}
	tw.e.h.SetVisibility(githost.VisibilityPrivate) // a run records it when it starts
	w := &driveWorld{
		ticketWorld: tw, fake: &runner.Fake{}, logs: &logSink{}, filter: f,
		data: t.TempDir(), temp: t.TempDir(),
		version: func(context.Context, string) (string, error) { return fakeVersion, nil },
	}
	w.fake.Outcome = runner.Outcome{Status: runner.StatusFailed, Reason: "not set by the test"}
	return w
}

// commit makes a new commit on top of the base in the factory repository, as
// the runner would, with a file that differs for each call.
func (w *driveWorld) commit(name string) string {
	w.t.Helper()
	dir := w.t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("two\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("work\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	opts := repo.ImportOptions{Now: func() time.Time { return time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC) }}
	c, _, err := w.e.mirror.Import(context.Background(), dir, w.e.c2, "work", repo.Author{Name: "Factory Test", Email: "factory@example.invalid"}, opts)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

// succeeds sets the fake runner to a finished run with a new commit. The
// worker's own result claims another harness and a huge usage on purpose.
func (w *driveWorld) succeeds() string {
	c := w.commit("work-" + time.Now().Format("150405.000000000") + ".txt")
	w.fake.Outcome = runner.Outcome{
		Status: runner.StatusSucceeded, Commit: c, Changed: true,
		Result: &api.Result{
			SchemaVersion: 1, Status: api.StatusSucceeded, Summary: "Done.",
			Harness: api.HarnessInfo{Name: "codex", Version: "99.9"},
			Usage:   api.Usage{Billing: api.BillingMetered, InputTokens: 999999999, OutputTokens: 999999999, Source: "worker", Enforced: true},
		},
		Summary: harness.Summary{
			Harness: api.HarnessInfo{Name: "claude-code", Version: "forged-by-the-stream"},
			Usage:   api.Usage{Billing: api.BillingPlan, InputTokens: 120, OutputTokens: 45},
		},
	}
	return c
}

// driver makes a fresh Driver on the same store, host and repository.
func (w *driveWorld) driver(crashStep string) *Driver {
	w.t.Helper()
	var once sync.Once
	cfg := DriverConfig{
		Repository: "demo/demo", Store: w.e.s, Host: w.e.h, Repo: w.e.mirror, Fetcher: w.e.fetcher,
		Harnesses: w.e.src.Harnesses, Programs: map[string]string{"claude-code": "/a/claude"},
		MachineID: "alice-laptop", Runner: w.fake, DataDir: w.data, Demo: w.demo, StubScript: w.stubScript,
		Author: repo.Author{Name: "Factory Bot", Email: "factory@example.invalid"},
		Filter: w.filter, Log: w.logs.add, Tickets: w.e.src.Tickets, RunIDs: w.e.src.RunIDs,
		Environ: w.environ, TempRoot: w.temp, ReadVersion: w.version, WorkOnly: !w.finish, StartGate: w.startGate,
	}
	if crashStep != "" {
		cfg.Crash = func(step string) {
			if step == crashStep {
				once.Do(func() { panic(crashed{step}) })
			}
		}
	}
	if w.host != nil {
		cfg.Host = w.host
	}
	if w.store != nil {
		cfg.Store = w.store
	}
	if w.harnesses != nil {
		cfg.Harnesses = w.harnesses
	}
	if w.programs != nil {
		cfg.Programs = w.programs
	}
	if w.runner != nil {
		cfg.Runner = w.runner
	}
	if w.fetcher != nil {
		cfg.Fetcher = w.fetcher
	}
	d, err := NewDriver(cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

// cycle runs one cycle and fails the test on an error.
func (w *driveWorld) cycle(d *Driver) CycleReport {
	w.t.Helper()
	w.recover(d)
	rep, err := d.Cycle(context.Background())
	if err != nil {
		w.t.Fatalf("Cycle: %v", err)
	}
	return rep
}

// recover runs Recover once for a driver, as the command does at start.
func (w *driveWorld) recover(d *Driver) {
	w.t.Helper()
	if d.isRecovered() {
		return
	}
	if _, err := d.Recover(context.Background()); err != nil {
		w.t.Fatalf("Recover: %v", err)
	}
}

// crashCycle runs a cycle that is expected to panic with crashed at a step.
func (w *driveWorld) crashCycle(d *Driver, step string) {
	w.t.Helper()
	defer func() {
		r := recover()
		c, ok := r.(crashed)
		if !ok || c.step != step {
			w.t.Fatalf("expected a crash at %q, got %v", step, r)
		}
	}()
	w.recover(d)
	_, err := d.Cycle(context.Background())
	w.t.Fatalf("the cycle ended with %v, wanted a crash at %q", err, step)
}

// readyTicket makes a ticket by alice and marks it ready by alice.
func (w *driveWorld) readyTicket() int {
	n := w.ticket("alice")
	w.ready(n, w.id("alice"))
	return n
}

func (w *driveWorld) runsOf(n int) []*api.Run {
	w.t.Helper()
	all, damaged, err := w.e.s.ListRuns(context.Background(), storeFilter(n))
	if err != nil || len(damaged) != 0 {
		w.t.Fatalf("runs: %v %v", err, damaged)
	}
	return all
}

// claims counts the claim and release markers of the factory on a ticket.
func (w *driveWorld) claims(n int) (claims, releases int) {
	w.t.Helper()
	cs, err := w.e.h.ListComments(context.Background(), n, time.Time{})
	if err != nil {
		w.t.Fatal(err)
	}
	for _, c := range cs {
		if c.Claim != nil {
			claims++
		}
		if c.Release != nil {
			releases++
		}
	}
	return claims, releases
}

// liveClaims is the number of claims with no later release.
func (w *driveWorld) liveClaims(n int) int {
	w.t.Helper()
	cs, err := w.e.h.ListComments(context.Background(), n, time.Time{})
	if err != nil {
		w.t.Fatal(err)
	}
	live := 0
	for i, c := range cs {
		if c.Claim == nil {
			continue
		}
		released := false
		for _, r := range cs[i+1:] {
			if r.Release != nil && *r.Release == *c.Claim {
				released = true
			}
		}
		if !released {
			live++
		}
	}
	return live
}

func (w *driveWorld) refCommit(run string) string {
	w.t.Helper()
	c, err := w.e.mirror.Resolve(context.Background(), "refs/heads/factory/"+run)
	if err != nil {
		return ""
	}
	return c
}

var _ = githost.LabelReady

// driverWithHook is driver() with a Crash hook that does not panic.
func (w *driveWorld) driverWithHook(hook func(step string)) *Driver {
	w.t.Helper()
	d := w.driver("")
	d.cfg.Crash = hook
	return d
}

// movingHost is a fake host whose default branch head can be moved.
type movingHost struct {
	*githost.Fake
	mu    sync.Mutex
	moved string
}

func (h *movingHost) DefaultBranch(ctx context.Context) (githost.DefaultBranchInfo, error) {
	info, err := h.Fake.DefaultBranch(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil && h.moved != "" {
		info.Commit = h.moved
	}
	return info, err
}

func (h *movingHost) move(commit string) {
	h.mu.Lock()
	h.moved = commit
	h.mu.Unlock()
}

// claimIndex is the index of the first claim comment of a ticket.
func (w *driveWorld) claimIndex(n int) int {
	w.t.Helper()
	cs, err := w.e.h.ListComments(context.Background(), n, time.Time{})
	if err != nil {
		w.t.Fatal(err)
	}
	for i, c := range cs {
		if c.Claim != nil {
			return i
		}
	}
	w.t.Fatal("no claim comment")
	return -1
}

// switchingFetcher fetches whatever commit the test says now.
type switchingFetcher struct {
	fakeFetcher
	commit *string
}

func (f *switchingFetcher) Fetch(ctx context.Context) (Fetched, error) {
	ft := f.fakeFetcher.fetched
	ft.commit = *f.commit
	return ft, nil
}

func runnerInfo(pid int) runner.ProcInfo { return runner.ProcInfo{Pid: pid, Pgid: pid} }
