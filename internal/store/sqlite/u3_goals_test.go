package sqlite

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/store"
)

var evAt = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

func goalOf(n int, lines ...string) store.Goal {
	return store.Goal{Number: n, Lines: lines, EventID: "LE_made_up_1", EventAt: evAt}
}

func TestRecordGoalAndRead(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.GetGoal(ctx, 40); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing goal: %v, want ErrNotFound", err)
	}
	// Lines are kept exactly, in order, even when they look odd.
	lines := []string{"odd <b>text</b> ; DROP TABLE goals", "second", "third é"}
	res, err := s.RecordGoal(ctx, goalOf(40, lines...))
	if err != nil || res != (store.RecordResult{Created: true, Approved: true}) {
		t.Fatalf("RecordGoal = %+v, %v", res, err)
	}
	got, err := s.GetGoal(ctx, 40)
	if err != nil {
		t.Fatal(err)
	}
	want := store.Goal{Number: 40, Lines: lines, Approved: true, EventID: "LE_made_up_1", EventAt: evAt, LatestEventID: "LE_made_up_1", LatestEventAt: evAt}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("GetGoal = %+v, want %+v", got, want)
	}
}

func TestRecordGoalSameLinesIsNoop(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.RecordGoal(ctx, goalOf(40, "a", "b")); err != nil {
		t.Fatal(err)
	}
	again := goalOf(40, "a", "b")
	again.EventID = "LE_made_up_2"
	res, err := s.RecordGoal(ctx, again)
	if err != nil || res != (store.RecordResult{Created: false, Approved: true}) {
		t.Fatalf("same lines again = %+v, %v; want not created, approved", res, err)
	}
	// After an un-approve the result says so: it is not "approved now".
	s.UnapproveGoal(ctx, 40)
	res, err = s.RecordGoal(ctx, again)
	if err != nil || res != (store.RecordResult{Created: false, Approved: false}) {
		t.Fatalf("same lines after un-approve = %+v, %v", res, err)
	}
	if g, _ := s.GetGoal(ctx, 40); g.EventID != "LE_made_up_1" {
		t.Errorf("a no-op changed the event id: %q", g.EventID)
	}
}

func TestRecordGoalOtherLinesIsRefusedAndNeverLeaksText(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.RecordGoal(ctx, goalOf(40, "a", "b")); err != nil {
		t.Fatal(err)
	}
	for name, lines := range map[string][]string{
		"changed":  {"a", "SECRET-LINE"},
		"fewer":    {"a"},
		"more":     {"a", "b", "c"},
		"reorder":  {"b", "a"},
		"case":     {"A", "b"},
		"trailing": {"a", "b."},
	} {
		_, err := s.RecordGoal(ctx, goalOf(40, lines...))
		if !errors.Is(err, store.ErrGoalConflict) {
			t.Errorf("%s: %v, want ErrGoalConflict", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRET-LINE") {
			t.Errorf("%s: the error holds a line", name)
		}
	}
	if g, _ := s.GetGoal(ctx, 40); !reflect.DeepEqual(g.Lines, []string{"a", "b"}) {
		t.Errorf("lines were rewritten: %v", g.Lines)
	}
}

func TestRecordGoalRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	long := strings.Repeat("x", api.MaxGoalLineRune+1)
	tests := map[string]store.Goal{
		"number 0":       goalOf(0, "a"),
		"no lines":       goalOf(40),
		"four lines":     goalOf(40, "a", "b", "c", "d"),
		"empty line":     goalOf(40, "a", ""),
		"long line":      goalOf(40, long),
		"bad utf8":       goalOf(40, "a\xffb"),
		"no event id":    {Number: 40, Lines: []string{"a"}, EventAt: evAt},
		"event id blank": {Number: 40, Lines: []string{"a"}, EventID: "a b", EventAt: evAt},
		"no event time":  {Number: 40, Lines: []string{"a"}, EventID: "LE_1"},
	}
	for name, g := range tests {
		_, err := s.RecordGoal(ctx, g)
		if !errors.Is(err, store.ErrBadGoal) {
			t.Errorf("%s: %v, want ErrBadGoal", name, err)
		}
		if _, err := s.GetGoal(ctx, 40); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: a bad call stored a goal", name)
		}
	}
	// 200 runes is allowed, counted in runes.
	if _, err := s.RecordGoal(ctx, goalOf(41, strings.Repeat("é", api.MaxGoalLineRune))); err != nil {
		t.Errorf("200 runes: %v", err)
	}
}

