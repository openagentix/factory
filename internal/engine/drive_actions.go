package engine

import (
	"context"
	"strconv"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// Ticket level actions are not steps of a run: nobody holds a claim for them.
// So the checks before them are these: the stop flag, the ticket is still
// open and was read whole, the repository is as it was at start, and for an
// action that puts the label on, the goal of the ticket is still approved.

// ticketGate reads the checks that apply to a ticket level action.
func (d *Driver) ticketGate(ctx context.Context, c *cycleState, ticket int, needGoal bool) bool {
	if ctx.Err() != nil || d.stopped.Load() || !c.ready() || !c.g.Labels.Good() {
		return false
	}
	f, err := d.cfg.Host.IssueFacts(ctx, ticket)
	if err != nil || !f.Complete || f.Number != ticket || f.State != "open" {
		c.failure("action_ticket_read", ticket)
		return false
	}
	// A ticket action has no run, so it compares with the visibility the
	// process read at start.
	d.mu.Lock()
	start := visString(d.startVis)
	d.mu.Unlock()
	if g, _ := d.visibilityGate(ctx, c, "ticket-"+strconv.Itoa(ticket), start); g != gateOK {
		return false
	}
	if needGoal {
		tk, ok := c.ticket(ticket)
		if !ok || tk.Goal < 1 || !ConfirmGoal(ctx, d.cfg.Host, d.cfg.Store, c.labels, c.trust, tk.Goal) {
			c.failure("action_goal", ticket)
			return false
		}
	}
	return true
}

// ticketAction does one part of a ticket level action: it plans the part in
// the store under its key, does the side effect, and records the host's id.
// A part that is done is not done again. It reports whether the part is done.
func (d *Driver) ticketAction(ctx context.Context, c *cycleState, ticket int, kind string, removal int64, key string, effect func() (string, error)) bool {
	done, err := d.cfg.Store.TicketActionDone(ctx, ticket, kind, removal)
	if err != nil {
		c.failure("action_read", ticket)
		return false
	}
	if done {
		return true
	}
	if err := d.cfg.Store.PlanTicketAction(ctx, store.TicketActionPlan{Key: key, Ticket: ticket, Kind: kind, Removal: removal}); err != nil {
		c.failure("action_plan", ticket)
		return false
	}
	d.crash("action." + kind + ".planned")
	ref, err := effect()
	if err != nil || ref == "" {
		c.failure("action_effect", ticket)
		return false
	}
	d.crash("action." + kind + ".effect")
	if err := d.cfg.Store.MarkTicketActionDone(context.WithoutCancel(ctx), key, ref); err != nil {
		c.failure("action_mark", ticket)
		return false
	}
	d.crash("action." + kind + ".done")
	return true
}

// carryOutMarkNeedsHuman puts the label factory:needs-human on a ticket and
// posts the one fixed comment, for the parts that are missing.
func (d *Driver) carryOutMarkNeedsHuman(ctx context.Context, c *cycleState, a orchestrator.MarkNeedsHuman) {
	if a.Ticket < 1 || a.Removal < 0 || !api.ValidRunID(a.Run) || (!a.AddLabel && !a.PostComment) {
		c.failure("action_bad", a.Ticket)
		return
	}
	if !d.ticketGate(ctx, c, a.Ticket, a.AddLabel) {
		return
	}
	key := "nh/" + strconv.Itoa(a.Ticket) + "/" + strconv.FormatInt(a.Removal, 10) + "/"
	if a.AddLabel {
		if !d.ticketAction(ctx, c, a.Ticket, store.ActionNeedsHumanLabel, a.Removal, key+"label", func() (string, error) {
			return githost.LabelNeedsHuman, d.cfg.Host.AddLabel(ctx, a.Ticket, githost.LabelNeedsHuman)
		}) {
			return
		}
	}
	if a.PostComment {
		run, err := d.cfg.Store.GetRun(ctx, a.Run)
		if err != nil || run.Ticket != a.Ticket {
			c.failure("action_run", a.Ticket)
			return
		}
		slot := "nh" + strconv.FormatInt(a.Removal, 10)
		text, err := orchestrator.NeedsHumanComment(a.Why, a.Run, run.Attempt, slot)
		if err != nil {
			c.failure("action_text", a.Ticket)
			return
		}
		d.ticketAction(ctx, c, a.Ticket, store.ActionNeedsHumanComment, a.Removal, key+"comment", func() (string, error) {
			id, err := d.postOnce(ctx, a.Ticket, a.Run, slot, text, nil)
			return itoa64(id), err
		})
	}
}

// carryOutPutBack puts the label back on a ticket whose question has no
// answer, and posts the fixed comment once for the removal.
func (d *Driver) carryOutPutBack(ctx context.Context, c *cycleState, a orchestrator.PutBackNeedsHuman) {
	// A put-back answers a removal of the label. Without one there is nothing
	// to answer, and the store refuses it too.
	if a.Ticket < 1 || a.Removal < 1 || a.Question < 1 || !api.ValidRunID(a.Run) || a.Attempt < 1 {
		c.failure("action_bad", a.Ticket)
		return
	}
	if !d.ticketGate(ctx, c, a.Ticket, true) {
		return
	}
	key := "pb/" + strconv.Itoa(a.Ticket) + "/" + strconv.FormatInt(a.Removal, 10) + "/"
	// The comment comes first. A crash after the label would leave a ticket
	// that is labelled again, which the decision no longer revisits.
	if a.PostComment {
		slot := orchestrator.SlotNoAnswer + strconv.FormatInt(a.Removal, 10)
		text, err := orchestrator.NoAnswerComment(a.Run, a.Attempt, slot)
		if err != nil {
			c.failure("action_text", a.Ticket)
			return
		}
		if !d.ticketAction(ctx, c, a.Ticket, store.ActionPutBackComment, a.Removal, key+"comment", func() (string, error) {
			id, err := d.postOnce(ctx, a.Ticket, a.Run, slot, text, nil)
			return itoa64(id), err
		}) {
			return
		}
	}
	d.ticketAction(ctx, c, a.Ticket, store.ActionPutBackLabel, a.Removal, key+"label", func() (string, error) {
		return githost.LabelNeedsHuman, d.cfg.Host.AddLabel(ctx, a.Ticket, githost.LabelNeedsHuman)
	})
}

// resumeRun goes on with a run a restart left in verifying or publishing.
func (d *Driver) resumeRun(ctx context.Context, c *cycleState, a orchestrator.ResumeRun) {
	run, err := d.cfg.Store.GetRun(ctx, a.RunID)
	if err != nil || (run.Phase != api.PhaseVerifying && run.Phase != api.PhasePublishing) || d.liveSet()[run.ID] {
		c.failure("resume_run", a.RunID)
		return
	}
	d.finishRun(ctx, c, run.ID)
}
