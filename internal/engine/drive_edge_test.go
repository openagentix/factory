package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

// On ANY error from Claim the driver releases. The claim that was written
// before the answer was lost is then released, and a later cycle goes on with
// the same row.
func TestDriveClaimErrorReleases(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	w.e.h.FailNext("Claim", true) // the marker is written, the answer is lost
	d := w.driver("")
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeNotDone || len(w.fake.Started()) != 0 {
		t.Fatalf("report %+v failures %v", rep.Started, rep.Failures)
	}
	if c, rel := w.claims(n); c != 1 || rel != 1 || w.liveClaims(n) != 0 {
		t.Fatalf("claims %d releases %d live %d", c, rel, w.liveClaims(n))
	}
	runs := w.runsOf(n)
	if len(runs) != 1 || runs[0].Phase != api.PhaseQueued || runs[0].Claim != nil {
		t.Fatalf("runs %+v", runs)
	}
	rep = w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying || rep.Started.Run != runs[0].ID {
		t.Fatalf("report %+v %v", rep.Started, rep.Failures)
	}
	if w.liveClaims(n) != 1 {
		t.Fatalf("live %d", w.liveClaims(n))
	}
}

type keyBusyStore struct {
	store.Store
	busy bool
}

func (s *keyBusyStore) CreateRun(ctx context.Context, r *api.Run) error {
	if s.busy {
		return store.ErrKeyBusy
	}
	return s.Store.CreateRun(ctx, r)
}

// A busy key stops the start before any claim.
func TestDriveKeyBusyStopsBeforeTheClaim(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	d := w.driver("")
	d.cfg.Store = &keyBusyStore{Store: w.e.s, busy: true}
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeKeyBusy || len(w.fake.Started()) != 0 {
		t.Fatalf("report %+v", rep.Started)
	}
	if c, rel := w.claims(n); c != 0 || rel != 0 {
		t.Fatalf("claims %d %d", c, rel)
	}
}

// The first signal: the run in flight finishes its stage and is recorded. The
// next cycle starts nothing.
func TestDriveStopLetsTheRunInFlightFinish(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	var d *Driver
	d = w.driverWithHook(func(step string) {
		if step == "start.runner_started" {
			d.Stop()
		}
	})
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v", rep.Started)
	}
	if r := w.runsOf(n)[0]; r.Phase != api.PhaseVerifying {
		t.Fatalf("run %+v", r)
	}
	if _, err := d.Cycle(context.Background()); err != ErrStopped {
		t.Fatalf("got %v", err)
	}
}

// This build reports the actions of the next piece. It carries none out.
func TestDriveReportsWhatItDoesNotCarryOut(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	for i, id := range []string{"r_00000000000000000000000fa1", "r_00000000000000000000000fa2", "r_00000000000000000000000fa3"} {
		r := w.runOf(n, id, api.PhaseWorking)
		r.Attempt = i + 1
		fin := r.CreatedAt.Add(time.Minute)
		r.Phase, r.EndReason, r.FinishedAt = api.PhaseFailed, "check_failed", &fin
		if err := w.e.s.UpdateRun(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	rep := w.cycle(w.driver(""))
	found := false
	for _, s := range rep.NotCarriedOut {
		found = found || strings.HasPrefix(s, "mark_needs_human:")
	}
	if !found || rep.Started != nil {
		t.Fatalf("report %+v", rep)
	}
	cs, _ := w.e.h.ListComments(context.Background(), n, time.Time{})
	for _, c := range cs {
		if c.Claim == nil && c.Release == nil {
			t.Fatalf("this build posts nothing but claim and release markers: %q", c.Body)
		}
	}
	if is, _ := w.e.h.GetIssue(context.Background(), n); containsLabel(is.Labels, githost.LabelNeedsHuman) {
		t.Fatal("the label is the next piece's work")
	}
}

func containsLabel(labels []string, name string) bool {
	for _, l := range labels {
		if l == name {
			return true
		}
	}
	return false
}

func TestNewDriverNeedsEveryPart(t *testing.T) {
	w := newDriveWorld(t)
	good := w.driver("").cfg
	for name, mod := range map[string]func(*DriverConfig){
		"filter": func(c *DriverConfig) { c.Filter = nil },
		"store":  func(c *DriverConfig) { c.Store = nil },
		"host":   func(c *DriverConfig) { c.Host = nil },
		"runner": func(c *DriverConfig) { c.Runner = nil },
		"repo":   func(c *DriverConfig) { c.Repo = nil },
		"author": func(c *DriverConfig) { c.Author.Email = "" },
		"data":   func(c *DriverConfig) { c.DataDir = "" },
	} {
		c := good
		mod(&c)
		if _, err := NewDriver(c); err == nil {
			t.Errorf("a driver with no %s", name)
		}
	}
}

func TestDriveLogLinesAreRedacted(t *testing.T) {
	w := newDriveWorld(t)
	d := w.driver("")
	d.logf("an error with %s inside", driveToken)
	if strings.Contains(w.logs.all(), driveToken) || !strings.Contains(w.logs.all(), "[redacted]") {
		t.Fatalf("log %q", w.logs.all())
	}
}

// The version call runs the program with the short environment, a cap on the
// output and a timeout.
func TestReadProgramVersionIsBounded(t *testing.T) {
	dir := t.TempDir()
	mk := func(name, body string) string {
		p := dir + "/" + name
		if err := writeScript(p, body); err != nil {
			t.Fatal(err)
		}
		return p
	}
	envv := []string{"PATH=/usr/bin:/bin", "GITHUB_TOKEN=" + driveToken, "FOO=" + driveToken}
	got, err := readProgramVersion(context.Background(), mk("env", "#!/bin/sh\nenv\n"), envv)
	if err != nil || strings.Contains(got, driveToken) || !strings.Contains(got, "PATH=") {
		t.Fatalf("env: %q %v", got, err)
	}
	got, err = readProgramVersion(context.Background(), mk("flood", "#!/bin/sh\nhead -c 5000000 /dev/zero | tr '\\0' a\n"), envv)
	if err != nil || len(got) > versionMaxBytes {
		t.Fatalf("flood: %d %v", len(got), err)
	}
	if _, err := cleanVersion(got); err == nil {
		t.Fatal("a flood is not a version")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := readProgramVersion(ctx, mk("hang", "#!/bin/sh\nsleep 30\n"), envv); err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("hang: %v after %v", err, time.Since(start))
	}
	if _, err := readProgramVersion(context.Background(), mk("fail", "#!/bin/sh\necho 1.0\nexit 3\n"), envv); err == nil {
		t.Fatal("a failing program has no version")
	}
}

func TestCleanVersion(t *testing.T) {
	for in, want := range map[string]string{"1.2.3\n": "1.2.3", "  codex-cli 0.5.0 \n\nbanner": "codex-cli 0.5.0", "2.0.1 (Claude Code)": "2.0.1 (Claude Code)"} {
		if got, err := cleanVersion(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", " \n ", "café", "a\x00b", "a\x1bb", strings.Repeat("x", 65)} {
		if _, err := cleanVersion(in); err == nil {
			t.Errorf("%q passed", in)
		}
	}
}
