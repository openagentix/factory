package engine

import (
	"os"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/runner"
)

// Every free text that comes from the worker or the runner is redacted before
// it is stored or logged: the summary, the questions, the claims, the rulings,
// the criteria notes and the runner's reason. The row and the bytes of the
// database file are both checked.
func TestDriveWorkerTextIsRedactedBeforeTheStore(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	tok := "see " + driveToken + " here"
	w.fake.Outcome = runner.Outcome{
		Status: runner.StatusNeedsHuman, Reason: "reason " + driveToken, StderrHead: "stderr " + driveToken,
		Result: &api.Result{
			SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: tok, Questions: []string{"Which? " + driveToken},
			Claims:   []api.Claim{{Text: tok, Files: []string{"a.txt"}}},
			Criteria: []api.CriterionOpinion{{ID: 1, Opinion: api.OpinionMet, Note: tok}},
			Rulings:  []api.Ruling{{Decision: tok, Why: tok, CostIfWrong: tok}},
			Harness:  api.HarnessInfo{Name: "x", Version: tok, Model: tok},
		},
	}
	rep := w.cycle(w.driver(""))
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v %v", rep.Started, rep.Failures)
	}
	r := w.runsOf(n)[0]
	if r.Result == nil || len(r.Result.Questions) != 1 || !strings.Contains(r.Result.Summary, "[redacted]") {
		t.Fatalf("result %+v", r.Result)
	}
	if strings.Contains(w.logs.all(), driveToken) {
		t.Fatalf("log: %s", w.logs.all())
	}
	path, _ := storePaths.Load(w.e.s)
	for _, p := range []string{path.(string), path.(string) + "-wal"} {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), driveToken) {
			t.Fatalf("the token is in %s", p)
		}
	}
	for _, field := range []string{r.Result.Summary, r.Result.Questions[0], r.Result.Claims[0].Text, r.Result.Criteria[0].Note,
		r.Result.Rulings[0].Decision, r.Result.Rulings[0].Why, r.Result.Rulings[0].CostIfWrong} {
		if strings.Contains(field, driveToken) {
			t.Fatalf("field %q", field)
		}
	}
}