func TestGoalUnapproveAndReapprove(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	at2 := evAt.Add(time.Hour)
	if err := s.UnapproveGoal(ctx, 40); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown goal: %v", err)
	}
	if _, err := s.ReapproveGoal(ctx, 40, []string{"a", "b"}, "LE_2", at2); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("reapprove unknown goal: %v", err)
	}
	s.RecordGoal(ctx, goalOf(40, "a", "b"))
	if err := s.UnapproveGoal(ctx, 40); err != nil {
		t.Fatal(err)
	}
	g, _ := s.GetGoal(ctx, 40)
	if g.Approved || !reflect.DeepEqual(g.Lines, []string{"a", "b"}) {
		t.Errorf("after un-approve: %+v", g)
	}
	// Other lines are refused and the text is not in the error.
	_, err := s.ReapproveGoal(ctx, 40, []string{"a", "SECRET-LINE"}, "LE_2", at2)
	if !errors.Is(err, store.ErrGoalConflict) || strings.Contains(err.Error(), "SECRET-LINE") {
		t.Errorf("other lines: %v", err)
	}
	if _, err := s.ReapproveGoal(ctx, 40, []string{"a"}, "LE_2", at2); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("fewer lines: %v", err)
	}
	if _, err := s.ReapproveGoal(ctx, 40, []string{"a", "b"}, "", at2); !errors.Is(err, store.ErrBadGoal) {
		t.Errorf("no event: %v", err)
	}
	if _, err := s.ReapproveGoal(ctx, 40, []string{"a", "b"}, "LE_2", time.Time{}); !errors.Is(err, store.ErrBadGoal) {
		t.Errorf("no time: %v", err)
	}
	if g, _ := s.GetGoal(ctx, 40); g.Approved {
		t.Error("a refused call approved the goal")
	}
	// RecordGoal does not approve again, only ReapproveGoal does.
	s.RecordGoal(ctx, goalOf(40, "a", "b"))
	if g, _ := s.GetGoal(ctx, 40); g.Approved {
		t.Error("RecordGoal approved a goal again")
	}
	if _, err := s.ReapproveGoal(ctx, 40, []string{"a", "b"}, "LE_2", at2); err != nil {
		t.Fatal(err)
	}
	g, _ = s.GetGoal(ctx, 40)
	if !g.Approved || g.EventID != "LE_made_up_1" || !g.EventAt.Equal(evAt) || g.LatestEventID != "LE_2" || !g.LatestEventAt.Equal(at2) {
		t.Errorf("after reapprove: %+v", g)
	}
	// The same event again is a no-op, even after another un-approve.
	s.UnapproveGoal(ctx, 40)
	if _, err := s.ReapproveGoal(ctx, 40, []string{"a", "b"}, "LE_2", at2); err != nil {
		t.Errorf("same event again: %v", err)
	}
	if g, _ := s.GetGoal(ctx, 40); g.Approved {
		t.Error("a replayed event approved the goal again")
	}
	var logs, events int
	s.db.QueryRow("SELECT COUNT(*) FROM goal_log WHERE goal = 40").Scan(&logs)
	s.db.QueryRow("SELECT COUNT(*) FROM goal_events WHERE goal = 40").Scan(&events)
	if logs != 3 || events != 2 {
		t.Errorf("log rows = %d (want 3), event rows = %d (want 2)", logs, events)
	}
	// An event of another goal is refused.
	s.RecordGoal(ctx, store.Goal{Number: 41, Lines: []string{"x"}, EventID: "LE_other", EventAt: evAt})
	s.UnapproveGoal(ctx, 41)
	if _, err := s.ReapproveGoal(ctx, 41, []string{"x"}, "LE_2", at2); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("event of another goal: %v", err)
	}
	if _, err := s.RecordGoal(ctx, store.Goal{Number: 42, Lines: []string{"x"}, EventID: "LE_2", EventAt: evAt}); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("record with an event of another goal: %v", err)
	}
}

func TestOneEventIsNotBothApprovalAndRefusal(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	s.RecordGoal(ctx, goalOf(40, "a"))
	// An approving event cannot be recorded as a refusal.
	_, err := s.RecordGoalRefusal(ctx, store.GoalRefusal{EventID: "LE_made_up_1", Goal: 40, Reason: store.RefusedUnreadable})
	if !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("refusal of an approving event: %v", err)
	}
	// A refusing event cannot approve: new goal, existing goal, and reapprove.
	s.RecordGoalRefusal(ctx, store.GoalRefusal{EventID: "LE_r", Goal: 41, Reason: store.RefusedUnreadable})
	if _, err := s.RecordGoal(ctx, store.Goal{Number: 41, Lines: []string{"a"}, EventID: "LE_r", EventAt: evAt}); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("approval by a refused event: %v", err)
	}
	if _, err := s.RecordGoal(ctx, store.Goal{Number: 40, Lines: []string{"a"}, EventID: "LE_r", EventAt: evAt}); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("no-op record by a refused event: %v", err)
	}
	s.UnapproveGoal(ctx, 40)
	if _, err := s.ReapproveGoal(ctx, 40, []string{"a"}, "LE_r", evAt); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("reapprove by a refused event: %v", err)
	}
	if _, err := s.GetGoal(ctx, 41); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused call stored goal 41: %v", err)
	}
}

