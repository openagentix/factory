package engine

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
	"github.com/openagentix/factory/internal/verify"
)

// FinishedRun says where a run stands after the verify and publish stages of a
// cycle. It holds fixed codes only.
type FinishedRun struct {
	Run string
	// Outcome is "succeeded", "needs_human", "failed:<reason>" when the run
	// ended, or "waiting:<code>" when it stays in verifying or publishing and
	// the next cycle goes on.
	Outcome string
}

// finishRun carries a run on from verifying or publishing to its end. It is
// the second half of a run: verify, then the publish steps, then the terminal
// phase and the release of the claim. It is safe to call again for a run that
// stopped part way, because every step reads its state from the store.
func (d *Driver) finishRun(ctx context.Context, c *cycleState, id string) {
	before := len(c.rep.Failures)
	d.finishRunOnce(ctx, c, id)
	d.noteOwnSide(ctx, c, id, before)
	d.noteFinish(ctx, c, id)
}

func (d *Driver) finishRunOnce(ctx context.Context, c *cycleState, id string) {
	run, err := d.cfg.Store.GetRun(ctx, id)
	if err != nil {
		c.failure("finish_read", id)
		return
	}
	if run.Phase == api.PhaseVerifying {
		if !d.verifyRun(ctx, c, run) {
			return
		}
		if run, err = d.cfg.Store.GetRun(ctx, id); err != nil {
			c.failure("finish_read", id)
			return
		}
	}
	if run.Phase == api.PhasePublishing {
		d.publishRun(ctx, c, run)
	}
}

// ownSideLimit is how many cycles in a row one run may stop at the same
// failure on the factory's own side before it is ended as a cut-off.
const ownSideLimit = 10

// noteOwnSide counts the cycles in a row in which a run stopped at the same
// failure code. A failure of the factory's own side, a store or a repository
// read, a host that does not answer, uses no attempt and posts nothing: the
// run waits. At the limit it ends as a cut-off, which uses no attempt either,
// and its claim is released.
func (d *Driver) noteOwnSide(ctx context.Context, c *cycleState, id string, before int) {
	run, err := d.cfg.Store.GetRun(context.WithoutCancel(ctx), id)
	code := ""
	if err == nil && !run.Phase.IsTerminal() && ctx.Err() == nil && !d.stopped.Load() && before <= len(c.rep.Failures) {
		for _, f := range c.rep.Failures[before:] {
			if strings.HasSuffix(f, ":"+id) {
				code = strings.TrimSuffix(f, ":"+id)
				break
			}
		}
	}
	d.mu.Lock()
	if d.ownFails == nil {
		d.ownFails = map[string]ownFail{}
	}
	if code == "" {
		delete(d.ownFails, id)
		d.mu.Unlock()
		return
	}
	e := d.ownFails[id]
	if e.code == code {
		e.n++
	} else {
		e = ownFail{code: code, n: 1}
	}
	d.ownFails[id] = e
	d.mu.Unlock()
	if e.n < ownSideLimit {
		return
	}
	d.mu.Lock()
	delete(d.ownFails, id)
	d.mu.Unlock()
	c.failure("own_side_limit", id)
	d.endWithoutPublishing(ctx, c, run, api.EndCutOff)
}

func (d *Driver) noteFinish(ctx context.Context, c *cycleState, id string) {
	run, err := d.cfg.Store.GetRun(context.WithoutCancel(ctx), id)
	if err != nil {
		return
	}
	out := ""
	switch run.Phase {
	case api.PhaseSucceeded:
		out = "succeeded"
	case api.PhaseNeedsHuman:
		out = "needs_human"
	case api.PhaseFailed:
		out = "failed:" + run.EndReason
	default:
		out = "waiting:" + string(run.Phase)
	}
	c.rep.Finished = append(c.rep.Finished, FinishedRun{Run: id, Outcome: out})
}

// publication is the state of one pass over the steps of a run.
type publication struct {
	run   *api.Run
	v     verdict
	steps []store.PublishStep
	// aborted is the fixed reason that turned a pass into a failure while the
	// steps ran. The steps that push and open the pull request are then left
	// as they are, and the comment says why.
	aborted string
	// pr is the number of the pull request, from its done step.
	pr int
	// pushed says whether the push step is done.
	pushed bool
	// endNow is a fixed reason that ends the run now, with no more steps. It is
	// set when a text must not be sent.
	endNow string
}

