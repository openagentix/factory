package main

import (
	"context"
	"fmt"
	"github.com/openagentix/factory/internal/engine"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/runner"
)

// gatedRunner holds each start until release is closed or the context ends,
// as a run that is working does.
type gatedRunner struct {
	inner   runner.Runner
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedRunner) Start(ctx context.Context, spec runner.Spec) (runner.Handle, error) {
	g.once.Do(func() { close(g.started) })
	select {
	case <-g.release:
		return g.inner.Start(ctx, spec)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func gated(w *cw) (*gatedRunner, chan os.Signal) {
	g := &gatedRunner{inner: runner.NewLocal(), started: make(chan struct{}), release: make(chan struct{})}
	sig := make(chan os.Signal, 2)
	w.env.Runner, w.env.Signals = g, sig
	return g, sig
}

func background(w *cw, args ...string) chan result {
	ch := make(chan result, 1)
	go func() { ch <- w.runCmd(args...) }()
	return ch
}

func waitStarted(t *testing.T, g *gatedRunner) {
	t.Helper()
	select {
	case <-g.started:
	case <-time.After(generous):
		t.Fatal("the run never started")
	}
}

func TestFirstSignalStopsNewWorkAndLetsTheRunEnd(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	g, sig := gated(w)
	done := background(w, "--repo", "demo/demo")
	waitStarted(t, g)
	sig <- os.Interrupt
	// The run in flight is not cut off: it goes on to its end.
	close(g.release)
	var r result
	select {
	case r = <-done:
	case <-time.After(generous):
		t.Fatal("the command did not stop")
	}
	if r.code != 0 || !strings.Contains(r.out, "Stopping. Nothing new starts.") || !strings.Contains(r.out, "Stopped.") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	// The stage in flight ended and was recorded. The stop flag then holds the
	// publish steps back, so the run waits in publishing and is not cut off.
	if !strings.Contains(r.out, "did its work") || strings.Contains(r.all(), "cut off") || len(w.prs(t)) != 0 {
		t.Errorf("the run in flight was not left recorded:\n%s", r.out)
	}
	// The next start resumes it and finishes it.
	w.env.Runner, w.env.Signals = nil, make(chan os.Signal)
	r2 := w.runCmd("--repo", "demo/demo", "--once")
	if r2.code != 0 || !strings.Contains(r2.out, "was in verify or publish at the last stop. It goes on now.") || len(w.prs(t)) != 1 {
		t.Fatalf("%d\n%s", r2.code, r2.all())
	}
}

func TestSecondSignalEndsAtOnce(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	g, sig := gated(w)
	done := background(w, "--repo", "demo/demo")
	waitStarted(t, g)
	sig <- os.Interrupt
	sig <- os.Interrupt
	var r result
	select {
	case r = <-done:
	case <-time.After(generous):
		t.Fatal("the command did not stop")
	}
	if r.code != 1 || !strings.Contains(r.out, "Stopped at once") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	if len(w.prs(t)) != 0 {
		t.Error("a pull request was opened after the second signal")
	}
	// The locks are free again.
	m, err := w.env.openMachine()
	if err != nil {
		t.Fatalf("the locks were not released: %v", err)
	}
	m.Close()
}

func TestOnceDoesNotExitWhileItsRunIsWorking(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	g, _ := gated(w)
	done := background(w, "--repo", "demo/demo", "--once")
	waitStarted(t, g)
	select {
	case r := <-done:
		t.Fatalf("it exited while the run was working: %d\n%s", r.code, r.all())
	case <-time.After(500 * time.Millisecond):
	}
	close(g.release)
	select {
	case r := <-done:
		if r.code != 0 || len(w.prs(t)) != 1 {
			t.Fatalf("%d\n%s", r.code, r.all())
		}
	case <-time.After(generous):
		t.Fatal("it never ended")
	}
}

func TestOnceGoesOnWhileARunWaitsToPublish(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	w.ticket()
	// The pull request step fails once, on the host's side.
	w.host.FailNext("OpenPullRequest", false)
	r := w.runCmd("--repo", "demo/demo", "--once")
	// The host failed once, so the exit is not clean. The run still ends.
	if r.code != 1 || !strings.Contains(lastLine(r.out), "not clean") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	if len(w.prs(t)) != 1 {
		t.Fatalf("the run was left unfinished:\n%s", r.all())
	}
	if !strings.Contains(r.out, "waits to go on") {
		t.Errorf("the wait was not said:\n%s", r.out)
	}
}

func TestSurvivorIsReportedInPlainWords(t *testing.T) {
	var out strings.Builder
	say := func(f string, a ...any) { out.WriteString(strings.TrimSpace(sprintf(f, a...)) + "\n") }
	printRecover(say, recoverReport("r_1"), "/data")
	for _, want := range []string{"never ends a process itself", "/data/procs/r_1.json", "delete"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q: %s", want, out.String())
		}
	}
}

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

func recoverReport(id string) engine.RecoverReport {
	return engine.RecoverReport{Survivors: []string{id}}
}