func TestGoalLinesWriteRuleIsStrictReadRuleIsNot(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.RecordGoal(ctx, goalOf(40, "ok")); err != nil {
		t.Fatal(err)
	}
	s.UnapproveGoal(ctx, 40)
	for name, l := range map[string]string{
		"leading space": " a", "trailing space": "a ", "newline": "a\nb", "tab": "a\tb",
		"zero width": "a\u200bb", "override": "a\u202eb", "comment": "a <!-- b",
	} {
		if _, err := s.RecordGoal(ctx, goalOf(41, l)); !errors.Is(err, store.ErrBadGoal) {
			t.Errorf("%s: %v, want ErrBadGoal", name, err)
		}
		if _, err := s.ReapproveGoal(ctx, 40, []string{l}, "LE_x"+name, evAt); !errors.Is(err, store.ErrBadGoal) {
			t.Errorf("reapprove %s: %v, want ErrBadGoal", name, err)
		}
	}
	if _, err := s.GetGoal(ctx, 41); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a bad line stored a goal: %v", err)
	}
	// A row stored with an older, looser rule still reads.
	s.RecordGoal(ctx, store.Goal{Number: 50, Lines: []string{"fine"}, EventID: "LE_50", EventAt: evAt})
	s.db.Exec("DROP TRIGGER goal_lines_no_update")
	if _, err := s.db.Exec("UPDATE goal_lines SET text = ' loose line ' WHERE goal = 50"); err != nil {
		t.Fatal(err)
	}
	if g, err := s.GetGoal(ctx, 50); err != nil || g.Lines[0] != " loose line " {
		t.Errorf("a row with a loose line = %+v, %v", g, err)
	}
}

func TestGoalLineCannotBeReplaced(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	s.RecordGoal(ctx, goalOf(40, "a", "b"))
	for _, q := range []string{
		"INSERT OR REPLACE INTO goal_lines (goal, n, text) VALUES (40, 1, 'x')",
		"INSERT INTO goal_lines (goal, n, text) VALUES (40, 1, 'x') ON CONFLICT (goal, n) DO UPDATE SET text = 'x'",
		"REPLACE INTO goal_lines (goal, n, text) VALUES (40, 2, 'x')",
	} {
		if _, err := s.db.Exec(q); err == nil {
			t.Errorf("%q was accepted", q)
		}
	}
	if g, _ := s.GetGoal(ctx, 40); !reflect.DeepEqual(g.Lines, []string{"a", "b"}) {
		t.Errorf("lines = %v", g.Lines)
	}
}

func TestGoalApprovedValueDamaged(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	s.RecordGoal(ctx, goalOf(40, "a"))
	damage(t, s, "UPDATE goals SET approved = 7 WHERE goal = 40")
	if g, err := s.GetGoal(ctx, 40); !errors.Is(err, store.ErrDamaged) || g.Number != 0 {
		t.Errorf("approved = 7: %+v, %v; want ErrDamaged", g, err)
	}
}

func TestGoalEchoSetOnce(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.SetGoalEcho(ctx, 40, 555); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown goal: %v", err)
	}
	s.RecordGoal(ctx, goalOf(40, "a"))
	if g, _ := s.GetGoal(ctx, 40); g.EchoComment != 0 {
		t.Fatalf("echo before post = %d", g.EchoComment)
	}
	for _, bad := range []int64{0, -1} {
		if err := s.SetGoalEcho(ctx, 40, bad); !errors.Is(err, store.ErrBadGoal) {
			t.Errorf("echo %d: %v, want ErrBadGoal", bad, err)
		}
	}
	if err := s.SetGoalEcho(ctx, 40, 555); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGoalEcho(ctx, 40, 555); err != nil {
		t.Errorf("same id again: %v", err)
	}
	if err := s.SetGoalEcho(ctx, 40, 556); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("other id: %v, want ErrGoalConflict", err)
	}
	if g, _ := s.GetGoal(ctx, 40); g.EchoComment != 555 {
		t.Errorf("echo = %d", g.EchoComment)
	}
}

