package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// newPubWorld makes a world whose runs go on to verify and publish. extra is
// added to the spec of the task: checks and limits.
func newPubWorld(t *testing.T, worker, extra string) *driveWorld {
	t.Helper()
	return newPubWorldWith(t, worker, extra, "")
}

// newPubWorldWith is newPubWorld with an addition to the factory file.
func newPubWorldWith(t *testing.T, worker, extra, factoryExtra string) *driveWorld {
	t.Helper()
	old, oldF := taskExtraSpec, factoryExtraSpec
	taskExtraSpec, factoryExtraSpec = extra, factoryExtra
	defer func() { taskExtraSpec, factoryExtraSpec = old, oldF }()
	w := newDriveWorldFor(t, worker)
	w.finish = true
	w.e.h.SetVisibility(githost.VisibilityPrivate)
	return w
}

// baseFiles are the files of the base commit that every work commit keeps.
var baseFiles = []string{".factory/factory.yaml", ".factory/tasks/implement.yaml", ".factory/prompts/implement.md", "README.md"}

// workCommit makes a commit on top of the base in the factory repository, as
// the runner would: the files of the base, and the given files on top.
func (w *driveWorld) workCommit(files map[string]string) string {
	w.t.Helper()
	dir := w.t.TempDir()
	put := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
	for _, f := range baseFiles {
		b, err := w.e.mirror.ReadFile(context.Background(), w.e.c2, f, 1<<20)
		if err != nil {
			w.t.Fatal(err)
		}
		put(f, string(b))
	}
	for name, body := range files {
		put(name, body)
	}
	opts := repo.ImportOptions{Now: func() time.Time { return time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC) }}
	c, _, err := w.e.mirror.Import(context.Background(), dir, w.e.c2, "work", repo.Author{Name: "Factory Test", Email: "factory@example.invalid"}, opts)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

// changes makes the fake runner finish with a new commit with these files.
// The worker's own claims about itself are wrong on purpose.
func (w *driveWorld) changes(summary string, files map[string]string) string {
	w.t.Helper()
	c := w.workCommit(files)
	w.fake.Outcome = runner.Outcome{
		Status: runner.StatusSucceeded, Commit: c, Changed: true,
		Result: &api.Result{
			SchemaVersion: 1, Status: api.StatusSucceeded, Summary: summary,
			Claims:  []api.Claim{{Text: "Added the feature", Files: []string{"feature.txt"}}},
			Harness: api.HarnessInfo{Name: "codex", Version: "99.9"},
			Usage:   api.Usage{Billing: api.BillingMetered, InputTokens: 999999999, OutputTokens: 999999999, Source: "worker", Enforced: true},
		},
		Summary: harness.Summary{
			Harness: api.HarnessInfo{Name: "claude-code", Version: "forged-by-the-stream"},
			Usage:   api.Usage{Billing: api.BillingPlan, InputTokens: 120, OutputTokens: 45},
		},
	}
	return c
}

// only returns the one run of a ticket.
func (w *driveWorld) only(n int) *api.Run {
	w.t.Helper()
	rs := w.runsOf(n)
	if len(rs) != 1 {
		w.t.Fatalf("want one run of ticket %d, got %d", n, len(rs))
	}
	return rs[0]
}

// factoryComments are the comments with a run marker that are no claim and no
// release, oldest first.
func (w *driveWorld) factoryComments(n int) []githost.Comment {
	w.t.Helper()
	cs, err := w.e.h.ListComments(context.Background(), n, time.Time{})
	if err != nil {
		w.t.Fatal(err)
	}
	var out []githost.Comment
	for _, c := range cs {
		if c.Kind == githost.KindFactory && c.RunID != "" && c.Claim == nil && c.Release == nil {
			out = append(out, c)
		}
	}
	return out
}

// pulls lists every pull request of the factory, whatever its state.
func (w *driveWorld) pulls() []githost.PullRequest {
	w.t.Helper()
	var out []githost.PullRequest
	for _, st := range []githost.PRState{githost.PROpen, githost.PRClosed, githost.PRMerged} {
		prs, err := w.e.h.ListAgentPullRequests(context.Background(), st)
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, prs...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

// stepsOf lists the stored publish steps of a run.
func (w *driveWorld) stepsOf(run string) []store.PublishStep {
	w.t.Helper()
	st, err := w.e.s.ListSteps(context.Background(), run)
	if err != nil {
		w.t.Fatal(err)
	}
	return st
}

// expectComment builds the text the factory must have posted for a failure.
func expectFailure(t *testing.T, reason, run string, attempt int, paths ...string) string {
	t.Helper()
	s, err := orchestrator.FailureComment(orchestrator.FailureInput{Reason: reason, Run: run, Attempt: attempt, Slot: orchestrator.SlotComment, Paths: paths})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// hostText is every text the factory wrote to the host for a ticket and its
// pull requests.
func (w *driveWorld) hostText(n int) string {
	w.t.Helper()
	var b strings.Builder
	cs, _ := w.e.h.ListComments(context.Background(), n, time.Time{})
	for _, c := range cs {
		b.WriteString(c.Body + "\n")
	}
	for _, p := range w.pulls() {
		b.WriteString(p.Title + "\n" + p.Body + "\n")
	}
	return b.String()
}

// everywhere is all the text that a token must never reach: the host, every
// stored run and step, and the log.
func (w *driveWorld) everywhere(n int) string {
	w.t.Helper()
	var b strings.Builder
	b.WriteString(w.hostText(n))
	b.WriteString(w.logs.all())
	for _, r := range w.runsOf(n) {
		b.WriteString(storeText(r))
		for _, s := range w.stepsOf(r.ID) {
			b.WriteString(s.Slot + s.HostRef)
		}
	}
	return b.String()
}

func storeText(r *api.Run) string {
	js, _ := json.Marshal(r)
	return string(js)
}

// onlyBranches says which branches below factory/ exist on the fake host.
func (w *driveWorld) branchOf(run string) string { return w.e.h.BranchHead("factory/" + run) }

var _ = githost.LabelReady

// workedRuns are the runs of a ticket that reached the work stage. A held row
// is the place where the reason of a wait is kept, and is not one of them.
func (w *driveWorld) workedRuns(n int) []*api.Run {
	var out []*api.Run
	for _, r := range w.runsOf(n) {
		if r.Phase != api.PhaseHeld && r.Phase != api.PhaseQueued {
			out = append(out, r)
		}
	}
	return out
}

// onlyWorked returns the one run of a ticket that reached the work stage.
func (w *driveWorld) onlyWorked(n int) *api.Run {
	w.t.Helper()
	rs := w.workedRuns(n)
	if len(rs) != 1 {
		w.t.Fatalf("want one worked run of ticket %d, got %d", n, len(rs))
	}
	return rs[0]
}
