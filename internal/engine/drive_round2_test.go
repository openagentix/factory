package engine

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
)

// runName makes a run-directory name of the shape the runner makes: 48 hex digits.
func runName(i int) string { return hex.EncodeToString([]byte(fmt.Sprintf("%024d", i))) }

// makeRunDir makes a run directory as the runner does, with a read-only in
// directory, and a canary file inside.
func makeRunDir(t *testing.T, data, name, run string) string {
	t.Helper()
	dir := filepath.Join(data, "runs", name)
	for _, sub := range []string{"workspace", "in", "out", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "in", "trigger.json"), []byte(`{"run":"`+run+`"}`), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workspace", "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "in"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	return dir
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// deadPid is the id of a process that has ended.
func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// A record names a directory by NAME only. No record can make Recover remove
// anything but one directory of the runs folder that belongs to a run of the
// store whose work stage is over.
func TestRecoverRemovesOnlyANamedRunDirectoryOfAnEndedRun(t *testing.T) {
	w := newDriveWorld(t)
	n := w.ticket("alice")
	d := w.driver("")
	runs := filepath.Join(w.data, "runs")
	if err := os.MkdirAll(runs, 0o700); err != nil {
		t.Fatal(err)
	}
	canaryData := filepath.Join(w.data, "canary.txt")
	outside := t.TempDir()
	canaryOut := filepath.Join(outside, "canary.txt")
	for _, p := range []string{canaryData, canaryOut} {
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dead := deadPid(t)
	rec := func(i int, name string) procRecord {
		return procRecord{Run: fmt.Sprintf("r_00000000000000000000000rd%02d", i), Pid: dead, Pgid: dead, Ident: "x", Name: name}
	}
	// The one record that may remove something.
	good := rec(1, runName(1))
	goodDir := makeRunDir(t, w.data, good.Name, good.Run)
	w.runOf(n, good.Run, api.PhaseWorking)
	// Records that must remove nothing. Each has an ended run, so only the
	// rules about the name stand in the way.
	var bad []procRecord
	for i, name := range []string{"..", ".", outside, "../" + filepath.Base(w.data), runName(2) + "/../.."} {
		r := rec(10+i, name)
		w.runOf(n, r.Run, api.PhaseWorking)
		bad = append(bad, r)
	}
	// A name that is a link to a directory outside the runs folder.
	linkName := runName(3)
	if err := os.Symlink(outside, filepath.Join(runs, linkName)); err != nil {
		t.Fatal(err)
	}
	r := rec(20, linkName)
	w.runOf(n, r.Run, api.PhaseWorking)
	bad = append(bad, r)
	// A run id that the store does not know, with the name of a real directory.
	other := makeRunDir(t, w.data, runName(4), "r_unknown")
	unknown := rec(30, runName(4))
	bad = append(bad, unknown)
	// A directory of a run that is still working: it is not touched.
	liveName := runName(5)
	liveDir := makeRunDir(t, w.data, liveName, "r_live")
	live := rec(40, liveName)
	bad = append(bad, live)

	for _, r := range append([]procRecord{good}, bad...) {
		writeRecord(t, d, r)
	}
	// The live run: working before and after (a held block keeps it working).
	d.cfg.ProcIdentity = func(int) (string, error) { return "", context.DeadlineExceeded }
	// Keep the run of "live" in the working phase by blocking it: its process is alive.
	livePid := bystander(t)
	live.Pid, live.Pgid = livePid, livePid
	writeRecord(t, d, live)
	w.runOf(n, live.Run, api.PhaseWorking)

	rep, err := d.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.RemovedRunDirs != 1 || exists(goodDir) {
		t.Fatalf("recover %+v, the directory of the ended run must go", rep)
	}
	for _, p := range []string{canaryData, canaryOut, filepath.Join(other, "workspace", "file"), filepath.Join(liveDir, "workspace", "file"),
		filepath.Join(runs, linkName)} {
		if !exists(p) {
			t.Fatalf("%s was removed", p)
		}
	}
	if !exists(w.data) || !exists(runs) {
		t.Fatal("the data directory or the runs folder was removed")
	}
	if fi, _ := os.Lstat(filepath.Join(runs, linkName)); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was changed")
	}
	for _, r := range append(bad[:len(bad)-1:len(bad)-1], good) {
		if exists(d.procPath(r.Run)) {
			t.Errorf("the record of %s is still there", r.Run)
		}
	}
}

// A script that sleeps in the background and waits: the leader stays the shell
// that runs the script, so its program is the shell and its arguments name the
// script.
func scriptProgram(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nsleep 300 &\nwait\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func start(t *testing.T, dir, prog string, args ...string) int {
	t.Helper()
	cmd := exec.Command(prog, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	go cmd.Wait()
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	return pid
}

// forgery sets up a working run with a run directory, a driver whose harness
// program is a script, and returns what a record needs.
type forgery struct {
	w      *driveWorld
	d      *Driver
	run    string
	name   string
	ws     string
	prog   string
	ticket int
}

func newForgery(t *testing.T, phase api.Phase) *forgery {
	t.Helper()
	w := newDriveWorld(t)
	f := &forgery{w: w, ticket: w.readyTicket(), run: "r_0000000000000000000000frg1", name: runName(7), prog: scriptProgram(t)}
	f.ws = filepath.Join(makeRunDir(t, w.data, f.name, f.run), "workspace")
	w.programs = map[string]string{"claude-code": f.prog}
	f.d = w.driver("")
	row := w.runOf(f.ticket, f.run, api.PhaseWorking)
	task, err := api.ParseTask([]byte(taskYAML(false)))
	if err != nil {
		t.Fatal(err)
	}
	row.Input.Task = task
	if phase != api.PhaseWorking {
		fin := row.CreatedAt.Add(time.Minute)
		row.Phase, row.EndReason, row.FinishedAt = api.PhaseFailed, "check_failed", &fin
	}
	if err := w.e.s.UpdateRun(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *forgery) record(t *testing.T, pid int) {
	t.Helper()
	ident, err := processIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}
	writeRecord(t, f.d, procRecord{Run: f.run, Pid: pid, Pgid: pid, Ident: ident, Name: f.name})
}

// A forged record never leads to a signal. The process stays alive, and starts
// wait while it lives and its identity matches, whatever else the record says.
func TestRecoverNeverSignalsAForgedRecordsProcess(t *testing.T) {
	cases := []struct {
		name string
		proc func(t *testing.T, f *forgery) int
	}{
		{"a bystander, with the right identity", func(t *testing.T, f *forgery) int {
			return start(t, "", "/bin/sleep", "300")
		}},
		{"a bystander in the directory of the run", func(t *testing.T, f *forgery) int {
			return start(t, f.ws, "/bin/sleep", "300")
		}},
		{"the harness program in another directory", func(t *testing.T, f *forgery) int {
			return start(t, t.TempDir(), f.prog)
		}},
		{"a workspace that is a link to the bystander's own directory", func(t *testing.T, f *forgery) int {
			home := t.TempDir() // where the owner's own session works
			if err := os.RemoveAll(f.ws); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(home, f.ws); err != nil {
				t.Fatal(err)
			}
			return start(t, home, "/bin/sleep", "300")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newForgery(t, api.PhaseWorking)
			pid := tc.proc(t, f)
			f.record(t, pid)
			rep, err := f.d.Recover(context.Background())
			if err != nil || len(rep.Survivors) != 1 {
				t.Fatalf("recover %+v %v", rep, err)
			}
			time.Sleep(300 * time.Millisecond)
			if !alive(pid) {
				t.Fatal("a process was signalled after a restart")
			}
			cr := f.w.cycle(f.d)
			if cr.Started == nil || cr.Started.Outcome != OutcomeHeld || len(f.w.fake.Started()) != 0 {
				t.Fatalf("starts must wait: %+v", cr.Started)
			}
			held := heldRows(f.w.runsOf(f.ticket))
			if len(held) != 1 || held[0].HeldReason != api.HeldMachineBusy {
				t.Fatalf("held %+v", held)
			}
			// The way out: delete the record.
			if err := os.Remove(f.d.procPath(f.run)); err != nil {
				t.Fatal(err)
			}
			if cr = f.w.cycle(f.d); cr.Started == nil || cr.Started.Outcome != OutcomeVerifying {
				t.Fatalf("after the record was deleted: %+v", cr.Started)
			}
		})
	}
}

// A record for a run that was not working is ignored and removed. Nothing is
// held, and nothing is signalled.
func TestRecoverIgnoresARecordOfARunThatWasNotWorking(t *testing.T) {
	f := newForgery(t, api.PhaseFailed)
	pid := start(t, f.ws, "/bin/sleep", "300")
	f.record(t, pid)
	rep, err := f.d.Recover(context.Background())
	if err != nil || len(rep.Survivors) != 0 {
		t.Fatalf("recover %+v %v", rep, err)
	}
	if !alive(pid) || exists(f.d.procPath(f.run)) {
		t.Fatalf("alive %v, record present %v", alive(pid), exists(f.d.procPath(f.run)))
	}
	if cr := f.w.cycle(f.d); cr.Started == nil || cr.Started.Outcome != OutcomeVerifying {
		t.Fatalf("nothing is held: %+v", cr.Started)
	}
}

// The records of this very process and of its parent never lead to a signal.
func TestRecoverNeverSignalsItsOwnProcessOrItsParent(t *testing.T) {
	f := newForgery(t, api.PhaseWorking)
	for i, pid := range []int{os.Getpid(), os.Getppid()} {
		run := fmt.Sprintf("r_0000000000000000000000own%d", i)
		ident, _ := processIdentity(pid)
		writeRecord(t, f.d, procRecord{Run: run, Pid: pid, Pgid: pid, Ident: ident, Name: runName(8)})
	}
	rep, err := f.d.Recover(context.Background())
	if err != nil || len(rep.Survivors) != 0 {
		t.Fatalf("recover %+v %v", rep, err)
	}
}

// The procs folder is made 0700. A link in its place is refused, and the
// records behind it are not read.
func TestRecoverRefusesALinkedProcsDirectory(t *testing.T) {
	f := newForgery(t, api.PhaseWorking)
	other := t.TempDir()
	pid := start(t, f.ws, f.prog)
	time.Sleep(300 * time.Millisecond)
	ident, _ := processIdentity(pid)
	b := fmt.Sprintf(`{"run":%q,"pid":%d,"pgid":%d,"ident":%q,"name":%q}`, f.run, pid, pid, ident, f.name)
	if err := os.WriteFile(filepath.Join(other, f.run+".json"), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(f.w.data, "procs")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if !alive(pid) {
		t.Fatal("a record behind a link was honoured")
	}
	if err := f.d.writeProc(f.run, runnerInfo(pid)); err == nil {
		t.Fatal("nothing may be written through a link")
	}
	os.Remove(filepath.Join(f.w.data, "procs"))
	if err := f.d.writeProc(f.run, runnerInfo(pid)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(f.w.data, "procs"))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("procs %v %v", fi, err)
	}
}

// A queued or held row with no claim id gets a release only when a read of the
// ticket's comments shows a live claim of this machine and run.
func TestRecoverPostsNothingForARowThatNeverClaimed(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.e.setLevel(0)
	w.cycle(w.driver("")) // one held row
	comments := func() int {
		cs, _ := w.e.h.ListComments(context.Background(), n, time.Time{})
		return len(cs)
	}
	before := comments()
	for i := 0; i < 3; i++ {
		d := w.driver("")
		if _, err := d.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if comments() != before {
		t.Fatalf("restarts posted %d comments on a ticket that never had a claim", comments()-before)
	}
}

func TestRecoverReleasesAnOrphanClaimExactlyOnce(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	w.crashCycle(w.driver("start.claim_posted"), "start.claim_posted")
	var last RecoverReport
	for i := 0; i < 3; i++ {
		d := w.driver("")
		var err error
		if last, err = d.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if _, rel := w.claims(n); rel != 1 || w.liveClaims(n) != 0 {
		t.Fatalf("releases %d live %d", rel, w.liveClaims(n))
	}
	_ = last
}

func TestRecoverPostsNothingWhenTheCommentsCannotBeRead(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	w.crashCycle(w.driver("start.claim_posted"), "start.claim_posted")
	w.host = newFlaky(w.e.h, "ListComments", errBoom)
	d := w.driver("")
	rep, err := d.Recover(context.Background())
	if err != nil || rep.OrphanReadFailed != 1 || rep.OrphanReleases != 0 {
		t.Fatalf("recover %+v %v", rep, err)
	}
	if _, rel := w.claims(n); rel != 0 {
		t.Fatalf("releases %d", rel)
	}
	noSecrets(t, rep)
}

// The head moves every cycle, so each cancel has other facts. The ticket still
// backs off: at most three claim and release pairs in ten cycles.
func TestDriveBackoffWhateverTheReasonOrTheBase(t *testing.T) {
	w := newDriveWorld(t)
	mh := &movingHost{Fake: w.e.h}
	w.host = mh
	cur := w.e.c2
	fetch := &switchingFetcher{fakeFetcher: w.e.fetcher}
	fetch.commit = &cur
	w.fetcher = fetch
	n := w.readyTicket()
	w.succeeds()
	d := w.driverWithHook(func(s string) {
		if s == "start.claim_stored" {
			// The head moves after the claim, and the next gather sees it.
			next := w.e.c1
			if cur == w.e.c1 {
				next = w.e.c2
			}
			cur = next
			mh.move(next)
		}
	})
	w.recover(d)
	for i := 0; i < 10; i++ {
		if _, err := d.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if c, r := w.claims(n); c > 3 || r > 3 {
		t.Fatalf("claims %d releases %d in ten cycles", c, r)
	}
	if c, _ := w.claims(n); c < 3 {
		t.Fatalf("the test did not reach the cancels: %d claims", c)
	}
}

var _ = githost.LabelReady
var _ = strings.TrimSpace

// A ticket that waits after repeated cancels is taken out of the cycle, so a
// healthy ticket behind it starts. The cycle names the waiting ticket and the
// cycles it has left.
func TestDriveWaitingTicketDoesNotBlockOthers(t *testing.T) {
	w := newDriveWorld(t)
	a := w.readyTicket()
	b := w.readyTicket()
	w.succeeds()
	d := w.driver("")
	w.recover(d)
	d.mu.Lock()
	d.cancels[a] = &cancelRecord{n: 3, skip: 5}
	d.mu.Unlock()
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Ticket != b || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v held %+v", rep.Started, rep.Held)
	}
	if len(rep.Waiting) != 1 || rep.Waiting[0].Ticket != a || rep.Waiting[0].CyclesLeft != 4 {
		t.Fatalf("waiting %+v", rep.Waiting)
	}
	if len(w.runsOf(a)) != 0 {
		t.Fatalf("a waiting ticket gets no new row: %+v", w.runsOf(a))
	}
	if c, r := w.claims(a); c != 0 || r != 0 {
		t.Fatalf("claims %d %d", c, r)
	}
}
