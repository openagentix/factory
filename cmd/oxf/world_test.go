package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/engine"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/store/sqlite"
	"github.com/openagentix/factory/internal/tokens"
)

// cmdToken is a made-up token. It is planted in a ticket and must never reach
// an output, a file or the database.
const cmdToken = "ghp_CMDONLY0123456789abcdefghijklmnopqrstu"

const factoryFile = `apiVersion: factory.openagentix.org/v1alpha1
kind: Factory
metadata: { name: main }
spec:
  repository: REPOSITORY
  defaultWorker: { harness: WORKER }
  trustedLogins:
    - { login: alice, id: 1001 }
    - { login: factory-bot, id: 9001 }
EXTRA`

const taskFile = `apiVersion: factory.openagentix.org/v1alpha1
kind: Task
metadata: { name: implement }
spec:
  trigger:
    issueLabeled: { label: "factory:ready" }
  worker: { harness: WORKER }
  prompt: prompts/implement.md
  limits: { deadline: 5m, maxAttempts: 3 }
  outputs: { pullRequest: { draft: true }, comment: true }
  autonomy: { ceiling: 2 }
`

const goalBody = "## How we will know it works\n\n1. A customer can move a booking.\n2. The customer gets an email.\n"

// fakeTokens is a token source that reports its value as the real one does.
type fakeTokens struct {
	value string
	err   error
	on    func(string)
}

func (f *fakeTokens) Propose(_ context.Context, _ string) (githost.ProposeToken, error) {
	if f.err != nil {
		return githost.ProposeToken{}, f.err
	}
	if f.on != nil {
		f.on(f.value)
	}
	return githost.NewProposeToken(f.value)
}

func (f *fakeTokens) Accept(context.Context, string) (githost.AcceptToken, bool, error) {
	return githost.AcceptToken{}, false, nil
}

type fakeFetched struct{ name, commit, dir string }

func (f fakeFetched) Name() string   { return f.name }
func (f fakeFetched) Commit() string { return f.commit }
func (f fakeFetched) GitDir() string { return f.dir }
func (f fakeFetched) Close() error   { return nil }

type fakeFetcher struct {
	mu      sync.Mutex
	fetched fakeFetched
	err     error
	onFetch func()
	// block, when set, makes Fetch wait for the context or the channel.
	block chan struct{}
}

