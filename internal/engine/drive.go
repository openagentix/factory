package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/redact"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// DriveHost is the part of the git host the driver uses: what Gather reads,
// the ticket reads, and the claim calls. githost.Proposer and the fake host
// satisfy it.
type DriveHost interface {
	Host
	TicketHost
	Claim(ctx context.Context, number int, machineID, runID string, expiry time.Duration, trusted []githost.Identity) (githost.ClaimResult, error)
	Release(ctx context.Context, number int, machineID, runID string, expiry time.Duration, trusted []githost.Identity) error
	CheckClaim(ctx context.Context, number int, machineID, runID string, expiry time.Duration, trusted []githost.Identity) (githost.ClaimState, error)
	// The publish steps.
	AddLabel(ctx context.Context, number int, label string) error
	PushBranch(ctx context.Context, dir, commit, branch string) error
	OpenPullRequest(ctx context.Context, spec githost.PRSpec) (githost.PullRequest, error)
	GetPullRequest(ctx context.Context, number int) (githost.PullRequest, error)
	ListOwnPullRequestsOfBranch(ctx context.Context, branch string) ([]githost.PullRequest, error)
	Visibility(ctx context.Context) (githost.Visibility, error)
}

var _ DriveHost = githost.Proposer(nil)

// Errors of the driver.
var (
	// ErrBusy is returned by Cycle when another Cycle is running.
	ErrBusy = errors.New("engine: a cycle is already running")
	// ErrNotRecovered is returned by Cycle before Recover has succeeded.
	ErrNotRecovered = errors.New("engine: Recover has not run yet")
	// ErrStopped is returned by Cycle after Stop: nothing new starts.
	ErrStopped = errors.New("engine: the driver was told to stop")
)

// DriverConfig is everything a Driver is made of. Nothing is global. There is
// no clock: every time the driver writes is the host's time, and a timeout
// is a context timeout.
type DriverConfig struct {
	// Repository is the --repo value, as owner/name.
	Repository string
	Store      store.Store
	Host       DriveHost
	// Repo is the factory's own repository: the mirror of the default branch
	// and the place where the runner makes its commits.
	Repo    *repo.Repo
	Fetcher Fetcher
	// Harnesses is the set of harnesses installed on this machine.
	Harnesses *harness.Set
	// Programs maps a harness name to the program path of the machine
	// settings. The driver runs "<path> --version" itself.
	Programs  map[string]string
	MachineID string
	Demo      bool
	Runner    runner.Runner
	// DataDir is where the runner makes its run directories.
	DataDir string
	Author  repo.Author
	// Filter removes the known secrets from every text the driver writes: the
	// files the agent reads and every log line. It is required.
	Filter *redact.Filter
	// Log gets every log line, after redaction. Nil means no log.
	Log func(string)
	// Tickets reads the tickets. Nil means NewTicketReader(Host, Store).
	Tickets TicketReader
	// RunIDs makes a fresh run id. Nil means api.NewRunID.
	RunIDs func() (string, error)
	// AdoptLimits and RepoLimits bound the fetch and the runner's export and
	// import.
	AdoptLimits repo.Limits
	RepoLimits  repo.Limits
	// Environ is the factory's environment. The driver passes only a short
	// allowlist of it to the harness program and to the agent. Nil means
	// os.Environ().
	Environ []string
	// TempRoot is the directory SweepTempDirs looks in. Empty means the
	// system temporary directory.
	TempRoot string
	// ReadVersion reads the version of a harness program. Nil means run
	// "<program> --version" with a short timeout and a small output cap.
	ReadVersion func(ctx context.Context, program string) (string, error)
	// StubScript gives the script file of the stub harness for a run. It is
	// used only when the adapter is the stub, which exists only in demo mode.
	StubScript func(runID string) (string, error)
	// KeepFailed passes the runner's own keep-failed setting: the run
	// directories of failed runs are kept, and Recover does not remove them.
	KeepFailed bool
	// ProcIdentity reads the identity fact of a process. Nil means
	// runner.ProcessIdentity. Tests replace it.
	ProcIdentity func(pid int) (string, error)
	// WorkOnly is for tests of the work stage only. It stops every run after
	// its work stage: the run stays in verifying, and ResumeRun,
	// MarkNeedsHuman and PutBackNeedsHuman are only reported. The command must
	// never set it: a driver with it set verifies and publishes nothing.
	WorkOnly bool
	// StartGate, when set, is called once for each planned start, after the
	// gather and immediately before the start, with the configuration of the
	// commit the start is built on. It says whether the start may go on. A
	// refusal holds every start of the cycle: nothing is written for it, and
	// the code is reported in CycleReport.GateRefused. The start itself
	// re-checks that the default branch head is still that commit, so a run
	// starts on the commit the gate passed or not at all. A gate that fails
	// to answer must refuse. Nil means no gate.
	StartGate func(ctx context.Context, cfg *config.Config) (ok bool, code string)
	// Crash is called after each persist step with the name of the step. A
	// test panics in it to simulate a crash. It is nil in production.
	Crash func(step string)
}

