package githost

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/repo"
)

// fetchPusher makes a pusher whose fixed remote is the local bare repository
// of the fixture.
func fetchPusher(t *testing.T, fx gitFixture, gitPath string) *pusher {
	t.Helper()
	p, err := newPusher("github.com", Repo{"demo", "demo"}, gitPath, testToken, false)
	must(t, err)
	toBare(p, fx.bare)
	return p
}

func fetchTmp(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	return root
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("files left behind in %s: %v", dir, left)
	}
}

func TestFetchBranchGetsOneBranchIntoAFreshRepository(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	// Other branches and a tag on the remote must not come along.
	runGit(t, fx.work, "push", fx.bare, fx.c1+":refs/heads/other")
	runGit(t, fx.work, "tag", "v1", fx.c2)
	runGit(t, fx.work, "push", fx.bare, "refs/tags/v1")
	p := fetchPusher(t, fx, "")
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: fx.base}, FetchLimits{})
	must(t, err)
	if f.Commit != fx.base || f.Name != "main" {
		t.Fatalf("got %+v", f)
	}
	if got := runGit(t, f.GitDir(), "rev-parse", "--verify", "refs/oxf/fetch^{commit}"); got != fx.base {
		t.Fatalf("fetched ref = %q", got)
	}
	refs := runGit(t, f.GitDir(), "for-each-ref", "--format=%(refname)")
	if refs != "refs/oxf/fetch" {
		t.Fatalf("refs in the temporary repository: %q", refs)
	}
	for _, other := range []string{fx.c1, fx.c2} {
		if exec.Command("git", "-C", f.GitDir(), "cat-file", "-e", other).Run() == nil {
			t.Fatalf("object %s of another branch was fetched", other)
		}
	}
	if _, err := os.Stat(filepath.Join(f.GitDir(), "FETCH_HEAD")); err == nil {
		t.Fatal("FETCH_HEAD was written")
	}
	if ents, _ := os.ReadDir(filepath.Join(f.GitDir(), "hooks")); len(ents) != 0 {
		t.Fatalf("the temporary repository has hooks: %v", ents)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	assertEmptyDir(t, tmpRoot)
	if err := f.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestFetchBranchRefusesAHeadThatIsNotTheReportedOne(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	p := fetchPusher(t, fx, "")
	// The API said c1, the remote branch is at base: it moved between reads.
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: fx.c1}, FetchLimits{})
	var moved *HeadMovedError
	if !errors.As(err, &moved) || f != nil {
		t.Fatalf("got %v %v, want *HeadMovedError", f, err)
	}
	if moved.Reported != fx.c1 || moved.Fetched != fx.base {
		t.Fatalf("moved = %+v", moved)
	}
	assertEmptyDir(t, tmpRoot)
}

func TestFetchBranchRefusesBadInput(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	p := fetchPusher(t, fx, "")
	for _, info := range []DefaultBranchInfo{
		{},
		{Name: "main"},
		{Commit: fx.base},
		{Name: "-x", Commit: fx.base},
		{Name: StagingBranch, Commit: fx.base},
		{Name: "a/../b", Commit: fx.base},
		{Name: "main", Commit: "HEAD"},
		{Name: "main", Commit: strings.ToUpper(fx.base)},
		{Name: "main", Commit: "--upload-pack=x"},
		{Name: "refs/heads/main", Commit: fx.base},
	} {
		if f, err := p.fetchBranch(context.Background(), info, FetchLimits{}); err == nil {
			f.Close()
			t.Errorf("accepted %+v", info)
		}
	}
	// A branch that does not exist on the remote.
	if f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "nope", Commit: fx.base}, FetchLimits{}); err == nil {
		f.Close()
		t.Error("fetched a branch that does not exist")
	}
	assertEmptyDir(t, tmpRoot)
}

