package engine

import (
	"strconv"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// End to end with the real runner and the stub: a ready ticket becomes a draft
// pull request into the default branch, with the evidence.
func TestPublishLocalStubPass(t *testing.T) {
	w := newPubWorld(t, "stub", buildCheck)
	n := w.readyTicket()
	w.useStub(func(string) harness.StubScript {
		return harness.StubScript{
			Files:  []harness.StubFile{{Path: "feature.txt", Content: "the feature\n"}},
			Result: &api.Result{SchemaVersion: 1, Status: api.StatusSucceeded, Summary: "Added it.", Harness: api.HarnessInfo{Name: "claude-code", Version: "7"}},
			Usage:  &api.Usage{Billing: api.BillingMetered, InputTokens: 11, OutputTokens: 5},
		}
	})
	rep := w.cycle(w.driver(""))
	if len(rep.Failures) != 0 {
		t.Fatalf("failures %v", rep.Failures)
	}
	r := w.only(n)
	if r.Phase != api.PhaseSucceeded || !r.Claim.Released || w.liveClaims(n) != 0 {
		t.Fatalf("run %+v", r)
	}
	prs := w.pulls()
	if len(prs) != 1 || !prs[0].Draft || prs[0].Base != "main" || prs[0].Head != "factory/"+r.ID || prs[0].HeadSHA != r.Outputs.Commit {
		t.Fatalf("pull requests %+v", prs)
	}
	if w.branchOf(r.ID) != r.Outputs.Commit {
		t.Errorf("branch %q", w.branchOf(r.ID))
	}
	ev := r.Provenance
	if ev == nil || ev.Worker.Name != "stub" || ev.Worker.Version != "stub 1.0.0" || ev.Usage.Source != "harness" || ev.Usage.InputTokens != 11 {
		t.Fatalf("evidence %+v", ev)
	}
	if len(ev.Checks) != 1 || ev.Checks[0].ExitCode != 0 || ev.Gate != api.GatePending || ev.Diff.Paths[0] != "feature.txt" {
		t.Errorf("evidence %+v", ev)
	}
	want, _ := orchestrator.PassComment(r.ID, 1, orchestrator.SlotComment, prs[0].Number)
	if cs := w.factoryComments(n); len(cs) != 1 || cs[0].Body != want {
		t.Errorf("comments %+v", cs)
	}
	for i, s := range w.stepsOf(r.ID) {
		if s.State != store.StepDone || s.HostRef == "" {
			t.Errorf("step %d %+v", i, s)
		}
	}
	if !strings.Contains(prs[0].Body, "Added it.") || !strings.Contains(prs[0].Body, strconv.Itoa(len(ev.Acceptance))) {
		t.Errorf("body %q", prs[0].Body)
	}
}

// A change that edits a protected path ends in one fixed comment, and nothing
// is pushed.
func TestPublishLocalStubProtectedPath(t *testing.T) {
	w := newPubWorld(t, "stub", "")
	n := w.readyTicket()
	w.useStub(func(string) harness.StubScript {
		return harness.StubScript{
			Files:  []harness.StubFile{{Path: ".github/workflows/ci.yml", Content: "on: push\n"}, {Path: "feature.txt", Content: "x\n"}},
			Result: &api.Result{SchemaVersion: 1, Status: api.StatusSucceeded, Summary: "Added it.", Harness: api.HarnessInfo{Name: "stub"}},
		}
	})
	rep := w.cycle(w.driver(""))
	if len(rep.Failures) != 0 {
		t.Fatalf("failures %v", rep.Failures)
	}
	r := w.only(n)
	if r.Phase != api.PhaseFailed || r.EndReason != "protected_path" || !r.Claim.Released {
		t.Fatalf("run %+v", r)
	}
	cs := w.factoryComments(n)
	if len(cs) != 1 || cs[0].Body != expectFailure(t, "protected_path", r.ID, 1, ".github/workflows/ci.yml") {
		t.Fatalf("comments %+v", cs)
	}
	if len(w.pulls()) != 0 || w.branchOf(r.ID) != "" {
		t.Errorf("something was pushed: %+v %q", w.pulls(), w.branchOf(r.ID))
	}
}
