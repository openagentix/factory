package engine

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/orchestrator"
)

// startInputs is what the agent is given.
type startInputs struct {
	trigger    []byte
	parts      harness.PromptParts
	promptHash string
}

// buildInputs makes trigger.json and the prompt from ONE read of the ticket
// (facts), the stored goal lines and the answers the start was decided on.
// Every text passes the redaction filter before it goes anywhere: a ticket
// body can hold a pasted token. A non-empty second value is a fixed code, and
// the run is cancelled with no attempt.
func (d *Driver) buildInputs(ctx context.Context, c *cycleState, a orchestrator.StartWork, task *api.Task, tk orchestrator.Ticket, f githost.IssueFacts) (startInputs, string) {
	red := d.cfg.Filter.Redact
	goal, err := d.cfg.Store.GetGoal(ctx, a.Goal)
	if err != nil || !goal.Approved || len(goal.Lines) == 0 {
		return startInputs{}, "goal_lines"
	}
	var crit []orchestrator.Criterion
	var ids []int
	for i, line := range goal.Lines {
		crit = append(crit, orchestrator.Criterion{ID: i + 1, Text: red(line)})
		ids = append(ids, i+1)
	}
	answers, why := d.answersFor(ctx, c, a, tk)
	if why != "" {
		return startInputs{}, why
	}
	for i := range answers {
		answers[i].Question, answers[i].Answer = red(answers[i].Question), red(answers[i].Answer)
	}
	in := orchestrator.TriggerInput{
		Run: a.RunID, Task: a.Task, Attempt: a.Attempt, Kind: a.TriggerKind, Ref: a.TriggerRef,
		GoalNumber: a.Goal, GoalCriteria: crit, TicketNumber: a.Ticket,
		Title: red(f.Title), Body: red(f.Body), TicketCriteria: ids, Answers: answers,
		Rework: d.reworkFor(c, a),
	}
	js, err := orchestrator.TriggerJSON(in)
	if err != nil {
		return startInputs{}, "trigger"
	}
	// A second pass over the finished bytes. A value that JSON escaping
	// changed would pass the first pass, so a change here is a refusal.
	if string(js) != red(string(js)) || !json.Valid(js) {
		return startInputs{}, "trigger_secret"
	}
	p, ok := c.cfg.Prompt(api.TaskImplement)
	if !ok {
		return startInputs{}, "no_prompt"
	}
	parts, err := orchestrator.PromptParts(task, "", red(string(p.Bytes)), "", in)
	if err != nil {
		return startInputs{}, "prompt"
	}
	parts.Trigger = red(parts.Trigger)
	return startInputs{trigger: js, parts: parts, promptHash: p.Hash}, ""
}

// answersFor builds the answers from exactly the comment ids of the action.
// Each comment is read again: it must be unedited and by a trusted person
// with write permission, after the question and before the removal of the
// label, and the question comment must be the factory's own and unedited.
// Anything else is a code, and no run starts.
func (d *Driver) answersFor(ctx context.Context, c *cycleState, a orchestrator.StartWork, tk orchestrator.Ticket) ([]orchestrator.Answer, string) {
	if len(a.AnswerIDs) == 0 {
		return nil, ""
	}
	q := tk.Question
	if !q.Good() || !q.V.Open || q.V.Comment < 1 || !slices.Equal(q.V.AnswerIDs, a.AnswerIDs) || tk.LatestRemoval < 1 {
		return nil, "answers_not_open"
	}
	rm, err := d.cfg.Store.GetRemoval(ctx, a.Ticket, tk.LatestRemoval)
	if err != nil || rm.At.IsZero() {
		return nil, "answers_removal"
	}
	comments, err := d.cfg.Host.ListComments(ctx, a.Ticket, time.Time{})
	if err != nil {
		return nil, "answers_unread"
	}
	var question *githost.Comment
	byID := map[int64]githost.Comment{}
	for i := range comments {
		byID[comments[i].ID] = comments[i]
		if comments[i].ID == q.V.Comment {
			question = &comments[i]
		}
	}
	if question == nil || question.Kind != githost.KindFactory || question.RunID != q.V.Run+"."+orchestrator.SlotComment ||
		question.Edited || !rm.At.After(question.Created) {
		return nil, "answers_question"
	}
	var cands []orchestrator.AnswerCandidate
	for _, id := range a.AnswerIDs {
		cm, ok := byID[id]
		if !ok || cm.Edited || cm.Kind != githost.KindPerson || cm.AuthorID < 1 || id <= q.V.Comment {
			return nil, "answers_comment"
		}
		trusted, known := c.trust.Person(ctx, githost.Identity{Login: cm.Author, ID: cm.AuthorID}, githost.AccountUser)
		if !known || !trusted {
			return nil, "answers_author"
		}
		cands = append(cands, orchestrator.AnswerCandidate{
			ID: id, Body: cm.Body, Edited: false, AuthorTrusted: true, BeforeRemoval: cm.Created.Before(rm.At),
		})
	}
	got := orchestrator.SelectAnswers(q.V.Comment, question.Body, cands)
	if len(got) != len(a.AnswerIDs) {
		return nil, "answers_select"
	}
	for i, ans := range got {
		if ans.ID != a.AnswerIDs[i] {
			return nil, "answers_select"
		}
	}
	return got, ""
}

// reworkFor is the rework brief of a later attempt: the run before it and the
// reason it ended, when that reason is one of the rework reasons. It never
// holds check output. A previous run that was cut off, lost its claim or
// asked a question gives none.
func (d *Driver) reworkFor(c *cycleState, a orchestrator.StartWork) *orchestrator.Rework {
	if a.Attempt < 2 || !c.g.Snapshot.Runs.Good() {
		return nil
	}
	var last *orchestrator.RunView
	for i := range c.g.Snapshot.Runs.V.Runs {
		r := &c.g.Snapshot.Runs.V.Runs[i]
		if r.Ticket != a.Ticket || r.Task != api.TaskImplement || r.Phase == api.PhaseHeld || r.Phase == api.PhaseQueued || r.ID == a.RunID {
			continue
		}
		if r.Phase == api.PhaseFailed && !api.EndReasonUsesAttempt(r.EndReason) {
			continue
		}
		if last == nil || r.ID > last.ID {
			last = r
		}
	}
	if last == nil || last.Phase != api.PhaseFailed || last.EndReason == api.EndNoProcess || !api.ValidEndReason(last.EndReason) {
		return nil
	}
	return &orchestrator.Rework{PreviousRun: last.ID, Reason: last.EndReason}
}