// result is the end state of a publication: the phase and the end reason.
func (p *publication) result() (api.Phase, string) {
	if p.aborted != "" {
		return api.PhaseFailed, p.aborted
	}
	switch p.v.kind {
	case verdictPass:
		return api.PhaseSucceeded, ""
	case verdictQuestion:
		return api.PhaseNeedsHuman, ""
	}
	return api.PhaseFailed, p.v.reason
}

// gate is the answer of the checks before a side effect.
type gate int

const (
	gateOK gate = iota
	// gateStop: publish nothing now. The run stays as it is.
	gateStop
	// gateEnd: the run ends failed with the reason, and publishes nothing more.
	gateEnd
)

// publishRun does the publish steps of a run in publishing, one at a time.
// Each step is planned in the store first, is checked before its side effect,
// and is marked done with the host's id after it. A step that is done is not
// touched again.
func (d *Driver) publishRun(ctx context.Context, c *cycleState, run *api.Run) {
	v := verdictOf(run)
	if v.kind == verdictCutOff {
		d.endWithoutPublishing(ctx, c, run, api.EndCutOff)
		return
	}
	steps, err := d.cfg.Store.ListSteps(ctx, run.ID)
	if err != nil {
		c.failure("publish_steps", run.ID)
		return
	}
	if len(steps) == 0 {
		// A crash after the move to publishing and before the plan was stored.
		plan, err := d.planFor(ctx, run, v)
		if err != nil || len(plan) == 0 {
			c.failure("publish_plan", run.ID)
			return
		}
		if err := d.cfg.Store.PlanSteps(ctx, run.ID, plan); err != nil {
			c.failure("publish_plan", run.ID)
			return
		}
		if steps, err = d.cfg.Store.ListSteps(ctx, run.ID); err != nil {
			c.failure("publish_steps", run.ID)
			return
		}
	}
	if !planMatches(v, steps) {
		// The stored plan does not fit what the run decided. Nothing is published.
		c.failure("publish_plan_shape", run.ID)
		d.endWithoutPublishing(ctx, c, run, "bad_result")
		return
	}
	p := &publication{run: run, v: v, steps: steps}
	for _, st := range steps {
		if st.State == store.StepDone {
			p.noteDone(st)
		}
	}
	for _, st := range p.steps {
		if st.State == store.StepDone {
			continue
		}
		if p.aborted != "" && (st.Kind == store.StepPush || st.Kind == store.StepPullRequest) {
			continue
		}
		if g, why := d.preflight(ctx, c, run); g != gateOK {
			if g == gateEnd {
				d.endPublish(ctx, c, run, p, api.PhaseFailed, why)
			}
			return
		}
		if !d.doStep(ctx, c, p, st) {
			if p.endNow != "" {
				d.endPublish(ctx, c, run, p, api.PhaseFailed, p.endNow)
			}
			return
		}
	}
	// The pull request may have been closed since it was opened.
	if p.v.kind == verdictPass && p.aborted == "" && p.pr > 0 {
		switch d.prClosed(ctx, p.pr) {
		case prUnknown:
			c.failure("publish_pr_read", run.ID)
			return
		case prIsClosed:
			p.aborted = "pull_request_closed"
		}
	}
	phase, reason := p.result()
	d.endPublish(ctx, c, run, p, phase, reason)
}