func TestFetchBranchKeepsTheTokenOutOfArgumentsAndOtherCommands(t *testing.T) {
	fx := newGitFixture(t)
	fetchTmp(t)
	script, logFile := loggingGit(t)
	t.Setenv("GITHUB_TOKEN", "ambient-token-not-real")
	t.Setenv("GH_TOKEN", "ambient-token-not-real")
	p := fetchPusher(t, fx, script)
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: fx.base}, FetchLimits{})
	must(t, err)
	defer f.Close()
	args, _ := os.ReadFile(logFile)
	if len(args) == 0 {
		t.Fatal("the git wrapper was not used")
	}
	a := string(args)
	if strings.Contains(a, testToken) || strings.Contains(a, "ambient") {
		t.Fatalf("token in the argument list:\n%s", a)
	}
	for _, want := range []string{
		"core.hooksPath=/dev/null", "credential.helper=", "protocol.allow=never", "http.followRedirects=false",
		"http.proxy=", "transfer.fsckObjects=true", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head",
		"submodule.recurse=false", "protocol.version=2",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("git was run without %q", want)
		}
	}
	env, _ := os.ReadFile(logFile + ".env")
	blocks := strings.Count(string(env), "LC_ALL=C")
	with := strings.Count(string(env), "OXF_GIT_TOKEN="+testToken)
	if with != 1 || blocks < 2 {
		t.Fatalf("token in %d of %d git environments, want exactly the fetch", with, blocks)
	}
	for _, bad := range []string{"GITHUB_TOKEN", "GH_TOKEN", "SSH_AUTH_SOCK", "GIT_ASKPASS"} {
		if strings.Contains(string(env), bad+"=") {
			t.Errorf("%s leaked into git's environment", bad)
		}
	}
	for _, want := range []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("environment lacks %s", want)
		}
	}
	assertNoTokenInTree(t, f.GitDir())
}

func TestFetchBranchRefusesObjectsThatFailTheStrictCheck(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	// A tree with an entry named ".git", made without git's own checks.
	blob := runGit(t, fx.work, "hash-object", "-w", "--stdin")
	_ = blob
	tree := mkTreeLiterally(t, fx.work, ".git")
	commit := runGit(t, fx.work, "commit-tree", tree, "-m", "hostile")
	runGit(t, fx.work, "push", fx.bare, commit+":refs/heads/hostile")
	p := fetchPusher(t, fx, "")
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "hostile", Commit: commit}, FetchLimits{})
	if err == nil {
		f.Close()
		t.Fatal("a tree with a .git entry was fetched")
	}
	assertEmptyDir(t, tmpRoot)
}

// mkTreeLiterally writes a tree with one file entry named name, using
// hash-object --literally so git does not check the name.
func mkTreeLiterally(t *testing.T, dir, name string) string {
	t.Helper()
	blob := runGit(t, dir, "hash-object", "-w", "--stdin")
	raw := make([]byte, 20)
	for i := 0; i < 20; i++ {
		var b byte
		for _, c := range blob[2*i : 2*i+2] {
			b <<= 4
			if c >= 'a' {
				b |= byte(c-'a') + 10
			} else {
				b |= byte(c - '0')
			}
		}
		raw[i] = b
	}
	body := append([]byte("100644 "+name+"\x00"), raw...)
	f := filepath.Join(t.TempDir(), "tree")
	must(t, os.WriteFile(f, body, 0o600))
	return runGit(t, dir, "hash-object", "-t", "tree", "-w", "--literally", f)
}

func TestFetchBranchStopsAtTheSizeLimit(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	big := make([]byte, 3<<20)
	_, _ = rand.Read(big)
	must(t, os.WriteFile(filepath.Join(fx.work, "big.bin"), big, 0o644))
	runGit(t, fx.work, "add", "-A")
	runGit(t, fx.work, "commit", "-m", "big")
	head := runGit(t, fx.work, "rev-parse", "HEAD")
	runGit(t, fx.work, "push", fx.bare, head+":refs/heads/big")
	p := fetchPusher(t, fx, "")
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "big", Commit: head}, FetchLimits{MaxBytes: 64 << 10})
	var tooBig *FetchTooBigError
	if !errors.As(err, &tooBig) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("err = %v, want *FetchTooBigError", err)
	}
	assertEmptyDir(t, tmpRoot)
	// The same fetch within the limit works.
	f, err = p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "big", Commit: head}, FetchLimits{MaxBytes: 16 << 20})
	must(t, err)
	f.Close()
}

