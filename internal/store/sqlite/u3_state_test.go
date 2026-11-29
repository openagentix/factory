package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

// --- removals and count resets ----------------------------------------------

func TestNoteRemoval(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if n, err := s.LatestRemoval(ctx, 3); err != nil || n != 0 {
		t.Fatalf("latest before = %d, %v", n, err)
	}
	if _, err := s.GetRemoval(ctx, 3, 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing removal: %v", err)
	}
	// Opaque ids with no order: the numbers follow the order of the calls.
	a, _ := s.NoteRemoval(ctx, 3, "LUE_zzz", t0)
	b, _ := s.NoteRemoval(ctx, 3, "LUE_aaa", t0.Add(time.Minute))
	if a != 1 || b != 2 {
		t.Errorf("numbers = %d, %d; want 1, 2", a, b)
	}
	if again, err := s.NoteRemoval(ctx, 3, "LUE_zzz", t0.Add(time.Hour)); err != nil || again != 1 {
		t.Errorf("same event again = %d, %v; want 1", again, err)
	}
	if other, _ := s.NoteRemoval(ctx, 4, "LUE_other", t0); other != 1 {
		t.Errorf("another ticket starts at 1, got %d", other)
	}
	if n, _ := s.LatestRemoval(ctx, 3); n != 2 {
		t.Errorf("latest = %d, want 2", n)
	}
	got, err := s.GetRemoval(ctx, 3, 1)
	if err != nil || got != (store.Removal{Ticket: 3, Seq: 1, EventID: "LUE_zzz", At: t0}) {
		t.Errorf("GetRemoval = %+v, %v", got, err)
	}
	if _, err := s.GetRemoval(ctx, 4, 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("number of another ticket: %v", err)
	}
	if _, err := s.NoteRemoval(ctx, 5, "LUE_zzz", t0); !errors.Is(err, store.ErrRemovalConflict) {
		t.Errorf("event of another ticket: %v, want ErrRemovalConflict", err)
	}
	if n, _ := s.LatestRemoval(ctx, 5); n != 0 {
		t.Errorf("a refused call gave a number: %d", n)
	}
	for name, f := range map[string]func() error{
		"ticket 0":   func() error { _, e := s.NoteRemoval(ctx, 0, "LUE_1", t0); return e },
		"empty":      func() error { _, e := s.NoteRemoval(ctx, 3, "", t0); return e },
		"space":      func() error { _, e := s.NoteRemoval(ctx, 3, "a b", t0); return e },
		"zero time":  func() error { _, e := s.NoteRemoval(ctx, 3, "LUE_9", time.Time{}); return e },
		"seq 0":      func() error { _, e := s.GetRemoval(ctx, 3, 0); return e },
		"latest t 0": func() error { _, e := s.LatestRemoval(ctx, 0); return e },
	} {
		if err := f(); !errors.Is(err, store.ErrBadRemoval) && !errors.Is(err, store.ErrBadArgument) {
			t.Errorf("%s: %v, want a typed bad-argument error", name, err)
		}
	}
}

func TestNoteRemovalConcurrent(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[int64]int{}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Four events, each noted three times at once.
			seq, err := s.NoteRemoval(ctx, 3, fmt.Sprintf("LUE_%d", i%4), t0)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			seen[seq]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(seen) != 4 {
		t.Errorf("numbers = %v, want 4 distinct", seen)
	}
	for seq := range seen {
		if seq < 1 || seq > 4 {
			t.Errorf("number %d is not in 1..4", seq)
		}
	}
	if n, _ := s.LatestRemoval(ctx, 3); n != 4 {
		t.Errorf("latest = %d", n)
	}
}