// planMatches says whether the stored steps are a plan that the verdict could
// have made, by slot and kind.
func planMatches(v verdict, steps []store.PublishStep) bool {
	var want [][2]string
	switch v.kind {
	case verdictPass:
		want = [][2]string{{orchestrator.SlotPush, string(store.StepPush)}, {orchestrator.SlotPR, string(store.StepPullRequest)}, {orchestrator.SlotComment, string(store.StepComment)}}
	case verdictQuestion:
		want = [][2]string{{orchestrator.SlotComment, string(store.StepComment)}, {orchestrator.SlotLabel, string(store.StepLabel)}}
	case verdictFail:
		if len(steps) < 1 || steps[0].Slot != orchestrator.SlotComment || steps[0].Kind != store.StepComment {
			return false
		}
		switch len(steps) {
		case 1:
			return true
		case 2:
			return steps[1].Slot == orchestrator.SlotLabel && steps[1].Kind == store.StepLabel
		}
		return false
	default:
		return false
	}
	if len(steps) != len(want) {
		return false
	}
	for i, s := range steps {
		if s.Slot != want[i][0] || string(s.Kind) != want[i][1] {
			return false
		}
	}
	return true
}

// noteDone records what a done step tells about the run.
func (p *publication) noteDone(st store.PublishStep) {
	switch st.Kind {
	case store.StepPush:
		p.pushed = true
	case store.StepPullRequest:
		if n, err := strconv.Atoi(st.HostRef); err == nil && n > 0 {
			p.pr = n
		}
	}
}

// preflight is the check before a side effect: the stop flag, the claim, the
// goal, and the visibility of the repository. It publishes nothing itself.
func (d *Driver) preflight(ctx context.Context, c *cycleState, run *api.Run) (gate, string) {
	if ctx.Err() != nil || d.stopped.Load() {
		return gateStop, ""
	}
	if !c.ready() || !c.g.Labels.Good() {
		c.failure("publish_not_ready", run.ID)
		return gateStop, ""
	}
	if run.Claim == nil || run.Ticket < 1 || run.Goal < 1 {
		return gateEnd, api.EndClaimLost
	}
	st, err := d.cfg.Host.CheckClaim(ctx, run.Ticket, d.cfg.MachineID, run.ID, c.expiry, c.trust.Identities())
	switch {
	case errors.Is(err, githost.ErrClaimMissing):
		return gateEnd, api.EndClaimLost
	case err != nil:
		c.failure("publish_claim_read", run.ID)
		return gateStop, ""
	case st != githost.ClaimHeld:
		return gateEnd, api.EndClaimLost
	}
	// A ticket that was closed gets nothing more.
	f, err := d.cfg.Host.IssueFacts(ctx, run.Ticket)
	if err != nil || !f.Complete || f.Number != run.Ticket {
		c.failure("publish_ticket_read", run.ID)
		return gateStop, ""
	}
	if f.State != "open" {
		return gateEnd, api.EndGoalNotApproved
	}
	if !ConfirmGoal(ctx, d.cfg.Host, d.cfg.Store, c.labels, c.trust, run.Goal) {
		if ctx.Err() != nil {
			return gateStop, ""
		}
		return gateEnd, api.EndGoalNotApproved
	}
	// The visibility is compared with the one the run started under. A row
	// with none is unknown, and nothing is published for it.
	want := ""
	if run.Start != nil {
		want = run.Start.Visibility
	}
	if want == "" {
		return gateEnd, api.EndGoalNotApproved
	}
	return d.visibilityGate(ctx, c, run.ID, want)
}

// visString is the word a run record keeps for a visibility.
func visString(v githost.Visibility) string {
	switch v {
	case githost.VisibilityPublic:
		return "public"
	case githost.VisibilityPrivate:
		return "private"
	case githost.VisibilityInternal:
		return "internal"
	}
	return ""
}

// visibilityGate checks that the repository is as it was when the run, or the
// process for a ticket action, began. A change ends the run with
// goal_not_approved, which record 0003 names for it.
func (d *Driver) visibilityGate(ctx context.Context, c *cycleState, run, want string) (gate, string) {
	vis, err := d.cfg.Host.Visibility(ctx)
	if err != nil || visString(vis) == "" {
		c.failure("publish_visibility_read", run)
		return gateStop, ""
	}
	if want == "" {
		// Unknown at start: nothing can be compared, so nothing is published.
		c.failure("publish_visibility_unknown", run)
		return gateStop, ""
	}
	if visString(vis) != want {
		return gateEnd, api.EndGoalNotApproved
	}
	if vis != githost.VisibilityPrivate {
		// Public, or any repository that is not known to be private: the
		// factory cannot lock, so lockTickets must be off.
		f := c.cfg.Factory()
		if f == nil || f.Spec.LockTickets == nil || *f.Spec.LockTickets {
			return gateEnd, api.EndGoalNotApproved
		}
	}
	return gateOK, ""
}

