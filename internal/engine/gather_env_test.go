package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/settings"
	"github.com/openagentix/factory/internal/store"
)

const factoryYAML = `apiVersion: factory.openagentix.org/v1alpha1
kind: Factory
metadata: { name: main }
spec:
  repository: Demo/Demo
  defaultWorker: { harness: claude-code }
  trustedLogins:
    - { login: alice, id: 1001 }
    - { login: bob, id: 1002 }
    - { login: factory-bot, id: 9001 }
`

// taskWorker is the harness the test task names. A test that needs the stub
// sets it before newEnv and puts it back.
var taskWorker = "claude-code"

// taskExtraSpec is added to the spec of the test task: checks, limits and the
// like. A test sets it before newEnv and puts it back.
var taskExtraSpec = ""

// factoryExtraSpec is added to the spec of the test factory file.
var factoryExtraSpec = ""

func taskYAML(throttle bool) string {
	th := ""
	if throttle {
		th = "    throttle: { maxPerDay: 4 }\n"
	}
	return `apiVersion: factory.openagentix.org/v1alpha1
kind: Task
metadata: { name: implement }
spec:
  trigger:
    issueLabeled: { label: "factory:ready" }
` + th + `  worker: { harness: ` + taskWorker + ` }
  prompt: prompts/implement.md
  outputs: { comment: true }
  autonomy: { ceiling: 2 }
` + taskExtraSpec
}

// fakeFetched is a fetched branch in a source repository.
type fakeFetched struct {
	name, commit, dir string
	closed            *int
}

func (f fakeFetched) Name() string   { return f.name }
func (f fakeFetched) Commit() string { return f.commit }
func (f fakeFetched) GitDir() string { return f.dir }
func (f fakeFetched) Close() error   { *f.closed++; return nil }

type fakeFetcher struct {
	fetched fakeFetched
	err     error
}

func (f fakeFetcher) Fetch(context.Context) (Fetched, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.fetched, nil
}

// env is a whole world for the gatherer: a fake host whose default branch is
// c2, a source repository with c1 and c2, a factory repository, a store.
type env struct {
	t       *testing.T
	h       *githost.Fake
	s       store.Store
	mirror  *repo.Repo
	c1, c2  string
	closed  *int
	srcDir  string
	src     Sources
	fetcher fakeFetcher
	ids     map[string]string
	clock   *stepClock
}

func newEnv(t *testing.T, throttle bool) *env {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src.git")
	if err := repo.Init(srcDir); err != nil {
		t.Fatal(err)
	}
	srcRepo, err := repo.Open(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "work")
	write := func(rel, content string) {
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".factory/factory.yaml", factoryYAML+factoryExtraSpec)
	write(".factory/tasks/implement.yaml", taskYAML(throttle))
	write(".factory/prompts/implement.md", "Build it.\n")
	author := repo.Author{Name: "Factory Test", Email: "factory@example.invalid"}
	opts := repo.ImportOptions{Now: func() time.Time { return time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC) }}
	c1, _, err := srcRepo.Import(ctx, work, "", "one", author, opts)
	if err != nil {
		t.Fatal(err)
	}
	write("README.md", "two\n")
	c2, _, err := srcRepo.Import(ctx, work, c1, "two", author, opts)
	if err != nil {
		t.Fatal(err)
	}
	mirrorDir := filepath.Join(root, "factory.git")
	if err := repo.Init(mirrorDir); err != nil {
		t.Fatal(err)
	}
	mirror, err := repo.Open(mirrorDir)
	if err != nil {
		t.Fatal(err)
	}

	clock := &stepClock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	h := githost.NewFake(githost.Fixture{
		DefaultBranch: "main", DefaultCommit: c2,
		FactoryLogin: "factory-bot", AcceptLogin: "repo-owner",
		Permissions: map[string]string{"alice": "write", "bob": "write", "factory-bot": "write", "repo-owner": "admin"},
	}, clock.now)
	h.SetUserID("factory-bot", 9001)
	h.SetUserID("alice", 1001)
	h.SetUserID("bob", 1002)
	h.SetUserID("mallory", 6666)

	s := newStore(t)
	ids := storeLabels(t, s, h)
	set, err := harness.Adapters([]settings.Harness{{Name: "claude-code", Path: "/a/claude"}}, false, "")
	demo := false
	if taskWorker == "stub" {
		set, err = harness.Adapters(nil, true, "/a/stub")
		demo = true
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	closed := 0
	e := &env{t: t, h: h, s: s, mirror: mirror, c1: c1, c2: c2, closed: &closed, srcDir: srcDir, ids: ids, clock: clock}
	e.fetcher = fakeFetcher{fetched: fakeFetched{name: "main", commit: c2, dir: srcDir, closed: &closed}}
	e.src = Sources{
		Repository: "demo/demo", Store: s, Host: h, Mirror: mirror, Fetcher: e.fetcher,
		Harnesses: set, MachineID: "alice-laptop", Demo: demo,
		RunIDs: func() (string, error) {
			n++
			return "r_0000000000000000000000000" + string(rune('A'+n)), nil
		},
	}
	return e
}

func (e *env) gather() Gathered {
	e.t.Helper()
	g := Gather(context.Background(), e.src, Input{Live: orchestrator.Ok(map[string]bool{})})
	noSecrets(e.t, g.Snapshot, g.Labels, g.Trust, g.Goals)
	e.noLeakOnTheHost()
	return g
}

// noLeakOnTheHost looks at every comment the factory has posted.
func (e *env) noLeakOnTheHost() {
	e.t.Helper()
	for n := 1; n <= 12; n++ {
		if cs, err := e.h.ListComments(context.Background(), n, time.Time{}); err == nil {
			noSecrets(e.t, cs)
		}
	}
}

// setLevel stores the implement level.
func (e *env) setLevel(l api.Level) {
	e.t.Helper()
	if err := e.s.SetLevel(context.Background(), "implement", l, 2); err != nil {
		e.t.Fatal(err)
	}
}