func TestResetCountsForRecordsRemoval(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	endRun(t, s, "b", 3, api.TaskImplement, api.EndClaimLost)
	endRun(t, s, "c", 3, api.TaskImplement, "check_failed")
	noteN(t, s, 3, 8)
	noteN(t, s, 4, 1)
	if n, err := s.CountsResetFor(ctx, 3); err != nil || n != 0 {
		t.Fatalf("before = %d, %v", n, err)
	}
	for _, bad := range []int64{0, -4} {
		if _, err := s.ResetCountsFor(ctx, 3, bad); !errors.Is(err, store.ErrBadRemoval) {
			t.Errorf("number %d: %v, want ErrBadRemoval", bad, err)
		}
	}
	if _, err := s.ResetCountsFor(ctx, 0, 5); !errors.Is(err, store.ErrBadArgument) {
		t.Errorf("ticket 0: %v", err)
	}
	// A number that was never noted, for this ticket, is refused.
	if _, err := s.ResetCountsFor(ctx, 3, 9); !errors.Is(err, store.ErrUnknownRemoval) {
		t.Errorf("never noted: %v, want ErrUnknownRemoval", err)
	}
	if _, err := s.ResetCountsFor(ctx, 4, 2); !errors.Is(err, store.ErrUnknownRemoval) {
		t.Errorf("noted for another ticket: %v, want ErrUnknownRemoval", err)
	}
	if c, _, _ := s.CountCutOffs(ctx, 3); c != 1 {
		t.Fatalf("a refused call reset the counts: %d", c)
	}
	attempts, _, _ := s.CountAttempts(ctx, 3)
	res, err := s.ResetCountsFor(ctx, 3, 5)
	if err != nil || res != (store.ResetResult{Outcome: store.ResetNow, Runs: 2}) {
		t.Fatalf("ResetCountsFor = %+v, %v; want now, 2", res, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 5 {
		t.Errorf("CountsResetFor = %d, want 5", got)
	}
	if c, d, _ := s.CountCutOffs(ctx, 3); c != 0 || len(d) != 0 {
		t.Errorf("cut-offs = %d, %v", c, d)
	}
	if a, _, _ := s.CountAttempts(ctx, 3); a != attempts {
		t.Errorf("attempts changed: %d, was %d", a, attempts)
	}
	if got, _ := s.CountsResetFor(ctx, 4); got != 0 {
		t.Errorf("other ticket = %d", got)
	}
	// New cut-off, then the same and an older number change nothing, and say so.
	endRun(t, s, "d", 3, api.TaskImplement, api.EndCutOff)
	var logs int
	s.db.QueryRow("SELECT COUNT(*) FROM count_resets WHERE ticket = 3").Scan(&logs)
	for _, id := range []int64{5, 4, 1} {
		res, err := s.ResetCountsFor(ctx, 3, id)
		if err != nil || res != (store.ResetResult{Outcome: store.ResetAlready}) {
			t.Errorf("number %d again = %+v, %v; want already", id, res, err)
		}
	}
	if c, _, _ := s.CountCutOffs(ctx, 3); c != 1 {
		t.Errorf("an old removal reset a new cut-off: %d", c)
	}
	var logs2 int
	s.db.QueryRow("SELECT COUNT(*) FROM count_resets WHERE ticket = 3").Scan(&logs2)
	if logs2 != logs {
		t.Errorf("log lines %d -> %d", logs, logs2)
	}
	// A newer removal resets again. One with nothing to reset is recorded.
	if res, _ := s.ResetCountsFor(ctx, 3, 6); res.Outcome != store.ResetNow || res.Runs != 1 {
		t.Errorf("newer removal = %+v, want now, 1", res)
	}
	if res, err := s.ResetCountsFor(ctx, 3, 8); err != nil || res != (store.ResetResult{Outcome: store.ResetNow}) {
		t.Errorf("empty reset = %+v, %v", res, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 8 {
		t.Errorf("CountsResetFor = %d, want 8", got)
	}
}

func TestResetCountsKeepsWorkingAndHasNoRemoval(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	noteN(t, s, 3, 5)
	if n, err := s.ResetCounts(ctx, 3); err != nil || n != 1 {
		t.Fatalf("ResetCounts = %d, %v", n, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 0 {
		t.Errorf("CountsResetFor after ResetCounts = %d, want 0", got)
	}
	if res, err := s.ResetCountsFor(ctx, 3, 5); err != nil || res.Outcome != store.ResetNow {
		t.Errorf("= %+v, %v", res, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 5 {
		t.Errorf("= %d, want 5", got)
	}
}

func TestResetLedgerRuleStillHolds(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	noteN(t, s, 3, 1)
	if _, err := s.ResetCountsFor(ctx, 3, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRun(ctx, "a"); err != nil {
		t.Fatalf("a run reset by removal reads damaged: %v", err)
	}
	// Flag set by hand on another ticket, with no log line: damaged.
	endRun(t, s, "b", 8, api.TaskImplement, api.EndCutOff)
	s.db.Exec("UPDATE runs SET count_reset = 1 WHERE id = 'b'")
	if _, err := s.GetRun(ctx, "b"); !errors.Is(err, store.ErrDamaged) {
		t.Errorf("reset flag with no log line: %v, want ErrDamaged", err)
	}
}

func TestResetCountsForConcurrent(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	noteN(t, s, 3, 8)
	var wg sync.WaitGroup
	for i := int64(1); i <= 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.ResetCountsFor(ctx, 3, i); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got, _ := s.CountsResetFor(ctx, 3); got != 8 {
		t.Errorf("CountsResetFor = %d, want 8", got)
	}
}

// --- an old database --------------------------------------------------------

func TestOldDatabaseMigratesToLatest(t *testing.T) {
	ctx := context.Background()
	path := tempPath(t)
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:5] {
		if _, err := db.Exec(m.sql); err != nil {
			t.Fatal(err)
		}
	}
	body := func(id string) string {
		r := newRun(id, 3)
		r.Phase = api.PhaseFailed
		r.EndReason = api.EndCutOff
		st, en := t0.Add(time.Minute), t0.Add(2*time.Minute)
		r.StartedAt, r.FinishedAt = &st, &en
		b, _, err := encodeRun(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if _, err := db.Exec(`INSERT INTO runs (id, task, ticket, goal, phase, created_at, started_at, finished_at, worked, cut_off, end_reason, count_reset, body)
		VALUES ('old', 'implement', 3, 40, 'failed', ?, ?, ?, 1, 1, 'cut_off', 1, ?)`,
		formatTime(t0), formatTime(t0.Add(time.Minute)), formatTime(t0.Add(2*time.Minute)), body("old")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO count_resets (ticket, at, runs) VALUES (3, ?, 1)", formatTime(t0)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 5"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()
	if _, err := s.GetRun(ctx, "old"); err != nil {
		t.Errorf("old row reads damaged after the upgrade: %v", err)
	}
	if n, _, _ := s.CountCutOffs(ctx, 3); n != 0 {
		t.Errorf("old reset forgotten: cut-offs = %d", n)
	}
	if got, err := s.CountsResetFor(ctx, 3); err != nil || got != 0 {
		t.Errorf("CountsResetFor = %d, %v; want 0", got, err)
	}
	endRun(t, s, "new", 3, api.TaskImplement, api.EndCutOff)
	noteN(t, s, 3, 1)
	if res, err := s.ResetCountsFor(ctx, 3, 1); err != nil || res.Runs != 1 {
		t.Errorf("ResetCountsFor = %+v, %v", res, err)
	}
	if _, err := s.RecordGoal(ctx, goalOf(40, "a")); err != nil {
		t.Errorf("new tables missing: %v", err)
	}
}

// --- pause flag ---------------------------------------------------------------

func TestPauseFlag(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := t0
	s.now = func() time.Time { return now }
	if p, set, err := s.GetPaused(ctx); err != nil || set || p {
		t.Fatalf("unset = %v, %v, %v; want false, false, nil", p, set, err)
	}
	if l, _ := s.PauseLog(ctx); len(l) != 0 {
		t.Errorf("log before any write: %v", l)
	}
	if err := s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	if p, set, _ := s.GetPaused(ctx); p || !set {
		t.Errorf("after set false = %v, %v", p, set)
	}
	if err := s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(time.Hour)
	if err := s.SetPaused(ctx, true); err != nil {
		t.Fatal(err)
	}
	if p, set, _ := s.GetPaused(ctx); !p || !set {
		t.Errorf("after set true = %v, %v", p, set)
	}
	want := []store.PauseChange{{Time: t0, Paused: false}, {Time: t0.Add(time.Hour), Paused: true}}
	if l, err := s.PauseLog(ctx); err != nil || !reflect.DeepEqual(l, want) {
		t.Errorf("log = %v, %v; want %v", l, err, want)
	}
}

func TestPauseFlagDamagedAndReopen(t *testing.T) {
	ctx := context.Background()
	path := tempPath(t)
	s, _ := Open(ctx, path)
	s.SetPaused(ctx, true)
	s.Close()
	s, _ = Open(ctx, path)
	defer s.Close()
	if p, set, _ := s.GetPaused(ctx); !p || !set {
		t.Errorf("after reopen = %v, %v", p, set)
	}
	if _, err := s.db.Exec("UPDATE pause_state SET paused = 7"); err == nil {
		t.Error("the database took paused = 7")
	}
	if _, err := s.db.Exec("INSERT INTO pause_state (id, paused, at) VALUES (2, 1, 'x')"); err == nil {
		t.Error("the database took a second flag row")
	}
}

func TestPauseFlagConcurrent(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.SetPaused(ctx, i%2 == 0); err != nil {
				t.Error(err)
			}
			if _, _, err := s.GetPaused(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

// --- started since -------------------------------------------------------------

func startedRun(t *testing.T, s *Store, id, task string, ticket int, host *time.Time) {
	t.Helper()
	r := newRun(id, ticket)
	r.Task = task
	settle(r)
	r.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	r.StartedOnHost = host
	if err := s.CreateRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestCountStartedSince(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	at := func(m int) *time.Time { x := t0.Add(time.Duration(m) * time.Minute); return &x }
	startedRun(t, s, "a", api.TaskImplement, 1, at(10))
	startedRun(t, s, "b", api.TaskImplement, 2, at(20))
	startedRun(t, s, "c", api.TaskImplement, 3, at(5))
	startedRun(t, s, "d", api.TaskFixCI, 4, at(30))
	q := newRun("q", 5)
	s.CreateRun(ctx, q) // queued, never started
	n, d, err := s.CountStartedSince(ctx, api.TaskImplement, t0.Add(10*time.Minute))
	if err != nil || n != 2 || len(d) != 0 {
		t.Errorf("since 10 = %d, %v, %v; want 2 (at or after)", n, d, err)
	}
	if n, _, _ := s.CountStartedSince(ctx, api.TaskImplement, t0.Add(21*time.Minute)); n != 0 {
		t.Errorf("since 21 = %d", n)
	}
	if n, _, _ := s.CountStartedSince(ctx, api.TaskFixCI, t0); n != 1 {
		t.Errorf("other task = %d", n)
	}
	if _, _, err := s.CountStartedSince(ctx, "", t0); err == nil {
		t.Error("empty task accepted")
	}
	if _, _, err := s.CountStartedSince(ctx, api.TaskImplement, time.Time{}); err == nil {
		t.Error("zero since accepted")
	}
}

func TestCountStartedSinceNeverReadsLow(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	// A working run with no host time counts, whatever its local time.
	startedRun(t, s, "nohost", api.TaskImplement, 1, nil)
	far := t0.Add(1000 * time.Hour)
	n, d, err := s.CountStartedSince(ctx, api.TaskImplement, far)
	if err != nil || n != 1 || len(d) != 0 {
		t.Errorf("working run without host time = %d, %v, %v; want 1", n, d, err)
	}
	// A queued run never started: not counted.
	s.CreateRun(ctx, newRun("q", 2))
	if n, _, _ := s.CountStartedSince(ctx, api.TaskImplement, far); n != 1 {
		t.Errorf("a queued run was counted: %d", n)
	}
	// A damaged row with a start column, the machine clock far behind the
	// host cut-off: counted and named.
	startedRun(t, s, "bad", api.TaskImplement, 3, &t0)
	s.db.Exec("UPDATE runs SET body = 'not json' WHERE id = 'bad'")
	n, d, _ = s.CountStartedSince(ctx, api.TaskImplement, far)
	if n != 2 || !reflect.DeepEqual(d, []string{"bad"}) {
		t.Errorf("damaged row = %d, %v; want 2 and bad named", n, d)
	}
	// A damaged row with a work phase and no start column.
	startedRun(t, s, "bad2", api.TaskImplement, 4, &t0)
	s.db.Exec("UPDATE runs SET body = 'not json', started_at = NULL WHERE id = 'bad2'")
	n, d, _ = s.CountStartedSince(ctx, api.TaskImplement, far)
	if n != 3 || !reflect.DeepEqual(d, []string{"bad", "bad2"}) {
		t.Errorf("damaged work row = %d, %v; want 3", n, d)
	}
	// Ended by EndDamaged after it started: counted, no longer named.
	if err := s.EndDamaged(ctx, "bad"); err != nil {
		t.Fatal(err)
	}
	n, d, _ = s.CountStartedSince(ctx, api.TaskImplement, far)
	if n != 3 || !reflect.DeepEqual(d, []string{"bad2"}) {
		t.Errorf("after EndDamaged = %d, %v; want 3, bad2 only", n, d)
	}
	// A damaged row that never started is not counted, but is still named.
	s.CreateRun(ctx, newRun("badq", 5))
	s.db.Exec("UPDATE runs SET body = 'not json' WHERE id = 'badq'")
	n, d, _ = s.CountStartedSince(ctx, api.TaskImplement, far)
	if n != 3 || !reflect.DeepEqual(d, []string{"bad2", "badq"}) {
		t.Errorf("damaged queued row = %d, %v", n, d)
	}
}

// damage runs statements with the check constraints off, on one connection,
// the way a hand edit of the database file can.
func damage(t *testing.T, s *Store, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	c, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "PRAGMA ignore_check_constraints = ON"); err != nil {
		t.Fatal(err)
	}
	for _, q := range stmts {
		if _, err := c.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func TestPauseValueDamaged(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	s.SetPaused(ctx, true)
	damage(t, s, "UPDATE pause_state SET paused = 7")
	if p, set, err := s.GetPaused(ctx); !errors.Is(err, store.ErrDamaged) || p || set {
		t.Errorf("paused = 7: %v, %v, %v; want ErrDamaged", p, set, err)
	}
	damage(t, s, "UPDATE pause_state SET paused = 1, at = 'yesterday'")
	if _, _, err := s.GetPaused(ctx); !errors.Is(err, store.ErrDamaged) {
		t.Errorf("bad time: %v, want ErrDamaged", err)
	}
	damage(t, s, "UPDATE pause_state SET at = '"+formatTime(t0)+"'", "INSERT INTO pause_log (paused, at) VALUES (5, '"+formatTime(t0)+"')")
	if l, err := s.PauseLog(ctx); !errors.Is(err, store.ErrDamaged) || l != nil {
		t.Errorf("log with paused = 5: %v, %v; want nil, ErrDamaged", l, err)
	}
	if _, _, err := s.GetPaused(ctx); err != nil {
		t.Errorf("a good flag read: %v", err)
	}
}

// --- fixed label ids -------------------------------------------------------------

var labelNames = []string{"factory:goal", "factory:planned", "factory:ready", "factory:claimed", "factory:agent", "factory:approved", "factory:needs-human"}

func labelMap(prefix string) map[string]string {
	m := map[string]string{}
	for i, name := range labelNames {
		m[name] = prefix + string(rune('a'+i))
	}
	return m
}

func TestFixedLabelIDs(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if m, err := s.GetFixedLabelIDs(ctx, labelNames); !errors.Is(err, store.ErrNotFound) || m != nil {
		t.Fatalf("unset = %v, %v; want nil, ErrNotFound", m, err)
	}
	ids := labelMap("LA_")
	if err := s.SetFixedLabelIDs(ctx, ids); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetFixedLabelIDs(ctx, labelNames); err != nil || !reflect.DeepEqual(got, ids) {
		t.Errorf("get = %v, %v", got, err)
	}
	if err := s.SetFixedLabelIDs(ctx, labelMap("LA_")); err != nil {
		t.Errorf("same ids again: %v", err)
	}
	if err := s.SetFixedLabelIDs(ctx, labelMap("LB_")); !errors.Is(err, store.ErrLabelIDsConflict) {
		t.Errorf("other ids: %v, want ErrLabelIDsConflict", err)
	}
	if got, _ := s.GetFixedLabelIDs(ctx, labelNames); !reflect.DeepEqual(got, ids) {
		t.Errorf("a refused write changed the ids: %v", got)
	}
	got, _ := s.GetFixedLabelIDs(ctx, labelNames)
	got["x"] = "y"
	if again, _ := s.GetFixedLabelIDs(ctx, labelNames); len(again) != len(ids) {
		t.Error("the returned map is shared")
	}
	if err := s.ReplaceFixedLabelIDs(ctx, labelMap("LB_")); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetFixedLabelIDs(ctx, labelNames); !reflect.DeepEqual(got, labelMap("LB_")) {
		t.Errorf("after replace: %v", got)
	}
	var logs int
	s.db.QueryRow("SELECT COUNT(*) FROM label_id_log").Scan(&logs)
	if logs != 1 {
		t.Errorf("replace log lines = %d, want 1", logs)
	}
}

func TestFixedLabelIDsNamesComeFromTheCaller(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	// An old set with fewer names: a later version expects one more.
	old := labelMap("LA_")
	delete(old, "factory:needs-human")
	if err := s.SetFixedLabelIDs(ctx, old); err != nil {
		t.Fatalf("a map of other names: %v", err)
	}
	if m, err := s.GetFixedLabelIDs(ctx, labelNames); !errors.Is(err, store.ErrLabelNamesMissing) || m != nil || errors.Is(err, store.ErrDamaged) {
		t.Errorf("missing name = %v, %v; want nil, ErrLabelNamesMissing and not damage", m, err)
	}
	// Extra stored names are returned.
	if m, err := s.GetFixedLabelIDs(ctx, labelNames[:2]); err != nil || len(m) != len(old) {
		t.Errorf("fewer expected names = %v, %v; want all %d stored", m, err, len(old))
	}
	if _, err := s.GetFixedLabelIDs(ctx, nil); !errors.Is(err, store.ErrBadLabelIDs) {
		t.Errorf("no expected names: %v", err)
	}
	if _, err := s.GetFixedLabelIDs(ctx, []string{""}); !errors.Is(err, store.ErrBadLabelIDs) {
		t.Errorf("empty expected name: %v", err)
	}
	// The grown set replaces the old one on purpose.
	if err := s.ReplaceFixedLabelIDs(ctx, labelMap("LA_")); err != nil {
		t.Fatal(err)
	}
	if m, err := s.GetFixedLabelIDs(ctx, labelNames); err != nil || len(m) != len(labelNames) {
		t.Errorf("after growing = %v, %v", m, err)
	}
}

func TestFixedLabelIDsRefuseBadMaps(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	mut := func(f func(m map[string]string)) map[string]string {
		m := labelMap("LA_")
		f(m)
		return m
	}
	tests := map[string]map[string]string{
		"nil":           nil,
		"empty":         {},
		"empty name":    mut(func(m map[string]string) { m[""] = "LA_x" }),
		"space in name": mut(func(m map[string]string) { m["a b"] = "LA_x" }),
		"empty id":      mut(func(m map[string]string) { m[labelNames[0]] = "" }),
		"space in id":   mut(func(m map[string]string) { m[labelNames[0]] = "a b" }),
		"same id twice": mut(func(m map[string]string) { m[labelNames[1]] = m[labelNames[0]] }),
	}
	for name, m := range tests {
		if err := s.SetFixedLabelIDs(ctx, m); !errors.Is(err, store.ErrBadLabelIDs) {
			t.Errorf("set %s: %v, want ErrBadLabelIDs", name, err)
		}
		if err := s.ReplaceFixedLabelIDs(ctx, m); !errors.Is(err, store.ErrBadLabelIDs) {
			t.Errorf("replace %s: %v, want ErrBadLabelIDs", name, err)
		}
	}
	if _, err := s.GetFixedLabelIDs(ctx, labelNames); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused call stored ids: %v", err)
	}
	if _, err := s.db.Exec("INSERT INTO label_ids (name, id) VALUES ('x', '')"); err == nil {
		t.Error("the database took an empty id")
	}
}

func TestFixedLabelIDsSurviveReopen(t *testing.T) {
	ctx := context.Background()
	path := tempPath(t)
	s, _ := Open(ctx, path)
	s.SetFixedLabelIDs(ctx, labelMap("LA_"))
	s.Close()
	s, _ = Open(ctx, path)
	defer s.Close()
	if got, err := s.GetFixedLabelIDs(ctx, labelNames); err != nil || !reflect.DeepEqual(got, labelMap("LA_")) {
		t.Errorf("after reopen: %v, %v", got, err)
	}
}

// --- EndDamaged and worked -----------------------------------------------------------

func TestEndDamagedSetsWorkedWhenStartedAtIsSet(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	r := newRun("hand", 3)
	r.Phase = api.PhaseWorking
	st := t0.Add(time.Minute)
	r.StartedAt = &st
	if err := s.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	// Both the phase and the worked columns were changed by hand.
	if _, err := s.db.Exec("UPDATE runs SET phase = 'queued', worked = 0 WHERE id = 'hand'"); err != nil {
		t.Fatal(err)
	}
	if err := s.EndDamaged(ctx, "hand"); err != nil {
		t.Fatalf("EndDamaged: %v", err)
	}
	if n, _, _ := s.CountAttempts(ctx, 3); n != 1 {
		t.Errorf("attempts = %d, want 1: the attempt was lost", n)
	}
	// A row that never started stays unworked.
	q := newRun("never", 4)
	s.CreateRun(ctx, q)
	s.db.Exec("UPDATE runs SET phase = 'held' WHERE id = 'never'")
	if err := s.EndDamaged(ctx, "never"); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := s.CountAttempts(ctx, 4); n != 0 {
		t.Errorf("a run that never started used an attempt: %d", n)
	}
}

func TestSchemaVersionIsSix(t *testing.T) {
	path := tempPath(t)
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if v := userVersion(t, path); v != 6 || latestVersion != 6 {
		t.Errorf("user_version = %d, latestVersion = %d; want 6", v, latestVersion)
	}
}

func TestRemovalRegistryCannotBeEdited(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	noteN(t, s, 3, 3)
	if _, err := s.db.Exec("DELETE FROM removals WHERE ticket = 3 AND seq = 3"); err == nil {
		t.Error("a removal row was deleted")
	}
	if _, err := s.db.Exec("UPDATE removals SET event_id = 'x' WHERE seq = 1"); err == nil {
		t.Error("a removal row was updated")
	}
	if n, _ := s.LatestRemoval(ctx, 3); n != 3 {
		t.Errorf("latest = %d", n)
	}
}

// If the registry rows are deleted by hand, a number that other tables
// remember is never given again.
func TestRemovalNumberNeverComesBack(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	noteN(t, s, 3, 4)
	if _, err := s.ResetCountsFor(ctx, 3, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.PlanTicketAction(ctx, plan("pb", 3, store.ActionPutBackComment, 4)); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DROP TRIGGER removals_no_delete", "DELETE FROM removals"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// The action remembers 4, so the next number is 5.
	if n, err := s.NoteRemoval(ctx, 3, "LUE_new", t0.Add(time.Hour)); err != nil || n != 5 {
		t.Errorf("after deleting the registry = %d, %v; want 5", n, err)
	}
	// With the action row gone as well, the count reset remembers 2.
	s.db.Exec("DELETE FROM removals")
	s.db.Exec("DELETE FROM ticket_actions")
	if n, err := s.NoteRemoval(ctx, 3, "LUE_new2", t0.Add(2*time.Hour)); err != nil || n != 3 {
		t.Errorf("with only the count reset left = %d, %v; want 3", n, err)
	}
}

func TestNoteRemovalRefusesOlderNewEvents(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.NoteRemoval(ctx, 3, "LUE_1", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NoteRemoval(ctx, 3, "LUE_old", t0); !errors.Is(err, store.ErrRemovalOutOfOrder) {
		t.Errorf("older new event: %v, want ErrRemovalOutOfOrder", err)
	}
	if n, _ := s.LatestRemoval(ctx, 3); n != 1 {
		t.Errorf("a refused call gave a number: %d", n)
	}
	// An equal time is allowed.
	if n, err := s.NoteRemoval(ctx, 3, "LUE_2", t0.Add(time.Hour)); err != nil || n != 2 {
		t.Errorf("equal time = %d, %v", n, err)
	}
	// A replay returns its number whatever time is passed.
	if n, err := s.NoteRemoval(ctx, 3, "LUE_1", t0.Add(-time.Hour)); err != nil || n != 1 {
		t.Errorf("replay with an old time = %d, %v; want 1", n, err)
	}
	// Another ticket has its own clock.
	if n, err := s.NoteRemoval(ctx, 4, "LUE_3", t0); err != nil || n != 1 {
		t.Errorf("other ticket = %d, %v", n, err)
	}
}