// doStep does one step: the side effect, then the record. It returns false
// when the publication must stop here, for this cycle or for good.
func (d *Driver) doStep(ctx context.Context, c *cycleState, p *publication, st store.PublishStep) bool {
	run := p.run
	var ref string
	switch st.Kind {
	case store.StepPush:
		r, abort, ok := d.stepPush(ctx, c, p)
		if !ok {
			return false
		}
		if abort != "" {
			p.aborted = abort
			return true
		}
		ref = r
	case store.StepPullRequest:
		r, abort, ok := d.stepPullRequest(ctx, c, p)
		if !ok {
			return false
		}
		if abort != "" {
			p.aborted = abort
			return true
		}
		ref = r
	case store.StepComment:
		r, ok := d.stepComment(ctx, c, p, st.Slot)
		if !ok {
			return false
		}
		ref = r
	case store.StepLabel:
		if err := d.cfg.Host.AddLabel(ctx, run.Ticket, githost.LabelNeedsHuman); err != nil {
			c.failure("publish_label", run.ID)
			return false
		}
		ref = githost.LabelNeedsHuman
	default:
		c.failure("publish_step_kind", run.ID)
		return false
	}
	d.crash("publish." + st.Slot + ".effect")
	// The side effect is done. Recording it must not be cut short by a stop.
	if err := d.cfg.Store.MarkStepDone(context.WithoutCancel(ctx), run.ID, st.Slot, ref); err != nil {
		c.failure("publish_mark", run.ID)
		return false
	}
	st.State, st.HostRef = store.StepDone, ref
	p.noteDone(st)
	d.crash("publish." + st.Slot + ".done")
	return true
}

// stepPush pushes exactly the stored commit to the run branch. The host ref
// of the step is the commit id.
func (d *Driver) stepPush(ctx context.Context, c *cycleState, p *publication) (string, string, bool) {
	run := p.run
	commit, branch := run.Outputs.Commit, runBranch(run.ID)
	if !api.ValidCommitID(commit) {
		return "", "bad_result", true
	}
	// The branch in the factory's repository must still be the verified commit.
	cur, err := d.cfg.Repo.Resolve(ctx, "refs/heads/"+branch)
	if err != nil {
		// The ref is the factory's own. A read that fails is its own side.
		c.failure("publish_ref", run.ID)
		return "", "", false
	}
	if cur != commit {
		c.failure("publish_ref_moved", run.ID)
		return "", "bad_result", true
	}
	if err := d.cfg.Host.PushBranch(ctx, d.cfg.Repo.Dir(), commit, branch); err != nil {
		c.failure("publish_push", run.ID)
		return "", "", false
	}
	return commit, "", true
}

// stepPullRequest opens the draft pull request into the default branch, with
// the evidence as its body, and checks what the host made. The host ref is the
// number of the pull request.
func (d *Driver) stepPullRequest(ctx context.Context, c *cycleState, p *publication) (string, string, bool) {
	run := p.run
	branch := runBranch(run.ID)
	// The pull requests of this branch only, in any state: one that was closed
	// or merged is never opened again, and its run ends. An open one that is the
	// factory's own draft is taken by OpenPullRequest, as before. A read that
	// is cut or fails stops the step.
	own, err := d.cfg.Host.ListOwnPullRequestsOfBranch(ctx, branch)
	if err != nil {
		c.failure("publish_pr_list", run.ID)
		return "", "", false
	}
	for _, pr := range own {
		if pr.Head == branch && pr.State != githost.PROpen {
			c.failure("publish_pr_closed_before", run.ID)
			return "", "pull_request_closed", true
		}
	}
	body, err := d.pullRequestBody(ctx, c, run)
	if errors.Is(err, errSecretInText) {
		c.failure("publish_secret", run.ID)
		return "", "bad_result", true
	}
	if err != nil {
		return "", "", false
	}
	title, ok := d.finalText("Run " + run.ID + " for ticket #" + strconv.Itoa(run.Ticket))
	if !ok {
		c.failure("publish_secret", run.ID)
		return "", "bad_result", true
	}
	info, err := d.cfg.Host.DefaultBranch(ctx)
	if err != nil || info.Name == "" {
		c.failure("publish_default_branch", run.ID)
		return "", "", false
	}
	pr, err := d.cfg.Host.OpenPullRequest(ctx, githost.PRSpec{Head: branch, Base: info.Name, Markdown: true, Title: title, Body: body})
	var taken *githost.PullRequestTakenError
	if errors.As(err, &taken) {
		// Another account's pull request, or one that is not a draft. The
		// factory never takes it over.
		c.failure("publish_pr_taken", run.ID)
		return "", "pull_request_closed", true
	}
	if err != nil {
		c.failure("publish_pr", run.ID)
		return "", "", false
	}
	if pr.Number < 1 || pr.State != githost.PROpen || !pr.Draft || pr.Head != branch || pr.Base != info.Name || pr.HeadSHA != run.Outputs.Commit {
		// The host made something other than what was asked for. It is not
		// recorded as done.
		c.failure("publish_pr_mismatch", run.ID)
		return "", "bad_result", true
	}
	return strconv.Itoa(pr.Number), "", true
}

