package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/runner"
)

// useStub points the world at the local runner and the stub harness, in demo
// mode. The program is a small script: it answers --version itself and hands
// every other call to the oxf binary, where the stub lives.
func (w *driveWorld) useStub(script func(run string) harness.StubScript) {
	w.t.Helper()
	bin := oxfBinary(w.t)
	prog := filepath.Join(w.t.TempDir(), "stub-program")
	body := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"stub 1.0.0\"; exit 0; fi\nexec " + bin + " \"$@\"\n"
	if err := os.WriteFile(prog, []byte(body), 0o700); err != nil {
		w.t.Fatal(err)
	}
	set, err := harness.Adapters(nil, true, prog)
	if err != nil {
		w.t.Fatal(err)
	}
	scripts := w.t.TempDir()
	w.harnesses, w.programs, w.runner, w.version, w.demo = set, map[string]string{"stub": prog}, runner.NewLocal(), nil, true
	w.stubScript = func(run string) (string, error) {
		b, err := json.Marshal(script(run))
		if err != nil {
			return "", err
		}
		p := filepath.Join(scripts, run+".json")
		return p, os.WriteFile(p, b, 0o600)
	}
}

// End to end with the real runner and the stub: a ready ticket becomes a run
// in verifying, with a commit made from the files of the base commit.
func TestDriveStubEndToEndChange(t *testing.T) {
	w := newDriveWorldFor(t, "stub")
	n := w.readyTicket()
	w.useStub(func(string) harness.StubScript {
		return harness.StubScript{
			Files:  []harness.StubFile{{Path: "feature.txt", Content: "the feature\n"}},
			Result: &api.Result{SchemaVersion: 1, Status: api.StatusSucceeded, Summary: "Added it.", Harness: api.HarnessInfo{Name: "claude-code", Version: "7"}},
			Usage:  &api.Usage{Billing: api.BillingMetered, InputTokens: 11, OutputTokens: 5},
		}
	})
	rep := w.cycle(w.driver(""))
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying || rep.Started.Ending != api.WorkChanged {
		t.Fatalf("report %+v failures %v held %+v", rep.Started, rep.Failures, rep.Held)
	}
	r := w.runsOf(n)[0]
	if r.Phase != api.PhaseVerifying || r.Outputs.Commit == "" || w.refCommit(r.ID) != r.Outputs.Commit || r.Input.Base != w.e.c2 {
		t.Fatalf("run %+v", r)
	}
	// The commit has the base files and the new one.
	if b, err := w.e.mirror.ReadFile(context.Background(), r.Outputs.Commit, "feature.txt", 1<<20); err != nil || string(b) != "the feature\n" {
		t.Fatalf("feature.txt: %q %v", b, err)
	}
	if b, err := w.e.mirror.ReadFile(context.Background(), r.Outputs.Commit, "README.md", 1<<20); err != nil || string(b) != "two\n" {
		t.Fatalf("README.md: %q %v", b, err)
	}
	if r.Work.Harness.Name != "stub" || r.Work.Harness.Version != "stub 1.0.0" || r.Usage.Source != "harness" {
		t.Fatalf("facts %+v %+v", r.Work, r.Usage)
	}
}

// The agent asks a question and changes files: no commit, no ref, the question
// kept, and the run waits in verifying so the next piece can publish it.
func TestDriveStubEndToEndQuestion(t *testing.T) {
	w := newDriveWorldFor(t, "stub")
	n := w.readyTicket()
	w.useStub(func(string) harness.StubScript {
		return harness.StubScript{
			Files: []harness.StubFile{{Path: "half.txt", Content: "half done\n"}},
			Result: &api.Result{SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: "Need an answer.",
				Questions: []string{"Keep the old endpoint?"}, Harness: api.HarnessInfo{Name: "stub"}},
		}
	})
	rep := w.cycle(w.driver(""))
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying || rep.Started.Ending != api.WorkQuestion {
		t.Fatalf("report %+v %v", rep.Started, rep.Failures)
	}
	r := w.runsOf(n)[0]
	if r.Phase != api.PhaseVerifying || r.Outputs.Commit != "" || w.refCommit(r.ID) != "" {
		t.Fatalf("run %+v", r)
	}
	if r.Result == nil || len(r.Result.Questions) != 1 || r.Result.Questions[0] != "Keep the old endpoint?" || r.Work.Ending != api.WorkQuestion {
		t.Fatalf("result %+v work %+v", r.Result, r.Work)
	}
	if cnt, _, _ := w.e.s.CountAttempts(context.Background(), n); cnt != 1 {
		t.Fatalf("a question uses an attempt: %d", cnt)
	}
}