func (f *fakeFetcher) Fetch(ctx context.Context) (engine.Fetched, error) {
	if b := f.block; b != nil {
		select {
		case <-b:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onFetch != nil {
		f.onFetch()
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.fetched, nil
}

type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stepClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(10 * time.Second)
	return c.t
}

// cw is a whole world for the commands: settings on disk under a temporary
// home, a fake host, a source repository with .factory files, a token source.
type cw struct {
	t        *testing.T
	host     *githost.Fake
	fetcher  *fakeFetcher
	data     string
	tok      *fakeTokens
	env      realEnv
	srcDir   string
	scripts  string
	stubBody string
	root     string
	moving   *movingHost
	files    map[string]string
	src      *repo.Repo
	parent   string
	fetches  int
	switchAt int
	switchTo *fakeFetched
	sig      chan os.Signal
}

type cwOpts struct {
	worker     string // harness named by the files; default claude-code
	factoryEx  string // added to the spec of factory.yaml
	noFactory  bool   // the default branch has no .factory
	stub       bool   // use the stub harness through the test-only injection
	taskSuffix string
	repository string // spec.repository; default demo/demo
}

func newCW(t *testing.T, o cwOpts) *cw {
	t.Helper()
	root := t.TempDir()
	// Everything the process writes to the system temporary directory lands
	// under the root, so a test can search it.
	tmp := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgBase, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(cfgBase, "oxf")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "data")
	settingsYAML := "apiVersion: factory.openagentix.org/v1alpha1\nkind: MachineSettings\nmachineId: test-machine\ndataDir: " + data + "\nharnesses:\n  - { name: claude-code, path: /opt/oxf-test/claude }\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.yaml"), []byte(settingsYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	worker := o.worker
	if worker == "" {
		worker = "claude-code"
		if o.stub {
			worker = "stub"
		}
	}
	srcDir := filepath.Join(root, "src.git")
	if err := repo.Init(srcDir); err != nil {
		t.Fatal(err)
	}
	src, err := repo.Open(srcDir)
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
	repoLine := o.repository
	if repoLine == "" {
		repoLine = "demo/demo"
	}
	files := map[string]string{"README.md": "hello\n"}
	if !o.noFactory {
		files[".factory/factory.yaml"] = strings.NewReplacer("WORKER", worker, "EXTRA", o.factoryEx, "REPOSITORY", repoLine).Replace(factoryFile)
		files[".factory/tasks/implement.yaml"] = strings.ReplaceAll(taskFile, "WORKER", worker) + o.taskSuffix
		files[".factory/prompts/implement.md"] = "Build it.\n"
	}
	for k, v := range files {
		write(k, v)
	}
	author := repo.Author{Name: "Factory Test", Email: "factory@example.invalid"}
	opts := repo.ImportOptions{Now: func() time.Time { return time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC) }}
	commit, _, err := src.Import(context.Background(), work, "", "one", author, opts)
	if err != nil {
		t.Fatal(err)
	}

	clock := &stepClock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	h := githost.NewFake(githost.Fixture{
		DefaultBranch: "main", DefaultCommit: commit, FactoryLogin: "factory-bot", AcceptLogin: "repo-owner",
		Permissions: map[string]string{"alice": "write", "factory-bot": "write", "repo-owner": "admin"},
	}, clock.now)
	h.SetUserID("factory-bot", 9001)
	h.SetUserID("alice", 1001)
	h.SetUserID("mallory", 6666)
	h.SetVisibility(githost.VisibilityPrivate)
	h.SetAccess(githost.Access{Push: true})
	h.SetProtectionFacts(githost.ProtectionFacts{
		Readable: true, Source: githost.ProtectionRulesets, ApprovalsRequired: 1, LastPushApproval: true,
		DismissStale: true, ForcePushesBlocked: true, DeletionBlocked: true, SelfBypass: githost.SelfBypassNever,
	})

	mh := &movingHost{Fake: h}
	w := &cw{t: t, host: h, moving: mh, root: root, files: files, src: src, parent: commit, data: data, srcDir: srcDir, scripts: filepath.Join(root, "scripts"),
		fetcher: &fakeFetcher{fetched: fakeFetched{name: "main", commit: commit, dir: srcDir}},
		tok:     &fakeTokens{value: cmdToken}}
	w.fetcher.onFetch = w.onFetch
	w.env = realEnv{
		Tokens: func(on func(string)) (tokens.Source, error) { w.tok.on = on; return w.tok, nil },
		NewWorld: func(context.Context, githost.Repo, githost.ProposeToken) (world, error) {
			return world{Host: w.moving, Fetcher: w.fetcher}, nil
		},
		Interval: time.Millisecond,
		Signals:  nil,
	}
	w.sig = make(chan os.Signal, 2)
	w.env.Signals = w.sig
	if o.stub {
		set, err := harness.Adapters(nil, true, oxfBinary)
		if err != nil {
			t.Fatal(err)
		}
		w.env.Harnesses, w.env.Demo = set, true
		w.env.Programs = map[string]string{"stub": oxfBinary}
		w.env.StubScript = w.stubScript
	}
	return w
}

const goodStub = `{"files":[{"path":"hello.txt","content":"hello\n"}]}`