// maxBodyBytes is where the pull request body is cut, at a line end.
const maxBodyBytes = 60000

// pullRequestBody renders the evidence. Every text goes through the redaction
// filter. The page is built from facts the factory computed: the worker's own
// words are in code spans only.
func (d *Driver) pullRequestBody(ctx context.Context, c *cycleState, run *api.Run) (string, error) {
	ev := run.Provenance
	if ev == nil || run.Result == nil {
		c.failure("publish_body", run.ID)
		return "", errors.New("engine: no evidence to show")
	}
	cs, err := verify.ChangedFiles(ctx, d.cfg.Repo.Dir(), run.Input.Base, run.Outputs.Commit)
	if err != nil {
		c.failure("publish_body", run.ID)
		return "", err
	}
	body := verify.Render(verify.RenderInput{Evidence: ev, Summary: run.Result.Summary, Uncovered: verify.UncoveredFiles(cs, ev.Claims)})
	var b strings.Builder
	b.WriteString(body)
	b.WriteString("\n## Acceptance\n\nThe factory has no checks for the goal's lines yet. It could not confirm any of them.\n\n")
	for _, a := range ev.Acceptance {
		b.WriteString("- Line " + strconv.Itoa(a.ID) + ": " + a.State.Name() + "\n")
	}
	b.WriteString("\nThis pull request is a draft. No review and no gate has judged the change.\n")
	out := b.String()
	if len(out) > maxBodyBytes {
		cut := strings.LastIndex(out[:maxBodyBytes], "\n")
		if cut < 0 {
			cut = 0
		}
		out = out[:cut] + "\n\n(The rest of this page was cut because it was too long.)\n"
	}
	// The last redaction, after the rendering has cleaned the texts.
	final, ok := d.finalText(out)
	if !ok {
		return "", errSecretInText
	}
	return final, nil
}

type prState int

const (
	prUnknown prState = iota
	prIsOpen
	prIsClosed
)

// prClosed reads the state of a recorded pull request. Closed and not merged
// is the only state that ends the run.
func (d *Driver) prClosed(ctx context.Context, n int) prState {
	pr, err := d.cfg.Host.GetPullRequest(ctx, n)
	if err != nil || pr.Number != n {
		return prUnknown
	}
	if pr.State == githost.PRClosed {
		return prIsClosed
	}
	return prIsOpen
}

