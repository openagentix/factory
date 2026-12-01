package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/runner"
)

// The happy path: a ready ticket leads to one run that reaches verifying with
// its commit stored, the ref set, the claim live, and the facts the factory
// saw itself.
func TestDriveHappyPathReachesVerifying(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	commit := w.succeeds()
	d := w.driver("")
	rep := w.cycle(d)

	if rep.Started == nil || rep.Started.Outcome != "verifying" || rep.Started.Ticket != n {
		t.Fatalf("report %+v", rep)
	}
	runs := w.runsOf(n)
	if len(runs) != 1 {
		t.Fatalf("runs %d", len(runs))
	}
	r := runs[0]
	if r.ID != rep.Started.Run || r.Phase != api.PhaseVerifying || r.Attempt != 1 || r.Task != api.TaskImplement || r.Goal != w.goal {
		t.Fatalf("run %+v", r)
	}
	if r.Outputs.Commit != commit || r.Input.Base != w.e.c2 || r.Input.PromptHash == "" || r.StartedOnHost == nil || r.StartedAt == nil {
		t.Fatalf("run facts %+v %+v", r.Outputs, r.Input)
	}
	if r.ConcurrencyKey == "" || r.Claim == nil || r.Claim.Comment < 1 || r.Claim.Released {
		t.Fatalf("key and claim %q %+v", r.ConcurrencyKey, r.Claim)
	}
	if w.refCommit(r.ID) != commit {
		t.Fatalf("ref factory/%s = %q, want %q", r.ID, w.refCommit(r.ID), commit)
	}
	// The facts are the factory's own, never the worker's.
	if r.Work == nil || r.Work.Ending != api.WorkChanged || r.Work.Harness.Name != "claude-code" || r.Work.Harness.Version != fakeVersion {
		t.Fatalf("work %+v", r.Work)
	}
	if r.Usage == nil || r.Usage.Source != "harness" || r.Usage.InputTokens != 120 || r.Usage.OutputTokens != 45 || r.Usage.Enforced || r.Usage.Billing != api.BillingPlan {
		t.Fatalf("usage %+v", r.Usage)
	}
	if r.Result == nil || r.Result.Harness.Name != "claude-code" || r.Result.Harness.Version != fakeVersion || r.Result.Usage.InputTokens != 120 {
		t.Fatalf("the stored result must carry the factory's facts, not the worker's: %+v", r.Result)
	}
	if got := w.fake.Started(); len(got) != 1 || got[0].Adapter.Name() != "claude-code" || got[0].Commit != w.e.c2 {
		t.Fatalf("started %+v", got)
	}
	if c, rel := w.claims(n); c != 1 || rel != 0 || w.liveClaims(n) != 1 {
		t.Fatalf("claims %d releases %d", c, rel)
	}
	// Nothing is published in this piece.
	if _, err := w.e.h.GetPullRequest(context.Background(), 1); err == nil {
		t.Fatal("no pull request may exist")
	}
	// The next cycle does not start the same ticket again.
	rep2 := w.cycle(d)
	if rep2.Started != nil || len(w.fake.Started()) != 1 {
		t.Fatalf("second cycle %+v", rep2)
	}
}

// The agent is told what the ticket says, marked as untrusted, and the
// ticket text and the goal lines are in trigger.json.
func TestDriveInputsAreBuiltFromTheRead(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	w.cycle(w.driver(""))
	spec := w.fake.Started()[0]
	var trig map[string]any
	if err := json.Unmarshal(spec.TriggerJSON, &trig); err != nil {
		t.Fatal(err)
	}
	tk := trig["ticket"].(map[string]any)
	if int(tk["number"].(float64)) != n || tk["title"] != "Add the thing" || tk["body"] != "Please add the thing." {
		t.Fatalf("trigger %s", spec.TriggerJSON)
	}
	goal := trig["goal"].(map[string]any)
	if int(goal["number"].(float64)) != w.goal || len(goal["criteria"].([]any)) < 1 {
		t.Fatalf("goal %s", spec.TriggerJSON)
	}
	if !strings.Contains(spec.Prompt.Trigger, "Please add the thing.") || !strings.Contains(spec.Prompt.TaskPrompt, "Build it.") {
		t.Fatalf("prompt %+v", spec.Prompt)
	}
	if spec.Deadline <= 0 || spec.Task.Metadata.Name != "implement" || spec.Metered || len(spec.KeyEnv) != 0 {
		t.Fatalf("spec %+v", spec)
	}
}

// Two goroutines call Cycle: one runs, the other gets a busy error.
func TestDriveCycleIsOneAtATime(t *testing.T) {
	w := newDriveWorld(t)
	w.readyTicket()
	w.succeeds()
	gate := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	d := w.driverWithHook(func(step string) {
		if step == "start.working" {
			once.Do(func() { close(entered) })
			<-gate
		}
	})
	w.recover(d)
	done := make(chan error, 1)
	go func() {
		_, err := d.Cycle(context.Background())
		done <- err
	}()
	<-entered
	if _, err := d.Cycle(context.Background()); err != ErrBusy {
		t.Fatalf("second cycle: %v", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(w.fake.Started()) != 1 {
		t.Fatalf("starts %d", len(w.fake.Started()))
	}
}

func TestDriveStopStartsNothingNew(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	d := w.driver("")
	w.recover(d)
	d.Stop()
	if _, err := d.Cycle(context.Background()); err != ErrStopped {
		t.Fatalf("got %v", err)
	}
	if len(w.runsOf(n)) != 0 || len(w.fake.Started()) != 0 {
		t.Fatal("a stopped driver must start nothing")
	}
}

var _ = runner.StatusFailed
