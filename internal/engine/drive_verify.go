package engine

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
	"github.com/openagentix/factory/internal/verify"
)

// What a run decided at the end of verify. The decision is never stored on
// its own: verdictOf works it out again from what the run row holds, so a
// crash can never leave a decision and the facts apart.
type verdictKind int

const (
	// verdictPass: push, open the draft pull request, comment.
	verdictPass verdictKind = iota + 1
	// verdictFail: one comment with a fixed reason, and maybe the label.
	verdictFail
	// verdictQuestion: the question comment, then the label.
	verdictQuestion
	// verdictCutOff: the work was cancelled. Nothing is published.
	verdictCutOff
)

type verdict struct {
	kind   verdictKind
	reason string
}

func failWith(reason string) verdict { return verdict{kind: verdictFail, reason: reason} }

// verdictOf reads the decision off the run row. Anything missing, cut or
// unknown is a failed result, never a pass.
func verdictOf(run *api.Run) verdict {
	if run == nil || run.Work == nil {
		return failWith("bad_result")
	}
	switch run.Work.Ending {
	case api.WorkChanged:
		ev := run.Provenance
		if ev == nil || run.Result == nil || !api.ValidCommitID(run.Outputs.Commit) || ev.Commit != run.Outputs.Commit ||
			ev.Run != run.ID || ev.Attempt != run.Attempt || ev.Validate() != nil {
			return failWith("bad_result")
		}
		if !ev.ProtectedPaths.OK || len(ev.ProtectedPaths.Touched) > 0 {
			return failWith("protected_path")
		}
		for _, c := range ev.Checks {
			if c.ExitCode != 0 || c.TimedOut {
				return failWith("check_failed")
			}
		}
		return verdict{kind: verdictPass}
	case api.WorkNoChange:
		return failWith("no_change")
	case api.WorkQuestion:
		if run.Result != nil && run.Result.Status == api.StatusNeedsHuman && len(questionLines(run.Result.Questions)) > 0 {
			return verdict{kind: verdictQuestion}
		}
		return failWith("bad_result")
	case api.WorkTimedOut:
		return failWith("deadline")
	case api.WorkCancelled:
		return verdict{kind: verdictCutOff}
	}
	return failWith("bad_result")
}

// questionLines are the questions that still hold text after cleaning.
func questionLines(qs []string) []string {
	var out []string
	for _, q := range qs {
		if strings.TrimSpace(orchestrator.CleanText(q)) != "" {
			out = append(out, q)
		}
	}
	return out
}

// verifyRun is the verify stage of a run in verifying. It works from the
// stored commit id and the factory's own repository only, never from the run
// directory. It stores the evidence and moves the run to publishing, then
// stores the plan of the publish steps, with the crash hook between the
// writes. It reports whether the run goes on to publish. A run it cannot
// verify now, because the context ended, stays in verifying.
func (d *Driver) verifyRun(ctx context.Context, c *cycleState, run *api.Run) bool {
	var ev *api.Evidence
	if run.Work != nil && run.Work.Ending == api.WorkChanged {
		built, st := d.buildEvidence(ctx, c, run)
		switch st {
		case evCtx:
			c.failure("verify_cancelled", run.ID)
			return false
		case evOwn:
			// The failure is on the factory's side. The run stays in verifying
			// for the next cycle, and uses no attempt.
			return false
		}
		ev = built
	}
	run.Provenance = ev
	v := verdictOf(run)
	if v.kind == verdictCutOff {
		d.endWithoutPublishing(ctx, c, run, api.EndCutOff)
		return false
	}
	// The counts are read before anything is written, so a read that fails
	// leaves the run in verifying for the next cycle.
	plan, err := d.planFor(ctx, run, v)
	if err != nil {
		c.failure("verify_plan", run.ID)
		return false
	}
	fresh, err := d.cfg.Store.GetRun(ctx, run.ID)
	if err != nil || fresh.Phase != api.PhaseVerifying {
		c.failure("verify_record", run.ID)
		return false
	}
	fresh.Provenance = ev
	fresh.Phase = api.PhasePublishing
	if err := d.cfg.Store.UpdateRun(ctx, fresh); err != nil {
		// A refused or failed update is on the factory's side: the evidence was
		// checked before it was stored.
		c.failure("verify_record", run.ID)
		return false
	}
	d.crash("verify.stored")
	if len(plan) > 0 {
		if err := d.cfg.Store.PlanSteps(ctx, run.ID, plan); err != nil {
			c.failure("verify_plan", run.ID)
			return false
		}
	}
	d.crash("verify.planned")
	return true
}

