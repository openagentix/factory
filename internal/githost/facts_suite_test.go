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
			if !reflect.DeepEqual(f.Labels, []string{LabelReady}) || f.Parent != nil || !f.Complete {
				t.Fatalf("labels, parent, complete = %v %v %v", f.Labels, f.Parent, f.Complete)
			}
			want := []LabelEvent{{Added: true, Label: LabelReady, Actor: owner, ActorKind: AccountUser, At: start}}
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
			var got []row
			for i, e := range f.LabelEvents {
				got = append(got, row{e.Added, e.Label, e.Actor})
				if e.ID == "" || e.ActorKind != AccountUser || (i > 0 && e.At.Before(f.LabelEvents[i-1].At)) {
					t.Errorf("event %d = %+v", i, e)
				}
			}
			want := []row{{true, LabelReady, alice}, {true, LabelNeedsHuman, bob}, {false, LabelReady, bob}, {true, LabelReady, Identity{"alice", 99}}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("events = %+v\nwant     %+v", got, want)
			}
			if !f.HasLabel(LabelReady) || !f.HasLabel(LabelNeedsHuman) || !f.HasLabel("bug") {
				t.Fatalf("labels = %v", f.Labels)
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
		{"an event of a factory label with no actor fails the whole read", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			w.labelAs(n, LabelReady, "") // the actor is gone
			f, err := w.host.IssueFacts(ctx, n)
			if err == nil || !reflect.DeepEqual(f, IssueFacts{}) {
				t.Fatalf("facts = %+v, err = %v, want an error and no facts", f, err)
			}
			// An event of another label with no actor is not read at all.
			m := w.seedIssue("T", "repo-owner", "OWNER")
			w.labelAs(m, "bug", "")
			if _, err := w.host.IssueFacts(ctx, m); err != nil {
				t.Fatalf("an event of a label that is not the factory's: %v", err)
			}
		}},
		{"the actor of an event may be a bot, and the kind is told", func(t *testing.T, w *world) {
			n := w.seedIssue("T", "repo-owner", "OWNER")
			w.labelAsID(n, LabelNeedsHuman, Identity{"helper[bot]", 5000}, true)
			w.setKind("helper[bot]", AccountBot)
			f, err := w.host.IssueFacts(ctx, n)
			must(t, err)
			e := f.LabelEvents[len(f.LabelEvents)-1]
			if e.Actor.Login != "helper[bot]" || e.ActorKind != AccountBot {
				t.Fatalf("event = %+v", e)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, mk(t)) })
	}
}
