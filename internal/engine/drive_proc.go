package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// procRecord says which process the runner started for a run. It is written
// the moment the agent is running, to <data dir>/procs/<run id>.json, mode
// 0600. After a hard kill of the factory it helps to find the agent that
// outlived it. A record is only a hint: any process of the same user can write
// one, so nothing in it is believed (see reapProcesses and cleanRunDirs).
//
// Ident is the second fact that proves later that the process id still names
// the same process: on Linux the boot id and the start time from /proc, on
// macOS the start time that ps prints. Name is the NAME of the run directory
// and never a path.
type procRecord struct {
	Run   string `json:"run"`
	Pid   int    `json:"pid"`
	Pgid  int    `json:"pgid"`
	Ident string `json:"ident"`
	Name  string `json:"name"`
}

const maxProcRecordBytes = 4096

// runNameRE is the shape of the names the runner gives its run directories.
var runNameRE = regexp.MustCompile(`\A[0-9a-f]{48}\z`)

// validRunName is true for a plain name of the runner's shape: no separator,
// not "." or "..", and equal to its own base name.
func validRunName(n string) bool {
	return runNameRE.MatchString(n) && n == filepath.Base(n) && n != "." && n != ".."
}

func (d *Driver) procsDir() string { return filepath.Join(d.cfg.DataDir, "procs") }

func (d *Driver) procPath(run string) string { return filepath.Join(d.procsDir(), run+".json") }

func (d *Driver) identityOf(pid int) (string, error) {
	if d.cfg.ProcIdentity != nil {
		return d.cfg.ProcIdentity(pid)
	}
	return processIdentity(pid)
}

// openOwnDir opens a directory of the factory as a root. It refuses a link,
// anything that is not a directory, a directory of another user, and one that
// others or the group can write to. With create, a missing directory is made
// with mode 0700.
func openOwnDir(path string, create bool) (*os.Root, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		fi, err = os.Lstat(path)
	}
	if err != nil {
		return nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() || !ownedByUser(fi) || fi.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("engine: a directory of the factory is a link, not a directory, not owned by the user, or writable by others")
	}
	return os.OpenRoot(path)
}

func (d *Driver) procsRoot(create bool) (*os.Root, error) {
	return openOwnDir(d.procsDir(), create)
}

// writeProc records the process of a run. An identity that cannot be read is
// recorded as empty: a later start then cannot prove the process is its own.
func (d *Driver) writeProc(run string, info runner.ProcInfo) error {
	if !api.ValidRunID(run) {
		return errors.New("engine: bad run id")
	}
	ident, err := d.identityOf(info.Pid)
	if err != nil {
		ident = ""
	}
	b, err := json.Marshal(procRecord{Run: run, Pid: info.Pid, Pgid: info.Pgid, Ident: ident, Name: filepath.Base(info.Dir)})
	if err != nil {
		return err
	}
	root, err := d.procsRoot(true)
	if err != nil {
		return err
	}
	defer root.Close()
	tmp := ".proc-" + run + ".tmp"
	root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, run+".json"); err != nil {
		root.Remove(tmp)
		return err
	}
	return nil
}

func (d *Driver) removeProc(run string) {
	if !api.ValidRunID(run) {
		return
	}
	root, err := d.procsRoot(false)
	if err != nil {
		return
	}
	defer root.Close()
	root.Remove(run + ".json")
}

// procRecordExists says whether the record file of a run is there.
func (d *Driver) procRecordExists(run string) bool {
	root, err := d.procsRoot(false)
	if err != nil {
		return false
	}
	defer root.Close()
	_, err = root.Lstat(run + ".json")
	return err == nil
}

// readProcs reads every record, through a root. A file that is a link, too
// big or not a record is ignored. A procs folder that is a link, or not the
// user's, gives no records.
func (d *Driver) readProcs() []procRecord {
	root, err := d.procsRoot(false)
	if err != nil {
		return nil
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil
	}
	ents, _ := dir.ReadDir(-1)
	dir.Close()
	var out []procRecord
	for _, e := range ents {
		run, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !api.ValidRunID(run) {
			continue
		}
		fi, err := root.Lstat(e.Name())
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxProcRecordBytes {
			continue
		}
		f, err := root.Open(e.Name())
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, maxProcRecordBytes+1))
		f.Close()
		if err != nil || len(b) > maxProcRecordBytes {
			continue
		}
		var rec procRecord
		if json.Unmarshal(b, &rec) != nil || rec.Run != run || rec.Pid <= 1 {
			continue
		}
		out = append(out, rec)
	}
	return out
}

// wait polls until the process is gone, up to the limit.
func waitGone(ctx context.Context, pid int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for runner.ProcessAlive(pid) {
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return !runner.ProcessAlive(pid)
		case <-time.After(50 * time.Millisecond):
		}
	}
	return true
}

