package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// newRunID takes the next run id the gatherer made that nothing else used. It
// asks the generator when the candidates are used up.
func (d *Driver) newRunID(c *cycleState) (string, error) {
	for _, id := range c.g.Snapshot.NewRunIDs {
		if !c.idsUsed[id] {
			c.idsUsed[id] = true
			return id, nil
		}
	}
	for i := 0; i < 3; i++ {
		id, err := d.cfg.RunIDs()
		if err != nil {
			return "", err
		}
		if api.ValidRunID(id) && !c.idsUsed[id] {
			c.idsUsed[id] = true
			return id, nil
		}
	}
	return "", errors.New("engine: no fresh run id")
}

// heldRowsOf lists the held implement runs of a ticket, from the snapshot.
func heldRowsOf(c *cycleState, ticket int) []string {
	var ids []string
	if !c.g.Snapshot.Runs.Good() {
		return nil
	}
	for _, r := range c.g.Snapshot.Runs.V.Runs {
		if r.Ticket == ticket && r.Task == api.TaskImplement && r.Phase == api.PhaseHeld {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// taskOf returns the implement task of the loaded configuration.
func (c *cycleState) taskOf() (*api.Task, bool) {
	if c.cfg == nil {
		return nil, false
	}
	return c.cfg.Task(api.TaskImplement)
}

// carryOutHold writes the one held row of a ticket: it creates it, or changes
// its reason. It never makes a second row for a ticket.
func (d *Driver) carryOutHold(ctx context.Context, c *cycleState, h orchestrator.Hold) {
	if !api.ValidHeldReason(h.Reason) || h.Ticket < 1 {
		c.failure("hold_bad_action", h.Ticket)
		return
	}
	if !c.g.Snapshot.Runs.Good() {
		c.failure("hold_runs_unread", h.Ticket)
		return
	}
	rows := heldRowsOf(c, h.Ticket)
	switch len(rows) {
	case 1:
		run, err := d.cfg.Store.GetRun(ctx, rows[0])
		if err != nil || run.Phase != api.PhaseHeld {
			c.failure("hold", h.Ticket)
			return
		}
		if run.HeldReason == h.Reason {
			return
		}
		run.HeldReason = h.Reason
		if err := d.cfg.Store.UpdateRun(ctx, run); err != nil {
			c.failure("hold", h.Ticket)
			return
		}
	case 0:
		// Without a loaded task the row has no limits and the built-in
		// method. The start fills them in when it reuses the row.
		task, _ := c.taskOf()
		id, err := d.newRunID(c)
		if err != nil {
			c.failure("hold_no_id", h.Ticket)
			return
		}
		goal := 0
		if t, ok := c.ticket(h.Ticket); ok {
			goal = t.Goal
		}
		run := d.newRow(ctx, task, id, h.Ticket, goal, 1, "issueLabeled", "#"+itoa(h.Ticket))
		run.Phase, run.HeldReason = api.PhaseHeld, h.Reason
		if err := d.cfg.Store.CreateRun(ctx, run); err != nil {
			c.failure("hold", h.Ticket)
			return
		}
	default:
		// Two held rows for one ticket is damage. The plan holds the ticket as
		// read_failed. Nothing is written.
		c.failure("hold_two_rows", h.Ticket)
		return
	}
	c.rep.Holds = append(c.rep.Holds, h.Ticket)
	d.logf("ticket %d held: %s", h.Ticket, h.Reason)
}

// newRow makes an unsaved run row for the implement task. Phase is queued.
func (d *Driver) newRow(ctx context.Context, task *api.Task, id string, ticket, goal, attempt int, kind, ref string) *api.Run {
	method := api.MethodBuiltin
	limits := api.RunLimits{}
	if task != nil {
		if task.Spec.Method != "" {
			method = task.Spec.Method
		}
		limits = api.RunLimits{Deadline: task.Spec.Limits.Deadline, MaxCostUSD: task.Spec.Limits.MaxCostUSD}
	}
	return &api.Run{
		ID: id, Task: api.TaskImplement, Attempt: attempt, Goal: goal, Ticket: ticket,
		Mode: api.ModeUnattended, Method: method, MethodUsed: method,
		Trigger:   api.TriggerRef{Kind: kind, Ref: ref},
		Limits:    limits,
		Phase:     api.PhaseQueued,
		CreatedAt: d.hostNow(ctx),
	}
}

// endHeldWithoutLabel ends held runs whose ticket no longer has the ready
// label. The reader found them by label NAME, which a stranger controls, so
// the run ends only when the effective state by label id says a trusted
// person took the label off. Anything else leaves the run alone.
func (d *Driver) endHeldWithoutLabel(ctx context.Context, c *cycleState) {
	ids := c.g.TicketReport.HeldWithoutLabel
	if len(ids) == 0 || !c.ready() || c.labels.ID(githost.LabelReady) == "" {
		return
	}
	for _, id := range slices.Clone(ids) {
		run, err := d.cfg.Store.GetRun(ctx, id)
		if err != nil || run.Phase != api.PhaseHeld || run.Ticket < 1 {
			continue
		}
		if !d.readyTakenOffByPerson(ctx, c, run.Ticket) {
			continue
		}
		ended, err := d.endRow(ctx, id, api.PhaseCancelled, "")
		if err != nil {
			c.failure("end_held", id)
			continue
		}
		c.rep.Ended = append(c.rep.Ended, EndedRun{Run: id, Phase: api.PhaseCancelled, Reason: "ready_label_removed"})
		d.logf("held run %s cancelled: the ready label was removed", id)
		d.releaseOf(ctx, c, ended)
	}
}

// readyTakenOffByPerson is true when the ready label is not in effect and the
// latest event of the label that counts is a removal by a trusted person.
func (d *Driver) readyTakenOffByPerson(ctx context.Context, c *cycleState, ticket int) bool {
	f, err := d.cfg.Host.IssueFacts(ctx, ticket)
	if err != nil || !f.Complete || f.Number != ticket {
		return false
	}
	readyID := c.labels.ID(githost.LabelReady)
	perms := permissionsFor(ctx, f, c.trust, readyID)
	state, _ := Effective(f, readyID, c.trust, perms, true)
	if state != LabelOff {
		return false
	}
	var last *githost.LabelEvent
	for i := range f.LabelEvents {
		e := f.LabelEvents[i]
		if !e.Is(readyID) || !e.ActorKnown {
			continue
		}
		if ok, known := c.trust.Person(ctx, e.Actor, e.ActorKind); known && ok {
			last = &f.LabelEvents[i]
		}
	}
	return last != nil && !last.Added
}

var _ = store.ErrNotFound

// endQueuedNotReady ends queued rows that have no live handle when their
// ticket is no longer ready, by the same rule as for held rows: the label is
// off by a trusted person, checked by label id. The claim is released by
// machine and run even when no claim id was stored, because a crash may have
// left a claim whose id never reached the row.
func (d *Driver) endQueuedNotReady(ctx context.Context, c *cycleState) {
	if !c.ready() || c.labels.ID(githost.LabelReady) == "" || !c.g.Snapshot.Runs.Good() {
		return
	}
	live := d.liveSet()
	for _, r := range slices.Clone(c.g.Snapshot.Runs.V.Runs) {
		if r.Phase != api.PhaseQueued || r.Task != api.TaskImplement || r.Ticket < 1 || live[r.ID] {
			continue
		}
		if !d.readyTakenOffByPerson(ctx, c, r.Ticket) {
			continue
		}
		ended, err := d.endRow(ctx, r.ID, api.PhaseCancelled, "")
		if err != nil {
			c.failure("end_queued", r.ID)
			continue
		}
		c.rep.Ended = append(c.rep.Ended, EndedRun{Run: r.ID, Phase: api.PhaseCancelled, Reason: "ready_label_removed"})
		d.logf("queued run %s cancelled: the ready label was removed", r.ID)
		d.release(ctx, c, r.Ticket, r.ID, ended.Claim != nil && !ended.Claim.Released)
	}
}