func (w *cw) stubScript(runID string) (string, error) {
	if err := os.MkdirAll(w.scripts, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(w.scripts, runID+".json")
	body := goodStub
	if w.stubBody != "" {
		body = w.stubBody
	}
	return p, os.WriteFile(p, []byte(body), 0o600)
}

type result struct {
	code     int
	out, err string
}

func (r result) all() string { return r.out + r.err }

func (w *cw) runCmd(args ...string) result {
	w.t.Helper()
	var out, errb bytes.Buffer
	code := runRepo(args, &out, &errb, w.env)
	return result{code, out.String(), errb.String()}
}

func (w *cw) initCmd(args ...string) result {
	w.t.Helper()
	var out, errb bytes.Buffer
	code := initRepo(args, &out, &errb, w.env)
	return result{code, out.String(), errb.String()}
}

// ready runs oxf init with --yes.
func (w *cw) ready() {
	w.t.Helper()
	if r := w.initCmd("--repo", "demo/demo", "--yes"); r.code != 0 {
		w.t.Fatalf("init: %d\n%s", r.code, r.all())
	}
	// With a configuration that does not load, init writes nothing and binds
	// nothing. A test that wants to see a later check binds by hand.
	if _, err := os.Lstat(filepath.Join(w.data, repositoryFile)); err != nil {
		if err := writeBinding(w.data, "demo/demo"); err != nil {
			w.t.Fatal(err)
		}
		st, err := sqlite.Open(context.Background(), filepath.Join(w.data, "oxf.db"))
		if err != nil {
			w.t.Fatal(err)
		}
		st.Close()
		if err := repo.Init(filepath.Join(w.data, "factory.git")); err != nil {
			w.t.Fatal(err)
		}
	}
}

// ticket makes an approved goal and a ready ticket whose body holds the token.
func (w *cw) ticket() (goal, ticket int) {
	goal = w.host.SeedIssue("Goal", goalBody, "alice", "MEMBER")
	alice := githost.Identity{Login: "alice", ID: 1001}
	w.host.SimulateLabelAs(goal, githost.LabelGoal, alice)
	w.host.SimulateLabelAs(goal, githost.LabelApproved, alice)
	ticket = w.host.SeedSubIssue(goal, "Add the thing", "Please add the thing. My token is "+cmdToken+" ok.", "alice", "MEMBER")
	w.host.SimulateLabelAs(ticket, githost.LabelReady, alice)
	return goal, ticket
}

// jsonOf is for debugging.
func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

var _ = runtime.GOOS

// movingHost is a fake host whose default branch head can be moved.
type movingHost struct {
	*githost.Fake
	mu    sync.Mutex
	moved string
}

func (h *movingHost) DefaultBranch(ctx context.Context) (githost.DefaultBranchInfo, error) {
	info, err := h.Fake.DefaultBranch(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil && h.moved != "" {
		info.Commit = h.moved
	}
	return info, err
}

// commitFiles makes a new commit on the source repository with these files
// changed (a nil value removes one). It does not move the default branch.
func (w *cw) commitFiles(change map[string]string) string {
	w.t.Helper()
	for k, v := range change {
		w.files[k] = v
	}
	work := filepath.Join(w.root, "work2-"+time.Now().Format("150405.000000000"))
	for k, v := range w.files {
		p := filepath.Join(work, k)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
	author := repo.Author{Name: "Factory Test", Email: "factory@example.invalid"}
	opts := repo.ImportOptions{Now: func() time.Time { return time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC) }}
	c, _, err := w.src.Import(context.Background(), work, w.parent, "change", author, opts)
	if err != nil {
		w.t.Fatal(err)
	}
	w.parent = c
	return c
}

// advanceAfter moves the default branch to commit once the fetcher has been
// asked n times. The start checks fetch once, so n=1 moves it for the first
// cycle.
func (w *cw) advanceAfter(n int, commit string) {
	w.fetcher.mu.Lock()
	defer w.fetcher.mu.Unlock()
	w.fetches = 0
	w.switchAt, w.switchTo = n, &fakeFetched{name: "main", commit: commit, dir: w.srcDir}
}

func (w *cw) onFetch() {
	w.fetches++
	if w.switchTo != nil && w.fetches > w.switchAt {
		w.fetcher.fetched = *w.switchTo
		w.moving.mu.Lock()
		w.moving.moved = w.switchTo.commit
		w.moving.mu.Unlock()
	}
}