func TestGoalRefusalByEvent(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.GetGoalRefusal(ctx, "LE_x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	r := store.GoalRefusal{EventID: "LE_x", Goal: 40, Reason: store.RefusedUnreadable}
	created, err := s.RecordGoalRefusal(ctx, r)
	if err != nil || !created {
		t.Fatalf("record = %v, %v", created, err)
	}
	created, err = s.RecordGoalRefusal(ctx, r)
	if err != nil || created {
		t.Errorf("same again = %v, %v; want false, nil", created, err)
	}
	other := r
	other.Reason = store.RefusedChangedLines
	if _, err := s.RecordGoalRefusal(ctx, other); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("other reason: %v", err)
	}
	other = r
	other.Goal = 41
	if _, err := s.RecordGoalRefusal(ctx, other); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("other goal: %v", err)
	}
	for name, bad := range map[string]store.GoalRefusal{
		"no event":  {Goal: 40, Reason: store.RefusedUnreadable},
		"goal 0":    {EventID: "LE_y", Reason: store.RefusedUnreadable},
		"reason":    {EventID: "LE_y", Goal: 40, Reason: "odd"},
		"no reason": {EventID: "LE_y", Goal: 40},
	} {
		if _, err := s.RecordGoalRefusal(ctx, bad); !errors.Is(err, store.ErrBadGoal) {
			t.Errorf("%s: %v, want ErrBadGoal", name, err)
		}
	}
	// A second add of the label is another event: it gets its own comment.
	r2 := r
	r2.EventID = "LE_z"
	if created, err := s.RecordGoalRefusal(ctx, r2); err != nil || !created {
		t.Errorf("second event = %v, %v", created, err)
	}
	if err := s.SetGoalRefusalComment(ctx, "LE_nope", 9); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown event: %v", err)
	}
	if err := s.SetGoalRefusalComment(ctx, "LE_x", 0); !errors.Is(err, store.ErrBadGoal) {
		t.Errorf("comment 0: %v", err)
	}
	if err := s.SetGoalRefusalComment(ctx, "LE_x", 77); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGoalRefusalComment(ctx, "LE_x", 77); err != nil {
		t.Errorf("same comment again: %v", err)
	}
	if err := s.SetGoalRefusalComment(ctx, "LE_x", 78); !errors.Is(err, store.ErrGoalConflict) {
		t.Errorf("other comment: %v", err)
	}
	got, err := s.GetGoalRefusal(ctx, "LE_x")
	want := store.GoalRefusal{EventID: "LE_x", Goal: 40, Reason: store.RefusedUnreadable, Comment: 77}
	if err != nil || got != want {
		t.Errorf("GetGoalRefusal = %+v, %v", got, err)
	}
	// Recording again after the comment is set leaves the comment.
	if created, err := s.RecordGoalRefusal(ctx, r); err != nil || created {
		t.Errorf("record after comment = %v, %v", created, err)
	}
	if got, _ := s.GetGoalRefusal(ctx, "LE_x"); got.Comment != 77 {
		t.Errorf("comment lost: %+v", got)
	}
}

func TestGoalLinesCannotBeChangedByTheDatabase(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	s.RecordGoal(ctx, goalOf(40, "a", "b"))
	if _, err := s.db.Exec("UPDATE goal_lines SET text = 'x' WHERE goal = 40"); err == nil {
		t.Error("a line was updated")
	}
	if _, err := s.db.Exec("DELETE FROM goal_lines WHERE goal = 40"); err == nil {
		t.Error("a line was deleted")
	}
	if _, err := s.db.Exec("INSERT INTO goal_lines (goal, n, text) VALUES (40, 4, 'x')"); err == nil {
		t.Error("a fourth line was accepted")
	}
	if _, err := s.db.Exec("INSERT INTO goal_lines (goal, n, text) VALUES (40, 3, '')"); err == nil {
		t.Error("an empty line was accepted")
	}
}

