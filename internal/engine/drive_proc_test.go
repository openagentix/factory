package engine

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/settings"
	"github.com/openagentix/factory/internal/store/sqlite"
)

// sleepingClaude is a program that acts as claude and then sleeps. It writes
// its process id to pidFile first.
func sleepingClaude(t *testing.T, path, pidFile string) {
	t.Helper()
	script := "#!/bin/sh\ncase \"$1\" in --version) echo \"sleepy 1.0\"; exit 0;; esac\ncat > /dev/null\necho $$ > \"" + pidFile + ".tmp\"\nmv \"" + pidFile + ".tmp\" \"" + pidFile + "\"\nsleep 300 &\nwait\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func alive(pid int) bool { return runner.ProcessAlive(pid) }

func waitFor(t *testing.T, what string, limit time.Duration, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestDriveChildCycle is not a test of its own. The kill test starts it as a
// child process: it runs a real cycle with the local runner and an agent that
// sleeps, and the parent kills it hard.
func TestDriveChildCycle(t *testing.T) {
	dir := os.Getenv("OXF_DRIVE_CHILD_DIR")
	if dir == "" {
		t.Skip("helper of the kill test")
	}
	w := newDriveWorld(t)
	w.data = filepath.Join(dir, "data")
	prog := filepath.Join(dir, "claude")
	sleepingClaude(t, prog, filepath.Join(dir, "agent.pid"))
	set, err := harness.Adapters([]settings.Harness{{Name: "claude-code", Path: prog}}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	w.harnesses, w.programs, w.runner, w.version = set, map[string]string{"claude-code": prog}, runner.NewLocal(), nil
	w.readyTicket()
	db, _ := storePaths.Load(w.e.s)
	if err := os.WriteFile(filepath.Join(dir, "db.path"), []byte(db.(string)), 0o600); err != nil {
		t.Fatal(err)
	}
	d := w.driver("")
	w.recover(d)
	d.Cycle(context.Background()) // blocks in Wait until the parent kills this process
}

// recoveryDriver is a new driver, as a restarted factory would make it, on the
// data directory and the store file of the killed process.
func recoveryDriver(t *testing.T, dir string, mod func(*DriverConfig)) (*Driver, *logSink) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "db.path"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(context.Background(), string(b))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rdir := filepath.Join(t.TempDir(), "factory.git")
	if err := repo.Init(rdir); err != nil {
		t.Fatal(err)
	}
	r, err := repo.Open(rdir)
	if err != nil {
		t.Fatal(err)
	}
	set, err := harness.Adapters([]settings.Harness{{Name: "claude-code", Path: "/a/claude"}}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	w := newDriveWorld(t)
	logs := &logSink{}
	cfg := DriverConfig{
		Repository: "demo/demo", Store: st, Host: githost.NewFake(githost.DemoFixture(), time.Now), Repo: r,
		Fetcher: fakeFetcher{}, Harnesses: set, Programs: map[string]string{"claude-code": filepath.Join(dir, "claude")}, MachineID: "alice-laptop", Runner: &runner.Fake{},
		DataDir: filepath.Join(dir, "data"), Author: repo.Author{Name: "Factory Bot", Email: "factory@example.invalid"},
		Filter: w.filter, Log: logs.add, TempRoot: t.TempDir(),
	}
	if mod != nil {
		mod(&cfg)
	}
	d, err := NewDriver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d, logs
}

func startChild(t *testing.T) (dir string, agent int) {
	t.Helper()
	dir = t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDriveChildCycle$")
	cmd.Env = append(os.Environ(), "OXF_DRIVE_CHILD_DIR="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	// The run directory has a read-only in directory. Make it removable.
	t.Cleanup(func() {
		filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	var pid int
	waitFor(t, "the agent to start", 120*time.Second, func() bool {
		b, err := os.ReadFile(filepath.Join(dir, "agent.pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil && pid > 1
	})
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	// The record is in the data directory, 0600, and names this process.
	fi, err := os.Stat(filepath.Join(dir, "data", "procs"))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("procs dir %v %v", fi, err)
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "data", "procs"))
	if len(ents) != 1 {
		t.Fatalf("records %v", ents)
	}
	info, _ := os.Stat(filepath.Join(dir, "data", "procs", ents[0].Name()))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %v", info.Mode())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	return dir, pid
}

// The factory is killed hard while an agent runs. The factory never signals a
// process after a restart. The run is cut off, its directory is kept, and new
// starts wait while the survivor lives. The person ends it, or deletes the
// record file.
func TestRecoverDoesNotSignalASurvivorAndHoldsStarts(t *testing.T) {
	dir, pid := startChild(t)
	if !alive(pid) {
		t.Fatal("setup: the agent must outlive the factory")
	}
	d, logs := recoveryDriver(t, dir, nil)
	rec, err := d.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Survivors) != 1 || len(rec.CutOff) != 1 || rec.RemovedRunDirs != 0 {
		t.Fatalf("recover %+v", rec)
	}
	time.Sleep(500 * time.Millisecond)
	if !alive(pid) {
		t.Fatal("the factory signalled a process after a restart")
	}
	runs, _, _ := d.cfg.Store.ListRuns(context.Background(), storeFilter(0))
	if len(runs) != 1 || runs[0].EndReason != api.EndCutOff {
		t.Fatalf("runs %+v", runs)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "data", "runs")); len(ents) != 1 {
		t.Fatalf("the run directory must be kept: %v", ents)
	}
	recFile := d.procPath(runs[0].ID)
	if !exists(recFile) {
		t.Fatal("the record file must stay: it is the way out")
	}
	log := logs.all()
	for _, want := range []string{runs[0].ID, strconv.Itoa(pid), recFile, SurvivorSentence} {
		if !strings.Contains(log, want) {
			t.Fatalf("the log must name %q: %s", want, log)
		}
	}
	if !d.stillBlocked() {
		t.Fatal("starts must wait while the survivor lives")
	}
	// The person ends the process. The test started it and ends it by pid.
	syscall.Kill(-pid, syscall.SIGKILL)
	waitFor(t, "the survivor to end", 10*time.Second, func() bool { return !alive(pid) })
	if d.stillBlocked() {
		t.Fatal("starts must go on when the process is gone")
	}
}

// The way out by deleting the record file.
func TestRecoverSurvivorBlockEndsWhenTheRecordIsDeleted(t *testing.T) {
	dir, pid := startChild(t)
	d, _ := recoveryDriver(t, dir, nil)
	rec, err := d.Recover(context.Background())
	if err != nil || len(rec.Survivors) != 1 {
		t.Fatalf("recover %+v %v", rec, err)
	}
	if !d.stillBlocked() {
		t.Fatal("blocked")
	}
	if err := os.Remove(d.procPath(rec.Survivors[0])); err != nil {
		t.Fatal(err)
	}
	if d.stillBlocked() {
		t.Fatal("deleting the record is a way out")
	}
	if !alive(pid) {
		t.Fatal("nothing may be signalled")
	}
}

// When the agent is already gone, Recover removes the run directory and the
// record, unless the runner keeps failed runs.
func TestRecoverRemovesTheRunDirectoryOfAGoneAgent(t *testing.T) {
	for _, keep := range []bool{false, true} {
		dir, pid := startChild(t)
		t.Cleanup(func() {
			filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
				if err == nil && e.IsDir() {
					os.Chmod(p, 0o700)
				}
				return nil
			})
		})
		syscall.Kill(-pid, syscall.SIGKILL)
		waitFor(t, "the agent to end", 10*time.Second, func() bool { return !alive(pid) })
		d, _ := recoveryDriver(t, dir, func(c *DriverConfig) { c.KeepFailed = keep })
		rec, err := d.Recover(context.Background())
		if err != nil || len(rec.Survivors) != 0 || len(rec.CutOff) != 1 {
			t.Fatalf("keep=%v recover %+v %v", keep, rec, err)
		}
		ents, _ := os.ReadDir(filepath.Join(dir, "data", "runs"))
		if keep && (rec.RemovedRunDirs != 0 || len(ents) != 1) || !keep && (rec.RemovedRunDirs != 1 || len(ents) != 0) {
			t.Fatalf("keep=%v removed %d dirs left %v", keep, rec.RemovedRunDirs, ents)
		}
		if recs, _ := os.ReadDir(filepath.Join(dir, "data", "procs")); len(recs) != 0 {
			t.Fatalf("records left: %v", recs)
		}
	}
}

// bystander starts a process of its own group that the factory did not start.
func bystander(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "300")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	// Reap it when it ends, as init would for an orphan, so it is not a zombie.
	go cmd.Wait()
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	return pid
}

func writeRecord(t *testing.T, d *Driver, rec procRecord) {
	t.Helper()
	if err := os.MkdirAll(d.procsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(rec)
	if err := os.WriteFile(d.procPath(rec.Run), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A recorded process id that now names another process, with another start
// time, is not ours. It is left alone.
func TestRecoverLeavesABystanderAlone(t *testing.T) {
	w := newDriveWorld(t)
	d := w.driver("")
	pid := bystander(t)
	real, err := processIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}
	w.runOf(w.ticket("alice"), "r_0000000000000000000000byst", api.PhaseWorking)
	writeRecord(t, d, procRecord{Run: "r_0000000000000000000000byst", Pid: pid, Pgid: pid, Ident: real + "-other"})
	rec, err := d.Recover(context.Background())
	if err != nil || len(rec.Bystanders) != 1 || len(rec.Survivors) != 0 {
		t.Fatalf("recover %+v %v", rec, err)
	}
	time.Sleep(300 * time.Millisecond)
	if !alive(pid) {
		t.Fatal("a process that is not ours was signalled")
	}
	if _, err := os.Stat(d.procPath("r_0000000000000000000000byst")); err == nil {
		t.Fatal("the stale record must go")
	}
}

// When the identity cannot be read, nothing is signalled, and new starts wait
// with machine_busy until the process is gone.
func TestRecoverUnknownIdentityHoldsNewStarts(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	pid := bystander(t)
	d := w.driver("")
	d.cfg.ProcIdentity = func(int) (string, error) { return "", context.DeadlineExceeded }
	w.runOf(n, "r_0000000000000000000000unkn", api.PhaseWorking)
	writeRecord(t, d, procRecord{Run: "r_0000000000000000000000unkn", Pid: pid, Pgid: pid, Ident: "whatever"})
	rec, err := d.Recover(context.Background())
	if err != nil || len(rec.Survivors) != 1 {
		t.Fatalf("recover %+v %v", rec, err)
	}
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeHeld || len(w.fake.Started()) != 0 {
		t.Fatalf("report %+v", rep.Started)
	}
	held := heldRows(w.runsOf(n))
	if len(held) != 1 || held[0].HeldReason != api.HeldMachineBusy {
		t.Fatalf("held %+v", held)
	}
	time.Sleep(200 * time.Millisecond)
	if !alive(pid) {
		t.Fatal("an unproved process was signalled")
	}
	// The way out: the person removes the record, or the process ends.
	if err := os.Remove(d.procPath("r_0000000000000000000000unkn")); err != nil {
		t.Fatal(err)
	}
	rep = w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("after the record was removed: %+v", rep.Started)
	}
}

func TestRecoverUnknownIdentityEndsWhenTheProcessIsGone(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	cmd := exec.Command("/bin/sleep", "300")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	go cmd.Wait()
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	d := w.driver("")
	d.cfg.ProcIdentity = func(int) (string, error) { return "", context.DeadlineExceeded }
	w.runOf(n, "r_00000000000000000000000gone", api.PhaseWorking)
	writeRecord(t, d, procRecord{Run: "r_00000000000000000000000gone", Pid: pid, Pgid: pid, Ident: "x"})
	if rec, _ := d.Recover(context.Background()); len(rec.Survivors) != 1 {
		t.Fatalf("recover %+v", rec)
	}
	if rep := w.cycle(d); rep.Started == nil || rep.Started.Outcome != OutcomeHeld {
		t.Fatalf("report %+v", rep.Started)
	}
	syscall.Kill(-pid, syscall.SIGKILL)
	waitFor(t, "the process to end", 10*time.Second, func() bool { return !alive(pid) })
	if rep := w.cycle(d); rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v", rep.Started)
	}
}

// A record never names pid 1, a group that is not the leader's, or a link.
func TestRecoverIgnoresRecordsThatCouldReachOthers(t *testing.T) {
	w := newDriveWorld(t)
	d := w.driver("")
	pid := bystander(t)
	writeRecord(t, d, procRecord{Run: "r_0000000000000000000000one1", Pid: 1, Pgid: 1, Ident: "x"})
	writeRecord(t, d, procRecord{Run: "r_0000000000000000000000grp1", Pid: pid, Pgid: os.Getpid(), Ident: "x"})
	rec, err := d.Recover(context.Background())
	if err != nil || len(rec.Survivors) != 0 {
		t.Fatalf("recover %+v %v", rec, err)
	}
	if !alive(pid) || !alive(os.Getpid()) {
		t.Fatal("a process that is not the agent was signalled")
	}
}

// While a real agent runs, its record is in the data directory with mode
// 0600. When the run is over the record is gone.
func TestDriveRecordsTheAgentProcessWhileItRuns(t *testing.T) {
	w := newDriveWorld(t)
	dump := t.TempDir()
	w.useLocalClaude(dump)
	n := w.readyTicket()
	var seen procRecord
	d := w.driverWithHook(func(step string) {
		if step == "start.runner_started" {
			ents, _ := os.ReadDir(filepath.Join(w.data, "procs"))
			if len(ents) != 1 {
				t.Errorf("records %v", ents)
				return
			}
			p := filepath.Join(w.data, "procs", ents[0].Name())
			fi, _ := os.Stat(p)
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("mode %v", fi.Mode())
			}
			b, _ := os.ReadFile(p)
			json.Unmarshal(b, &seen)
		}
	})
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v", rep.Started)
	}
	if seen.Pid <= 1 || seen.Pgid != seen.Pid || seen.Ident == "" || seen.Run != w.runsOf(n)[0].ID || seen.Name == "" {
		t.Fatalf("record %+v", seen)
	}
	if ents, _ := os.ReadDir(filepath.Join(w.data, "procs")); len(ents) != 0 {
		t.Fatalf("records left: %v", ents)
	}
}

func TestProcessIdentityNamesOneProcess(t *testing.T) {
	a, err := processIdentity(os.Getpid())
	if err != nil || a == "" {
		t.Fatalf("self: %q %v", a, err)
	}
	if b, _ := processIdentity(os.Getpid()); a != b {
		t.Fatalf("not stable: %q %q", a, b)
	}
	pid := bystander(t)
	c, err := processIdentity(pid)
	if err != nil || c == "" || c == a {
		t.Fatalf("child: %q %v (self %q)", c, err, a)
	}
	if _, err := processIdentity(0); err == nil {
		t.Fatal("pid 0")
	}
	if _, err := processIdentity(1); err == nil {
		t.Fatal("pid 1")
	}
}