// ownProcess is true for the process of the factory, its parent, and any
// process of the factory's own process group. A record never leads to a signal
// for these.
func ownProcess(rec procRecord) bool {
	return rec.Pid == os.Getpid() || rec.Pid == os.Getppid() || rec.Pgid == ownGroup() || rec.Pid <= 1
}

// reapProcesses ends the agents that an earlier process of the factory left
// running. A record can be written by any process of the same user, so it
// is a hint, never proof. A group is signalled only when ALL of these hold:
//
//	(a) the run of the record is one the store held as working when Recover began;
//	(b) the group id equals the process id, which is above 1, and neither is the
//	    factory's own process, its parent, or its process group;
//	(c) the identity fact matches (the start time as the system reports it);
//	(d) the working directory of the leader, read from the system, is the
//	    workspace of THAT run in the factory's own runs folder. The folder is found
//	    by the run id in the run's own in/trigger.json, never from the record;
//	(e) the program of the leader, read from the system, is the harness program of
//	    that run's task from the settings, or the exact pair (the interpreter named
//	    in the script's first line, the script as the first argument).
//
// A process that is alive and fails (c) is another process with a reused id:
// it is left alone and the stale record is removed. One that is alive and
// passes (c) but fails (a), (d) or (e), or whose identity cannot be read, is
// not signalled. It holds new starts (machine_busy) while it lives. The way
// out is to end the process or to delete its record file.
func (d *Driver) reapProcesses(ctx context.Context, working map[string]*api.Run, rep *RecoverReport) {
	for _, rec := range d.readProcs() {
		if rec.Pgid != rec.Pid || ownProcess(rec) || !runner.ProcessAlive(rec.Pid) {
			continue
		}
		block := func(why string) {
			d.setBlocked(rec)
			rep.UnknownProcs = append(rep.UnknownProcs, rec.Run)
			d.logf("a process (%d) may be the agent of run %s. It is not proved, so it is not signalled (%s). New starts wait. End it, or remove %s", rec.Pid, rec.Run, why, d.procPath(rec.Run))
		}
		ident, err := d.identityOf(rec.Pid)
		switch {
		case err != nil || rec.Ident == "":
			block("identity unknown")
			continue
		case ident != rec.Ident:
			d.removeProc(rec.Run)
			rep.Bystanders = append(rep.Bystanders, rec.Run)
			d.logf("process %d of run %s is not the agent any more. It was left alone", rec.Pid, rec.Run)
			continue
		}
		if why := d.proveAgent(rec, working); why != "" {
			block(why)
			continue
		}
		_ = runner.SignalGroup(rec.Pgid, false)
		if !waitGone(ctx, rec.Pid, 3*time.Second) {
			if again, err := d.identityOf(rec.Pid); err != nil || again != rec.Ident || d.proveAgent(rec, working) != "" {
				block("changed during the stop")
				continue
			}
			_ = runner.SignalGroup(rec.Pgid, true)
			if !waitGone(ctx, rec.Pid, 5*time.Second) {
				block("did not end")
				continue
			}
		}
		rep.KilledGroups = append(rep.KilledGroups, rec.Run)
		d.logf("the agent of run %s was ended (process group %d)", rec.Run, rec.Pgid)
	}
}

// proveAgent checks (a), (b), (d) and (e). It returns "" when all hold, or a
// short reason.
func (d *Driver) proveAgent(rec procRecord, working map[string]*api.Run) string {
	run, ok := working[rec.Run]
	if !ok {
		return "run not working"
	}
	if g, err := groupOf(rec.Pid); err != nil || g != rec.Pid || g == ownGroup() {
		return "not the leader of its own group"
	}
	if run.Input.Task == nil || run.Input.Task.Spec.Worker.Harness == "" {
		return "harness of the run unknown"
	}
	prog := d.cfg.Programs[run.Input.Task.Spec.Worker.Harness]
	if prog == "" || !filepath.IsAbs(prog) {
		return "harness program unknown"
	}
	ws, ok := d.workspaceOf(rec.Run)
	if !ok {
		return "workspace of the run not found"
	}
	cwd, err := processCwd(rec.Pid)
	if err != nil {
		return "working directory unreadable"
	}
	if !samePath(cwd, ws) {
		return "working directory differs"
	}
	exe, args, err := processProgram(rec.Pid)
	if err != nil {
		return "program unreadable"
	}
	if !programIs(prog, exe, args) {
		return "program differs"
	}
	return ""
}