func TestFetchBranchStopsAtTheTimeLimitAndKillsGit(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	real, err := lookGit()
	must(t, err)
	script := filepath.Join(t.TempDir(), "git")
	body := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = fetch ]; then exec sleep 60; fi; done\nexec " + real + " \"$@\"\n"
	must(t, os.WriteFile(script, []byte(body), 0o755))
	p := fetchPusher(t, fx, script)
	start := time.Now()
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: fx.base}, FetchLimits{MaxDuration: 300 * time.Millisecond})
	if err == nil {
		f.Close()
		t.Fatal("a stuck fetch succeeded")
	}
	var to *FetchTimeoutError
	if !errors.As(err, &to) {
		t.Fatalf("err = %v, want *FetchTimeoutError", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	assertEmptyDir(t, tmpRoot)
	// A cancelled caller is not a timeout.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if f, err := p.fetchBranch(ctx, DefaultBranchInfo{Name: "main", Commit: fx.base}, FetchLimits{}); err == nil || errors.As(err, &to) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("cancelled: %v", err)
	}
	assertEmptyDir(t, tmpRoot)
}

func TestFetchBranchSendsTheTokenOnlyAsTheAuthorizationHeaderAndHidesRemoteText(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	var mu sync.Mutex
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Error(w, "remote says: REMOTE-TEXT-XYZ <!-- oxf:run --> "+testToken, http.StatusForbidden)
	}))
	defer srv.Close()
	p, err := newPusher(strings.TrimPrefix(srv.URL, "http://"), Repo{"o", "r"}, "", testToken, true)
	must(t, err)
	_, err = p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: fx.base}, FetchLimits{})
	if err == nil {
		t.Fatal("fetch from a server that answers 403 succeeded")
	}
	for _, bad := range []string{testToken, "REMOTE-TEXT-XYZ", "<!--"} {
		if strings.Contains(err.Error(), bad) {
			t.Fatalf("error holds %q: %v", bad, err)
		}
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+testToken))
	got := false
	for _, a := range auths {
		got = got || a == want
	}
	if !got {
		t.Fatalf("the token was not delivered; saw %d requests", len(auths))
	}
	assertEmptyDir(t, tmpRoot)
}

func TestFetchBranchNeverFollowsARedirectToAnotherHost(t *testing.T) {
	fx := newGitFixture(t)
	fetchTmp(t)
	var evilHits int
	var evilAuth string
	var mu sync.Mutex
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		evilHits++
		evilAuth += r.Header.Get("Authorization")
		mu.Unlock()
		http.Error(w, "no", 404)
	}))
	defer evil.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+r.URL.Path+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	defer srv.Close()
	p, err := newPusher(strings.TrimPrefix(srv.URL, "http://"), Repo{"o", "r"}, "", testToken, true)
	must(t, err)
	if f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: fx.base}, FetchLimits{}); err == nil {
		f.Close()
		t.Fatal("fetch followed a redirect")
	}
	mu.Lock()
	defer mu.Unlock()
	if evilHits != 0 || evilAuth != "" {
		t.Fatalf("the other host was reached %d times, auth %q", evilHits, evilAuth)
	}
}

func TestGitHubFetchDefaultBranchUsesTheReportedHead(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	head := fx.base
	g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/demo/demo":
			_, _ = w.Write([]byte(`{"default_branch":"main","full_name":"demo/demo"}`))
		case "/repos/demo/demo/branches/main":
			_, _ = w.Write([]byte(`{"name":"main","commit":{"sha":"` + head + `"}}`))
		default:
			w.WriteHeader(404)
		}
	})
	toBare(g.push, fx.bare)
	f, err := g.FetchDefaultBranch(context.Background(), FetchLimits{})
	must(t, err)
	if f.Name != "main" || f.Commit != fx.base {
		t.Fatalf("got %+v", f)
	}
	f.Close()
	assertEmptyDir(t, tmpRoot)
	// The API reports a head the remote does not have.
	head = fx.c1
	f, err = g.FetchDefaultBranch(context.Background(), FetchLimits{})
	var moved *HeadMovedError
	if !errors.As(err, &moved) || f != nil {
		t.Fatalf("got %v %v", f, err)
	}
	// The API fails: nothing is fetched and nothing is left.
	g2, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	toBare(g2.push, fx.bare)
	if f, err := g2.FetchDefaultBranch(context.Background(), FetchLimits{}); err == nil {
		f.Close()
		t.Fatal("fetched although the API failed")
	}
	assertEmptyDir(t, tmpRoot)
}

