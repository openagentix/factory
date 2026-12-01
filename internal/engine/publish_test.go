package engine

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

const buildCheck = "  checks:\n    - { name: build, run: \"test -f feature.txt\" }\n"

// A ready ticket ends in a draft pull request into the default branch, with
// the evidence, one comment, and the claim released.
func TestPublishPassOnTheFakeHost(t *testing.T) {
	w := newPubWorld(t, "claude-code", buildCheck)
	n := w.readyTicket()
	commit := w.changes("Added the feature.", map[string]string{"feature.txt": "the feature\n"})
	rep := w.cycle(w.driver(""))
	if rep.Started == nil || len(rep.Failures) != 0 {
		t.Fatalf("started %+v failures %v", rep.Started, rep.Failures)
	}
	r := w.only(n)
	if r.Phase != api.PhaseSucceeded || r.EndReason != "" || r.FinishedAt == nil || r.Claim == nil || !r.Claim.Released {
		t.Fatalf("run %+v", r)
	}
	if w.liveClaims(n) != 0 {
		t.Fatal("the claim is not released")
	}
	prs := w.pulls()
	if len(prs) != 1 {
		t.Fatalf("pull requests %+v", prs)
	}
	pr := prs[0]
	if pr.Head != "factory/"+r.ID || pr.Base != "main" || !pr.Draft || pr.State != githost.PROpen || pr.HeadSHA != commit {
		t.Fatalf("pull request %+v", pr)
	}
	if want := "Run " + r.ID + " for ticket #" + strconv.Itoa(n); pr.Title != want {
		t.Errorf("title %q, want %q", pr.Title, want)
	}
	for _, want := range []string{"## Summary\n", "## Evidence\n", "## Merge danger\n", "Gate: `pending`", "`feature.txt`", "build", "Added the feature."} {
		if !strings.Contains(pr.Body, want) {
			t.Errorf("the pull request body lacks %q:\n%s", want, pr.Body)
		}
	}
	if strings.HasPrefix(pr.Body, "```") {
		t.Errorf("the factory body must stay markdown:\n%s", pr.Body)
	}
	if !strings.Contains(pr.Body, "The factory has no checks for the goal's lines yet. It could not confirm any of them.") {
		t.Errorf("the body must say that no line was confirmed:\n%s", pr.Body)
	}
	if w.branchOf(r.ID) != commit || r.Outputs.Commit != commit || r.Outputs.Branch != "factory/"+r.ID || r.Outputs.PullRequest != strconv.Itoa(pr.Number) {
		t.Errorf("outputs %+v branch %q", r.Outputs, w.branchOf(r.ID))
	}
	cs := w.factoryComments(n)
	want, err := orchestrator.PassComment(r.ID, 1, orchestrator.SlotComment, pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].Body != want || cs[0].RunID != r.ID+".comment" {
		t.Fatalf("comments %+v\nwant %q", cs, want)
	}
	steps := w.stepsOf(r.ID)
	refs := []string{commit, strconv.Itoa(pr.Number), itoa64(cs[0].ID)}
	if len(steps) != 3 {
		t.Fatalf("steps %+v", steps)
	}
	for i, s := range steps {
		if s.State != store.StepDone || s.HostRef != refs[i] {
			t.Errorf("step %d = %+v, want ref %q", i, s, refs[i])
		}
	}
	// The evidence is the factory's own record.
	ev := r.Provenance
	if ev == nil {
		t.Fatal("no evidence stored")
	}
	if ev.Run != r.ID || ev.Task != api.TaskImplement || ev.Attempt != 1 || ev.Ticket != n || ev.Goal != w.goal || ev.Commit != commit || ev.Base != w.e.c2 {
		t.Errorf("evidence ids %+v", ev)
	}
	if ev.Worker.Name != "claude-code" || ev.Worker.Version != fakeVersion {
		t.Errorf("worker %+v comes from the factory", ev.Worker)
	}
	if ev.Usage.Source != "harness" || ev.Usage.Billing != api.BillingPlan || ev.Usage.InputTokens != 120 || ev.Usage.OutputTokens != 45 || ev.Usage.Enforced {
		t.Errorf("usage %+v", ev.Usage)
	}
	if ev.Diff.Files != 1 || ev.Diff.Paths[0] != "feature.txt" || ev.Diff.Added != 1 || !ev.ProtectedPaths.OK {
		t.Errorf("diff %+v protected %+v", ev.Diff, ev.ProtectedPaths)
	}
	if len(ev.Checks) != 1 || ev.Checks[0].Name != "build" || ev.Checks[0].ExitCode != 0 || ev.Checks[0].RanBy != "orchestrator" {
		t.Errorf("checks %+v", ev.Checks)
	}
	if ev.Gate != api.GatePending || ev.Review != nil || ev.Limits.Deadline != "30m" {
		t.Errorf("gate %q review %+v limits %+v", ev.Gate, ev.Review, ev.Limits)
	}
	goal, _ := w.e.s.GetGoal(context.Background(), w.goal)
	if len(ev.Acceptance) != len(goal.Lines) || len(goal.Lines) == 0 {
		t.Fatalf("acceptance %+v for %d lines", ev.Acceptance, len(goal.Lines))
	}
	for i, a := range ev.Acceptance {
		if a.ID != i+1 || a.State != api.StateCouldNotConfirm {
			t.Errorf("acceptance %+v", a)
		}
	}
	if len(ev.Claims) != 1 || ev.Claims[0].Text != "Added the feature" {
		t.Errorf("claims %+v", ev.Claims)
	}
	if strings.Contains(w.everywhere(n), driveToken) {
		t.Error("the token is somewhere it must not be")
	}
}

