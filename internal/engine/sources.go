package engine

import (
	"context"
	"errors"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/store"
)

// The interfaces below hold only the methods this package calls. The real
// store (store.Store), githost.Proposer and the fake host, and *repo.Repo
// satisfy them.

// Host is the part of the git host the gatherer reads, and the one write of
// the goal step (a comment).
type Host interface {
	HostTime(ctx context.Context) (time.Time, error)
	Self(ctx context.Context) (githost.Identity, error)
	DefaultBranch(ctx context.Context) (githost.DefaultBranchInfo, error)
	ListAgentPullRequests(ctx context.Context, state githost.PRState) ([]githost.PullRequest, error)
	FixedLabelIDs(ctx context.Context) (map[string]string, error)
	ListOpenIssues(ctx context.Context, label string) ([]githost.Issue, error)
	WritePermission(ctx context.Context, login string) (bool, error)
	IssueFacts(ctx context.Context, number int) (githost.IssueFacts, error)
	ListComments(ctx context.Context, number int, since time.Time) ([]githost.Comment, error)
	PostComment(ctx context.Context, number int, runID, body string) (int64, error)
}

// Mirror is the factory repository: the mirror of the default branch and the
// reads of one commit. *repo.Repo satisfies it, and so satisfies config.Reader.
type Mirror interface {
	MirrorHead(ctx context.Context) (string, error)
	AdoptMirror(ctx context.Context, srcGitDir, commit, old string, lim repo.Limits) error
	Resolve(ctx context.Context, rev string) (string, error)
	ReadFile(ctx context.Context, commit, path string, maxBytes int64) ([]byte, error)
}

// Fetched is a fetched default branch in a temporary repository. The caller of
// Fetch must Close it.
type Fetched interface {
	Name() string
	Commit() string
	GitDir() string
	Close() error
}

// Fetcher fetches the default branch of the repository. *githost.GitHub does
// it through FetchDefaultBranch, and GitHubFetcher wraps that. The fake host
// has no fetch, so tests give their own Fetcher.
type Fetcher interface {
	Fetch(ctx context.Context) (Fetched, error)
}

// BranchFetcher is the method of *githost.GitHub that fetches.
type BranchFetcher interface {
	FetchDefaultBranch(ctx context.Context, lim githost.FetchLimits) (*githost.FetchedBranch, error)
}

// GitHubFetcher is a Fetcher over a BranchFetcher.
type GitHubFetcher struct {
	Host   BranchFetcher
	Limits githost.FetchLimits
}

type fetchedBranch struct{ fb *githost.FetchedBranch }

func (f fetchedBranch) Name() string   { return f.fb.Name }
func (f fetchedBranch) Commit() string { return f.fb.Commit }
func (f fetchedBranch) GitDir() string { return f.fb.GitDir() }
func (f fetchedBranch) Close() error   { return f.fb.Close() }

// Fetch fetches the default branch.
func (g GitHubFetcher) Fetch(ctx context.Context) (Fetched, error) {
	if g.Host == nil {
		return nil, errors.New("engine: no host to fetch from")
	}
	fb, err := g.Host.FetchDefaultBranch(ctx, g.Limits)
	if err != nil {
		return nil, err
	}
	if fb == nil {
		return nil, errors.New("engine: the fetch gave nothing")
	}
	return fetchedBranch{fb}, nil
}

// GoalStore is the part of the store the goal approval uses.
type GoalStore interface {
	ListApprovedGoals(ctx context.Context) ([]int, error)
	GetGoal(ctx context.Context, number int) (store.Goal, error)
	RecordGoal(ctx context.Context, g store.Goal) (store.RecordResult, error)
	ReapproveGoal(ctx context.Context, number int, lines []string, eventID string, at time.Time) (store.ApproveResult, error)
	UnapproveGoal(ctx context.Context, number int) error
	SetGoalEcho(ctx context.Context, number int, comment int64) error
	RecordGoalRefusal(ctx context.Context, r store.GoalRefusal) (bool, error)
	SetGoalRefusalComment(ctx context.Context, eventID string, comment int64) error
	GetGoalRefusal(ctx context.Context, eventID string) (store.GoalRefusal, error)
}

// StateStore is the part of the store the gatherer reads, and the goal store.
type StateStore interface {
	GoalStore
	ListRuns(ctx context.Context, f store.RunFilter) ([]*api.Run, []string, error)
	ListEndedDamaged(ctx context.Context) ([]store.EndedDamaged, error)
	GetLevel(ctx context.Context, task string) (api.Level, bool, error)
	CountStartedSince(ctx context.Context, task string, since time.Time) (int, []string, error)
	GetPaused(ctx context.Context) (paused, set bool, err error)
	GetFixedLabelIDs(ctx context.Context, names []string) (map[string]string, error)
}

var (
	_ StateStore = store.Store(nil)
	_ Host       = githost.Proposer(nil)
	_ Mirror     = (*repo.Repo)(nil)
)