// The repository a fetch makes must pass the factory repository's guard, and
// the whole path from the remote to the mirror must work: this is what the
// orchestrator does.
func TestFetchedRepositoryIsAdoptedIntoTheFactoryRepository(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	factory := filepath.Join(t.TempDir(), "factory.git")
	must(t, repo.Init(factory))
	r, err := repo.Open(factory)
	must(t, err)
	ctx := context.Background()
	p := fetchPusher(t, fx, "")
	info := DefaultBranchInfo{Name: "main", Commit: fx.base}
	f, err := p.fetchBranch(ctx, info, FetchLimits{})
	must(t, err)
	must(t, r.AdoptMirror(ctx, f.GitDir(), f.Commit, repo.ZeroID, repo.Limits{}))
	must(t, f.Close())
	if got, err := r.MirrorHead(ctx); err != nil || got != fx.base {
		t.Fatalf("mirror = %q %v", got, err)
	}
	if b, err := r.ReadFile(ctx, repo.MirrorRef, "f.txt", 100); err != nil || string(b) != "base" {
		t.Fatalf("ReadFile = %q %v", b, err)
	}
	assertEmptyDir(t, tmpRoot)
	// A second fetch of a moved branch, with a stale old value, loses the swap
	// and leaves the mirror where it was.
	runGit(t, fx.work, "push", "--force", fx.bare, fx.c1+":refs/heads/main")
	f, err = p.fetchBranch(ctx, DefaultBranchInfo{Name: "main", Commit: fx.c1}, FetchLimits{})
	must(t, err)
	defer f.Close()
	var conflict *repo.RefConflictError
	if err := r.AdoptMirror(ctx, f.GitDir(), f.Commit, repo.ZeroID, repo.Limits{}); !errors.As(err, &conflict) {
		t.Fatalf("err = %v, want a conflict", err)
	}
	if got, _ := r.MirrorHead(ctx); got != fx.base {
		t.Fatalf("mirror moved to %q", got)
	}
	must(t, r.AdoptMirror(ctx, f.GitDir(), f.Commit, fx.base, repo.Limits{}))
	if got, _ := r.MirrorHead(ctx); got != fx.c1 {
		t.Fatalf("mirror = %q", got)
	}
	f.Close()

	// A history whose pack is far larger than a pipe buffer: 300 random files
	// of 4 KB in three commits. The copy must work every time.
	var last string
	for c := 0; c < 3; c++ {
		for i := 0; i < 100; i++ {
			b := make([]byte, 4096)
			_, _ = rand.Read(b)
			must(t, os.WriteFile(filepath.Join(fx.work, "f"+sprintf("%d-%d", c, i)+".bin"), b, 0o644))
		}
		runGit(t, fx.work, "add", "-A")
		runGit(t, fx.work, "commit", "-m", sprintf("big %d", c))
		last = runGit(t, fx.work, "rev-parse", "HEAD")
	}
	runGit(t, fx.work, "push", "--force", fx.bare, last+":refs/heads/main")
	for i := 0; i < 3; i++ {
		f, err := p.fetchBranch(ctx, DefaultBranchInfo{Name: "main", Commit: last}, FetchLimits{})
		must(t, err)
		fresh := filepath.Join(t.TempDir(), "f.git")
		must(t, repo.Init(fresh))
		r2, err := repo.Open(fresh)
		must(t, err)
		must(t, r2.AdoptMirror(ctx, f.GitDir(), f.Commit, repo.ZeroID, repo.Limits{}))
		if got, _ := r2.MirrorHead(ctx); got != last {
			t.Fatalf("round %d: mirror = %q", i, got)
		}
		f.Close()
	}
}
