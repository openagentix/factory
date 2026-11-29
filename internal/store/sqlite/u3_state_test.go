package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

// --- count resets by removal ----------------------------------------------

func TestResetCountsForRecordsRemoval(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	endRun(t, s, "b", 3, api.TaskImplement, api.EndClaimLost)
	endRun(t, s, "c", 3, api.TaskImplement, "check_failed")
	if n, err := s.CountsResetFor(ctx, 3); err != nil || n != 0 {
		t.Fatalf("before = %d, %v", n, err)
	}
	for _, bad := range []int64{0, -4} {
		if _, err := s.ResetCountsFor(ctx, 3, bad); err == nil {
			t.Errorf("removal %d accepted", bad)
		}
	}
	if _, err := s.ResetCountsFor(ctx, 0, 5); err == nil {
		t.Error("ticket 0 accepted")
	}
	attempts, _, _ := s.CountAttempts(ctx, 3)
	n, err := s.ResetCountsFor(ctx, 3, 50)
	if err != nil || n != 2 {
		t.Fatalf("ResetCountsFor = %d, %v; want 2", n, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 50 {
		t.Errorf("CountsResetFor = %d, want 50", got)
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
	// New cut-off, then the same and an older removal change nothing.
	endRun(t, s, "d", 3, api.TaskImplement, api.EndCutOff)
	var logs int
	s.db.QueryRow("SELECT COUNT(*) FROM count_resets WHERE ticket = 3").Scan(&logs)
	for _, id := range []int64{50, 49, 1} {
		if n, err := s.ResetCountsFor(ctx, 3, id); err != nil || n != 0 {
			t.Errorf("removal %d again = %d, %v; want 0, nil", id, n, err)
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
	if n, _ := s.ResetCountsFor(ctx, 3, 60); n != 1 {
		t.Errorf("newer removal reset %d, want 1", n)
	}
	if n, err := s.ResetCountsFor(ctx, 3, 70); err != nil || n != 0 {
		t.Errorf("empty reset = %d, %v", n, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 70 {
		t.Errorf("CountsResetFor = %d, want 70", got)
	}
}

func TestResetCountsKeepsWorkingAndHasNoRemoval(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	if n, err := s.ResetCounts(ctx, 3); err != nil || n != 1 {
		t.Fatalf("ResetCounts = %d, %v", n, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 0 {
		t.Errorf("CountsResetFor after ResetCounts = %d, want 0", got)
	}
	if n, err := s.ResetCountsFor(ctx, 3, 5); err != nil || n != 0 {
		t.Errorf("= %d, %v", n, err)
	}
	if got, _ := s.CountsResetFor(ctx, 3); got != 5 {
		t.Errorf("= %d, want 5", got)
	}
}

func TestResetLedgerRuleStillHolds(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	endRun(t, s, "a", 3, api.TaskImplement, api.EndCutOff)
	if _, err := s.ResetCountsFor(ctx, 3, 5); err != nil {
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
	var wg sync.WaitGroup
	for i := int64(1); i <= 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.ResetCountsFor(ctx, 3, i*10); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got, _ := s.CountsResetFor(ctx, 3); got != 80 {
		t.Errorf("CountsResetFor = %d, want 80", got)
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
	if n, err := s.ResetCountsFor(ctx, 3, 9); err != nil || n != 1 {
		t.Errorf("ResetCountsFor = %d, %v", n, err)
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

func TestCountStartedSinceNamesDamagedRows(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	h := t0.Add(10 * time.Minute)
	startedRun(t, s, "good", api.TaskImplement, 1, &h)
	startedRun(t, s, "bad", api.TaskImplement, 2, &h)
	if _, err := s.db.Exec("UPDATE runs SET body = 'not json' WHERE id = 'bad'"); err != nil {
		t.Fatal(err)
	}
	n, d, err := s.CountStartedSince(ctx, api.TaskImplement, t0)
	if err != nil || n != 2 || !reflect.DeepEqual(d, []string{"bad"}) {
		t.Errorf("= %d, %v, %v; want 2 and bad named (counted by its column)", n, d, err)
	}
	// A damaged row that was ended is counted and no longer named.
	if err := s.EndDamaged(ctx, "bad"); err != nil {
		t.Fatal(err)
	}
	n, d, _ = s.CountStartedSince(ctx, api.TaskImplement, t0)
	if n != 2 || len(d) != 0 {
		t.Errorf("after EndDamaged = %d, %v", n, d)
	}
}

// --- fixed label ids -------------------------------------------------------------

func labelMap(prefix string) map[string]string {
	m := map[string]string{}
	for i, name := range githost.FixedLabels() {
		m[name] = prefix + string(rune('a'+i))
	}
	return m
}

func TestFixedLabelIDs(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if m, err := s.GetFixedLabelIDs(ctx); !errors.Is(err, store.ErrNotFound) || m != nil {
		t.Fatalf("unset = %v, %v; want nil, ErrNotFound", m, err)
	}
	ids := labelMap("LA_")
	if err := s.SetFixedLabelIDs(ctx, ids); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetFixedLabelIDs(ctx); err != nil || !reflect.DeepEqual(got, ids) {
		t.Errorf("get = %v, %v", got, err)
	}
	if err := s.SetFixedLabelIDs(ctx, labelMap("LA_")); err != nil {
		t.Errorf("same ids again: %v", err)
	}
	if err := s.SetFixedLabelIDs(ctx, labelMap("LB_")); !errors.Is(err, store.ErrLabelIDsConflict) {
		t.Errorf("other ids: %v, want ErrLabelIDsConflict", err)
	}
	if got, _ := s.GetFixedLabelIDs(ctx); !reflect.DeepEqual(got, ids) {
		t.Errorf("a refused write changed the ids: %v", got)
	}
	// The result is a copy.
	got, _ := s.GetFixedLabelIDs(ctx)
	got["x"] = "y"
	if again, _ := s.GetFixedLabelIDs(ctx); len(again) != len(ids) {
		t.Error("the returned map is shared")
	}
	if err := s.ReplaceFixedLabelIDs(ctx, labelMap("LB_")); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetFixedLabelIDs(ctx); !reflect.DeepEqual(got, labelMap("LB_")) {
		t.Errorf("after replace: %v", got)
	}
	var logs int
	s.db.QueryRow("SELECT COUNT(*) FROM label_id_log").Scan(&logs)
	if logs != 1 {
		t.Errorf("replace log lines = %d, want 1", logs)
	}
}

func TestFixedLabelIDsRefuseBadMaps(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	good := labelMap("LA_")
	mut := func(f func(m map[string]string)) map[string]string {
		m := labelMap("LA_")
		f(m)
		return m
	}
	first := githost.FixedLabels()[0]
	second := githost.FixedLabels()[1]
	tests := map[string]map[string]string{
		"nil":           nil,
		"empty":         {},
		"missing name":  mut(func(m map[string]string) { delete(m, first) }),
		"extra name":    mut(func(m map[string]string) { m["factory:other"] = "LA_x" }),
		"empty id":      mut(func(m map[string]string) { m[first] = "" }),
		"space in id":   mut(func(m map[string]string) { m[first] = "a b" }),
		"same id twice": mut(func(m map[string]string) { m[second] = m[first] }),
	}
	for name, m := range tests {
		if err := s.SetFixedLabelIDs(ctx, m); !errors.Is(err, store.ErrBadLabelIDs) {
			t.Errorf("set %s: %v, want ErrBadLabelIDs", name, err)
		}
		if err := s.ReplaceFixedLabelIDs(ctx, m); !errors.Is(err, store.ErrBadLabelIDs) {
			t.Errorf("replace %s: %v, want ErrBadLabelIDs", name, err)
		}
	}
	if _, err := s.GetFixedLabelIDs(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused call stored ids: %v", err)
	}
	// A partial set in the table is damage, never a partial map.
	if err := s.SetFixedLabelIDs(ctx, good); err != nil {
		t.Fatal(err)
	}
	s.db.Exec("DELETE FROM label_ids WHERE name = ?", first)
	if m, err := s.GetFixedLabelIDs(ctx); !errors.Is(err, store.ErrDamaged) || m != nil {
		t.Errorf("partial = %v, %v; want nil, ErrDamaged", m, err)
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
	if got, err := s.GetFixedLabelIDs(ctx); err != nil || !reflect.DeepEqual(got, labelMap("LA_")) {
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
