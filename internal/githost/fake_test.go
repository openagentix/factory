package githost

import "testing"

func newFakeWorld(t *testing.T) *world {
	clock := newTestClock()
	fx := DemoFixture()
	f := NewFake(fx, clock.Now)
	c1, c2 := fakeCommits()
	return &world{
		host: f, noAccept: f.ProposeOnly(), clock: clock,
		seedComment: f.SeedComment,
		seedIssue: func(title, author, assoc string, labels ...string) int {
			return f.SeedIssue(title, "", author, assoc, labels...)
		},
		labelAs:   func(n int, label, actor string) { f.SimulateLabel(n, label, actor) },
		unlabelAs: func(n int, label, actor string) { f.SimulateUnlabel(n, label, actor) },
		idOf:      f.UserID,
		labelAsID: func(n int, label string, who Identity, add bool) {
			if add {
				f.SimulateLabelAs(n, label, who)
			} else {
				f.SimulateUnlabelAs(n, label, who)
			}
		},
		editBody:     f.EditIssueBody,
		renameTitle:  f.RenameIssue,
		setParentRef: f.SetParentRef,
		closeIssue:   f.CloseIssue,
		renameLabel:  f.RenameLabel,
		deleteLabel:  f.DeleteRepositoryLabel,
		setWindow:    f.SetTimelineWindow,
		setKind:      f.SetUserKind,
		addUser: func(id Identity, kind AccountKind) {
			f.SetUserID(id.Login, id.ID)
			f.SetUserKind(id.Login, kind)
		},
		setPush:       f.SetPushAccess,
		setAccess:     f.SetAccess,
		setVisibility: f.SetVisibility,
		setProtection: f.SetProtectionFacts,
		seedPR: func(author, head, base string) int {
			n, err := f.SeedPullRequest(author, head, base)
			if err != nil {
				t.Fatalf("SeedPullRequest: %v", err)
			}
			return n
		},
		repoIsFork:   f.SimulateRepositoryIsFork,
		branchHead:   f.BranchHead,
		defaultName:  fx.DefaultBranch,
		mergePR:      f.SimulateMerge,
		closePR:      f.SimulateClose,
		status:       f.Status,
		parentOf:     f.Parent,
		setProtected: f.SetProtected,
		forkPR:       f.SimulateFork,
		setPerm:      f.SetPermission,
		editComment:  f.EditComment,
		repoDir:      t.TempDir(), c1: c1, c2: c2,
	}
}

func fakeCommits() (string, string) {
	return "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
}

func TestFakeSuite(t *testing.T) { runSuite(t, newFakeWorld) }

func TestFakeOpenPR(t *testing.T) { runOpenPRSuite(t, newFakeWorld) }

func TestFakeFacts(t *testing.T) { runFactsSuite(t, newFakeWorld) }

func TestFakeRepositoryFacts(t *testing.T) { runRepoFactsSuite(t, newFakeWorld) }
