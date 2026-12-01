package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/repo"
)

// lockedBuf is a buffer that is safe to write from two goroutines and to reset.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }
func (l *lockedBuf) Reset()         { l.mu.Lock(); l.b.Reset(); l.mu.Unlock() }

// Point 1. Clean first, then redact: a control byte inside a token must not
// let the token past the filter.
func TestTokenWithAControlByteInsideIsStillRedacted(t *testing.T) {
	w := newCW(t, cwOpts{})
	var out, errb lockedBuf
	s, sentence := openSession(context.Background(), w.env, "demo/demo", githost.Repo{Owner: "demo", Name: "demo"}, &out, &errb)
	if s == nil {
		t.Fatal(sentence)
	}
	defer s.Close()
	inserts := []string{"\x1b", "\x07", "\x00", "‮", "\xff", "\x9b", "\u009b", "\x1b[0m", "\r", "\t"}
	cases := 0
	for _, ins := range inserts {
		for pos := 1; pos < len(cmdToken); pos++ {
			tok := cmdToken[:pos] + ins + cmdToken[pos:]
			// Written whole, and written in two parts split at every position.
			for split := -1; split <= len(tok); split++ {
				for _, w := range []*struct {
					name string
					put  func(string)
					buf  *lockedBuf
				}{
					{"out", func(x string) { s.out.Write([]byte(x)) }, &out},
					{"err", func(x string) { s.err.Write([]byte(x)) }, &errb},
				} {
					w.buf.Reset()
					if split < 0 {
						w.put("x " + tok + " y\n")
					} else {
						w.put("x " + tok[:split])
						w.put(tok[split:] + " y\n")
					}
					got := w.buf.String()
					if strings.Contains(got, cmdToken) {
						t.Fatalf("%s: token printed with %q at %d, split %d: %q", w.name, ins, pos, split, got)
					}
					for _, r := range got {
						if r != '\n' && (r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x202e) {
							t.Fatalf("%s: control %q left: %q", w.name, r, got)
						}
					}
					cases++
				}
			}
		}
	}
	if cases < 1000 {
		t.Fatalf("only %d cases", cases)
	}
}

// Point 2.

// visHost fails the read of visibility while fail is set.
type visHost struct {
	*movingHost
	fail atomic.Bool
}

func (v *visHost) Visibility(ctx context.Context) (githost.Visibility, error) {
	if v.fail.Load() {
		return 0, errBoomVis
	}
	return v.movingHost.Visibility(ctx)
}

type boomErr string

func (b boomErr) Error() string { return string(b) }

const errBoomVis = boomErr("host said no")

func TestFailedVisibilityReadRefusesOneStartAndDoesNotLatch(t *testing.T) {
	w := newCW(t, cwOpts{stub: true, factoryEx: "  lockTickets: false\n"})
	w.ready()
	vh := &visHost{movingHost: w.moving}
	w.useHost(vh)
	b := w.runBG("--repo", "demo/demo")
	b.out.waitFor(t, "Running on")
	vh.fail.Store(true)
	w.ticket()
	b.out.waitFor(t, "could not be read")
	if strings.Contains(b.out.String(), "changed") {
		t.Errorf("a failed read was called a change:\n%s", b.out.String())
	}
	vh.fail.Store(false)
	// The next good read starts the work again.
	for i := 0; i < 2000 && len(w.prs(t)) == 0; i++ {
		time.Sleep(25 * time.Millisecond)
	}
	w.sig <- os.Interrupt
	if c := b.wait(t); c != 0 {
		t.Fatalf("code %d\n%s", c, b.out.String())
	}
	if len(w.prs(t)) != 1 {
		t.Fatalf("no work after the read came back\n%s", b.out.String())
	}
	if strings.Contains(b.out.String(), "changed since oxf started") {
		t.Errorf("latched:\n%s", b.out.String())
	}
}

func TestFailedVisibilityReadMakesOnceNotClean(t *testing.T) {
	w := newCW(t, cwOpts{stub: true, factoryEx: "  lockTickets: false\n"})
	w.ready()
	w.ticket()
	vh := &visHost{movingHost: w.moving}
	w.useHost(vh)
	w.fetcher.onFetch = func() {
		w.fetches++
		if w.fetches > 1 {
			vh.fail.Store(true)
		}
	}
	w.fetches = 0
	r := w.runCmd("--repo", "demo/demo", "--once")
	if r.code != 1 || !strings.Contains(r.out, "could not be read") || !strings.Contains(lastLine(r.out), "not clean") || !strings.Contains(lastLine(r.out), "read") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	if w.startedRuns(t) != 0 {
		t.Error("a run started")
	}
}

// Point 3.

