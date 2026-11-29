package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/runner"
)

// procRecord says which process the runner started for a run. It is written
// the moment the agent is running, to <data dir>/procs/<run id>.json, mode
// 0600. After a hard kill of the factory it is the only way to find the agent
// that outlived it. Ident is the second fact that proves later that the
// process id still names the same process: on Linux the boot id and the
// start time from /proc, on macOS the start time that ps prints. The factory
// signals a group only when the leader is alive and Ident matches.
type procRecord struct {
	Run   string `json:"run"`
	Pid   int    `json:"pid"`
	Pgid  int    `json:"pgid"`
	Ident string `json:"ident"`
	Dir   string `json:"dir"`
}

const maxProcRecordBytes = 4096

func (d *Driver) procsDir() string { return filepath.Join(d.cfg.DataDir, "procs") }

func (d *Driver) procPath(run string) string { return filepath.Join(d.procsDir(), run+".json") }

func (d *Driver) identityOf(pid int) (string, error) {
	if d.cfg.ProcIdentity != nil {
		return d.cfg.ProcIdentity(pid)
	}
	return runner.ProcessIdentity(pid)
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
	b, err := json.Marshal(procRecord{Run: run, Pid: info.Pid, Pgid: info.Pgid, Ident: ident, Dir: info.Dir})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d.procsDir(), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(d.procsDir(), ".proc-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if err := os.Chmod(name, 0o600); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	_, werr := tmp.Write(b)
	if err := errors.Join(werr, tmp.Sync(), tmp.Close()); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, d.procPath(run)); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func (d *Driver) removeProc(run string) {
	if api.ValidRunID(run) {
		os.Remove(d.procPath(run))
	}
}

// readProcs reads every record. A file that is a link, too big or not a
// record is ignored: it is not trusted to name a process.
func (d *Driver) readProcs() []procRecord {
	ents, err := os.ReadDir(d.procsDir())
	if err != nil {
		return nil
	}
	var out []procRecord
	for _, e := range ents {
		run, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !api.ValidRunID(run) {
			continue
		}
		path := filepath.Join(d.procsDir(), e.Name())
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxProcRecordBytes {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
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

// reapProcesses ends the agents that an earlier process of the factory left
// running. It signals a group only when the recorded leader is alive and its
// identity fact matches the record. The factory never signals a process that
// it cannot prove is its own.
//
//   - alive and the identity matches: TERM to the group, a short wait, KILL,
//     and a check that the leader is gone;
//   - alive and the identity differs: another process has the id. It is left
//     alone, and the stale record is removed;
//   - alive and the identity cannot be read (or was never recorded): nothing is
//     signalled. The run is listed, and new starts are held with machine_busy
//     until the process is gone, or the person removes the record file named
//     in the log, or stops the process.
func (d *Driver) reapProcesses(ctx context.Context, rep *RecoverReport) {
	for _, rec := range d.readProcs() {
		if rec.Pgid != rec.Pid || !runner.ProcessAlive(rec.Pid) {
			continue
		}
		ident, err := d.identityOf(rec.Pid)
		switch {
		case err != nil || rec.Ident == "":
			d.setBlocked(rec)
			rep.UnknownProcs = append(rep.UnknownProcs, rec.Run)
			d.logf("agent of run %s may still run (process %d). Its identity cannot be proved, so it is not signalled. New starts wait. Remove %s when it is gone", rec.Run, rec.Pid, d.procPath(rec.Run))
			continue
		case ident != rec.Ident:
			d.removeProc(rec.Run)
			rep.Bystanders = append(rep.Bystanders, rec.Run)
			d.logf("process %d of run %s is not the agent any more. It was left alone", rec.Pid, rec.Run)
			continue
		}
		_ = runner.SignalGroup(rec.Pgid, false)
		if !waitGone(ctx, rec.Pid, 3*time.Second) {
			if again, err := d.identityOf(rec.Pid); err != nil || again != rec.Ident {
				d.setBlocked(rec)
				rep.UnknownProcs = append(rep.UnknownProcs, rec.Run)
				continue
			}
			_ = runner.SignalGroup(rec.Pgid, true)
			if !waitGone(ctx, rec.Pid, 5*time.Second) {
				d.setBlocked(rec)
				rep.UnknownProcs = append(rep.UnknownProcs, rec.Run)
				d.logf("the agent of run %s did not end (process %d). New starts wait", rec.Run, rec.Pid)
				continue
			}
		}
		rep.KilledGroups = append(rep.KilledGroups, rec.Run)
		d.logf("the agent of run %s was ended (process group %d)", rec.Run, rec.Pgid)
	}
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
	defer d.mu.Unlock()
	for run, rec := range d.blocked {
		if _, err := os.Lstat(d.procPath(run)); err != nil || !runner.ProcessAlive(rec.Pid) {
			delete(d.blocked, run)
			continue
		}
		if ident, err := d.identityOf(rec.Pid); err == nil && rec.Ident != "" && ident != rec.Ident {
			delete(d.blocked, run)
			os.Remove(d.procPath(run))
		}
	}
	return len(d.blocked) > 0
}

// cleanRunDirs removes the run directory of every run whose work stage is
// over, and its record, unless the keep-failed setting says to keep them. A
// run that still has an agent that could not be ended is left alone. The
// directory is removed only when it is a plain directory directly in the runs
// folder of the data directory.
func (d *Driver) cleanRunDirs(ctx context.Context, rep *RecoverReport) {
	runs := filepath.Join(d.cfg.DataDir, "runs")
	for _, rec := range d.readProcs() {
		d.mu.Lock()
		_, blocked := d.blocked[rec.Run]
		d.mu.Unlock()
		if blocked || runner.ProcessAlive(rec.Pid) && rec.Ident == "" {
			continue
		}
		run, err := d.cfg.Store.GetRun(ctx, rec.Run)
		if err == nil && run.Phase == api.PhaseWorking {
			continue
		}
		if !d.cfg.KeepFailed && rec.Dir != "" && filepath.Dir(rec.Dir) == runs {
			if fi, err := os.Lstat(rec.Dir); err == nil && fi.IsDir() && fi.Mode()&fs.ModeSymlink == 0 {
				_ = filepath.WalkDir(rec.Dir, func(p string, e fs.DirEntry, err error) error {
					if err == nil && e.IsDir() {
						os.Chmod(p, 0o700)
					}
					return nil
				})
				if os.RemoveAll(rec.Dir) == nil {
					rep.RemovedRunDirs++
				}
			}
		}
		d.removeProc(rec.Run)
	}
}