// stepComment posts the one comment of a slot. The host ref is the comment id.
func (d *Driver) stepComment(ctx context.Context, c *cycleState, p *publication, slot string) (string, bool) {
	run := p.run
	if p.v.kind == verdictPass && p.aborted == "" && p.pr > 0 {
		switch d.prClosed(ctx, p.pr) {
		case prUnknown:
			c.failure("publish_pr_read", run.ID)
			return "", false
		case prIsClosed:
			p.aborted = "pull_request_closed"
		}
	}
	text, err := d.commentText(run, p, slot)
	if err != nil {
		c.failure("publish_text", run.ID)
		return "", false
	}
	id, err := d.postOnce(ctx, run.Ticket, run.ID, slot, text, run.StartedOnHost)
	switch {
	case errors.Is(err, errSecretInText):
		// The text still holds a secret after the last redaction. Nothing is
		// posted, and the run ends with a fixed reason.
		c.failure("publish_secret", run.ID)
		p.endNow = "bad_result"
		return "", false
	case errors.Is(err, errEditedComment):
		c.failure("publish_comment_edited", run.ID)
		return "", false
	case err != nil:
		c.failure("publish_comment", run.ID)
		return "", false
	}
	return itoa64(id), true
}

// commentText is the fixed text of the comment of a run, from the builders of
// the orchestrator. It holds codes and numbers, and worker words only inside
// a fenced block.
func (d *Driver) commentText(run *api.Run, p *publication, slot string) (string, error) {
	red := d.cfg.Filter.Redact
	phase, reason := p.result()
	switch {
	case phase == api.PhaseSucceeded:
		if p.pr < 1 {
			return "", errors.New("engine: no pull request number")
		}
		return orchestrator.PassComment(run.ID, run.Attempt, slot, p.pr)
	case phase == api.PhaseNeedsHuman:
		var qs []string
		if run.Result != nil {
			for _, q := range run.Result.Questions {
				qs = append(qs, red(q))
			}
		}
		return orchestrator.QuestionComment(run.ID, run.Attempt, slot, qs)
	}
	in := orchestrator.FailureInput{Reason: reason, Run: run.ID, Attempt: run.Attempt, Slot: slot}
	if reason == "protected_path" && run.Provenance != nil {
		for _, path := range run.Provenance.ProtectedPaths.Touched {
			in.Paths = append(in.Paths, red(path))
		}
	}
	return orchestrator.FailureComment(in)
}

var (
	errSecretInText  = errors.New("engine: the text still holds a secret")
	errEditedComment = errors.New("engine: the comment of the factory was edited")
)

// splitBuilt takes the text of a comment builder of internal/orchestrator,
// which ends with its own run marker line, and returns the text without that
// line and the marker id for the host. The host adds the one marker. The line
// must be exactly the builder's line, and nothing else in the text may be a
// comment opener or closer.
func splitBuilt(text, run, slot string) (body, markerID string, err error) {
	line, err := orchestrator.RunMarkerLine(run, slot)
	if err != nil {
		return "", "", err
	}
	suffix := "\n\n" + line
	if !strings.HasSuffix(text, suffix) {
		return "", "", errors.New("engine: the text does not end with its run marker line")
	}
	body = strings.TrimSuffix(text, suffix)
	if strings.TrimSpace(body) == "" || strings.Contains(body, "<!--") || strings.Contains(body, "-->") {
		return "", "", errors.New("engine: the text holds a comment marker of its own")
	}
	return body, run + "." + slot, nil
}

// postOnce posts a built text as a comment with the marker "<run>.<slot>",
// unless the factory's own comment with that marker is on the ticket already:
// a crash between the post and the record leaves one. It returns the id of the
// comment. A list that cannot be read whole is an error and nothing is posted.
func (d *Driver) postOnce(ctx context.Context, ticket int, run, slot, text string, since *time.Time) (int64, error) {
	body, markerID, err := splitBuilt(text, run, slot)
	if err != nil {
		return 0, err
	}
	// The last redaction, after the builder cleaned the text, at the last point
	// before the host call.
	body, ok := d.finalText(body)
	if !ok {
		return 0, errSecretInText
	}
	var from time.Time
	if since != nil {
		from = *since
	}
	comments, err := d.cfg.Host.ListComments(ctx, ticket, from)
	if err != nil {
		return 0, err
	}
	for _, cm := range comments {
		if cm.Kind == githost.KindFactory && cm.RunID == markerID && cm.Claim == nil && cm.Release == nil && cm.ID > 0 {
			if cm.Edited {
				// The factory's token can edit its own comment, so an edited
				// one is not taken as the one that was posted. No second one
				// is posted either: the cycle fails and the run waits.
				return 0, errEditedComment
			}
			return cm.ID, nil
		}
	}
	id, err := d.cfg.Host.PostComment(ctx, ticket, markerID, body)
	if err != nil {
		return 0, err
	}
	if id < 1 {
		return 0, errors.New("engine: the host gave no comment id")
	}
	return id, nil
}

