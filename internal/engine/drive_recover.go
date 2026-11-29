package engine

import (
	"context"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

// Recover is called once at start, before the first cycle. It never starts
// anything. In order:
//
//  1. SweepTempDirs removes the leftovers of a fetch or a push that a kill
//     left behind.
//  2. FailInterrupted cuts off every run a restart left in working (no
//     attempt, and it counts toward the cut-off limit). The runs in
//     verifying and publishing are only listed: the next piece resumes them.
//  3. The claim of every run that ended with its claim unreleased is
//     released, and the ended-damaged rows too, as far as the store allows.
//     The trusted list and the claim expiry come from the configuration at
//     the head of the mirror, as of the last cycle: Recover makes no fetch.
//     When they cannot be read, the releases wait: each cycle plans them
//     again from the same rows.
//
// A held or queued row is left alone: it lost no work. The cycle reuses it.
func (d *Driver) Recover(ctx context.Context) (RecoverReport, error) {
	var rep RecoverReport
	if !d.busy.TryLock() {
		return rep, ErrBusy
	}
	defer d.busy.Unlock()

	if n, err := githost.SweepTempDirs(d.cfg.TempRoot, githost.MinTempSweepAge); err != nil {
		d.logf("sweep of leftover temporary directories failed")
	} else {
		rep.SweptTempDirs = n
	}
	// An agent that outlived a crash is ended before its run is cut off.
	d.reapProcesses(ctx, &rep)
	in, err := d.cfg.Store.FailInterrupted(ctx)
	if err != nil {
		return rep, err
	}
	rep.CutOff, rep.Resume, rep.Damaged = in.CutOff, in.Resume, in.Damaged
	d.mu.Lock()
	d.recovered, d.firstCycle = true, true
	d.mu.Unlock()
	for _, id := range in.CutOff {
		d.logf("run %s cut off by the restart", id)
	}
	d.cleanRunDirs(ctx, &rep)

	c := d.recoverState(ctx)
	unreleased, damaged, err := d.cfg.Store.ListUnreleasedClaims(ctx)
	if err != nil {
		return rep, err
	}
	rep.Damaged = append(rep.Damaged, damaged...)
	for _, run := range unreleased {
		if run.Claim == nil || run.Ticket < 1 {
			continue
		}
		if !d.release(ctx, c, run.Ticket, run.ID, true) {
			rep.Deferred++
		}
	}
	ended, err := d.cfg.Store.ListEndedDamaged(ctx)
	if err != nil {
		return rep, err
	}
	for _, e := range ended {
		if !e.ClaimOpen || e.Ticket < 1 {
			continue
		}
		if !d.release(ctx, c, e.Ticket, e.Run, true) {
			rep.Deferred++
		}
	}
	// A queued or held row with no stored claim id may have had a claim posted
	// before a crash. Release by machine and run, once. It is safe to repeat.
	for _, phase := range []api.Phase{api.PhaseQueued, api.PhaseHeld} {
		rows, _, err := d.cfg.Store.ListRuns(ctx, store.RunFilter{Phase: phase, Task: api.TaskImplement})
		if err != nil {
			return rep, err
		}
		for _, run := range rows {
			if run.Claim != nil || run.Ticket < 1 {
				continue
			}
			if d.release(ctx, c, run.Ticket, run.ID, false) {
				rep.OrphanReleases++
			} else {
				rep.Deferred++
			}
		}
	}
	rep.Released = c.rep.Released
	return rep, nil
}

// recoverState reads the trusted list and the claim expiry from the
// configuration at the head of the mirror. A part that cannot be read stays
// empty, and a release that needs it is deferred.
func (d *Driver) recoverState(ctx context.Context) *cycleState {
	c := &cycleState{rep: &CycleReport{}, idsUsed: map[string]bool{}, versions: map[string]versionRead{}}
	head, err := d.cfg.Repo.MirrorHead(ctx)
	if err != nil || head == "" {
		return c
	}
	cfg, err := config.Load(ctx, d.cfg.Repo, config.Request{Commit: head, Repository: d.cfg.Repository, Harnesses: d.cfg.Harnesses})
	if err != nil {
		return c
	}
	f := cfg.Factory()
	if f == nil {
		return c
	}
	expiry, err := time.ParseDuration(f.Spec.ClaimExpiry)
	if err != nil || expiry <= 0 {
		return c
	}
	self, err := d.cfg.Host.Self(ctx)
	if err != nil {
		return c
	}
	trust, err := NewTrust(f.Spec.TrustedLogins, self)
	if err != nil {
		return c
	}
	c.cfg, c.trust, c.expiry = cfg, trust, expiry
	return c
}