// Every ending that is not a pass leads to one fixed comment, and publishes
// nothing else. The checks do not run for a change that touched a protected
// path.
func TestPublishEachEnding(t *testing.T) {
	type tc struct {
		name   string
		extra  string
		setup  func(w *driveWorld)
		reason string
		paths  []string
		phase  api.Phase
	}
	cases := []tc{
		{name: "check failed", extra: "  checks:\n    - { name: test, run: \"exit 3\" }\n", reason: "check_failed", phase: api.PhaseFailed,
			setup: func(w *driveWorld) { w.changes("Done.", map[string]string{"feature.txt": "x\n"}) }},
		{name: "protected path", reason: "protected_path", phase: api.PhaseFailed, paths: []string{".github/workflows/ci.yml"},
			setup: func(w *driveWorld) { w.changes("Done.", map[string]string{".github/workflows/ci.yml": "on: push\n"}) }},
		{name: "no change", reason: "no_change", phase: api.PhaseFailed,
			setup: func(w *driveWorld) {
				w.fake.Outcome = runner.Outcome{Status: runner.StatusSucceededNoChange, Commit: w.e.c2, Result: &api.Result{SchemaVersion: 1, Status: api.StatusSucceeded, Summary: "Nothing to do."}}
			}},
		{name: "failed", reason: "bad_result", phase: api.PhaseFailed,
			setup: func(w *driveWorld) {
				w.fake.Outcome = runner.Outcome{Status: runner.StatusFailed, Reason: "no result.json"}
			}},
		{name: "timed out", reason: "deadline", phase: api.PhaseFailed,
			setup: func(w *driveWorld) { w.fake.Outcome = runner.Outcome{Status: runner.StatusTimedOut, TimedOut: true} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", c.extra)
			n := w.readyTicket()
			c.setup(w)
			rep := w.cycle(w.driver(""))
			if len(rep.Failures) != 0 {
				t.Fatalf("failures %v", rep.Failures)
			}
			r := w.only(n)
			if r.Phase != c.phase || r.EndReason != c.reason || !r.Claim.Released || w.liveClaims(n) != 0 {
				t.Fatalf("run %+v", r)
			}
			cs := w.factoryComments(n)
			if len(cs) != 1 || cs[0].Body != expectFailure(t, c.reason, r.ID, 1, c.paths...) || cs[0].RunID != r.ID+".comment" {
				t.Fatalf("comments %+v\nwant %q", cs, expectFailure(t, c.reason, r.ID, 1, c.paths...))
			}
			if len(w.pulls()) != 0 || w.branchOf(r.ID) != "" {
				t.Errorf("nothing may be pushed: %+v branch %q", w.pulls(), w.branchOf(r.ID))
			}
			steps := w.stepsOf(r.ID)
			if len(steps) != 1 || steps[0].Slot != "comment" || steps[0].State != store.StepDone || steps[0].HostRef != itoa64(cs[0].ID) {
				t.Errorf("steps %+v", steps)
			}
			if c.reason == "protected_path" && len(r.Provenance.Checks) != 0 {
				t.Errorf("the checks ran on a change that touched a protected path: %+v", r.Provenance.Checks)
			}
			if c.reason == "check_failed" && (len(r.Provenance.Checks) != 1 || r.Provenance.Checks[0].ExitCode != 3) {
				t.Errorf("checks %+v", r.Provenance.Checks)
			}
			if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 1 {
				t.Errorf("attempts %d, a failed verify uses one", a)
			}
		})
	}
}

