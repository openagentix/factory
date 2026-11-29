package engine

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// endingOf says how the work stage ended, from the runner's one answer. A
// success with no valid commit, and a question with no question, are failures.
func endingOf(out runner.Outcome) string {
	switch out.Status {
	case runner.StatusSucceeded:
		if out.Changed && api.ValidCommitID(out.Commit) {
			return api.WorkChanged
		}
	case runner.StatusSucceededNoChange:
		return api.WorkNoChange
	case runner.StatusNeedsHuman:
		if out.Result != nil && out.Result.Status == api.StatusNeedsHuman && len(out.Result.Questions) > 0 {
			return api.WorkQuestion
		}
	case runner.StatusTimedOut:
		return api.WorkTimedOut
	case runner.StatusCancelled:
		return api.WorkCancelled
	}
	return api.WorkFailed
}

// usageOf is the usage the adapter read from the harness stream. The source is
// always "harness" and it is never enforced. A value that cannot be right is
// dropped. The agent can forge its own stream: the figure is a report, and
// the record says where it came from.
func usageOf(u api.Usage) api.Usage {
	out := api.Usage{Billing: u.Billing, Source: "harness"}
	switch u.Billing {
	case api.BillingMetered, api.BillingPlan, api.BillingUnknown:
	default:
		out.Billing = api.BillingUnknown
	}
	if u.InputTokens > 0 {
		out.InputTokens = u.InputTokens
	}
	if u.OutputTokens > 0 {
		out.OutputTokens = u.OutputTokens
	}
	if out.Billing == api.BillingMetered && u.CostUSD != nil && *u.CostUSD >= 0 {
		v := *u.CostUSD
		out.CostUSD = &v
	}
	return out
}

// recordWork stores what the factory saw of the work stage, sets the run
// branch ref, and moves the run to verifying. It does not verify or publish.
// It uses a context that outlives a stop signal: the work is done, and
// recording it is better than cutting off a finished run.
func (d *Driver) recordWork(ctx context.Context, c *cycleState, a orchestrator.StartWork, task *api.Task, harnessName, version string, out runner.Outcome, rep *StartReport) {
	ctx = context.WithoutCancel(ctx)
	ending := endingOf(out)
	commit := ""
	if ending == api.WorkChanged {
		commit = out.Commit
		err := d.cfg.Repo.SetRef(ctx, "refs/heads/"+runBranch(a.RunID), commit, repo.ZeroID)
		var unknown *repo.RefStateUnknownError
		switch {
		case err == nil:
		case errors.As(err, &unknown):
			// The state of the ref is not known. Stop: end the run as cut off.
			c.failure("start_ref_unknown", a.RunID)
			rep.Outcome = OutcomeCutOff
			d.endAfterWork(ctx, c, a.RunID, api.EndCutOff)
			return
		default:
			// A ref with another value, or one that cannot be set: the work
			// cannot be used.
			c.failure("start_ref", a.RunID)
			ending, commit = api.WorkFailed, ""
		}
	}
	run, err := d.cfg.Store.GetRun(ctx, a.RunID)
	if err != nil || run.Phase != api.PhaseWorking {
		c.failure("start_record", a.RunID)
		return
	}
	usage := usageOf(out.Summary.Usage)
	info := api.HarnessInfo{Name: harnessName, Version: version}
	run.Work = &api.RunWork{Ending: ending, Harness: api.HarnessInfo{Name: harnessName, Version: version, Model: task.Spec.Worker.Model}}
	run.Usage = &usage
	run.Outputs.Commit = commit
	if out.Result != nil {
		res := *out.Result
		res.Questions = slices.Clone(res.Questions)
		// The harness and usage in a worker's result are its own report. The
		// record keeps the factory's facts in their place.
		res.Harness, res.Usage = info, usage
		run.Result = &res
	}
	run.Phase = api.PhaseVerifying
	if err := d.cfg.Store.UpdateRun(ctx, run); err != nil {
		c.failure("start_record", a.RunID)
		return
	}
	rep.Outcome, rep.Ending = OutcomeVerifying, ending
	d.logf("run %s: work ended (%s), waiting for verify", a.RunID, ending)
	d.crash("start.verifying")
}

// runBranch is the name of the run's branch, below the heads folder.
func runBranch(run string) string { return githost.BranchPrefix + run }

var (
	_ = time.Second
	_ = store.ErrNotFound
)