func TestInitDoesNotTouchTheDiskBeforeTheYesAndRunNeverMakesFiles(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.env.StdinTerminal = func() bool { return true }
	w.env.Stdin = strings.NewReader("no\n")
	if r := w.initCmd("--repo", "demo/demo"); r.code != 1 {
		t.Fatal(r.all())
	}
	w.assertNothingStored(t)
	// A run on a directory that no init has set up makes nothing either.
	wantRefusal(t, w.runCmd("--repo", "demo/demo", "--once"), 1, "oxf init --repo demo/demo")
	w.assertNothingStored(t)
	// And the yes makes the files.
	w.ready()
	for _, name := range []string{"oxf.db", "factory.git", repositoryFile} {
		if _, err := os.Stat(filepath.Join(w.data, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A temporary mirror made for the reads is gone.
	tmp, _ := os.ReadDir(os.Getenv("TMPDIR"))
	for _, e := range tmp {
		if strings.HasPrefix(e.Name(), "oxf-init-") {
			t.Errorf("left in the temporary directory: %s", e.Name())
		}
	}
}

func TestInitRefusesToBindADirectoryWithAMirrorOfUnknownOrigin(t *testing.T) {
	w := newCW(t, cwOpts{})
	_ = w.runCmd("--repo", "demo/demo", "--once") // makes the data directory
	if err := repo.Init(filepath.Join(w.data, "factory.git")); err != nil {
		t.Fatal(err)
	}
	r := w.initCmd("--repo", "demo/demo", "--yes")
	wantRefusal(t, r, 1, "not tied to a repository")
	if _, err := os.Stat(filepath.Join(w.data, repositoryFile)); err == nil {
		t.Error("bound")
	}
}

// Point 4.

func TestPanicTraceIsWrittenWhileTheLocksAreHeld(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	ch := &countingHost{movingHost: w.moving, panicAt: 1}
	w.useHost(ch)
	var heldDuring atomic.Bool
	w.env.OnPanic = func() {
		if _, err := w.env.openMachine(); err != nil {
			heldDuring.Store(true)
		}
	}
	r := w.runCmd("--repo", "demo/demo", "--once")
	if r.code != 1 || !heldDuring.Load() {
		t.Fatalf("code %d, locks held while the trace was written: %v\n%s", r.code, heldDuring.Load(), r.all())
	}
	lockIsFree(t, w)
}

func TestPanicTextWithAControlByteInsideATokenIsNotWritten(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	ch := &countingHost{movingHost: w.moving, panicAt: 1, panicText: "boom " + cmdToken[:12] + "\x1b" + cmdToken[12:]}
	w.useHost(ch)
	r := w.runCmd("--repo", "demo/demo", "--once")
	b, err := os.ReadFile(filepath.Join(w.data, "panic.txt"))
	if r.code != 1 || err != nil {
		t.Fatalf("%d %v", r.code, err)
	}
	if strings.Contains(string(b), cmdToken[:12]) || strings.ContainsRune(string(b), 0x1b) {
		t.Errorf("the trace holds the token or a control byte: %q", b)
	}
}

func TestPanicInTheSignalGoroutineIsHandledToo(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	sig := make(chan os.Signal, 2)
	w.env.Signals = sig
	w.env.Interval = time.Hour
	w.env.OnSignal = func() { panic("boom in the signal goroutine " + cmdToken) }
	b := w.runBG("--repo", "demo/demo")
	b.out.waitFor(t, "Running on")
	sig <- os.Interrupt
	c := b.wait(t)
	all := b.out.String() + b.err.String()
	if c != 1 || !strings.Contains(all, "unexpected internal error") || strings.Contains(all, "goroutine") || strings.Contains(all, cmdToken) {
		t.Fatalf("code %d\n%s", c, all)
	}
	tr, err := os.ReadFile(filepath.Join(w.data, "panic.txt"))
	if err != nil || strings.Contains(string(tr), cmdToken) || !strings.Contains(string(tr), "signal goroutine") {
		t.Fatalf("trace: %v %q", err, tr)
	}
	lockIsFree(t, w)
}

// Point 5.

func TestPanicInsideTheGateDuringACycleStartsNothing(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	// The visibility reads: the start checks (1), Recover (2), then the gate (3).
	ch := &countingHost{movingHost: w.moving, panicAt: 3}
	w.useHost(ch)
	r := w.runCmd("--repo", "demo/demo", "--once")
	if r.code != 1 || !strings.Contains(r.out, "A start check failed unexpectedly") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	if strings.Contains(r.all(), cmdToken) || strings.Contains(r.all(), "goroutine") {
		t.Error("the panic text reached the terminal")
	}
	if w.startedRuns(t) != 0 || len(w.prs(t)) != 0 {
		t.Error("a run started")
	}
}