func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// programIs is true when the running program is the harness program, or the
// exact pair the harness script makes: the interpreter of its first line, run
// with the script as its first argument (after the interpreter's one optional
// argument). A first line with env cannot be proved, because the system shows
// the program that env started and not the script. It is refused.
func programIs(prog, exe string, args []string) bool {
	if samePath(prog, exe) {
		return true
	}
	f, err := os.Open(prog)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 256)
	n, _ := f.Read(head)
	line, ok := strings.CutPrefix(strings.SplitN(string(head[:n]), "\n", 2)[0], "#!")
	if !ok {
		return false
	}
	fields := strings.Fields(line)
	if len(fields) == 0 || len(fields) > 2 || filepath.Base(fields[0]) == "env" || !samePath(fields[0], exe) {
		return false
	}
	want := fields[1:]
	want = append(want, prog)
	if len(args) < len(want)+1 {
		return false
	}
	for i, w := range want {
		if args[i+1] != w {
			return false
		}
	}
	return true
}

// workspaceOf finds the workspace of a run in the factory's own runs folder:
// the one directory there whose in/trigger.json names the run. It is read
// through a root, so no link leads out of the folder.
func (d *Driver) workspaceOf(run string) (string, bool) {
	runsPath := filepath.Join(d.cfg.DataDir, "runs")
	root, err := openOwnDir(runsPath, false)
	if err != nil {
		return "", false
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return "", false
	}
	ents, _ := dir.ReadDir(-1)
	dir.Close()
	found := ""
	for _, e := range ents {
		if !validRunName(e.Name()) || !e.IsDir() {
			continue
		}
		if runOfDir(root, e.Name()) == run {
			if found != "" {
				return "", false
			}
			found = e.Name()
		}
	}
	if found == "" {
		return "", false
	}
	return filepath.Join(runsPath, found, "workspace"), true
}

// runOfDir reads the run id from the in/trigger.json of a run directory.
func runOfDir(root *os.Root, name string) string {
	f, err := root.Open(name + "/in/trigger.json")
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return ""
	}
	var t struct {
		Run string `json:"run"`
	}
	if json.Unmarshal(b, &t) != nil {
		return ""
	}
	return t.Run
}

func (d *Driver) setBlocked(rec procRecord) {
	d.mu.Lock()
	if d.blocked == nil {
		d.blocked = map[string]procRecord{}
	}
	d.blocked[rec.Run] = rec
	d.mu.Unlock()
}

// stillBlocked drops a block whose process is gone, or whose record file the
// person removed, and says whether any block is left.
func (d *Driver) stillBlocked() bool {
	d.mu.Lock()
	runs := make([]string, 0, len(d.blocked))
	for run := range d.blocked {
		runs = append(runs, run)
	}
	d.mu.Unlock()
	for _, run := range runs {
		d.mu.Lock()
		rec := d.blocked[run]
		d.mu.Unlock()
		drop := !d.procRecordExists(run) || !runner.ProcessAlive(rec.Pid)
		if !drop {
			if ident, err := d.identityOf(rec.Pid); err == nil && rec.Ident != "" && ident != rec.Ident {
				drop = true
				d.removeProc(run)
			}
		}
		if drop {
			d.mu.Lock()
			delete(d.blocked, run)
			d.mu.Unlock()
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.blocked) > 0
}

// cleanRunDirs removes the run directory of a run whose work stage is over,
// and the record, unless the keep-failed setting says to keep them. No path
// from a record is ever used. The record gives a NAME, which must be of the
// runner's shape, must name a plain directory of the runs folder (opened as a
// root, so no link leads out), must hold an in/trigger.json that names this
// run, and the run must be a row of the store that is not working. A record
// whose run is not in the store is only deleted. A run with an agent that
// could not be ended is left alone.
func (d *Driver) cleanRunDirs(ctx context.Context, rep *RecoverReport) {
	var runs *os.Root
	if !d.cfg.KeepFailed {
		if r, err := openOwnDir(filepath.Join(d.cfg.DataDir, "runs"), false); err == nil {
			runs = r
			defer runs.Close()
		}
	}
	for _, rec := range d.readProcs() {
		d.mu.Lock()
		_, blocked := d.blocked[rec.Run]
		d.mu.Unlock()
		if blocked {
			continue
		}
		run, err := d.cfg.Store.GetRun(ctx, rec.Run)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				d.removeProc(rec.Run)
			}
			continue
		}
		if run.Phase == api.PhaseWorking {
			continue
		}
		if runs != nil && validRunName(rec.Name) && runOfDir(runs, rec.Name) == rec.Run {
			if fi, err := runs.Lstat(rec.Name); err == nil && fi.IsDir() && fi.Mode()&fs.ModeSymlink == 0 {
				if removeThrough(runs, rec.Name) == nil {
					rep.RemovedRunDirs++
				}
			}
		}
		d.removeProc(rec.Run)
	}
}

// removeThrough removes a directory of a root, through the root. Read-only
// directories (the in directory is one) are made writable first.
func removeThrough(root *os.Root, name string) error {
	sub, err := root.OpenRoot(name)
	if err != nil {
		return err
	}
	var dirs []string
	_ = fs.WalkDir(sub.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	for _, p := range dirs {
		sub.Chmod(p, 0o700)
	}
	sub.Close()
	return root.RemoveAll(name)
}