// A question stops the ticket: one comment with the questions, then the
// label. The run ends needs_human.
func TestPublishQuestion(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	n := w.readyTicket()
	w.fake.Outcome = runner.Outcome{Status: runner.StatusNeedsHuman, Result: &api.Result{
		SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: "Need an answer.", Questions: []string{"Keep the old endpoint?", "Which day?"}}}
	rep := w.cycle(w.driver(""))
	if len(rep.Failures) != 0 {
		t.Fatalf("failures %v", rep.Failures)
	}
	r := w.only(n)
	if r.Phase != api.PhaseNeedsHuman || r.EndReason != "" || !r.Claim.Released {
		t.Fatalf("run %+v", r)
	}
	want, err := orchestrator.QuestionComment(r.ID, 1, orchestrator.SlotComment, []string{"Keep the old endpoint?", "Which day?"})
	if err != nil {
		t.Fatal(err)
	}
	cs := w.factoryComments(n)
	if len(cs) != 1 || cs[0].Body != want {
		t.Fatalf("comments %+v\nwant %q", cs, want)
	}
	iss, err := w.e.h.GetIssue(context.Background(), n)
	if err != nil || !iss.HasLabel(githost.LabelNeedsHuman) {
		t.Fatalf("labels %v %v", iss.Labels, err)
	}
	steps := w.stepsOf(r.ID)
	if len(steps) != 2 || steps[0].Slot != "comment" || steps[1].Slot != "label" || steps[1].HostRef != githost.LabelNeedsHuman || steps[0].HostRef != itoa64(cs[0].ID) {
		t.Fatalf("steps %+v", steps)
	}
	if len(w.pulls()) != 0 {
		t.Error("a question publishes no pull request")
	}
	// The next cycle starts nothing: the ticket waits for a person.
	w.cycle(w.driver(""))
	if len(w.fake.Started()) != 1 || len(w.workedRuns(n)) != 1 {
		t.Errorf("a stopped ticket was started again")
	}
}

// A cancelled work stage is a cut-off: no attempt, nothing posted, claim released.
func TestPublishCancelledWorkIsACutOffThatPostsNothing(t *testing.T) {
	w := newPubWorld(t, "claude-code", "")
	n := w.readyTicket()
	w.fake.Outcome = runner.Outcome{Status: runner.StatusCancelled, Cancelled: true}
	w.cycle(w.driver(""))
	r := w.only(n)
	if r.Phase != api.PhaseFailed || r.EndReason != api.EndCutOff || !r.Claim.Released || w.liveClaims(n) != 0 {
		t.Fatalf("run %+v", r)
	}
	if len(w.factoryComments(n)) != 0 || len(w.stepsOf(r.ID)) != 0 || len(w.pulls()) != 0 {
		t.Error("a cut-off run posts nothing")
	}
	if a, _, _ := w.e.s.CountAttempts(context.Background(), n); a != 0 {
		t.Errorf("attempts %d", a)
	}
}

