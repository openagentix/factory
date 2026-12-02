package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// cycleState is what one cycle knows. It is made after Gather and dropped at
// the end of the cycle.
type cycleState struct {
	g      Gathered
	rep    *CycleReport
	cfg    *config.Config
	trust  *Trust
	labels LabelIDs
	expiry time.Duration
	// idsUsed holds run ids that Plan chose for a start or that a hold took.
	idsUsed  map[string]bool
	versions map[string]versionRead
}

type versionRead struct {
	v   string
	err error
}

// ready is true when the parts a claim needs are all there.
func (c *cycleState) ready() bool {
	return c.cfg != nil && c.trust != nil && c.expiry > 0
}

func (c *cycleState) failure(code string, ref any) {
	c.rep.Failures = append(c.rep.Failures, fmt.Sprintf("%s:%v", code, ref))
}

// ticket returns the snapshot's view of a ticket.
func (c *cycleState) ticket(n int) (orchestrator.Ticket, bool) {
	if !c.g.Snapshot.Tickets.Good() {
		return orchestrator.Ticket{}, false
	}
	for _, t := range c.g.Snapshot.Tickets.V {
		if t.Number == n {
			return t, true
		}
	}
	return orchestrator.Ticket{}, false
}

// cycle is one poll cycle. The order is fixed:
//
//  1. Gather, then Plan.
//  2. End runs that are stuck or cut off (FailRun, CutOffRun).
//  3. Release the claim of every ended run (ReleaseClaim).
//  4. Reset the cut-off and claim-lost counts for a removal of
//     factory:needs-human by a trusted person.
//  5. Write the held rows (Hold), one row for each ticket.
//  6. End held runs whose ticket lost the ready label, after a check by label id.
//  7. Start work for at most one ticket (StartWork).
//
// 2b. ResumeRun, MarkNeedsHuman and PutBackNeedsHuman are carried out after the
// claims, unless the driver is WorkOnly. A run whose work just ended goes on to
// verify and publish in the same cycle.
func (d *Driver) cycle(ctx context.Context) (CycleReport, error) {
	var rep CycleReport
	if d.stopped.Load() {
		return rep, ErrStopped
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	g := Gather(ctx, d.src, Input{Start: d.takeFirstCycle(), Live: orchestrator.Ok(d.liveSet())})
	d.noteHost(g.Snapshot.Host)
	d.readStartVisibility(ctx)
	waiting := d.takeWaiting(&g.Snapshot)
	if !d.cfg.WorkOnly {
		rep.Awaiting = d.takeAwaitingPerson(ctx, &g)
	}
	res := orchestrator.Plan(g.Snapshot)
	rep.Waiting = waiting
	rep.Global, rep.Held, rep.Refused = res.Global, res.Held, res.Refused

	c := &cycleState{g: g, rep: &rep, cfg: g.Config, idsUsed: map[string]bool{}, versions: map[string]versionRead{}}
	rep.Config = g.Config
	if g.Trust.Good() {
		c.trust = g.Trust.V
	}
	if g.Labels.Good() {
		c.labels = g.Labels.V
	}
	if g.Config != nil {
		if f := g.Config.Factory(); f != nil {
			if e, err := time.ParseDuration(f.Spec.ClaimExpiry); err == nil && e > 0 {
				c.expiry = e
			}
		}
	}
	var start *orchestrator.StartWork
	for _, a := range res.Actions {
		if s, ok := a.(orchestrator.StartWork); ok {
			c.idsUsed[s.RunID] = true
			if start == nil {
				s := s
				start = &s
			}
		}
	}

	// 2. Runs that are stuck or were cut off.
	for _, a := range res.Actions {
		switch a := a.(type) {
		case orchestrator.CutOffRun:
			d.endWorking(ctx, c, a.RunID, api.EndCutOff)
		case orchestrator.FailRun:
			d.endWorking(ctx, c, a.RunID, a.EndReason)
		}
	}
	// 3. Claims of ended runs.
	for _, a := range res.Actions {
		if a, ok := a.(orchestrator.ReleaseClaim); ok {
			d.carryOutRelease(ctx, c, a)
		}
	}
	// Resume runs a restart left in verifying or publishing, then the ticket
	// level actions. With WorkOnly they are only reported.
	for _, a := range res.Actions {
		switch a := a.(type) {
		case orchestrator.ResumeRun:
			if d.cfg.WorkOnly {
				rep.NotCarriedOut = append(rep.NotCarriedOut, "resume_run:"+a.RunID)
			} else {
				d.resumeRun(ctx, c, a)
			}
		}
	}
	for _, a := range res.Actions {
		switch a := a.(type) {
		case orchestrator.MarkNeedsHuman:
			if d.cfg.WorkOnly {
				rep.NotCarriedOut = append(rep.NotCarriedOut, fmt.Sprintf("mark_needs_human:%d", a.Ticket))
			} else {
				d.carryOutMarkNeedsHuman(ctx, c, a)
			}
		case orchestrator.PutBackNeedsHuman:
			if d.cfg.WorkOnly {
				rep.NotCarriedOut = append(rep.NotCarriedOut, fmt.Sprintf("put_back_needs_human:%d", a.Ticket))
			} else {
				d.carryOutPutBack(ctx, c, a)
			}
		}
	}
	// 4. The reset rule.
	reset := d.resetCounts(ctx, c)
	// 5. Held rows.
	for _, a := range res.Actions {
		if h, ok := a.(orchestrator.Hold); ok && !reset[h.Ticket] {
			d.carryOutHold(ctx, c, h)
		}
	}
	// 6. Held runs whose ticket lost the ready label.
	d.endHeldWithoutLabel(ctx, c)
	d.endQueuedNotReady(ctx, c)
	// 7. One start.
	if start != nil && !d.stopped.Load() && ctx.Err() == nil && !d.gateAllows(ctx, c, start) {
		// The start gate held it. Nothing is written for the ticket.
	} else if start != nil && !d.stopped.Load() && ctx.Err() == nil {
		if d.stillBlocked() {
			// An agent of an earlier process may still run and is not proved to
			// be ours. Nothing starts beside it.
			rep.Started = &StartReport{Run: start.RunID, Ticket: start.Ticket, Outcome: OutcomeHeld}
			c.failure("agent_unknown", start.Ticket)
			d.carryOutHold(ctx, c, orchestrator.Hold{Ticket: start.Ticket, Reason: api.HeldMachineBusy})
		} else {
			d.startWork(ctx, c, *start)
			if r := c.rep.Started; r != nil && r.Outcome == OutcomeVerifying && !d.cfg.WorkOnly {
				d.finishRun(ctx, c, r.Run)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	return rep, nil
}

// gateAllows asks the start gate. It is the last thing before the start, so
// no read of the driver lies between the answer and the start. A start on a
// commit other than the one of the configuration is refused, so the gate
// always speaks for the commit the run is built on.
func (d *Driver) gateAllows(ctx context.Context, c *cycleState, start *orchestrator.StartWork) (allowed bool) {
	// A gate that panics holds the start, as a refusal does. The start does not
	// go on, and the next cycle asks again.
	defer func() {
		if r := recover(); r != nil {
			c.rep.GateRefused = "gate_panic"
			d.logf("the start gate panicked: %v", r)
			allowed = false
		}
	}()
	if d.cfg.StartGate == nil {
		return true
	}
	if c.cfg == nil || c.cfg.Commit() != start.Base {
		c.rep.GateRefused = "config_commit"
		return false
	}
	ok, code := d.cfg.StartGate(ctx, c.cfg)
	if !ok {
		if !codeRE.MatchString(code) {
			code = "gate"
		}
		c.rep.GateRefused = code
		return false
	}
	return true
}

// takeFirstCycle is true once after a successful Recover.
func (d *Driver) takeFirstCycle() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	first := d.firstCycle
	d.firstCycle = false
	return first
}

func (d *Driver) isRecovered() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.recovered
}

// noteHost remembers the latest host time. The driver writes only host
// times, and never one that goes back.
func (d *Driver) noteHost(r orchestrator.Read[time.Time]) {
	if !r.Good() {
		return
	}
	d.mu.Lock()
	if r.V.After(d.lastHost) {
		d.lastHost = r.V
	}
	d.mu.Unlock()
}

// hostNow is the host's time now. A failed read gives the latest host time
// the driver has seen. It never uses the local clock, and never goes back.
func (d *Driver) hostNow(ctx context.Context) time.Time {
	t, err := d.cfg.Host.HostTime(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err == nil && t.After(d.lastHost) {
		d.lastHost = t
	}
	return d.lastHost
}

// endRow ends a run that has not finished: failed with a reason, or
// cancelled. It reads the row again, so a stale copy is never written.
func (d *Driver) endRow(ctx context.Context, id string, phase api.Phase, endReason string) (*api.Run, error) {
	run, err := d.cfg.Store.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.Phase.IsTerminal() {
		return run, nil
	}
	now := d.hostNow(ctx)
	if run.StartedAt != nil && now.Before(*run.StartedAt) {
		now = *run.StartedAt
	}
	if now.Before(run.CreatedAt) {
		now = run.CreatedAt
	}
	run.Phase, run.HeldReason, run.EndReason, run.FinishedAt = phase, "", "", &now
	if phase == api.PhaseFailed {
		run.EndReason = endReason
	}
	if err := d.cfg.Store.UpdateRun(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

// endWorking ends a working run that has no live handle: a cut-off or a run
// with no process.
func (d *Driver) endWorking(ctx context.Context, c *cycleState, id, reason string) {
	if d.liveSet()[id] {
		return
	}
	run, err := d.cfg.Store.GetRun(ctx, id)
	if err != nil || run.Phase != api.PhaseWorking {
		c.failure("end_working", id)
		return
	}
	run, err = d.endRow(ctx, id, api.PhaseFailed, reason)
	if err != nil {
		c.failure("end_working", id)
		return
	}
	c.rep.Ended = append(c.rep.Ended, EndedRun{Run: id, Phase: api.PhaseFailed, Reason: reason})
	d.logf("run %s ended: %s", id, reason)
	d.releaseOf(ctx, c, run)
}

// releaseOf releases the claim of an ended run, when it has one, and records
// the release. A release that fails is retried by a later cycle: the plan
// lists every ended run with a claim that is not released.
func (d *Driver) releaseOf(ctx context.Context, c *cycleState, run *api.Run) {
	if run == nil || run.Claim == nil || run.Claim.Released || run.Ticket < 1 {
		return
	}
	d.release(ctx, c, run.Ticket, run.ID, true)
}

// release posts the release marker of a run, and when mark is true records
// it in the run row. It returns whether the marker is there.
func (d *Driver) release(ctx context.Context, c *cycleState, ticket int, runID string, mark bool) bool {
	if !c.ready() {
		c.failure("release_deferred", runID)
		return false
	}
	if err := d.cfg.Host.Release(ctx, ticket, d.cfg.MachineID, runID, c.expiry, c.trust.Identities()); err != nil {
		c.failure("release", runID)
		d.logf("release of run %s failed: %v", runID, err)
		return false
	}
	if mark {
		if err := d.cfg.Store.MarkClaimReleased(ctx, runID); err != nil && !errors.Is(err, store.ErrNoClaim) {
			c.failure("mark_released", runID)
			return false
		}
	}
	c.rep.Released = append(c.rep.Released, runID)
	d.logf("claim of run %s released", runID)
	return true
}

// carryOutRelease does a ReleaseClaim action.
func (d *Driver) carryOutRelease(ctx context.Context, c *cycleState, a orchestrator.ReleaseClaim) {
	if a.Ticket < 1 || a.Comment < 1 {
		c.failure("release_bad_action", a.RunID)
		return
	}
	d.release(ctx, c, a.Ticket, a.RunID, true)
}

// resetCounts calls ResetCountsFor for each ticket whose latest removal of
// factory:needs-human by a trusted person is newer than the reset. The next
// cycle decides on fresh counts. It returns the tickets it looked at.
func (d *Driver) resetCounts(ctx context.Context, c *cycleState) map[int]bool {
	seen := map[int]bool{}
	if !c.g.Snapshot.Tickets.Good() {
		return seen
	}
	for _, t := range c.g.Snapshot.Tickets.V {
		if t.LatestRemoval <= t.CountsResetFor || t.LatestRemoval < 1 {
			continue
		}
		seen[t.Number] = true
		r, err := d.cfg.Store.ResetCountsFor(ctx, t.Number, t.LatestRemoval)
		if err != nil {
			c.failure("reset_counts", t.Number)
			continue
		}
		if r.Outcome == store.ResetNow {
			c.rep.Reset = append(c.rep.Reset, t.Number)
			d.logf("counts of ticket %d reset", t.Number)
		}
	}
	return seen
}

var _ = githost.LabelReady

// readStartVisibility remembers the visibility of the repository the first
// time it can be read. Every publish step compares it with a fresh read.
func (d *Driver) readStartVisibility(ctx context.Context) {
	d.mu.Lock()
	known := d.startVis != 0
	d.mu.Unlock()
	if known {
		return
	}
	if v, err := d.cfg.Host.Visibility(ctx); err == nil && v != 0 {
		d.mu.Lock()
		d.startVis = v
		d.mu.Unlock()
	}
}

// takeAwaitingPerson takes the tickets whose latest run succeeded out of the
// snapshot. Such a ticket has a draft pull request that waits for a person.
// The decisions of the orchestrator have no rule for it, so it would be built
// again, a second pull request would follow, and its one start per cycle would
// keep every other ticket waiting.
//
// A ticket stays out while the add of the ready label that is in effect now,
// by a trusted person, is the same label event the succeeded run started
// under (Run.Start.ReadyEvent). A new trusted add, with another event id (a
// person took the label off and put it on again), makes the ticket eligible
// again. Attempts keep counting, so maxAttempts still bounds it. An add by
// anyone else is not in effect, and changes nothing. When either event id is
// unknown, the ticket stays out.
func (d *Driver) takeAwaitingPerson(ctx context.Context, g *Gathered) []int {
	s := &g.Snapshot
	if !s.Tickets.Good() || !s.Runs.Good() {
		return nil
	}
	last := map[int]orchestrator.RunView{}
	for _, r := range s.Runs.V.Runs {
		if r.Task != api.TaskImplement || r.Phase == api.PhaseHeld || r.Phase == api.PhaseQueued {
			continue
		}
		if cur, ok := last[r.Ticket]; !ok || r.ID > cur.ID {
			last[r.Ticket] = r
		}
	}
	var out []int
	kept := make([]orchestrator.Ticket, 0, len(s.Tickets.V))
	for _, t := range s.Tickets.V {
		r, ok := last[t.Number]
		if !ok || r.Phase != api.PhaseSucceeded {
			kept = append(kept, t)
			continue
		}
		if run, err := d.cfg.Store.GetRun(ctx, r.ID); err == nil && run.Start != nil && run.Start.ReadyEvent != "" {
			if now, known := g.TicketReport.ReadyEvents[t.Number]; known && now != "" && now != run.Start.ReadyEvent {
				kept = append(kept, t)
				continue
			}
		}
		out = append(out, t.Number)
	}
	s.Tickets.V = kept
	return out
}
