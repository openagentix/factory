package githost

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// runFactsSuite is run by the Fake and by the GitHub client over the test
// server. It holds what both must do the same way.
func runFactsSuite(t *testing.T, mk func(t *testing.T) *world) {
	ctx := context.Background()
	tests := []struct {
		name string
		fn   func(t *testing.T, w *world)
	}{
		{"the facts of a new issue", func(t *testing.T, w *world) {
			start := w.clock.Now()
			n := w.seedIssue("A ticket", "repo-owner", "OWNER", LabelReady)
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			owner := Identity{Login: "repo-owner", ID: w.idOf("repo-owner")}
			if f.Number != n || f.State != "open" || f.Title != "A ticket" || f.Body != "" || f.Author != owner || f.AuthorKind != AccountUser {
				t.Fatalf("facts = %+v", f)
			}
			if !f.Created.Equal(start) || f.BodyEdited || !f.BodyEditedAt.Equal(start) || f.TitleChanged || !f.TitleChangedAt.Equal(start) {
				t.Fatalf("times = %+v, want all of them %v and nothing edited", f, start)
			}
			if len(f.Labels) != 1 || f.Labels[0].Name != LabelReady || f.Labels[0].ID == "" || f.Parent != nil || !f.Complete {
				t.Fatalf("labels, parent, complete = %v %v %v", f.Labels, f.Parent, f.Complete)
			}
			if f.EventsCut || !f.TitleChangeKnown || !f.OldestEventAt.Equal(start) {
				t.Fatalf("cut %v, title known %v, oldest %v", f.EventsCut, f.TitleChangeKnown, f.OldestEventAt)
			}
			want := []LabelEvent{{Added: true, Label: LabelReady, LabelID: f.Labels[0].ID, LabelKnown: true, Actor: owner, ActorKind: AccountUser, ActorKnown: true, At: start}}
			if len(f.LabelEvents) != 1 {
				t.Fatalf("events = %+v", f.LabelEvents)
			}
			got := f.LabelEvents[0]
			if got.ID == "" {
				t.Errorf("the event has no id")
			}
			got.ID = ""
			if got != want[0] {
				t.Fatalf("event = %+v, want %+v", got, want[0])
			}
		}},
		{"label events carry the id of the actor and keep the host's order", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			alice, bob := Identity{"alice", 1001}, Identity{"bob", 1002}
			w.labelAsID(n, LabelReady, alice, true)
			w.clock.Advance(time.Minute)
			w.labelAsID(n, "bug", bob, true) // not a factory label: no event
			w.labelAsID(n, LabelNeedsHuman, bob, true)
			w.clock.Advance(time.Minute)
			w.labelAsID(n, LabelReady, bob, false)
			w.clock.Advance(time.Minute)
			// The same name, with another id: a renamed account whose login was reused.
			w.labelAsID(n, "Factory:Ready", Identity{"alice", 99}, true)
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			type row struct {
				Added bool
				Label string
				Who   Identity
			}
			ids, err := w.host.FixedLabelIDs(ctx)
			must(t, err)
			var got []row
			for i, e := range f.LabelEvents {
				got = append(got, row{e.Added, e.Label, e.Actor})
				if e.ID == "" || e.ActorKind != AccountUser || (i > 0 && e.At.Before(f.LabelEvents[i-1].At)) {
					t.Errorf("event %d = %+v", i, e)
				}
			}
			// Every event is returned, the one of "bug" too. The host spells a label
			// one way, whatever case the caller used.
			want := []row{{true, LabelReady, alice}, {true, "bug", bob}, {true, LabelNeedsHuman, bob}, {false, LabelReady, bob}, {true, LabelReady, Identity{"alice", 99}}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("events = %+v\nwant     %+v", got, want)
			}
			if !f.HasLabel(LabelReady) || !f.HasLabel(LabelNeedsHuman) || !f.HasLabel("bug") {
				t.Fatalf("labels = %v", f.Labels)
			}
			if f.LabelEvents[0].LabelID != ids[LabelReady] || f.LabelEvents[2].LabelID != ids[LabelNeedsHuman] || f.LabelEvents[1].LabelID == ids[LabelReady] ||
				!f.HasLabelID(ids[LabelReady]) || f.HasLabelID(ids[LabelClaimed]) {
				t.Fatalf("label ids: events %+v, fixed %v", f.LabelEvents, ids)
			}
		}},
		{"an edit of the body and a change of the title have their own times", func(t *testing.T, w *world) {
			n := w.seedIssue("Old title", "repo-owner", "OWNER")
			created := w.clock.Now()
			w.clock.Advance(time.Hour)
			w.editBody(n, "new body")
			bodyAt := w.clock.Now()
			w.clock.Advance(time.Hour)
			w.renameTitle(n, "Newer title")
			w.clock.Advance(time.Hour)
			w.renameTitle(n, "Newest title")
			titleAt := w.clock.Now()
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.Body != "new body" || f.Title != "Newest title" {
				t.Fatalf("text = %q %q", f.Title, f.Body)
			}
			if !f.Created.Equal(created) || !f.BodyEdited || !f.BodyEditedAt.Equal(bodyAt) || !f.TitleChanged || !f.TitleChangedAt.Equal(titleAt) {
				t.Fatalf("times = created %v body %v/%v title %v/%v", f.Created, f.BodyEdited, f.BodyEditedAt, f.TitleChanged, f.TitleChangedAt)
			}
		}},
		{"the parent, in this repository and in another, and none", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.Parent != nil {
				t.Fatalf("parent = %+v, want none", f.Parent)
			}
			w.setParentRef(n, IssueRef{Owner: "demo", Name: "demo", Number: 1})
			f, err = w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.Parent == nil || *f.Parent != (IssueRef{"demo", "demo", 1}) || !f.Parent.SameRepository(Repo{"demo", "demo"}) {
				t.Fatalf("parent = %+v", f.Parent)
			}
			w.setParentRef(n, IssueRef{Owner: "other", Name: "thing", Number: 7})
			f, err = w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.Parent == nil || *f.Parent != (IssueRef{"other", "thing", 7}) || f.Parent.SameRepository(Repo{"demo", "demo"}) {
				t.Fatalf("parent = %+v", f.Parent)
			}
		}},
		{"a closed issue, a missing issue and a pull request", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			w.closeIssue(n)
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.State != "closed" {
				t.Fatalf("state = %q", f.State)
			}
			if f, err := w.host.IssueFacts(ctx, 999); !errors.Is(err, ErrNotFound) || f.Number != 0 {
				t.Fatalf("missing: %+v %v", f, err)
			}
			must(t, w.host.PushBranch(ctx, w.repoDir, w.c2, "factory/run-1"))
			pr, err := w.host.OpenPullRequest(ctx, PRSpec{Head: "factory/run-1", Base: w.defaultName, Title: "x"})
			must(t, err)
			if _, err := w.host.IssueFacts(ctx, pr.Number); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a pull request is not an issue: %v", err)
			}
		}},
		{"an event with no actor is returned with the actor unknown", func(t *testing.T, w *world) {
			for _, label := range []string{LabelReady, "bug"} {
				n := w.seedIssue("T", "repo-owner", "OWNER")
				w.labelAs(n, label, "") // the actor is gone
				f, err := w.host.IssueFacts(ctx, n)
				must(t, err)
				if len(f.LabelEvents) != 1 {
					t.Fatalf("%s: events = %+v", label, f.LabelEvents)
				}
				e := f.LabelEvents[0]
				if e.ActorKnown || e.Actor != (Identity{}) || e.ActorKind != 0 || !e.LabelKnown || e.LabelID == "" || e.At.IsZero() || !e.Added {
					t.Fatalf("%s: event = %+v", label, e)
				}
			}
		}},
		{"a deleted label leaves events with the label unknown, and is off the issue", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			w.labelAsID(n, "bug", Identity{"alice", 1001}, true)
			w.labelAsID(n, LabelReady, Identity{"alice", 1001}, true)
			w.deleteLabel("bug")
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.HasLabel("bug") || len(f.Labels) != 1 || len(f.LabelEvents) != 2 {
				t.Fatalf("labels %+v, events %+v", f.Labels, f.LabelEvents)
			}
			gone, kept := f.LabelEvents[0], f.LabelEvents[1]
			if gone.LabelKnown || gone.LabelID != "" || gone.Label != "" || !gone.ActorKnown || gone.Actor.ID != 1001 {
				t.Fatalf("event of the deleted label = %+v", gone)
			}
			if !kept.LabelKnown || kept.LabelID == "" || kept.Label != LabelReady {
				t.Fatalf("other event = %+v", kept)
			}
		}},
		{"with no events and nothing cut the times are the creation time", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.EventsCut || len(f.LabelEvents) != 0 || f.OldestEventAt.IsZero() || !f.OldestEventAt.Equal(f.Created) || !f.TitleChangedAt.Equal(f.Created) || !f.TitleChangeKnown {
				t.Fatalf("facts = %+v", f)
			}
		}},
		{"a bot is told by its kind and its login has no suffix", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			w.setKind("helper[bot]", AccountBot)
			w.labelAsID(n, LabelNeedsHuman, Identity{"helper[bot]", 5000}, true)
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			e := f.LabelEvents[len(f.LabelEvents)-1]
			if e.Actor != (Identity{"helper", 5000}) || e.ActorKind != AccountBot {
				t.Fatalf("event = %+v", e)
			}
		}},
		{"renaming labels rewrites names but not ids", func(t *testing.T, w *world) {
			ids, err := w.host.FixedLabelIDs(ctx)
			must(t, err)
			if len(ids) != len(FixedLabels()) {
				t.Fatalf("ids = %v", ids)
			}
			n := w.seedIssue("T", "repo-owner", "OWNER")
			w.labelAsID(n, LabelReady, Identity{"alice", 1001}, true) // the real label
			w.labelAsID(n, "bug", Identity{"mallory", 666}, true)     // an ordinary label
			// An attacker with rights over labels swaps the names.
			w.renameLabel(LabelReady, "parked")
			w.renameLabel("bug", LabelReady)
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			if len(f.LabelEvents) != 2 {
				t.Fatalf("events = %+v", f.LabelEvents)
			}
			real, fake := f.LabelEvents[0], f.LabelEvents[1]
			if real.LabelID != ids[LabelReady] || real.Label != "parked" || fake.Label != LabelReady || fake.LabelID == ids[LabelReady] {
				t.Fatalf("real = %+v, fake = %+v, recorded id %s", real, fake, ids[LabelReady])
			}
			if !f.HasLabelID(ids[LabelReady]) || len(f.Labels) != 2 {
				t.Fatalf("labels = %+v", f.Labels)
			}
			now, err := w.host.FixedLabelIDs(ctx)
			must(t, err)
			if now[LabelReady] == ids[LabelReady] {
				t.Fatalf("the ids as they are now should show the swap: %v", now)
			}
		}},
		{"a fixed label that is gone from the host is an error", func(t *testing.T, w *world) {
			w.deleteLabel(LabelApproved)
			if ids, err := w.host.FixedLabelIDs(ctx); err == nil || ids != nil {
				t.Fatalf("ids = %v, err = %v", ids, err)
			}
		}},
		{"older events than the window are said to exist", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			w.clock.Advance(time.Minute)
			w.renameTitle(n, "second title") // the oldest event
			var times []time.Time
			for i := 0; i < 4; i++ {
				w.clock.Advance(time.Minute)
				w.labelAsID(n, "bug", Identity{"alice", 1001}, i%2 == 0)
				times = append(times, w.clock.Now())
			}
			w.setWindow(3)
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			if !f.EventsCut || len(f.LabelEvents) != 3 || !f.OldestEventAt.Equal(times[1]) {
				t.Fatalf("cut %v, events %d, oldest %v, want true 3 %v", f.EventsCut, len(f.LabelEvents), f.OldestEventAt, times[1])
			}
			// The seed's own add of nothing; the title change is older than the window.
			if f.TitleChangeKnown || f.TitleChanged || !f.TitleChangedAt.Equal(f.OldestEventAt) {
				t.Fatalf("title: known %v changed %v at %v", f.TitleChangeKnown, f.TitleChanged, f.TitleChangedAt)
			}
			// A new title change is in the window.
			w.clock.Advance(time.Minute)
			w.renameTitle(n, "third title")
			f, err = w.host.IssueFacts(ctx, n)
			must(t, err)
			if !f.EventsCut || !f.TitleChangeKnown || !f.TitleChanged || !f.TitleChangedAt.Equal(w.clock.Now()) {
				t.Fatalf("title: %+v", f)
			}
			// With room for everything nothing is cut, and the title change is known.
			w.setWindow(100)
			f, err = w.host.IssueFacts(ctx, n)
			must(t, err)
			if f.EventsCut || !f.TitleChangeKnown || len(f.LabelEvents) != 4 {
				t.Fatalf("whole: cut %v known %v events %d", f.EventsCut, f.TitleChangeKnown, len(f.LabelEvents))
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, mk(t)) })
	}
}
