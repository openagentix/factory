package engine

import (
	"context"
	"errors"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// Outcomes of a start, for StartReport.Outcome.
const (
	OutcomeVerifying = "verifying"
	OutcomeCancelled = "cancelled"
	OutcomeClaimLost = "claim_lost"
	OutcomeKeyBusy   = "key_busy"
	OutcomeCutOff    = "cut_off"
	OutcomeNoProcess = "no_process"
	OutcomeHeld      = "held"
	OutcomeNotDone   = "not_started"
)

// startWork carries out one StartWork action, in this order. Each step stores
// first, then does the side effect, then records it. The crash hook fires
// after each persist step.
//
//	a. the run row, queued, with the concurrency key (or the held or queued row
//	   the action names)                                   hook start.row_stored
//	b. the claim; the comment id is stored in the row     hooks start.claim_posted,
//	                                                            start.claim_stored
//	c. a fresh read of everything the decision was based on, and the claim
//	   check; any mismatch releases the claim and cancels the run, with no attempt
//	                                                            hook start.rechecked
//	d. the inputs, from that same read
//	e. the row moves to working, with the host's start time, base, attempt and
//	   prompt hash                                           hook start.working
//	f. the runner starts; the live handle is registered after e
//	                                                         hook start.runner_started
//	g. Wait                                                  hook start.waited
//	h. the facts the factory saw go in the row, the ref is set, and the run
//	   moves to verifying                                    hook start.verifying
func (d *Driver) startWork(ctx context.Context, c *cycleState, a orchestrator.StartWork) {
	rep := &StartReport{Run: a.RunID, Ticket: a.Ticket, Outcome: OutcomeNotDone}
	c.rep.Started = rep
	task, ok := c.taskOf()
	tk, haveTicket := c.ticket(a.Ticket)
	if !ok || !c.ready() || !haveTicket || a.Task != api.TaskImplement || !api.ValidCommitID(a.Base) || a.Attempt < 1 {
		c.failure("start_not_ready", a.Ticket)
		return
	}
	harnessName := task.Spec.Worker.Harness
	adapter, err := d.cfg.Harnesses.Get(harnessName)
	if err != nil || adapter.Name() != harnessName {
		c.failure("start_no_harness", a.Ticket)
		return
	}
	deadline, err := time.ParseDuration(task.Spec.Limits.Deadline)
	if err != nil || deadline <= 0 {
		c.failure("start_no_deadline", a.Ticket)
		return
	}
	// The version is read before anything is written or claimed. A harness
	// that gives no version cannot make evidence, so the ticket is held with
	// read_failed instead: no claim and no run row for each cycle that fails.
	version, err := d.harnessVersion(ctx, c, harnessName)
	if err != nil {
		c.failure("start_no_version", a.Ticket)
		rep.Outcome = OutcomeHeld
		d.carryOutHold(ctx, c, orchestrator.Hold{Ticket: a.Ticket, Reason: api.HeldReadFailed})
		return
	}

	// a. The row.
	run, err := d.openRow(ctx, c, a, task)
	if err != nil {
		if errors.Is(err, store.ErrKeyBusy) {
			rep.Outcome = OutcomeKeyBusy
			return
		}
		c.failure("start_row", a.Ticket)
		return
	}
	d.crash("start.row_stored")

	// b. The claim.
	run, ok = d.claimFor(ctx, c, a, run, rep)
	if !ok {
		return
	}

	// c. The recheck.
	facts, startFacts, why := d.recheck(ctx, c, a)
	if why != "" {
		d.logf("run %s cancelled before start: %s", a.RunID, why)
		d.cancelBeforeStart(ctx, c, a, run, rep, why)
		return
	}
	d.crash("start.rechecked")

	// d. The inputs, from the read of step c.
	in, why := d.buildInputs(ctx, c, a, task, tk, facts)
	if why != "" {
		d.logf("run %s cancelled before start: %s", a.RunID, why)
		d.cancelBeforeStart(ctx, c, a, run, rep, why)
		return
	}
	spec := runner.Spec{
		Repo: d.cfg.Repo, Commit: a.Base, DataDir: d.cfg.DataDir,
		Task: *task, TriggerJSON: in.trigger, Prompt: in.parts,
		Adapter: adapter,
		Harness: harness.Spec{
			Model: task.Spec.Worker.Model, Method: run.Method, Commands: append([]string(nil), task.Spec.Permissions.Commands...),
		},
		Environ: minimalEnv(d.cfg.Environ),
		Author:  d.cfg.Author, Message: "Run " + a.RunID + " for ticket " + itoa(a.Ticket),
		RepoLimits: d.cfg.RepoLimits, Deadline: deadline,
		Limits: runner.Limits{}, KeepFailed: d.cfg.KeepFailed,
		OnProcess: func(info runner.ProcInfo) error { return d.writeProc(a.RunID, info) },
	}
	if harnessName == api.HarnessStub && d.cfg.StubScript != nil {
		sp, err := d.cfg.StubScript(a.RunID)
		if err != nil {
			d.cancelBeforeStart(ctx, c, a, run, rep, "stub_script")
			return
		}
		spec.Harness.StubScript = sp
	}

	// A stop signal, or the end of the context, during the start: the run
	// has not begun to work, so it is cancelled with no attempt.
	if d.stopped.Load() || ctx.Err() != nil {
		d.cancelBeforeStart(context.WithoutCancel(ctx), c, a, run, rep, "stopped")
		return
	}

	// e. Working.
	now := d.hostNow(ctx)
	run.Phase, run.HeldReason, run.Attempt = api.PhaseWorking, "", a.Attempt
	onHost := now
	run.StartedAt, run.StartedOnHost = &now, &onHost
	run.Input.Base, run.Input.PromptHash, run.Input.Task = a.Base, in.promptHash, task
	run.Start = &startFacts
	run.Trigger = api.TriggerRef{Kind: a.TriggerKind, Ref: a.TriggerRef}
	if err := d.cfg.Store.UpdateRun(ctx, run); err != nil {
		c.failure("start_working", a.Ticket)
		d.cancelBeforeStart(ctx, c, a, run, rep, "store")
		return
	}
	d.clearCancels(a.Ticket)
	d.crash("start.working")

	// f. The runner. The live handle is registered after the row is working.
	h, err := d.cfg.Runner.Start(ctx, spec)
	if err != nil {
		c.failure("start_runner", a.Ticket)
		d.removeProc(a.RunID)
		if ctx.Err() != nil {
			// The context ended while the start was under way: a cut-off.
			rep.Outcome = OutcomeCutOff
			d.endAfterWork(context.WithoutCancel(ctx), c, a.RunID, api.EndCutOff)
			return
		}
		rep.Outcome = OutcomeNoProcess
		d.endAfterWork(ctx, c, a.RunID, api.EndNoProcess)
		return
	}
	d.register(a.RunID, h)
	defer d.unregister(a.RunID)
	// The agent is gone once the run is over, one way or the other.
	defer d.removeProc(a.RunID)
	d.crash("start.runner_started")

	// g. Wait.
	out, err := h.Wait(ctx)
	if err != nil {
		// The context ended: a second signal. Stop the agent through the
		// runner's own cancel path and cut the run off.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = h.Cancel(cctx)
		cancel()
		rep.Outcome = OutcomeCutOff
		d.endAfterWork(context.WithoutCancel(ctx), c, a.RunID, api.EndCutOff)
		return
	}
	d.crash("start.waited")

	// h. Record what the factory saw, set the ref, move to verifying.
	d.recordWork(ctx, c, a, task, harnessName, version, out, rep)
}

// MaxConsecutiveCancels is how many starts of one ticket may be cancelled
// before work, in a row, whatever the reason or the facts, before the driver
// waits before it claims the ticket again. The wait grows with each further
// cancel: 8, 16, 32 cycles, and 60 at most. The first wait is 8 so that a
// ticket that is cancelled every cycle costs at most three claim and release
// pairs in ten cycles. The count is in memory, and a restart clears it. It is
// cleared when a start of the ticket reaches the working phase.
const (
	MaxConsecutiveCancels = 3
	firstBackoffCycles    = 8
	maxBackoffCycles      = 60
)

// noteCancel counts a cancel and, from the third in a row, sets the wait.
func (d *Driver) noteCancel(a orchestrator.StartWork, reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.cancels[a.Ticket]
	if e == nil {
		e = &cancelRecord{}
		d.cancels[a.Ticket] = e
	}
	e.n++
	if e.n >= MaxConsecutiveCancels {
		e.skip = firstBackoffCycles
		for i := MaxConsecutiveCancels; i < e.n && e.skip < maxBackoffCycles; i++ {
			e.skip *= 2
		}
		if e.skip > maxBackoffCycles {
			e.skip = maxBackoffCycles
		}
	}
}

// takeWaiting takes the tickets that wait out repeated cancels out of the
// snapshot, so that they get no start and no new hold, and uses one cycle of
// each wait. An existing held row stays as it is. A ticket that waits does not
// stop the others.
func (d *Driver) takeWaiting(s *orchestrator.Snapshot) []WaitingTicket {
	if !s.Tickets.Good() {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var waiting []WaitingTicket
	kept := make([]orchestrator.Ticket, 0, len(s.Tickets.V))
	for _, t := range s.Tickets.V {
		if e, ok := d.cancels[t.Number]; ok && e.skip > 0 {
			e.skip--
			waiting = append(waiting, WaitingTicket{Ticket: t.Number, CyclesLeft: e.skip})
			continue
		}
		kept = append(kept, t)
	}
	s.Tickets.V = kept
	return waiting
}

// clearCancels forgets the cancels of a ticket.
func (d *Driver) clearCancels(ticket int) {
	d.mu.Lock()
	delete(d.cancels, ticket)
	d.mu.Unlock()
}

// openRow makes the queued row of the run, or takes the held or queued row
// the action names. Everything but the id comes from the action.
func (d *Driver) openRow(ctx context.Context, c *cycleState, a orchestrator.StartWork, task *api.Task) (*api.Run, error) {
	if !a.Reuse {
		run := d.newRow(ctx, task, a.RunID, a.Ticket, a.Goal, a.Attempt, a.TriggerKind, a.TriggerRef)
		run.ConcurrencyKey = a.ConcurrencyKey
		if err := d.cfg.Store.CreateRun(ctx, run); err != nil {
			return nil, err
		}
		return run, nil
	}
	run, err := d.cfg.Store.GetRun(ctx, a.RunID)
	if err != nil {
		return nil, err
	}
	if run.Task != a.Task || run.Ticket != a.Ticket || run.Goal != a.Goal ||
		(run.Phase != api.PhaseHeld && run.Phase != api.PhaseQueued) ||
		(run.ConcurrencyKey != "" && run.ConcurrencyKey != a.ConcurrencyKey) {
		return nil, errors.New("engine: the run named for reuse is not the held or queued run of the ticket")
	}
	run.ConcurrencyKey = a.ConcurrencyKey
	run.Attempt = a.Attempt
	run.Trigger = api.TriggerRef{Kind: a.TriggerKind, Ref: a.TriggerRef}
	run.Limits = api.RunLimits{Deadline: task.Spec.Limits.Deadline, MaxCostUSD: task.Spec.Limits.MaxCostUSD}
	if err := d.cfg.Store.UpdateRun(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

// claimFor claims the ticket for the run and stores the claim comment id in
// the row. It returns the row and true when the run holds the claim. On false
// the run was ended or left for the next cycle, and the report says which.
func (d *Driver) claimFor(ctx context.Context, c *cycleState, a orchestrator.StartWork, run *api.Run, rep *StartReport) (*api.Run, bool) {
	trusted := c.trust.Identities()
	// A row that already has a claim came from a crash after the claim was
	// stored. It may go on only while the claim is still held.
	if run.Claim != nil {
		st, err := d.cfg.Host.CheckClaim(ctx, a.Ticket, d.cfg.MachineID, a.RunID, c.expiry, trusted)
		if err == nil && st == githost.ClaimHeld {
			return run, true
		}
		d.logf("run %s: the stored claim is not held any more", a.RunID)
		d.cancelBeforeStart(ctx, c, a, run, rep, "stale_claim")
		return run, false
	}
	// A reused row may have had a claim posted before a crash, with its id
	// never stored. Release by machine and run first, so that claim cannot win.
	if a.Reuse {
		live, err := d.ownClaimLive(ctx, a.Ticket, a.RunID)
		if err != nil {
			c.failure("start_release_old", a.Ticket)
			return run, false
		}
		if live {
			if err := d.cfg.Host.Release(ctx, a.Ticket, d.cfg.MachineID, a.RunID, c.expiry, trusted); err != nil {
				c.failure("start_release_old", a.Ticket)
				return run, false
			}
		}
	}
	res, err := d.cfg.Host.Claim(ctx, a.Ticket, d.cfg.MachineID, a.RunID, c.expiry, trusted)
	if err != nil {
		// On any error from Claim, release.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = d.cfg.Host.Release(rctx, a.Ticket, d.cfg.MachineID, a.RunID, c.expiry, trusted)
		cancel()
		c.failure("start_claim", a.Ticket)
		return run, false
	}
	d.crash("start.claim_posted")
	if !res.Won || res.Comment < 1 {
		// The loser releases at once (Claim did it; this is safe to repeat).
		// The run ends failed with claim_lost and uses no attempt.
		ended, err := d.endRow(ctx, a.RunID, api.PhaseFailed, api.EndClaimLost)
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = d.cfg.Host.Release(rctx, a.Ticket, d.cfg.MachineID, a.RunID, c.expiry, trusted)
		cancel()
		if err != nil {
			c.failure("start_end_row", a.Ticket)
		} else {
			c.rep.Ended = append(c.rep.Ended, EndedRun{Run: ended.ID, Phase: api.PhaseFailed, Reason: api.EndClaimLost})
		}
		rep.Outcome = OutcomeClaimLost
		return run, false
	}
	run.Claim = &api.RunClaim{Comment: res.Comment}
	if err := d.cfg.Store.UpdateRun(ctx, run); err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = d.cfg.Host.Release(rctx, a.Ticket, d.cfg.MachineID, a.RunID, c.expiry, trusted)
		cancel()
		c.failure("start_claim_store", a.Ticket)
		return run, false
	}
	d.crash("start.claim_stored")
	return run, true
}

// cancelBeforeStart ends a run that never began to work: cancelled, no
// attempt, and its claim released. The row is ended first, then the release.
func (d *Driver) cancelBeforeStart(ctx context.Context, c *cycleState, a orchestrator.StartWork, run *api.Run, rep *StartReport, reason string) {
	rep.Outcome = OutcomeCancelled
	d.noteCancel(a, reason)
	ended, err := d.endRow(ctx, run.ID, api.PhaseCancelled, "")
	if err != nil {
		c.failure("start_end_row", run.Ticket)
		// The row stays as it is. Release anyway: a claim with no run behind it
		// would block the ticket until it expires.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = d.cfg.Host.Release(rctx, run.Ticket, d.cfg.MachineID, run.ID, c.expiry, c.trust.Identities())
		cancel()
		return
	}
	c.rep.Ended = append(c.rep.Ended, EndedRun{Run: ended.ID, Phase: api.PhaseCancelled, Reason: "cancelled_before_start"})
	d.releaseOf(context.WithoutCancel(ctx), c, ended)
}

// endAfterWork ends a run that was working and has nothing to record: a start
// that failed, or a cut-off. Its claim is released.
func (d *Driver) endAfterWork(ctx context.Context, c *cycleState, id, reason string) {
	ended, err := d.endRow(ctx, id, api.PhaseFailed, reason)
	if err != nil {
		c.failure("end_after_work", id)
		return
	}
	c.rep.Ended = append(c.rep.Ended, EndedRun{Run: id, Phase: api.PhaseFailed, Reason: reason})
	d.releaseOf(ctx, c, ended)
}

// recheck reads the ticket again, just before the start, and checks that
// every fact the decision stood on still holds. A failed read counts as a
// mismatch. It returns the facts of that one read, for the inputs.
func (d *Driver) recheck(ctx context.Context, c *cycleState, a orchestrator.StartWork) (githost.IssueFacts, api.RunStart, string) {
	h := d.cfg.Host
	f, err := h.IssueFacts(ctx, a.Ticket)
	switch {
	case err != nil || !f.Complete || f.Number != a.Ticket:
		return f, api.RunStart{}, "facts_unread"
	case f.State != "open":
		return f, api.RunStart{}, "ticket_closed"
	case TicketTextHash(f.Title, f.Body) != a.BodyHash:
		return f, api.RunStart{}, "text_changed"
	}
	readyID, nhID := c.labels.ID(githost.LabelReady), c.labels.ID(githost.LabelNeedsHuman)
	perms := permissionsFor(ctx, f, c.trust, readyID, nhID)
	ready, ev := Effective(f, readyID, c.trust, perms, true)
	if ready != LabelOn {
		return f, api.RunStart{}, "not_ready"
	}
	if human, _ := EffectiveNeedsHuman(f, nhID, c.trust, perms); human != LabelOff {
		return f, api.RunStart{}, "needs_human"
	}
	if tr := (&TicketsReader{}).ticketTrusted(ctx, c.trust, f, ready, ev); !tr.Good() || !tr.V {
		return f, api.RunStart{}, "ticket_not_trusted"
	}
	owner, name, _ := splitRepo(d.cfg.Repository)
	if f.Parent == nil || f.Parent.Number != a.Goal || !f.Parent.SameRepository(githost.Repo{Owner: owner, Name: name}) {
		return f, api.RunStart{}, "parent_changed"
	}
	if !ConfirmGoal(ctx, h, d.cfg.Store, c.labels, c.trust, a.Goal) {
		return f, api.RunStart{}, "goal_not_approved"
	}
	info, err := h.DefaultBranch(ctx)
	if err != nil || info.Commit != a.Base {
		return f, api.RunStart{}, "head_moved"
	}
	if head, err := d.cfg.Repo.MirrorHead(ctx); err != nil || head != a.Base {
		return f, api.RunStart{}, "mirror_moved"
	}
	st, err := h.CheckClaim(ctx, a.Ticket, d.cfg.MachineID, a.RunID, c.expiry, c.trust.Identities())
	if err != nil || st != githost.ClaimHeld {
		return f, api.RunStart{}, "claim_not_held"
	}
	// What the run starts under: the add of the ready label in effect, and the
	// visibility of the repository now. The gates of the publish steps compare
	// with these.
	if ev.ID == "" {
		return f, api.RunStart{}, "ready_event_unknown"
	}
	vis, err := h.Visibility(ctx)
	if err != nil || visString(vis) == "" {
		return f, api.RunStart{}, "visibility_unread"
	}
	return f, api.RunStart{ReadyEvent: ev.ID, Visibility: visString(vis)}, ""
}

func splitRepo(s string) (owner, name string, ok bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

var _ = repo.ZeroID