// Driver carries out what orchestrator.Plan decides. It is the first half of
// the driver: start-up recovery, one cycle, and the work stage of an
// implement run. Verify and publish belong to the next piece.
type Driver struct {
	cfg  DriverConfig
	src  Sources
	busy sync.Mutex

	mu        sync.Mutex
	live      map[string]runner.Handle
	recovered bool
	lastHost  time.Time

	stopped atomic.Bool

	// cancels counts, for each ticket, the starts cancelled before work in a
	// row for the same reason and the same facts.
	cancels map[int]*cancelRecord
	// ownFails counts, for each run, the cycles in a row that stopped at the
	// same failure on the factory's own side.
	ownFails map[string]ownFail
	// startVis is the visibility of the repository at start. A run reads it
	// again before each publish step.
	startVis githost.Visibility
	// firstCycle is true from a successful Recover until the first cycle.
	firstCycle bool
	// blocked holds the records of agents that may still run and whose
	// identity could not be proved. New starts wait while any is left.
	blocked map[string]procRecord
}

type ownFail struct {
	code string
	n    int
}

type cancelRecord struct {
	// n counts the cancels in a row. skip is how many cycles are left of the wait.
	n, skip int
}

// NewDriver checks the parts and makes a Driver. A missing part is an error:
// there is no default for the store, the host, the repository, the runner,
// the harness set or the redaction filter.
func NewDriver(cfg DriverConfig) (*Driver, error) {
	switch {
	case cfg.Store == nil, cfg.Host == nil, cfg.Repo == nil, cfg.Runner == nil, cfg.Harnesses == nil, cfg.Fetcher == nil:
		return nil, errors.New("engine: the driver needs a store, a host, a repository, a fetcher, a runner and a harness set")
	case cfg.Filter == nil:
		return nil, errors.New("engine: the driver needs a redaction filter")
	case cfg.Repository == "" || cfg.DataDir == "" || cfg.MachineID == "":
		return nil, errors.New("engine: the driver needs a repository, a data directory and a machine id")
	case cfg.Author.Name == "" || cfg.Author.Email == "":
		return nil, errors.New("engine: the driver needs the factory's author name")
	}
	if cfg.Tickets == nil {
		cfg.Tickets = NewTicketReader(cfg.Host, cfg.Store)
	}
	if cfg.RunIDs == nil {
		cfg.RunIDs = api.NewRunID
	}
	d := &Driver{cfg: cfg, live: map[string]runner.Handle{}, cancels: map[int]*cancelRecord{}}
	d.src = Sources{
		Repository: cfg.Repository, Store: cfg.Store, Host: cfg.Host, Mirror: cfg.Repo, Fetcher: cfg.Fetcher,
		Harnesses: cfg.Harnesses, MachineID: cfg.MachineID, Demo: cfg.Demo, RunIDs: cfg.RunIDs,
		AdoptLimits: cfg.AdoptLimits, Tickets: cfg.Tickets,
	}
	return d, nil
}

// Stop is the first stop signal: nothing new starts. A run in flight goes on
// to the end of its stage and is recorded, within its own deadline. It is not
// a cut-off. A second signal is the cancel of the context given to Cycle.
func (d *Driver) Stop() { d.stopped.Store(true) }

