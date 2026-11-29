package githost

import (
	"context"
	"errors"
	"testing"
)

func TestFakeIssueFactsFailureCutAndMoved(t *testing.T) {
	ctx := context.Background()
	f := NewFake(DemoFixture(), newTestClock().Now)
	if _, err := f.IssueFacts(ctx, 2); err != nil {
		t.Fatal(err)
	}
	f.FailNext("IssueFacts", false)
	if got, err := f.IssueFacts(ctx, 2); err == nil || got.Complete {
		t.Fatalf("planned failure: %+v %v", got, err)
	}
	if _, err := f.IssueFacts(ctx, 2); err != nil { // one shot
		t.Fatalf("the failure was not one shot: %v", err)
	}
	for _, what := range []string{"labels", "events", "timeline"} {
		f.SimulateCutIssueFacts(2, what)
		var tr *TruncatedError
		if got, err := f.IssueFacts(ctx, 2); !errors.As(err, &tr) || got.Complete {
			t.Fatalf("cut %s: %+v %v", what, got, err)
		}
	}
	f.SimulateCutIssueFacts(2, "")
	if _, err := f.IssueFacts(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.IssueFacts(ctx, 0); !errors.Is(err, ErrRefused) {
		t.Fatalf("number 0: %v", err)
	}
	f.SimulateRepositoryMoved()
	if _, err := f.IssueFacts(ctx, 2); !errors.Is(err, ErrRepositoryMoved) {
		t.Fatalf("moved: %v", err)
	}
}

// The facts of a sub-issue made with SeedSubIssue name the goal as its parent.
func TestFakeSubIssueHasItsParentInTheFacts(t *testing.T) {
	f := NewFake(DemoFixture(), newTestClock().Now)
	n := f.SeedSubIssue(1, "T", "B", "repo-owner", "OWNER")
	got, err := f.IssueFacts(context.Background(), n)
	if err != nil || got.Parent == nil || *got.Parent != (IssueRef{"demo", "demo", 1}) {
		t.Fatalf("%+v %v", got.Parent, err)
	}
}

// A label put on by the factory's own calls records the factory's id.
func TestFakeOwnLabelCallsRecordTheFactoryID(t *testing.T) {
	ctx := context.Background()
	f := NewFake(DemoFixture(), newTestClock().Now)
	must(t, f.AddLabel(ctx, 2, LabelNeedsHuman))
	other := f.AsUser("alice", 1001)
	must(t, other.RemoveLabel(ctx, 2, LabelNeedsHuman))
	got, err := f.IssueFacts(ctx, 2)
	must(t, err)
	self, _ := f.Self(ctx)
	n := len(got.LabelEvents)
	if n < 2 || got.LabelEvents[n-2].Actor != self || got.LabelEvents[n-1].Actor != (Identity{"alice", 1001}) || got.LabelEvents[n-1].Added {
		t.Fatalf("events = %+v", got.LabelEvents)
	}
}

func TestFakeRepositoryFactsFailAndDefaultToUnknown(t *testing.T) {
	ctx := context.Background()
	f := NewFake(DemoFixture(), newTestClock().Now)
	f.SetAccess(Access{Push: true})
	if p, err := f.BranchProtection(ctx); err != nil || p.Readable {
		t.Fatalf("unset protection: %+v %v", p, err)
	}
	f.SetProtectionFacts(ProtectionFacts{Readable: true, Source: ProtectionClassic, ApprovalsRequired: 1})
	f.FailNext("BranchProtection", false)
	if p, err := f.BranchProtection(ctx); err == nil || p.Readable {
		t.Fatalf("planned failure: %+v %v", p, err)
	}
	if p, err := f.BranchProtection(ctx); err != nil || !p.Readable || p.Branch != f.DefaultBranchName() {
		t.Fatalf("after: %+v %v", p, err)
	}
}

func TestFakeRepositoryReadsHonourAMovedRepository(t *testing.T) {
	ctx := context.Background()
	f := NewFake(DemoFixture(), newTestClock().Now)
	f.SetAccess(Access{Push: true})
	f.SetVisibility(VisibilityPrivate)
	f.SetUserID("alice", 1001)
	f.SimulateRepositoryMoved()
	if _, err := f.Access(ctx); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("Access: %v", err)
	}
	if _, err := f.CanPush(ctx); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("CanPush: %v", err)
	}
	if _, err := f.Visibility(ctx); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("Visibility: %v", err)
	}
	if _, err := f.BranchProtection(ctx); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("BranchProtection: %v", err)
	}
	if _, _, err := f.User(ctx, "alice"); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("User: %v", err)
	}
	if _, err := f.FixedLabelIDs(ctx); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("FixedLabelIDs: %v", err)
	}
}

// The host does not send an issue whose author is gone as a facts read.
func TestFakeIssueWithNoAuthorIsAnError(t *testing.T) {
	f := NewFake(DemoFixture(), newTestClock().Now)
	n := f.SeedIssue("T", "B", "", "NONE")
	if got, err := f.IssueFacts(context.Background(), n); err == nil || got.Complete {
		t.Fatalf("%+v %v", got, err)
	}
}

// A window of events counts the events of every label and the title changes.
func TestFakeWindowCountsEveryKindOfEvent(t *testing.T) {
	ctx := context.Background()
	f := NewFake(DemoFixture(), newTestClock().Now)
	n := f.SeedIssue("T", "B", "repo-owner", "OWNER")
	f.SetTimelineWindow(2)
	f.SimulateLabelAs(n, "bug", Identity{"alice", 1001})
	f.RenameIssue(n, "T2")
	got, err := f.IssueFacts(ctx, n)
	must(t, err)
	if got.EventsCut || !got.TitleChangeKnown || len(got.LabelEvents) != 1 {
		t.Fatalf("two events fit: %+v", got)
	}
	f.SimulateLabelAs(n, "other", Identity{"alice", 1001})
	got, err = f.IssueFacts(ctx, n)
	must(t, err)
	if !got.EventsCut || len(got.LabelEvents) != 1 || !got.TitleChanged {
		t.Fatalf("three events do not: %+v", got)
	}
	f.SimulateLabelAs(n, "third", Identity{"alice", 1001})
	got, err = f.IssueFacts(ctx, n)
	must(t, err)
	if !got.EventsCut || got.TitleChanged || got.TitleChangeKnown {
		t.Fatalf("the title change is out of the window: %+v", got)
	}
}
