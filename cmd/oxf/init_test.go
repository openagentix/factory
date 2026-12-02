package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/store/sqlite"
)

func TestInitNeedsATerminalOrYes(t *testing.T) {
	w := newCW(t, cwOpts{})
	r := w.initCmd("--repo", "demo/demo")
	wantRefusal(t, r, 1, "the input is not a terminal")
	// Nothing was written: the run still says oxf init is needed.
	wantRefusal(t, w.runCmd("--repo", "demo/demo", "--once"), 1, "Check 7 failed")
	if !strings.Contains(r.out, "Task implement will get level 2.") {
		t.Errorf("the level is not shown: %s", r.out)
	}
}

func TestInitTypedAnswer(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.env.StdinTerminal = func() bool { return true }
	w.env.Stdin = strings.NewReader("no\n")
	r := w.initCmd("--repo", "demo/demo")
	if r.code != 1 || !strings.Contains(r.out, "Nothing was written.") {
		t.Fatalf("%d %s", r.code, r.all())
	}
	wantRefusal(t, w.runCmd("--repo", "demo/demo", "--once"), 1, "Check 7 failed")
	w.env.Stdin = strings.NewReader("YES\n")
	r = w.initCmd("--repo", "demo/demo")
	if r.code != 0 {
		t.Fatalf("%d %s", r.code, r.all())
	}
	if r := w.runCmd("--repo", "demo/demo", "--once"); r.code != 0 {
		t.Fatalf("run after init: %d\n%s", r.code, r.all())
	}
}

func TestInitReportAndSecondRun(t *testing.T) {
	w := newCW(t, cwOpts{})
	r := w.initCmd("--repo", "demo/demo", "--yes")
	if r.code != 0 {
		t.Fatalf("%d %s", r.code, r.all())
	}
	for _, want := range []string{
		"The factory account is factory-bot, id 9001.",
		"Trusted login alice: the host gives id 1001 (the list says 1001).",
		"Trusted login factory-bot: the host gives id 9001",
		"Check 2 passes.", "Check 3 passes.", "Check 4 passes.", "Check 5 passes.", "Check 6 passes.", "Check 7 passes.",
	} {
		if !strings.Contains(r.out, want) {
			t.Errorf("missing %q in\n%s", want, r.out)
		}
	}
	if strings.Contains(r.all(), cmdToken) {
		t.Error("token in output")
	}
	r2 := w.initCmd("--repo", "demo/demo") // no yes needed: nothing to write
	if r2.code != 0 || !strings.Contains(r2.out, "Task implement keeps its level 2.") {
		t.Fatalf("second init: %d\n%s", r2.code, r2.all())
	}
}

func TestInitNeverReplacesStoredLabelIds(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	w.host.DeleteRepositoryLabel(githost.LabelReady)
	n := w.host.SeedIssue("x", "y", "alice", "MEMBER")
	if err := w.host.AddLabel(context.Background(), n, githost.LabelReady); err != nil {
		t.Skipf("the fake cannot remake a label here: %v", err)
	}
	r := w.initCmd("--repo", "demo/demo", "--yes")
	wantRefusal(t, r, 1, "differ from the host now")
}

func TestInitFixedLabelMissingCreatesNothing(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.host.DeleteRepositoryLabel(githost.LabelClaimed)
	r := w.initCmd("--repo", "demo/demo", "--yes")
	wantRefusal(t, r, 1, "Create the missing ones by hand")
}

func TestInitWithoutFactoryFilesPrintsStarterThatParses(t *testing.T) {
	w := newCW(t, cwOpts{noFactory: true})
	r := w.initCmd("--repo", "demo/demo", "--yes")
	if r.code != 0 || !strings.Contains(r.out, "Starter files follow") {
		t.Fatalf("%d %s", r.code, r.all())
	}
	parts := strings.Split(r.out, "--- ")
	var fy, ty string
	for _, p := range parts {
		switch {
		case strings.HasPrefix(p, ".factory/factory.yaml\n"):
			fy = strings.TrimPrefix(p, ".factory/factory.yaml\n")
		case strings.HasPrefix(p, ".factory/tasks/implement.yaml\n"):
			ty = strings.TrimPrefix(p, ".factory/tasks/implement.yaml\n")
		}
	}
	f, err := api.ParseFactory([]byte(fy))
	if err != nil {
		t.Fatalf("starter factory.yaml: %v\n%s", err, fy)
	}
	if len(f.Spec.TrustedLogins) != 1 || f.Spec.TrustedLogins[0].Login != "factory-bot" || f.Spec.TrustedLogins[0].ID != 9001 {
		t.Errorf("trusted: %+v", f.Spec.TrustedLogins)
	}
	if _, err := api.ParseTask([]byte(ty)); err != nil {
		t.Fatalf("starter task: %v\n%s", err, ty)
	}
}

func TestRunDoesNotSeeALevelItNeverWrote(t *testing.T) {
	// Label ids are stored but no level: check 7 alone fails.
	w := newCW(t, cwOpts{})
	_ = w.runCmd("--repo", "demo/demo", "--once") // makes the data directory
	st, err := sqlite.Open(context.Background(), filepath.Join(w.data, "oxf.db"))
	if err != nil {
		t.Fatal(err)
	}
	ids, _ := w.host.FixedLabelIDs(context.Background())
	if err := st.SetFixedLabelIDs(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := writeBinding(w.data, "demo/demo"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(filepath.Join(w.data, "factory.git")); err != nil {
		t.Fatal(err)
	}
	r := w.runCmd("--repo", "demo/demo", "--once")
	wantRefusal(t, r, 1, "no level was written for the task implement")
	if strings.Count(r.err, "Check") != 1 {
		t.Errorf("another check failed too: %s", r.err)
	}
}