// After a failed verify the next attempt is a new run. Its trigger.json holds
// the fixed reason and the previous run, and never the output of a check.
func TestPublishReworkBriefOfTheNextAttempt(t *testing.T) {
	w := newPubWorld(t, "claude-code", "  checks:\n    - { name: test, run: \"printf 'CHECK%sOUTPUT' -1234; exit 3\" }\n")
	n := w.readyTicket()
	w.changes("Done.", map[string]string{"feature.txt": "x\n"})
	d := w.driver("")
	w.cycle(d)
	first := w.only(n)
	w.changes("Done again.", map[string]string{"feature.txt": "y\n"})
	w.cycle(d)
	if len(w.fake.Started()) != 2 {
		t.Fatalf("started %d runs", len(w.fake.Started()))
	}
	var tr struct {
		Attempt int `json:"attempt"`
		Rework  *struct {
			PreviousRun string `json:"previousRun"`
			Reason      string `json:"reason"`
		} `json:"rework"`
	}
	raw := w.fake.Started()[1].TriggerJSON
	if err := json.Unmarshal(raw, &tr); err != nil {
		t.Fatal(err)
	}
	if tr.Attempt != 2 || tr.Rework == nil || tr.Rework.PreviousRun != first.ID || tr.Rework.Reason != "check_failed" {
		t.Fatalf("trigger %s", raw)
	}
	if strings.Contains(string(raw), "CHECK-1234OUTPUT") || strings.Contains(w.everywhere(n), "CHECK-1234OUTPUT") {
		t.Error("check output reached the next attempt or the host")
	}
}

// With maxAttempts 2 the second failed run puts the label on, once, and a
// third and a fourth cycle start nothing.
func TestPublishAttemptsRunOut(t *testing.T) {
	w := newPubWorld(t, "claude-code", "  checks:\n    - { name: test, run: \"exit 1\" }\n  limits: { maxAttempts: 2 }\n")
	n := w.readyTicket()
	d := w.driver("")
	w.changes("One.", map[string]string{"feature.txt": "1\n"})
	w.cycle(d)
	iss, _ := w.e.h.GetIssue(context.Background(), n)
	if iss.HasLabel(githost.LabelNeedsHuman) {
		t.Fatal("the label came too early")
	}
	w.changes("Two.", map[string]string{"feature.txt": "2\n"})
	w.cycle(d)
	iss, _ = w.e.h.GetIssue(context.Background(), n)
	if !iss.HasLabel(githost.LabelNeedsHuman) {
		t.Fatal("the second failed run must put the label on")
	}
	rs := w.workedRuns(n)
	if len(rs) != 2 {
		t.Fatalf("runs %d", len(rs))
	}
	if st := w.stepsOf(rs[1].ID); len(st) != 2 || st[1].Slot != "label" || st[1].State != store.StepDone || st[1].HostRef != githost.LabelNeedsHuman {
		t.Errorf("steps of the second run %+v", st)
	}
	for i := 0; i < 2; i++ {
		w.changes("More.", map[string]string{"feature.txt": "3\n"})
		w.cycle(d)
	}
	if len(w.fake.Started()) != 2 || len(w.workedRuns(n)) != 2 {
		t.Fatalf("a ticket out of attempts was started again: %d", len(w.fake.Started()))
	}
	facts, err := w.e.h.IssueFacts(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	adds := 0
	for _, ev := range facts.LabelEvents {
		if ev.Is(w.e.ids[githost.LabelNeedsHuman]) && ev.Added {
			adds++
		}
	}
	if adds != 1 {
		t.Errorf("the label was added %d times", adds)
	}
}

var _ = time.Second