func TestDamagedGoalIsAnErrorNotAGoal(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	s.RecordGoal(ctx, goalOf(40, "a", "b"))
	// A gap in the line numbers: drop the triggers by hand, as a person could.
	for _, tr := range []string{"goal_lines_no_update", "goal_lines_no_delete"} {
		if _, err := s.db.Exec("DROP TRIGGER " + tr); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("DELETE FROM goal_lines WHERE goal = 40 AND n = 1"); err != nil {
		t.Fatal(err)
	}
	if g, err := s.GetGoal(ctx, 40); !errors.Is(err, store.ErrDamaged) || g.Number != 0 {
		t.Errorf("GetGoal = %+v, %v; want a zero goal and ErrDamaged", g, err)
	}
	if _, err := s.db.Exec("DELETE FROM goal_lines WHERE goal = 40"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetGoal(ctx, 40); !errors.Is(err, store.ErrDamaged) {
		t.Errorf("a goal with no lines: %v, want ErrDamaged", err)
	}
}

func TestGoalsSurviveReopen(t *testing.T) {
	ctx := context.Background()
	path := tempPath(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	s.RecordGoal(ctx, goalOf(40, "a", "b"))
	s.SetGoalEcho(ctx, 40, 5)
	s.RecordGoalRefusal(ctx, store.GoalRefusal{EventID: "LE_x", Goal: 40, Reason: store.RefusedChangedLines})
	s.UnapproveGoal(ctx, 40)
	s.ReapproveGoal(ctx, 40, []string{"a", "b"}, "LE_2", evAt.Add(time.Hour))
	s.UnapproveGoal(ctx, 40)
	s.Close()
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := s.GetGoal(ctx, 40)
	want := store.Goal{Number: 40, Lines: []string{"a", "b"}, EventID: "LE_made_up_1", EventAt: evAt, LatestEventID: "LE_2", LatestEventAt: evAt.Add(time.Hour), EchoComment: 5}
	if err != nil || !reflect.DeepEqual(g, want) {
		t.Errorf("after reopen: %+v, %v", g, err)
	}
	if r, err := s.GetGoalRefusal(ctx, "LE_x"); err != nil || r.Reason != store.RefusedChangedLines {
		t.Errorf("refusal after reopen: %+v, %v", r, err)
	}
}

func TestGoalConcurrentRecord(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.RecordGoal(ctx, goalOf(40, "a", "b"))
			if err != nil {
				t.Error(err)
			}
			if res.Created {
				mu.Lock()
				created++
				mu.Unlock()
			}
			if err := s.SetGoalEcho(ctx, 40, 9); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Errorf("created %d times, want 1", created)
	}
}

func TestReapproveResultAndOrder(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	lines := []string{"a", "b"}
	s.RecordGoal(ctx, goalOf(40, lines...))
	later := evAt.Add(time.Hour)
	// Already approved: a new event is recorded, nothing flips.
	res, err := s.ReapproveGoal(ctx, 40, lines, "LE_2", later)
	if err != nil || res != (store.ApproveResult{Approved: true, Changed: false}) {
		t.Errorf("approved goal = %+v, %v", res, err)
	}
	s.UnapproveGoal(ctx, 40)
	// A replay after the un-approve says: not approved, not changed.
	res, err = s.ReapproveGoal(ctx, 40, lines, "LE_2", later)
	if err != nil || res != (store.ApproveResult{Approved: false, Changed: false}) {
		t.Errorf("replay = %+v, %v; want not approved, not changed", res, err)
	}
	// A new event older than the latest one is refused. Equal is allowed.
	if _, err := s.ReapproveGoal(ctx, 40, lines, "LE_old", evAt); !errors.Is(err, store.ErrGoalOutOfOrder) {
		t.Errorf("older event: %v, want ErrGoalOutOfOrder", err)
	}
	if g, _ := s.GetGoal(ctx, 40); g.Approved || g.LatestEventID != "LE_2" {
		t.Errorf("a refused call changed the goal: %+v", g)
	}
	res, err = s.ReapproveGoal(ctx, 40, lines, "LE_3", later)
	if err != nil || res != (store.ApproveResult{Approved: true, Changed: true}) {
		t.Errorf("new event = %+v, %v; want approved, changed", res, err)
	}
}

func TestListApprovedGoals(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	got, err := s.ListApprovedGoals(ctx)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty store: %v %v", got, err)
	}
	for _, n := range []int{50, 7, 41} {
		g := goalOf(n, "a")
		g.EventID = "LE_made_up_" + string(rune('a'+n%26))
		if _, err := s.RecordGoal(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	if got, err = s.ListApprovedGoals(ctx); err != nil || !reflect.DeepEqual(got, []int{7, 41, 50}) {
		t.Fatalf("%v %v", got, err)
	}
	if err := s.UnapproveGoal(ctx, 41); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.ListApprovedGoals(ctx); !reflect.DeepEqual(got, []int{7, 50}) {
		t.Fatalf("after un-approve: %v", got)
	}
	s.Close()
	if _, err := s.ListApprovedGoals(ctx); err == nil {
		t.Fatal("a closed store listed goals")
	}
}
