package engine

import (
	"context"
	"time"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/repo"
)

// lyingMirror is a factory repository whose answers about the mirror head can
// be made wrong.
type lyingMirror struct {
	*repo.Repo
	firstHead, laterHead string
	headErr              error
	calls                int
}

func (m *lyingMirror) MirrorHead(ctx context.Context) (string, error) {
	m.calls++
	if m.headErr != nil {
		return "", m.headErr
	}
	if m.calls == 1 && m.firstHead != "" {
		return m.firstHead, nil
	}
	if m.calls > 1 && m.laterHead != "" {
		return m.laterHead, nil
	}
	return m.Repo.MirrorHead(ctx)
}

// flakyHost is a fake host where chosen operations fail, or are cut short.
type flakyHost struct {
	*githost.Fake
	fail map[string]error
	prs  []githost.PullRequest
	// issues is what a failed ListOpenIssues returns with its error.
	issues []githost.Issue
}

func newFlaky(f *githost.Fake, op string, err error) *flakyHost {
	return &flakyHost{Fake: f, fail: map[string]error{op: err}}
}

func (h *flakyHost) HostTime(ctx context.Context) (time.Time, error) {
	if err := h.fail["HostTime"]; err != nil {
		return time.Time{}, err
	}
	return h.Fake.HostTime(ctx)
}

func (h *flakyHost) Self(ctx context.Context) (githost.Identity, error) {
	if err := h.fail["Self"]; err != nil {
		return githost.Identity{}, err
	}
	return h.Fake.Self(ctx)
}

func (h *flakyHost) DefaultBranch(ctx context.Context) (githost.DefaultBranchInfo, error) {
	if err := h.fail["DefaultBranch"]; err != nil {
		return githost.DefaultBranchInfo{}, err
	}
	return h.Fake.DefaultBranch(ctx)
}

func (h *flakyHost) ListAgentPullRequests(ctx context.Context, st githost.PRState) ([]githost.PullRequest, error) {
	if err := h.fail["ListAgentPullRequests"]; err != nil {
		return h.prs, err
	}
	return h.Fake.ListAgentPullRequests(ctx, st)
}

func (h *flakyHost) FixedLabelIDs(ctx context.Context) (map[string]string, error) {
	if err := h.fail["FixedLabelIDs"]; err != nil {
		return nil, err
	}
	return h.Fake.FixedLabelIDs(ctx)
}

func (h *flakyHost) ListOpenIssues(ctx context.Context, label string) ([]githost.Issue, error) {
	if err := h.fail["ListOpenIssues"]; err != nil {
		return h.issues, err
	}
	return h.Fake.ListOpenIssues(ctx, label)
}

func (h *flakyHost) WritePermission(ctx context.Context, login string) (bool, error) {
	if err := h.fail["WritePermission"]; err != nil {
		return false, err
	}
	return h.Fake.WritePermission(ctx, login)
}

func (h *flakyHost) IssueFacts(ctx context.Context, n int) (githost.IssueFacts, error) {
	if err := h.fail["IssueFacts"]; err != nil {
		return githost.IssueFacts{}, err
	}
	return h.Fake.IssueFacts(ctx, n)
}

func (h *flakyHost) PostComment(ctx context.Context, n int, runID, body string) (int64, error) {
	if err := h.fail["PostComment"]; err != nil {
		return 0, err
	}
	return h.Fake.PostComment(ctx, n, runID, body)
}

func (h *flakyHost) ListComments(ctx context.Context, n int, since time.Time) ([]githost.Comment, error) {
	if err := h.fail["ListComments"]; err != nil {
		return nil, err
	}
	return h.Fake.ListComments(ctx, n, since)
}