// CycleReport says what one cycle did. It holds fixed codes and ids only,
// never text from the host, a check or the agent.
type CycleReport struct {
	// Global is the held reason that stopped every start, or "".
	Global  string
	Held    []orchestrator.HeldTicket
	Refused []orchestrator.Refusal
	// Holds lists the tickets whose held row was created or updated.
	Holds []int
	// Started is the run the cycle started, or nil.
	Started *StartReport
	// Ended lists the runs the cycle ended apart from the started one, with
	// the phase or end reason.
	Ended []EndedRun
	// Awaiting lists the tickets whose latest run succeeded and that have had
	// no new trusted add of the ready label since. They are left out of the
	// cycle. See takeAwaitingPerson.
	Awaiting []int
	// Finished says where each run that went through verify and publish in
	// this cycle stands.
	Finished []FinishedRun
	// Released lists the runs whose claim was released.
	Released []string
	// Reset lists the tickets whose cut-off and claim-lost counts were reset.
	Reset []int
	// Waiting lists the tickets that wait out repeated cancels. They are left
	// out of the cycle: no start and no new hold.
	Waiting []WaitingTicket
	// NotCarriedOut lists actions this build only reports: resume_run,
	// mark_needs_human and put_back_needs_human, each with its target.
	NotCarriedOut []string
	// GateRefused is the code the start gate gave when it held the start of
	// this cycle, or "".
	GateRefused string
	// Config is the configuration of this cycle, or nil when it did not load.
	Config *config.Config
	// Failures lists steps that failed, as fixed codes with a run or ticket.
	Failures []string
}

// WaitingTicket is a ticket that waits after repeated cancels.
type WaitingTicket struct {
	Ticket     int
	CyclesLeft int
}

// SurvivorSentence ends the log line about an agent that may still run.
const SurvivorSentence = "A person may end that process or delete the record file."

// StartReport says how one start ended.
type StartReport struct {
	Run    string
	Ticket int
	// Outcome is "verifying" when the work stage ended and the run waits for
	// verify, "cancelled", "claim_lost", "key_busy", "cut_off", "no_process",
	// "held" or "failed_to_start".
	Outcome string
	// Ending is the work ending (api.Work*) when there is one.
	Ending string
}

// EndedRun is a run the cycle ended.
type EndedRun struct {
	Run    string
	Phase  api.Phase
	Reason string
}

// RecoverReport says what Recover did.
type RecoverReport struct {
	// CutOff lists the runs that a restart cut off.
	CutOff []string
	// Resume lists the runs in verifying or publishing. The next piece
	// resumes them. Recover only lists them.
	Resume []string
	// Damaged lists the ids of damaged runs the store reported.
	Damaged []string
	// Released lists the runs whose claim was released.
	Released []string
	// Deferred counts claims that could not be released now. The cycle
	// retries them.
	Deferred int
	// Bystanders lists runs whose recorded process id now names another
	// process. It was left alone.
	Bystanders []string
	// Survivors lists runs whose agent may still run and whose identity
	// could not be proved. Nothing was signalled. New starts are held with
	// machine_busy until the process is gone or the person removes the
	// record file procs/<run>.json in the data directory.
	Survivors []string
	// RemovedRunDirs counts the run directories of ended runs that were removed.
	RemovedRunDirs int
	// OrphanReadFailed counts rows with no claim id whose ticket comments
	// could not be read. Nothing was posted for them.
	OrphanReadFailed int
	// OrphanReleases counts the queued and held rows with no stored claim id
	// for which a release by machine and run was posted.
	OrphanReleases int
	// SweptTempDirs is how many leftover temporary directories were removed.
	SweptTempDirs int
}

func (d *Driver) logf(format string, a ...any) {
	if d.cfg.Log == nil {
		return
	}
	d.cfg.Log(d.cfg.Filter.Redact(fmt.Sprintf(format, a...)))
}

func (d *Driver) crash(step string) {
	if d.cfg.Crash != nil {
		d.cfg.Crash(step)
	}
}

func (d *Driver) liveSet() map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]bool, len(d.live))
	for id := range d.live {
		out[id] = true
	}
	return out
}

func (d *Driver) register(id string, h runner.Handle) {
	d.mu.Lock()
	d.live[id] = h
	d.mu.Unlock()
}

func (d *Driver) unregister(id string) {
	d.mu.Lock()
	delete(d.live, id)
	d.mu.Unlock()
}

// Cycle runs one poll cycle. See cycle.go.
func (d *Driver) Cycle(ctx context.Context) (CycleReport, error) {
	if !d.busy.TryLock() {
		return CycleReport{}, ErrBusy
	}
	defer d.busy.Unlock()
	if !d.isRecovered() {
		return CycleReport{}, ErrNotRecovered
	}
	return d.cycle(ctx)
}