// endPublish ends a run in publishing: the terminal phase in one update with
// the outputs, then the release of the claim.
func (d *Driver) endPublish(ctx context.Context, c *cycleState, run *api.Run, p *publication, phase api.Phase, reason string) {
	ctx = context.WithoutCancel(ctx)
	// A run that succeeded records the ready label event in effect now, so
	// only a trusted add after the end asks for another try. Unknown keeps the
	// event the run started under.
	ready := ""
	if phase == api.PhaseSucceeded {
		ready = d.readyEventNow(ctx, c, run.Ticket)
	}
	ended, err := d.endRowWith(ctx, run.ID, phase, reason, func(r *api.Run) {
		d.nameOutputs(ctx, r)
		if ready != "" && r.Start != nil {
			r.Start.ReadyEvent = ready
		}
	})
	if err != nil {
		c.failure("publish_end", run.ID)
		return
	}
	d.crash("publish.ended")
	c.rep.Ended = append(c.rep.Ended, EndedRun{Run: run.ID, Phase: phase, Reason: reason})
	d.logf("run %s ended: %s %s", run.ID, phase, reason)
	d.releaseOf(ctx, c, ended)
}

// nameOutputs fills the branch and the pull request of the run record from the
// steps that are done, whatever the end. A branch already pushed is left, and
// named in the run record (record 0003).
func (d *Driver) nameOutputs(ctx context.Context, r *api.Run) {
	steps, err := d.cfg.Store.ListSteps(ctx, r.ID)
	if err != nil {
		return
	}
	for _, st := range steps {
		if st.State != store.StepDone {
			continue
		}
		switch st.Kind {
		case store.StepPush:
			r.Outputs.Branch = runBranch(r.ID)
		case store.StepPullRequest:
			if n, err := strconv.Atoi(st.HostRef); err == nil && n > 0 {
				r.Outputs.PullRequest = strconv.Itoa(n)
			}
		}
	}
}

// readyEventNow is the id of the add of the ready label that is in effect now,
// from a fresh read of the ticket. Empty when it cannot be known.
func (d *Driver) readyEventNow(ctx context.Context, c *cycleState, ticket int) string {
	if !c.ready() || !c.g.Labels.Good() {
		return ""
	}
	f, err := d.cfg.Host.IssueFacts(ctx, ticket)
	if err != nil || !f.Complete || f.Number != ticket {
		return ""
	}
	readyID, nhID := c.labels.ID(githost.LabelReady), c.labels.ID(githost.LabelNeedsHuman)
	perms := permissionsFor(ctx, f, c.trust, readyID, nhID)
	st, ev := Effective(f, readyID, c.trust, perms, true)
	if st != LabelOn {
		return ""
	}
	return ev.ID
}

// endWithoutPublishing ends a run that has nothing more to publish: a cut-off,
// or a run whose plan cannot be trusted. What its done steps made is named.
func (d *Driver) endWithoutPublishing(ctx context.Context, c *cycleState, run *api.Run, reason string) {
	ctx = context.WithoutCancel(ctx)
	ended, err := d.endRowWith(ctx, run.ID, api.PhaseFailed, reason, func(r *api.Run) { d.nameOutputs(ctx, r) })
	if err != nil {
		c.failure("publish_end", run.ID)
		return
	}
	c.rep.Ended = append(c.rep.Ended, EndedRun{Run: run.ID, Phase: api.PhaseFailed, Reason: reason})
	d.logf("run %s ended: %s", run.ID, reason)
	d.releaseOf(ctx, c, ended)
}

// endRowWith is endRow with a change to the row in the same update.
func (d *Driver) endRowWith(ctx context.Context, id string, phase api.Phase, endReason string, change func(*api.Run)) (*api.Run, error) {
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
	if change != nil {
		change(run)
	}
	if err := d.cfg.Store.UpdateRun(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}