// planFor makes the plan of the publish steps for a verdict. The counts are
// read now: attempts include this run, which has worked. Cut-offs and lost
// claims are not counted for this run, because it is not one of them.
func (d *Driver) planFor(ctx context.Context, run *api.Run, v verdict) ([]store.PlannedStep, error) {
	switch v.kind {
	case verdictPass:
		return orchestrator.PassPlan(), nil
	case verdictQuestion:
		return orchestrator.QuestionPlan(), nil
	case verdictFail:
		used, damaged, err := d.cfg.Store.CountAttempts(ctx, run.Ticket)
		if err != nil || len(damaged) > 0 || used < 1 {
			return nil, errCounts
		}
		maxAttempts := 0
		if run.Input.Task != nil {
			maxAttempts = run.Input.Task.Spec.Limits.MaxAttempts
		}
		return orchestrator.FailPlan(orchestrator.FailPlanInput{EndReason: v.reason, AttemptsUsed: used, MaxAttempts: maxAttempts}), nil
	}
	return nil, nil
}

type countsError struct{}

func (countsError) Error() string { return "engine: the attempts could not be counted" }

var errCounts error = countsError{}

// evStatus is how building the evidence ended.
type evStatus int

const (
	// evOK: the evidence is built.
	evOK evStatus = iota
	// evAgent: the agent's change cannot be verified. The verdict reads a bad
	// result off the missing evidence.
	evAgent
	// evOwn: a failure on the factory's side, such as a store or repository
	// read. The run stays where it is.
	evOwn
	// evCtx: the context ended.
	evCtx
)

// Limits of the secret scan of a change.
const (
	maxScanFileBytes  = 4 << 20
	maxScanTotalBytes = 64 << 20
)

// scanChange reads every changed file from the stored commit, and the changed
// paths, and says whether a value the redaction filter knows is in any of
// them, also after every non-printable character and space is taken out. A
// file over the size cap, or one that cannot be read, fails closed: nothing is
// skipped silently.
func (d *Driver) scanChange(ctx context.Context, cs *verify.ChangeSet, commit string) evStatus {
	var total int64
	for _, ch := range cs.Changes {
		if secretIn(d.cfg.Filter, ch.Path) || secretIn(d.cfg.Filter, ch.OldPath) {
			return evAgent
		}
		if ch.Status == verify.StatusDeleted {
			continue
		}
		b, err := d.cfg.Repo.ReadFile(ctx, commit, ch.Path, maxScanFileBytes)
		if err != nil {
			if ctx.Err() != nil {
				return evCtx
			}
			return evAgent
		}
		if total += int64(len(b)); total > maxScanTotalBytes {
			return evAgent
		}
		if secretIn(d.cfg.Filter, string(b)) {
			return evAgent
		}
	}
	return evOK
}

