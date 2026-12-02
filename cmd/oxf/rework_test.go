package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/engine"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
	"github.com/openagentix/factory/internal/store/sqlite"
)

// bg is a command that runs in the background with output a test can watch.
type bg struct {
	out, err *syncBuf
	done     chan int
}

func (w *cw) runBG(args ...string) *bg {
	b := &bg{out: &syncBuf{}, err: &syncBuf{}, done: make(chan int, 1)}
	go func() { b.done <- runRepo(args, b.out, b.err, w.env) }()
	return b
}

func (b *bg) wait(t *testing.T) int {
	t.Helper()
	select {
	case c := <-b.done:
		return c
	case <-time.After(generous):
		t.Fatalf("the command did not end\n%s\n%s", b.out.String(), b.err.String())
		return -1
	}
}

// openStore opens the database of the world for a look. The command must not
// be running.
func (w *cw) openStore(t *testing.T) store.Store {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(w.data, "oxf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// startedRuns counts the runs that began to work. A held row is a note that a
// ticket waits, not a start.
func (w *cw) startedRuns(t *testing.T) int {
	t.Helper()
	n := 0
	for _, r := range w.runsOfAll(t) {
		if r.Phase != api.PhaseHeld && r.Phase != api.PhaseQueued {
			n++
		}
	}
	return n
}

func (w *cw) runsOfAll(t *testing.T) []*api.Run {
	t.Helper()
	runs, _, err := w.openStore(t).ListRuns(context.Background(), store.RunFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// countingHost counts the reads of visibility and can block one of them.
type countingHost struct {
	*movingHost
	vis       atomic.Int64
	blockAt   int64         // block the call with this number, 0 for none
	entered   chan struct{} // closed when the blocked call is reached
	release   chan struct{}
	panicAt   int64
	panicText string
}

func (c *countingHost) Visibility(ctx context.Context) (githost.Visibility, error) {
	n := c.vis.Add(1)
	if c.panicAt != 0 && n == c.panicAt {
		if c.panicText != "" {
			panic(c.panicText)
		}
		panic("boom " + cmdToken)
	}
	if c.blockAt != 0 && n == c.blockAt {
		close(c.entered)
		select {
		case <-c.release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return c.movingHost.Visibility(ctx)
}

func (w *cw) useHost(h githost.Proposer) {
	w.env.NewWorld = func(context.Context, githost.Repo, githost.ProposeToken) (world, error) {
		return world{Host: h, Fetcher: w.fetcher}, nil
	}
}

func lockIsFree(t *testing.T, w *cw) {
	t.Helper()
	m, err := w.env.openMachine()
	if err != nil {
		t.Fatalf("the locks were not released: %v", err)
	}
	m.Close()
}

// Point 1.

func TestInternalVisibilityWithLockTicketsRefusesAtStart(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	w.host.SetVisibility(githost.VisibilityInternal)
	r := w.runCmd("--repo", "demo/demo", "--once")
	wantRefusal(t, r, 1, "Check 6 failed")
}

func TestVisibilityChangeWhileRunningStopsNewWorkForGood(t *testing.T) {
	w := newCW(t, cwOpts{factoryEx: "  lockTickets: false\n"})
	w.ready()
	ch := &countingHost{movingHost: w.moving}
	w.useHost(ch)
	b := w.runBG("--repo", "demo/demo")
	b.out.waitFor(t, "Running on")
	w.host.SetVisibility(githost.VisibilityPublic)
	w.ticket()
	b.out.waitFor(t, "The visibility of demo/demo changed")
	// It changes back. The stop still holds until the next start.
	w.host.SetVisibility(githost.VisibilityPrivate)
	base := ch.vis.Load()
	for ch.vis.Load() < base+3 {
		time.Sleep(5 * time.Millisecond)
	}
	w.sig <- os.Interrupt
	if c := b.wait(t); c != 0 {
		t.Fatalf("code %d\n%s", c, b.out.String())
	}
	if n := strings.Count(b.out.String(), "The visibility of demo/demo changed"); n != 1 {
		t.Errorf("the line was printed %d times", n)
	}
	if runs := w.runsOfAll(t); len(runs) != 0 || len(w.prs(t)) != 0 {
		t.Fatalf("work started after the change: %d runs", len(runs))
	}
}

// Point 2.

func TestOnceExitsOneWhenACycleCouldNotRead(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	w.advanceFetchFailure(1)
	r := w.runCmd("--repo", "demo/demo", "--once")
	if r.code != 1 {
		t.Fatalf("code %d\n%s", r.code, r.all())
	}
	last := lastLine(r.out)
	if !strings.Contains(last, "not clean") || !strings.Contains(last, "read") {
		t.Errorf("last line %q", last)
	}
}

func (w *cw) advanceFetchFailure(okFor int) {
	w.fetcher.mu.Lock()
	defer w.fetcher.mu.Unlock()
	prev := w.fetcher.onFetch
	n := 0
	w.fetcher.onFetch = func() {
		prev()
		n++
		if n > okFor {
			w.fetcher.err = errors.New("host down " + cmdToken)
		}
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func TestOnceExitsOneAfterAFailedRun(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.stubBody = `{"files":[{"path":"hello.txt","content":"x"}],"result":{"schemaVersion":1,"status":"failed","summary":"I could not."},"exitCode":1}`
	w.ready()
	w.ticket()
	var r result
	for i := 0; i < 8; i++ {
		r = w.runCmd("--repo", "demo/demo", "--once")
		if strings.Contains(r.out, "failed on ticket") {
			break
		}
	}
	if !strings.Contains(r.out, "failed on ticket") {
		t.Fatalf("no failed run\n%s", r.all())
	}
	if r.code != 1 || !strings.Contains(lastLine(r.out), "not clean") || !strings.Contains(lastLine(r.out), "failed") {
		t.Fatalf("code %d, last line %q", r.code, lastLine(r.out))
	}
}

func TestOnceExitsZeroOnlyWhenClean(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	r := w.runCmd("--repo", "demo/demo", "--once")
	if r.code != 0 || strings.Contains(r.out, "not clean") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
}

// Point 3.

func TestInitWritesNothingWithoutYesInAnyPath(t *testing.T) {
	// Levels waiting.
	w := newCW(t, cwOpts{})
	wantRefusal(t, w.initCmd("--repo", "demo/demo"), 1, "Nothing was written.")
	w.assertNothingStored(t)

	// No level waiting, but the label ids and the pause flag are not stored.
	w2 := newCW(t, cwOpts{noFactory: true})
	r := w2.initCmd("--repo", "demo/demo")
	if r.code != 0 || !strings.Contains(r.out, "Nothing was written.") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	w2.assertNothingStored(t)
	r = w2.initCmd("--repo", "demo/demo", "--yes")
	if r.code != 0 || !strings.Contains(r.out, "Nothing was written.") {
		t.Fatalf("with yes: %d\n%s", r.code, r.all())
	}
	w2.assertNothingStored(t)
}

// assertNothingStored looks at the disk, not through the store: opening the
// store would make the file. Only the lock file may be there.
func (w *cw) assertNothingStored(t *testing.T) {
	t.Helper()
	ents, err := os.ReadDir(w.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "oxf.lock" {
			t.Errorf("init left %s in the data directory", e.Name())
		}
	}
}

func TestInitNeverSetsAPauseAPersonSet(t *testing.T) {
	w := newCW(t, cwOpts{})
	_ = w.runCmd("--repo", "demo/demo", "--once") // makes the data directory
	if err := writeBinding(w.data, "demo/demo"); err != nil {
		t.Fatal(err)
	}
	st := w.openStore(t)
	if err := st.SetPaused(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	st.Close()
	w.ready()
	if paused, set, _ := w.openStore(t).GetPaused(context.Background()); !paused || !set {
		t.Errorf("paused %v set %v", paused, set)
	}
}

// Point 4.

func TestFailureLineIsTrueForEveryEnd(t *testing.T) {
	for _, reason := range []string{"goal_not_approved", "claim_lost", "cut_off", "no_process"} {
		l := failureLine("r_1", 7, reason)
		if strings.Contains(l, "fixed comment was posted") || !strings.Contains(l, "r_1") || !strings.Contains(l, "#7") || !strings.Contains(l, "Nothing was posted") {
			t.Errorf("%s: %q", reason, l)
		}
	}
	if l := failureLine("r_1", 7, "verify_failed"); !strings.Contains(l, "A fixed comment was posted.") {
		t.Errorf("%q", l)
	}
	if l := failureLine("r_1", 0, "cut_off"); strings.Contains(l, "#0") {
		t.Errorf("%q", l)
	}
}

// Point 5.

func TestStartChecksPassAgainForANewCommit(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		check string
	}{
		{"github path no longer protected", map[string]string{".factory/factory.yaml": strings.NewReplacer("WORKER", "stub", "EXTRA", "  protectedPaths: [\"docs/**\"]\n", "REPOSITORY", "demo/demo").Replace(factoryFile)}, "does not hold .github/**"},
		{"trusted id changed in the file", map[string]string{".factory/factory.yaml": strings.NewReplacer("WORKER", "stub", "EXTRA", "", "REPOSITORY", "demo/demo", "id: 1001", "id: 4242").Replace(factoryFile)}, "Check 4 failed"},
		{"public with lockTickets", nil, "Check 6 failed"},
		{"task removed", map[string]string{".factory/tasks/implement.yaml": ""}, "Check 3 failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newCW(t, cwOpts{stub: true})
			w.ready()
			w.ticket()
			w.fetches = 0
			if c.name == "public with lockTickets" {
				// Same commit, host state changes after the start checks: the
				// first fetch (check 3) sees private, then it turns public.
				w.fetcher.onFetch = func() {
					w.fetches++
					if w.fetches > 1 {
						w.host.SetVisibility(githost.VisibilityPublic)
					}
				}
			} else {
				w.advanceAfter(1, w.commitFiles(c.files))
			}
			r := w.runCmd("--repo", "demo/demo", "--once")
			if r.code != 1 || !strings.Contains(r.out, c.check) {
				t.Fatalf("code %d, wanted %q\n%s", r.code, c.check, r.all())
			}
			if w.startedRuns(t) != 0 || len(w.prs(t)) != 0 {
				t.Error("work started on a configuration the checks did not pass")
			}
			if !strings.Contains(lastLine(r.out), "not clean") {
				t.Errorf("last line %q", lastLine(r.out))
			}
		})
	}
}

func TestHostStateChangeAfterStartHoldsStarts(t *testing.T) {
	cases := map[string]func(w *cw){
		"alice id": func(w *cw) { w.host.SetUserID("alice", 4242) },
		"protection": func(w *cw) {
			w.host.SetProtectionFacts(githost.ProtectionFacts{Readable: true, Source: githost.ProtectionRulesets, ApprovalsRequired: 1, SelfBypass: githost.SelfBypassNever})
		},
		"push": func(w *cw) { w.host.SetAccess(githost.Access{Push: false}) },
	}
	want := map[string]string{"alice id": "Check 4 failed", "protection": "Check 5 failed", "push": "Check 2 failed"}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			w := newCW(t, cwOpts{stub: true})
			w.ready()
			w.ticket()
			w.fetches = 0
			w.fetcher.onFetch = func() {
				w.fetches++
				if w.fetches > 1 {
					mutate(w)
				}
			}
			r := w.runCmd("--repo", "demo/demo", "--once")
			if r.code != 1 || !strings.Contains(r.out, want[name]) {
				t.Fatalf("code %d\n%s", r.code, r.all())
			}
			if w.startedRuns(t) != 0 {
				t.Error("a run started")
			}
		})
	}
}

// Point 6.

func TestPollIntervalIsBounded(t *testing.T) {
	cases := map[string]time.Duration{
		"":          defaultInterval,
		"0s":        defaultInterval,
		"-5s":       defaultInterval,
		"1ns":       minInterval,
		"1s":        minInterval,
		"30s":       30 * time.Second,
		"2m":        2 * time.Minute,
		"10m":       10 * time.Minute,
		"11m":       10 * time.Minute,
		"100000h":   10 * time.Minute,
		"9999999h":  defaultInterval, // does not parse: it overflows
		"junk":      defaultInterval,
		"2562047h":  10 * time.Minute,
		"2562048h":  defaultInterval,
		"1h30m":     10 * time.Minute,
		"-9999999h": defaultInterval,
	}
	for in, want := range cases {
		f := &api.Factory{}
		f.Spec.PollInterval = in
		if got := pollInterval(f); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
	if pollInterval(nil) != defaultInterval {
		t.Error("nil factory")
	}
}

func TestLoopWaitFollowsTheCheckedCommitAndIsBounded(t *testing.T) {
	w := newCW(t, cwOpts{stub: true, factoryEx: "  pollInterval: 1s\n"})
	w.ready()
	w.ticket()
	var mu sync.Mutex
	var waits []time.Duration
	w.env.Interval = 0
	w.env.After = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		c := make(chan time.Time, 1)
		c <- time.Now()
		return c
	}
	// A run that waits to publish makes --once wait between two cycles. The
	// default branch then moves to a commit with another poll interval.
	w.host.FailNext("OpenPullRequest", false)
	r := w.runCmd("--repo", "demo/demo", "--once")
	if r.code != 1 || len(w.prs(t)) != 1 { // the host failed once: not clean, but the run finished
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(waits) == 0 || waits[0] != minInterval {
		t.Errorf("waits %v, want the floor of %s for a pollInterval of 1s", waits, minInterval)
	}
}

// Point 7.

func TestBindingFileIsHandledCarefully(t *testing.T) {
	setup := func(t *testing.T) *cw {
		w := newCW(t, cwOpts{})
		if r := w.runCmd("--repo", "demo/demo", "--once"); r.code != 1 { // makes the data directory
			t.Fatal(r.all())
		}
		if err := os.RemoveAll(filepath.Join(w.data, repositoryFile)); err != nil {
			t.Fatal(err)
		}
		return w
	}
	t.Run("link", func(t *testing.T) {
		w := setup(t)
		target := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.Symlink(target, filepath.Join(w.data, repositoryFile)); err != nil {
			t.Fatal(err)
		}
		r := w.initCmd("--repo", "demo/demo", "--yes")
		wantRefusal(t, r, 1, "damaged")
		if _, err := os.Stat(target); err == nil {
			t.Error("written through a link")
		}
	})
	t.Run("fifo does not block", func(t *testing.T) {
		w := setup(t)
		if err := syscall.Mkfifo(filepath.Join(w.data, repositoryFile), 0o600); err != nil {
			t.Skip(err)
		}
		done := make(chan result, 1)
		go func() { done <- w.initCmd("--repo", "demo/demo", "--yes") }()
		select {
		case r := <-done:
			wantRefusal(t, r, 1, "damaged")
		case <-time.After(30 * time.Second):
			t.Fatal("blocked on a fifo")
		}
	})
	t.Run("directory", func(t *testing.T) {
		w := setup(t)
		_ = os.Mkdir(filepath.Join(w.data, repositoryFile), 0o700)
		wantRefusal(t, w.initCmd("--repo", "demo/demo", "--yes"), 1, "damaged")
	})
	for name, content := range map[string]string{"empty": "", "garbage": "not a repo name at all\x00\x01", "two lines": "a/b\nc/d\n", "huge": strings.Repeat("a", 5000)} {
		t.Run(name, func(t *testing.T) {
			w := setup(t)
			if err := os.WriteFile(filepath.Join(w.data, repositoryFile), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			r := w.runCmd("--repo", "demo/demo", "--once")
			wantRefusal(t, r, 1, "is damaged")
			if strings.Contains(r.err, "belongs to another repository") {
				t.Error("a damaged file must not be called another repository")
			}
		})
	}
	t.Run("written atomically and only after the checks", func(t *testing.T) {
		w := setup(t)
		// The checks fail: nothing is bound.
		w.host.SetAccess(githost.Access{Push: false})
		_ = w.runCmd("--repo", "demo/demo", "--once")
		if _, err := os.Stat(filepath.Join(w.data, repositoryFile)); err == nil {
			t.Fatal("bound although the checks failed")
		}
		w.host.SetAccess(githost.Access{Push: true})
		w.ready()
		fi, err := os.Lstat(filepath.Join(w.data, repositoryFile))
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Fatalf("binding %v %v", fi, err)
		}
		ents, _ := os.ReadDir(w.data)
		for _, e := range ents {
			if strings.Contains(e.Name(), "tmp") || strings.HasPrefix(e.Name(), ".") {
				t.Errorf("a temporary file is left: %s", e.Name())
			}
		}
	})
	t.Run("declined init binds nothing", func(t *testing.T) {
		w := setup(t)
		w.env.StdinTerminal = func() bool { return true }
		w.env.Stdin = strings.NewReader("no\n")
		_ = w.initCmd("--repo", "demo/demo")
		if _, err := os.Stat(filepath.Join(w.data, repositoryFile)); err == nil {
			t.Fatal("bound before the yes")
		}
	})
}

// Point 8.

func TestCleanWriterRemovesControlCharacters(t *testing.T) {
	var out bytes.Buffer
	c := newCleanWriter(&out)
	in := "ok\x1b[31mred\x1b]0;title\x07 \u009bX \x00 tab\there\r\nline two\n"
	c.Write([]byte(in))
	// A character split across two writes survives, and a raw C1 byte goes.
	c.Write([]byte("caf\xc3"))
	c.Write([]byte("\xa9 \x9b\n"))
	c.Close()
	got := out.String()
	for _, r := range got {
		if r != '\n' && (r < 0x20 || (r >= 0x7f && r <= 0x9f)) {
			t.Fatalf("control character %q left in %q", r, got)
		}
	}
	if !strings.Contains(got, "line two\n") || !strings.Contains(got, "café ") {
		t.Errorf("%q", got)
	}
}

// loginHost reports a factory account whose login holds a control sequence.
type loginHost struct{ *movingHost }

func (l loginHost) Self(context.Context) (githost.Identity, error) {
	return githost.Identity{Login: "bot\x1b[2Jx", ID: 9001}, nil
}

func TestHostLoginWithControlCharactersIsRefused(t *testing.T) {
	w := newCW(t, cwOpts{noFactory: true})
	w.useHost(loginHost{w.moving})
	r := w.initCmd("--repo", "demo/demo", "--yes")
	if r.code != 1 || strings.ContainsRune(r.all(), 0x1b) {
		t.Fatalf("%d %q", r.code, r.all())
	}
	if !validLogin("factory-bot") || validLogin("a--b") || validLogin("-a") || validLogin("a-") || validLogin("a\x1b") || validLogin("") || validLogin(strings.Repeat("a", 40)) {
		t.Error("login rule")
	}
}

func TestEverythingPrintedIsCleaned(t *testing.T) {
	w := newCW(t, cwOpts{})
	var out, errb bytes.Buffer
	s, sentence := openSession(context.Background(), w.env, "demo/demo", githost.Repo{Owner: "demo", Name: "demo"}, &out, &errb)
	if s == nil {
		t.Fatal(sentence)
	}
	s.err.Write([]byte("log: \x1b[31mred " + cmdToken + "\x07\n"))
	s.err.Write([]byte("log: " + cmdToken[:10] + "\x1b" + cmdToken[10:] + "\n"))
	s.Close()
	if strings.ContainsRune(errb.String(), 0x1b) || strings.Contains(errb.String(), cmdToken) || strings.Contains(errb.String(), cmdToken[:10]) {
		t.Errorf("%q", errb.String())
	}
}

// Point 9.

func TestSignalDuringTheStartChecksStopsAndReleasesTheLocks(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	sig := make(chan os.Signal, 2)
	w.env.Signals = sig
	w.fetcher.block = make(chan struct{})
	b := w.runBG("--repo", "demo/demo")
	// The fetch of the checks is waiting. The signal ends the start.
	time.Sleep(200 * time.Millisecond)
	sig <- os.Interrupt
	if c := b.wait(t); c != 1 || !strings.Contains(b.out.String()+b.err.String(), "Nothing was started") {
		t.Fatalf("code %d\n%s%s", c, b.out.String(), b.err.String())
	}
	if strings.Contains(b.out.String(), "Running on") {
		t.Error("it went on to run")
	}
	lockIsFree(t, w)
}

func TestSignalDuringRecoverStopsBeforeTheFirstCycle(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	ch := &countingHost{movingHost: w.moving, blockAt: 2, entered: make(chan struct{}), release: make(chan struct{})}
	w.useHost(ch)
	sig := make(chan os.Signal, 2)
	w.env.Signals = sig
	b := w.runBG("--repo", "demo/demo")
	select {
	case <-ch.entered:
	case <-time.After(generous):
		t.Fatal("recover never reached")
	}
	sig <- os.Interrupt
	for !strings.Contains(b.out.String(), "Stopping.") {
		time.Sleep(5 * time.Millisecond)
	}
	close(ch.release)
	if c := b.wait(t); c != 0 {
		t.Fatalf("code %d\n%s", c, b.out.String())
	}
	if len(w.runsOfAll(t)) != 0 {
		t.Error("a run started after the signal")
	}
	lockIsFree(t, w)
}

func TestSignalDuringTheWaitBetweenCycles(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	sig := make(chan os.Signal, 2)
	w.env.Signals = sig
	w.env.Interval = time.Hour
	b := w.runBG("--repo", "demo/demo")
	b.out.waitFor(t, "Running on")
	// The first cycle has no work, then the loop waits for an hour.
	time.Sleep(500 * time.Millisecond)
	sig <- os.Interrupt
	if c := b.wait(t); c != 0 || !strings.Contains(b.out.String(), "Stopped.") {
		t.Fatalf("code %d\n%s", c, b.out.String())
	}
	lockIsFree(t, w)
}

func TestPanicIsOneFixedSentenceAndLocksAreReleased(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	ch := &countingHost{movingHost: w.moving, panicAt: 1}
	w.useHost(ch)
	r := w.runCmd("--repo", "demo/demo", "--once")
	all := r.all()
	if r.code != 1 || !strings.Contains(all, "unexpected internal error") {
		t.Fatalf("%d\n%s", r.code, all)
	}
	for _, bad := range []string{"goroutine", "panic:", ".go:", cmdToken, "boom"} {
		if strings.Contains(all, bad) {
			t.Errorf("the terminal shows %q", bad)
		}
	}
	lockIsFree(t, w)
	b, err := os.ReadFile(filepath.Join(w.data, "panic.txt"))
	if err != nil || strings.Contains(string(b), cmdToken) || !strings.Contains(string(b), "boom") {
		t.Fatalf("trace file: %v %q", err, b)
	}
	if fi, _ := os.Stat(filepath.Join(w.data, "panic.txt")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

func TestAfterTheSecondSignalNoTicketZeroLine(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	g, sig := gated(w)
	done := background(w, "--repo", "demo/demo")
	waitStarted(t, g)
	sig <- os.Interrupt
	sig <- os.Interrupt
	r := <-done
	if strings.Contains(r.out, "ticket #0") {
		t.Errorf("%s", r.out)
	}
}

func TestKeepsLevelLineIsTrueWhenTheCeilingIsLower(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	c := w.commitFiles(map[string]string{".factory/tasks/implement.yaml": strings.Replace(w.files[".factory/tasks/implement.yaml"], "ceiling: 2", "ceiling: 1", 1)})
	w.advanceAfter(0, c)
	r := w.initCmd("--repo", "demo/demo")
	if r.code != 0 || !strings.Contains(r.out, "ceiling") || strings.Contains(r.out, "keeps its level 2. oxf init never") {
		t.Fatalf("%d\n%s", r.code, r.out)
	}
}

func TestTheCommandNeverSetsWorkOnly(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	var got []engine.DriverConfig
	w.env.OnDriverConfig = func(c engine.DriverConfig) { got = append(got, c) }
	if r := w.runCmd("--repo", "demo/demo", "--once"); r.code != 0 {
		t.Fatal(r.all())
	}
	if len(got) != 1 || got[0].WorkOnly || got[0].Crash != nil || got[0].StartGate == nil {
		t.Fatalf("%+v", got)
	}
}

// Point 5, the check 3 forms of spec.repository.

func TestCheck3RepositoryInTheFile(t *testing.T) {
	for name, repoLine := range map[string]string{
		"other repository": "demo/other", "trailing slash": "demo/demo/", "host form": "github.com/demo/demo", "url form": "https://github.com/demo/demo",
	} {
		t.Run(name, func(t *testing.T) {
			w := newCW(t, cwOpts{repository: repoLine})
			w.ready()
			wantRefusal(t, w.runCmd("--repo", "demo/demo", "--once"), 1, "Check 3 failed")
		})
	}
	t.Run("different case is the same repository", func(t *testing.T) {
		w := newCW(t, cwOpts{repository: "Demo/DEMO"})
		w.ready()
		if r := w.runCmd("--repo", "demo/demo", "--once"); r.code != 0 {
			t.Fatalf("%d\n%s", r.code, r.all())
		}
	})
}

// The stub run must leave nothing outside the data directory either.
func TestNoTokenAnywhereAfterAFullRun(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	for i := 0; i < 3 && len(w.prs(t)) == 0; i++ {
		_ = w.runCmd("--repo", "demo/demo", "--once")
	}
	if len(w.prs(t)) != 1 {
		t.Fatal("no run")
	}
	w.noTokenUnder(t, w.root)
}

func (w *cw) noTokenUnder(t *testing.T, dir string) {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		n++
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), cmdToken) {
			t.Errorf("the token is in %s", p)
		}
		return nil
	})
	if n == 0 {
		t.Error("no file found")
	}
}
