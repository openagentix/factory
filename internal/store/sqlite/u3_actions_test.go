package sqlite

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/store"
)

func plan(key string, ticket int, kind string, removal int64) store.TicketActionPlan {
	return store.TicketActionPlan{Key: key, Ticket: ticket, Kind: kind, Removal: removal}
}

// noteN notes n removals for a ticket, so the numbers 1 to n exist.
func noteN(t *testing.T, s *Store, ticket, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		got, err := s.NoteRemoval(context.Background(), ticket, fmt.Sprintf("LUE_%d_%d", ticket, i), t0.Add(time.Duration(i)*time.Minute))
		if err != nil || got != int64(i) {
			t.Fatalf("NoteRemoval %d = %d, %v", i, got, err)
		}
	}
}

func TestTicketActionLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := t0.Add(time.Hour)
	s.now = func() time.Time { return now }
	if _, err := s.GetTicketAction(ctx, "needs_human/5/9/x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	noteN(t, s, 5, 10)
	p := plan("needs_human/5/9/attempts/comment", 5, store.ActionNeedsHumanComment, 9)
	if err := s.PlanTicketAction(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTicketAction(ctx, p.Key)
	if err != nil || got.State != store.StepPlanned || got.HostRef != "" || got.TicketActionPlan != p || !got.CreatedAt.Equal(now) || !got.DoneAt.IsZero() {
		t.Fatalf("planned = %+v, %v", got, err)
	}
	if done, _ := s.TicketActionDone(ctx, 5, store.ActionNeedsHumanComment, 9); done {
		t.Error("a planned action reads as done")
	}
	// Planning again, planned or done, is a no-op.
	if err := s.PlanTicketAction(ctx, p); err != nil {
		t.Errorf("plan again: %v", err)
	}
	now = now.Add(time.Minute)
	if err := s.MarkTicketActionDone(ctx, p.Key, "9876543"); err != nil {
		t.Fatal(err)
	}
	if err := s.PlanTicketAction(ctx, p); err != nil {
		t.Errorf("plan after done: %v", err)
	}
	got, _ = s.GetTicketAction(ctx, p.Key)
	if got.State != store.StepDone || got.HostRef != "9876543" || !got.DoneAt.Equal(now) {
		t.Errorf("done = %+v", got)
	}
	if err := s.MarkTicketActionDone(ctx, p.Key, "9876543"); err != nil {
		t.Errorf("same ref again: %v", err)
	}
	if err := s.MarkTicketActionDone(ctx, p.Key, "1111"); !errors.Is(err, store.ErrActionConflict) {
		t.Errorf("other ref: %v", err)
	}
	if done, _ := s.TicketActionDone(ctx, 5, store.ActionNeedsHumanComment, 9); !done {
		t.Error("a done action reads as not done")
	}
	if done, _ := s.TicketActionDone(ctx, 5, store.ActionNeedsHumanComment, 10); done {
		t.Error("done for another removal")
	}
	if done, _ := s.TicketActionDone(ctx, 6, store.ActionNeedsHumanComment, 9); done {
		t.Error("done for another ticket")
	}
}

func TestTicketActionRefusals(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	noteN(t, s, 5, 10)
	noteN(t, s, 6, 1)
	p := plan("k/1", 5, store.ActionPutBackComment, 9)
	if err := s.PlanTicketAction(ctx, p); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]store.TicketActionPlan{
		"ticket":  plan("k/1", 6, store.ActionPutBackComment, 9),
		"kind":    plan("k/1", 5, store.ActionPutBackLabel, 9),
		"removal": plan("k/1", 5, store.ActionPutBackComment, 10),
	} {
		if err := s.PlanTicketAction(ctx, o); !errors.Is(err, store.ErrActionConflict) {
			t.Errorf("%s: %v, want ErrActionConflict", name, err)
		}
	}
	for name, o := range map[string]store.TicketActionPlan{
		"no key":                        plan("", 5, "put_back_comment", 0),
		"key space":                     plan("a b", 5, "put_back_comment", 0),
		"long key":                      plan(string(make([]byte, 201)), 5, "put_back_comment", 0),
		"ticket 0":                      plan("k/2", 0, "put_back_comment", 0),
		"no kind":                       plan("k/2", 5, "", 0),
		"kind shape":                    plan("k/2", 5, "Put Back", 0),
		"long kind":                     plan("k/2", 5, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 0),
		"removal < 0":                   plan("k/2", 5, "put_back_comment", -1),
		"removal 0 for a put-back":      plan("k/2", 5, store.ActionPutBackComment, 0),
		"removal 0 for an unknown kind": plan("k/2", 5, "something_else", 0),
		"removal never noted":           plan("k/2", 5, store.ActionPutBackComment, 11),
		"removal of another ticket":     plan("k/2", 6, store.ActionPutBackComment, 2),
	} {
		if err := s.PlanTicketAction(ctx, o); !errors.Is(err, store.ErrBadAction) {
			t.Errorf("%s: %v, want ErrBadAction", name, err)
		}
	}
	for _, ref := range []string{"", " ", "a b", "x\n", "café"} {
		if err := s.MarkTicketActionDone(ctx, "k/1", ref); !errors.Is(err, store.ErrBadAction) {
			t.Errorf("ref %q: %v, want ErrBadAction", ref, err)
		}
	}
	if err := s.MarkTicketActionDone(ctx, "k/none", "1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown key: %v", err)
	}
	if a, _ := s.GetTicketAction(ctx, "k/1"); a.State != store.StepPlanned {
		t.Errorf("a refused call changed the action: %+v", a)
	}
	// The database refuses a done row with no ref, and an unknown state.
	if _, err := s.db.Exec("INSERT INTO ticket_actions (action, ticket, kind, removal, state, host_ref, created_at, done_at) VALUES ('z', 1, 'x', 0, 'done', '', 'a', 'b')"); err == nil {
		t.Error("the database took a done action with no ref")
	}
	if _, err := s.db.Exec("INSERT INTO ticket_actions (action, ticket, kind, removal, state, host_ref, created_at) VALUES ('z', 1, 'x', 0, 'odd', '', 'a')"); err == nil {
		t.Error("the database took an unknown state")
	}
}