// buildEvidence works out the change and the checks and builds the evidence
// bundle from the stored commit.
func (d *Driver) buildEvidence(ctx context.Context, c *cycleState, run *api.Run) (*api.Evidence, evStatus) {
	bad := func(code string, st evStatus) (*api.Evidence, evStatus) {
		if ctx.Err() != nil {
			return nil, evCtx
		}
		c.failure(code, run.ID)
		return nil, st
	}
	commit, base := run.Outputs.Commit, run.Input.Base
	if run.Result == nil {
		return bad("verify_no_result", evAgent)
	}
	if !api.ValidCommitID(commit) || !api.ValidCommitID(base) || run.Usage == nil || run.Work == nil {
		return bad("verify_facts", evOwn)
	}
	if got, err := d.cfg.Repo.Resolve(ctx, commit); err != nil || got != commit {
		return bad("verify_commit", evOwn)
	}
	// The factory file and the task come from the configuration at the base
	// commit of the run, never from the commit the agent made.
	cfg, err := config.Load(ctx, d.cfg.Repo, config.Request{Commit: base, Repository: d.cfg.Repository, Harnesses: d.cfg.Harnesses})
	if err != nil {
		return bad("verify_config", evOwn)
	}
	factory, task := cfg.Factory(), (*api.Task)(nil)
	if t, ok := cfg.Task(api.TaskImplement); ok {
		task = t
	}
	if factory == nil || task == nil {
		return bad("verify_config", evOwn)
	}
	goal, err := d.cfg.Store.GetGoal(ctx, run.Goal)
	if err != nil || len(goal.Lines) == 0 {
		return bad("verify_goal", evOwn)
	}
	dir := d.cfg.Repo.Dir()
	cs, err := verify.ChangedFiles(ctx, dir, base, commit)
	if err != nil {
		return bad("verify_diff", evOwn)
	}
	switch d.scanChange(ctx, cs, commit) {
	case evCtx:
		return nil, evCtx
	case evAgent:
		return bad("verify_secret", evAgent)
	}
	protected, err := verify.CheckProtected(factory, task, cs)
	if err != nil {
		return bad("verify_protected", evOwn)
	}
	var outcomes []verify.CheckOutcome
	if protected.OK {
		// The checks run code the agent wrote, with the same stripped
		// environment as the agent: no token, no credential helper.
		outcomes, err = verify.RunChecks(ctx, dir, commit, task.Spec.Checks, verify.CheckOptions{Environ: minimalEnv(d.cfg.Environ)})
		if err != nil {
			return bad("verify_checks", evOwn)
		}
	}
	built, err := verify.BuildEvidence(verify.EvidenceInput{
		Run: run.ID, Task: task, Factory: factory,
		Goal: run.Goal, Ticket: run.Ticket, Attempt: run.Attempt,
		Mode: run.Mode, Method: run.Method, MethodUsed: run.MethodUsed, Trigger: run.Trigger,
		Base: base, Commit: commit,
		Changes: cs, Result: run.Result, Checks: outcomes,
		// What ran, and what it used, are the factory's own facts: the harness
		// name and version it read itself, and the usage of the event stream.
		Worker: verify.WorkerFacts{Name: run.Work.Harness.Name, Version: run.Work.Harness.Version},
		Usage:  *run.Usage, Limits: run.Limits,
	})
	if err != nil {
		return bad("verify_evidence", evAgent)
	}
	ev := built.Evidence
	// The gate has not judged the change, and no check exists for the lines.
	ev.Gate = api.GatePending
	ev.Acceptance = nil
	for i := range goal.Lines {
		ev.Acceptance = append(ev.Acceptance, api.AcceptanceEntry{ID: i + 1, State: api.StateCouldNotConfirm, Before: api.StateCouldNotConfirm})
	}
	ev = d.redactedEvidence(ev)
	if ev == nil || ev.Validate() != nil {
		return bad("verify_evidence", evAgent)
	}
	return ev, evOK
}

// redactedEvidence is a deep copy of the bundle with every text passed through
// the redaction filter.
func (d *Driver) redactedEvidence(in *api.Evidence) *api.Evidence {
	b, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	var out api.Evidence
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	redactStrings(reflectValue(&out), d.cfg.Filter.Redact)
	return &out
}
