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

// ownProcess is true for the process of the factory, its parent, and any
// process of the factory's own process group, and for a record that cannot
// name a leader.
func ownProcess(rec procRecord) bool {
	return rec.Pid == os.Getpid() || rec.Pid == os.Getppid() || rec.Pgid == ownGroup() || rec.Pid <= 1 || rec.Pgid != rec.Pid
}

// reapProcesses looks at the records of an earlier process of the factory. It
// NEVER signals a process. The machine also runs the owner's other work, and a
// record can be written by any process of the same user, so nothing in a record
// can prove that a process is the agent. For each record:
//
//   - a record of the factory's own process, its parent or its group, a
//     malformed record, or a record of a run that was not working when Recover
//     began: ignored. The first two kinds are removed here. A run that was not
//     working is handled by cleanRunDirs.
//   - the pid is gone, or its identity fact differs (the id was reused): the
//     record is left for cleanRunDirs, which removes it, and the run directory
//     with it. Nothing is held.
//   - the pid is alive and its identity fact matches or cannot be read: the run
//     is cut off as usual, its run directory is kept, and new starts wait
//     (machine_busy) while the pid lives. The log names the run, the pid and the
//     record file. The way out is to end the process or delete the record file.
func (d *Driver) reapProcesses(ctx context.Context, working map[string]*api.Run, rep *RecoverReport) {
	for _, rec := range d.readProcs() {
		if ownProcess(rec) {
			d.removeProc(rec.Run)
			continue
		}
		if _, ok := working[rec.Run]; !ok || !runner.ProcessAlive(rec.Pid) {
			continue
		}
		ident, err := d.identityOf(rec.Pid)
		if err == nil && rec.Ident != "" && ident != rec.Ident {
			rep.Bystanders = append(rep.Bystanders, rec.Run)
			d.logf("process %d of run %s is not the agent any more. It was left alone", rec.Pid, rec.Run)
			continue
		}
		d.setBlocked(rec)
		rep.Survivors = append(rep.Survivors, rec.Run)
		d.logf("run %s may still have an agent running: process %d, record file %s. It is not signalled. New starts wait while it lives. %s", rec.Run, rec.Pid, d.procPath(rec.Run), SurvivorSentence)
	}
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