func TestTicketActionListsAndLatestRemoval(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	noteN(t, s, 5, 10)
	noteN(t, s, 6, 50)
	if l, err := s.ListTicketActions(ctx, 5); err != nil || l == nil || len(l) != 0 {
		t.Errorf("empty list = %v, %v", l, err)
	}
	if n, found, err := s.LatestDoneRemoval(ctx, 5, store.ActionPutBackComment); err != nil || n != 0 || found {
		t.Errorf("none = %d, %v, %v", n, found, err)
	}
	for i, r := range []int64{4, 9, 7} {
		k := "put_back/5/" + string(rune('a'+i))
		s.PlanTicketAction(ctx, plan(k, 5, store.ActionPutBackComment, r))
		if r != 9 { // the removal 9 stays planned
			s.MarkTicketActionDone(ctx, k, "100")
		}
	}
	s.PlanTicketAction(ctx, plan("other", 6, store.ActionPutBackComment, 50))
	s.MarkTicketActionDone(ctx, "other", "5")
	l, err := s.ListTicketActions(ctx, 5)
	if err != nil || len(l) != 3 || l[0].Removal != 4 || l[1].Removal != 9 || l[2].Removal != 7 {
		t.Errorf("list = %+v, %v", l, err)
	}
	if n, found, _ := s.LatestDoneRemoval(ctx, 5, store.ActionPutBackComment); n != 7 || !found {
		t.Errorf("latest done removal = %d, %v, want 7 (9 is only planned)", n, found)
	}
	if n, found, _ := s.LatestDoneRemoval(ctx, 5, store.ActionNeedsHumanComment); n != 0 || found {
		t.Errorf("other kind = %d, %v", n, found)
	}
	// A needs-human comment with no removal is not "a removal".
	s.PlanTicketAction(ctx, plan("nh0", 5, store.ActionNeedsHumanComment, 0))
	s.MarkTicketActionDone(ctx, "nh0", "55")
	if n, found, _ := s.LatestDoneRemoval(ctx, 5, store.ActionNeedsHumanComment); n != 0 || found {
		t.Errorf("a done action with no removal = %d, %v", n, found)
	}
	if done, _ := s.TicketActionDone(ctx, 5, store.ActionNeedsHumanComment, 0); !done {
		t.Error("the needs-human comment with no removal reads as not done")
	}
	if _, err := s.ListTicketActions(ctx, 0); !errors.Is(err, store.ErrBadArgument) {
		t.Errorf("ticket 0: %v, want ErrBadArgument", err)
	}
}

func TestTicketActionsSurviveReopenAndRaces(t *testing.T) {
	ctx := context.Background()
	path := tempPath(t)
	s, _ := Open(ctx, path)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.PlanTicketAction(ctx, plan("k", 5, store.ActionNeedsHumanLabel, 0)); err != nil {
				t.Error(err)
			}
			if err := s.MarkTicketActionDone(ctx, "k", "factory:needs-human"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	s.Close()
	s, _ = Open(ctx, path)
	defer s.Close()
	a, err := s.GetTicketAction(ctx, "k")
	if err != nil || a.State != store.StepDone || a.HostRef != "factory:needs-human" {
		t.Errorf("after reopen: %+v, %v", a, err)
	}
}
