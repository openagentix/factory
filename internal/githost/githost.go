// Package githost is the ticket tracker and git host of the factory.
//
// It holds one interface that lists every action the factory may take on the
// git host, and nothing else. There are two implementations: an in memory
// fake for tests and demo mode, and a GitHub client over REST.
//
// Two tokens are kept apart. The propose token can push agent branches, write
// the staging branch, comment, label, create issues and open pull requests.
// It can never write the default branch. The accept token is optional and is
// used only by the Accepter methods. Ticket and comment text is untrusted
// data. This package returns it as it is and never acts on it, apart from
// recognising its own markers.
package githost

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openagentix/factory/internal/api"
)

// Branch names and labels the factory uses.
const (
	// BranchPrefix starts the name of every agent branch.
	BranchPrefix = "factory/"
	// StagingBranch is the one staging branch of a repository.
	StagingBranch = "factory-staging"
)

// The fixed list of labels the factory may add or remove.
const (
	LabelGoal    = "factory:goal"
	LabelPlanned = "factory:planned"
	LabelReady   = "factory:ready"
	LabelClaimed = "factory:claimed"
	LabelAgent   = "factory:agent"
	// LabelApproved records the approval of a plan (record 0003).
	LabelApproved = "factory:approved"
	// LabelNeedsHuman is on a ticket whose agent ended with a question.
	LabelNeedsHuman = "factory:needs-human"
)

// FixedLabels returns the labels the factory may add, remove or list by.
func FixedLabels() []string {
	return []string{LabelGoal, LabelPlanned, LabelReady, LabelClaimed, LabelAgent, LabelApproved, LabelNeedsHuman}
}

// Errors. Use errors.Is to test for them.
var (
	// ErrNoAcceptToken matches (errors.Is) the NoAcceptTokenError that an
	// Accepter method returns when no accept token was given.
	ErrNoAcceptToken = errors.New("githost: this action needs the accept token and none was given")
	// ErrRefused is returned when a rule of this package forbids the action.
	ErrRefused = errors.New("githost: refused by a factory rule")
	// ErrRepositoryMoved is returned when an answer comes from, or names, a
	// repository other than the configured one: the repository was probably
	// renamed or transferred. Nothing from such an answer is taken.
	ErrRepositoryMoved = errors.New("githost: the answer is from another repository than the configured one; the repository seems to have moved")
	// ErrNotFound is returned when the host has no such item.
	ErrNotFound = errors.New("githost: not found")
)

// NoAcceptTokenError is returned by an Accepter method when no accept token
// was given. errors.Is(err, ErrNoAcceptToken) is true for it.
type NoAcceptTokenError struct{ Action string }

func (e *NoAcceptTokenError) Error() string {
	return "githost: " + e.Action + " needs the accept token and none was given"
}

// Is makes errors.Is(err, ErrNoAcceptToken) match.
func (e *NoAcceptTokenError) Is(target error) bool { return target == ErrNoAcceptToken }

// PullRequestTakenError is returned by OpenPullRequest when an open pull
// request for the same head and base exists and is not the factory's own
// draft: it is by another account, or it is not a draft. Nothing was changed.
// errors.Is(err, ErrRefused) is true for it, so a driver that tests for the
// type can end the run with a fixed reason.
type PullRequestTakenError struct {
	Number int
	Head   string
	Base   string
}

func (e *PullRequestTakenError) Error() string {
	return fmt.Sprintf("githost: refused by a factory rule: pull request %d for %q into %q is not the factory's own draft: it is not changed", e.Number, e.Head, e.Base)
}

// Is makes errors.Is(err, ErrRefused) match.
func (e *PullRequestTakenError) Is(target error) bool { return target == ErrRefused }

// TruncatedError is returned together with the items read so far when a list
// hit a size cap. The caller decides what to do with the partial result.
type TruncatedError struct {
	// Read is how many items were read.
	Read int
	// Reason says which cap was hit.
	Reason string
}

func (e *TruncatedError) Error() string {
	return fmt.Sprintf("githost: the list was cut short after %d items: %s", e.Read, e.Reason)
}

// CreatedIssue is one issue made by CreateSubIssues.
type CreatedIssue struct {
	// Index is the position in the input.
	Index int
	Issue Issue
	// Linked is false when the issue was made but linking it to the goal failed.
	Linked bool
}

// PartialCreateError is returned by CreateSubIssues when it failed part way.
// Created tells what exists already, so the caller can resume.
type PartialCreateError struct {
	Created []CreatedIssue
	Err     error
}

func (e *PartialCreateError) Error() string {
	return fmt.Sprintf("githost: created %d issues before failing: %v", len(e.Created), e.Err)
}
func (e *PartialCreateError) Unwrap() error { return e.Err }

// RateLimitError is returned when the host says the rate limit is used up.
// The client never sleeps. The caller decides when to try again.
type RateLimitError struct {
	// Reset is when the limit resets. It is the zero time if the host gave none.
	Reset time.Time
	// RetryAfter is the wait the host asked for, if it gave one.
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	if e.Reset.IsZero() {
		return "githost: rate limit reached"
	}
	return "githost: rate limit reached, resets at " + e.Reset.UTC().Format(time.RFC3339)
}

// APIError is a failed answer from the host. Message never holds a token.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("githost: host answered %d: %s", e.Status, e.Message)
}

// Is lets errors.Is(err, ErrNotFound) match a 404.
func (e *APIError) Is(target error) bool { return target == ErrNotFound && e.Status == 404 }

// Repo names a repository.
type Repo struct{ Owner, Name string }

func (r Repo) String() string { return r.Owner + "/" + r.Name }

// Issue is a ticket. Title and Body are untrusted text.
type Issue struct {
	Number int
	// ID is the host's id, used to link sub-issues.
	ID     int64
	Title  string
	Body   string
	State  string // "open" or "closed"
	Labels []string
	Author string
	// Association is the host's word for the author. It is information only.
	// Trust never depends on it.
	Association string
	// BodyEditedAt is when the body last changed, as far as the host says. It
	// is the zero time when the host does not say. Nothing may be assumed from
	// a zero value.
	BodyEditedAt time.Time
	// Trusted is true when the author has write, maintain or admin permission
	// on the repository, or is the factory itself.
	Trusted bool
}

// HasLabel reports whether the issue carries the label.
func (i Issue) HasLabel(l string) bool {
	for _, x := range i.Labels {
		if x == l {
			return true
		}
	}
	return false
}

// CommentKind tells who a comment is from, as far as this package can know.
type CommentKind int

const (
	// KindPerson is a comment from a user with write permission.
	KindPerson CommentKind = iota
	// KindFactory is a comment the factory posted with a run marker or a claim marker.
	KindFactory
	// KindAnswer is an answer a person typed in the web app, posted by the factory.
	KindAnswer
	// KindConsequence is a yes or no on a consequence, posted by the factory.
	// It is never an answer to a question.
	KindConsequence
)

func (k CommentKind) String() string {
	switch k {
	case KindFactory:
		return "factory"
	case KindAnswer:
		return "answer"
	case KindConsequence:
		return "consequence"
	}
	return "person"
}

// Comment is one ticket comment. Body is untrusted text.
type Comment struct {
	ID     int64
	Author string
	// AuthorID is the host's numeric id of the author. It is 0 when the host
	// did not say, and 0 is never a valid id.
	AuthorID    int64
	Association string
	Body        string
	Created     time.Time
	// Updated is the time of the last edit, or Created when never edited.
	Updated time.Time
	// Edited is true when the comment changed after it was posted. A caller
	// that acts on a comment may want to ignore edited ones.
	Edited bool
	Kind   CommentKind
	// RunID is set for factory comments with a run marker or a claim marker.
	RunID string
	// Claim is set when the comment is a claim marker.
	Claim *ClaimMarker
	// Release is set when the comment is a release marker.
	Release *ClaimMarker
	// Consequence is set when the comment is a consequence answer marker.
	Consequence *ConsequenceMarker
}

// ClaimMarker is the content of a claim marker comment.
type ClaimMarker struct{ Machine, Run string }

// Identity is a user on the host: the login and the numeric id. Both must
// match for a claim marker to count.
type Identity struct {
	Login string
	ID    int64
}

// ClaimSettle is the wait between the two reads of Claim (record 0003).
const ClaimSettle = 5 * time.Second

// ClaimResult is the outcome of Claim.
type ClaimResult struct {
	// Won is true only when two reads, a settle time apart, both name this
	// run's own claim as the live claim with the lowest comment id.
	Won bool
	// Winner is the marker of the live claim with the lowest comment id in the
	// second read.
	Winner ClaimMarker
	// Comment is the id of the claim comment this call posted. It is never 0
	// when the call returns no error.
	Comment int64
	// WinnerComment is the id of the winning claim comment.
	WinnerComment int64
}

// ClaimState is the answer of CheckClaim. The zero value is none of them and
// is never returned without an error.
type ClaimState int

const (
	// ClaimHeld means the run's own claim is live and has the lowest comment id.
	ClaimHeld ClaimState = iota + 1
	// ClaimLost means the claim is not the winner, was edited, or was released.
	ClaimLost
	// ClaimExpired means the claim is older than the claim expiry, by host time.
	ClaimExpired
)

func (c ClaimState) String() string {
	switch c {
	case ClaimHeld:
		return "held"
	case ClaimLost:
		return "lost"
	case ClaimExpired:
		return "expired"
	}
	return "unknown"
}

// ErrClaimMissing is returned when the run's own claim is not in what was
// read. It is an error and never "free".
var ErrClaimMissing = errors.New("githost: the claim of this run is not in the comments that were read")

// PRState is the state of a pull request.
type PRState string

// Pull request states.
const (
	PROpen   PRState = "open"
	PRMerged PRState = "merged"
	PRClosed PRState = "closed"
)

// PullRequest is the state of a pull request.
type PullRequest struct {
	Number int
	State  PRState
	// MergedBy is the login of who merged it. It is empty unless merged.
	MergedBy string
	Head     string
	HeadSHA  string
	Base     string
	Draft    bool
	Title    string
	Body     string
	URL      string
	// Author is the login of the user who opened it. It is empty when the
	// host did not say.
	Author string
}

// DefaultBranchInfo is the default branch as the host reports it.
type DefaultBranchInfo struct {
	// Name is the branch name. It has passed the branch name rules and is
	// never the staging branch.
	Name string
	// Commit is the full id of the head commit, as the host reports it now.
	Commit string
}

// LabelActorInfo tells who put a label on an issue. The zero value, with Known
// false, means "unknown" and must never be read as a trusted answer.
type LabelActorInfo struct {
	// Known is true only when the host's events name exactly one actor for
	// the latest add of the label, and the label is on the issue now.
	Known bool
	// Login is the user who made the latest add. Empty unless Known.
	Login string
	// At is when the host says that add happened. Zero unless Known.
	At time.Time
	// ActorCanWrite is NOT the list of trusted logins of record 0003: it is
	// true when the actor has write, maintain or admin permission on the
	// repository, or is the factory's own user, and the answer is Known. A
	// caller that acts on a label must also check the actor against the list of
	// trusted logins, by id.
	ActorCanWrite bool
}

// PRSpec asks for a pull request. A pull request from an agent branch goes
// into the staging branch or into the default branch (the first version on a
// real repository, record 0003) and is always a draft. The staging pull
// request, from the staging branch into the default branch, is not a draft,
// because the accept action must be able to merge it.
type PRSpec struct {
	Head, Base, Title, Body string
	// Markdown says the body is markdown the factory wrote itself, from facts
	// it computed, with every untrusted piece inside a code span or a fenced
	// block. It is shown as markdown. Closing keywords, at signs and comment
	// openers are still broken, and raw HTML outside a code span is turned
	// into text. Without it the body is shown as one code block.
	Markdown bool
}

// StatusState is the state of a commit status.
type StatusState string

// Commit status states.
const (
	StatusPending StatusState = "pending"
	StatusSuccess StatusState = "success"
	StatusFailure StatusState = "failure"
	StatusError   StatusState = "error"
)

// CommitStatus is a status to set on a commit.
type CommitStatus struct {
	SHA         string
	State       StatusState
	Context     string
	Description string
	TargetURL   string
}

// MergeSpec asks to merge a pull request at an expected head commit.
type MergeSpec struct {
	// PullRequest is the number of the staging pull request.
	PullRequest int
	// Commit is the staging commit the person accepted. The merge is refused
	// by the host if the head moved.
	Commit string
}

// RevertBranch returns the branch a revert commit must be pushed to.
func RevertBranch(commit string) string { return BranchPrefix + "revert-" + commit }

// RevertSpec asks to open a revert pull request. The caller first pushes the
// revert commit to RevertBranch(Commit) with PushBranch.
type RevertSpec struct {
	// Commit is the head commit of the revert branch.
	Commit string
	Title  string
	Body   string
}

// Proposer is everything the propose token may do. No method can write the
// default branch.
type Proposer interface {
	// ListIssues lists open and closed issues with the label, from users with
	// write permission or the factory only. Pull requests are not returned.
	// If a size cap is hit, the issues read so far come back together with a
	// *TruncatedError.
	ListIssues(ctx context.Context, label string) ([]Issue, error)
	// ListOpenIssues is ListIssues for open issues only. The host filters by
	// state, so closed issues are not downloaded. The same rules otherwise.
	ListOpenIssues(ctx context.Context, label string) ([]Issue, error)
	// WritePermission says whether the user with this login has write,
	// maintain or admin permission on the repository, by the host's
	// repository permission read (never the author association). The
	// factory's own user counts. A login that is not valid, or a user the host
	// does not know, is false with no error. An answer the host does not give
	// is an error, never false. This is NOT the trusted list: a caller that
	// acts on a person must also check the list by id.
	WritePermission(ctx context.Context, login string) (bool, error)
	// GetIssue reads one ticket.
	GetIssue(ctx context.Context, number int) (Issue, error)
	// ListComments lists the comments of a ticket from users with write
	// permission or the factory, oldest first. A non-zero since keeps only
	// comments created or edited at or after that time. If a size cap is hit,
	// the comments read so far come back together with a *TruncatedError.
	ListComments(ctx context.Context, number int, since time.Time) ([]Comment, error)
	// PostComment posts a comment carrying a run marker. It returns the host's id of the new comment, never 0 on success.
	PostComment(ctx context.Context, number int, runID, body string) (int64, error)
	// PostAnswer posts an answer a person typed in the web app, with an answer
	// marker. It returns the host's id of the new comment.
	PostAnswer(ctx context.Context, number int, body string) (int64, error)
	// PostConsequenceAnswer posts the fixed yes or no on a consequence, with
	// its consequence marker. It returns the host's id of the new comment.
	PostConsequenceAnswer(ctx context.Context, number int, m ConsequenceMarker) (int64, error)
	// AddLabel and RemoveLabel accept only labels from FixedLabels.
	AddLabel(ctx context.Context, number int, label string) error
	RemoveLabel(ctx context.Context, number int, label string) error
	// HostTime is the host's time, from the Date header of a response. A
	// missing or unreadable header is an error. The local clock is never used.
	HostTime(ctx context.Context) (time.Time, error)
	// Self reads the identity the propose token acts as, from the host's user
	// read: the login and the numeric id.
	Self(ctx context.Context) (Identity, error)
	// IssueFacts reads one issue in ONE response of the host (record 0003):
	// state, title, body, author, the times of the creation, the last body edit
	// and the last title change, the labels, the label events with their actors'
	// ids, and the parent. It returns facts only when the response was whole.
	// A cut list or page (*TruncatedError), a partial GraphQL error, a null
	// where a value is needed, an event of a factory label with no actor, a
	// repository name that is not the configured one (ErrRepositoryMoved), and
	// an issue that is not there (ErrNotFound) are errors and give no facts.
	IssueFacts(ctx context.Context, number int) (IssueFacts, error)
	// FixedLabelIDs reads the node ids of the factory's fixed labels as they
	// are on the host now, keyed by the spelling in FixedLabels. A fixed label
	// that is not on the host is an error. It looks the labels up BY NAME, so it
	// is for setup only: the caller stores the ids once, and afterwards refuses
	// to run when the stored id's current name differs from the fixed name. A
	// caller records these ids at setup and matches label events by id, never by
	// name (see LabelEvent).
	FixedLabelIDs(ctx context.Context) (map[string]string, error)
	// User reads a user by login: the login and the numeric id, and what kind
	// of account it is. A user that is not there is ErrNotFound. An answer
	// for another login than the one asked is an error.
	User(ctx context.Context, login string) (Identity, AccountKind, error)
	// Access reads what the propose token's user may do in the repository:
	// push, maintain and administer. An answer that leaves one out is an error.
	Access(ctx context.Context) (Access, error)
	// CanPush says whether the propose token's user may push to the repository,
	// as the host says it. An answer that does not say is an error, never false.
	CanPush(ctx context.Context) (bool, error)
	// Visibility reads the repository's visibility. A repository whose
	// visibility the host does not say is an error.
	Visibility(ctx context.Context) (Visibility, error)
	// BranchProtection reads the rules of the default branch as far as the
	// propose token can read them: first the classic protection rules, and when
	// the token cannot read those (403, 404), the active rules of the branch.
	// ProtectionFacts.Source says which answered. Rules that neither read can
	// give are not an error: facts with Readable false.
	BranchProtection(ctx context.Context) (ProtectionFacts, error)
	// Claim claims a ticket for a run (record 0003, "Claims"). It posts the
	// claim, reads, waits ClaimSettle, and reads again. A claim counts only
	// when it is the factory's own, unedited, not released and not older than
	// expiry by host time. The lowest comment id wins. A loser releases its
	// claim before it returns. A failed or truncated read, or an own claim
	// that is not in the second read, is an error.
	//
	// On ANY error from Claim the caller must call Release for the same
	// machine and run. A post that was written but whose answer was lost leaves
	// a claim on the host and no comment id (Comment is 0). Release works by
	// machine and run and is safe to repeat.
	Claim(ctx context.Context, number int, machineID, runID string, expiry time.Duration, trusted []Identity) (ClaimResult, error)
	// Release posts the release marker of a claim. It posts nothing when the
	// factory's own release of this machine and run is already there. Only
	// comments inside the claim window (expiry plus five minutes) are read.
	Release(ctx context.Context, number int, machineID, runID string, expiry time.Duration, trusted []Identity) error
	// CheckClaim says whether this run still holds its claim. The claim must
	// be in the window; if it is not there, the error is ErrClaimMissing.
	CheckClaim(ctx context.Context, number int, machineID, runID string, expiry time.Duration, trusted []Identity) (ClaimState, error)
	// CreateSubIssues decides by label NAME (it adds fixed labels by name), so it
	// is not for the real-repository path until it uses label ids.
	//
	// CreateSubIssues creates at most api.MaxIssuesPerRun issues as
	// sub-issues of the goal, each with a machine-read dependency block.
	// The result is in the order of the input. If it fails part way, the
	// result still lists what was made and the error is a *PartialCreateError.
	CreateSubIssues(ctx context.Context, goal int, issues []api.IssueProposal) ([]Issue, error)
	// OpenPullRequest opens a pull request, or updates the open one for the same head.
	OpenPullRequest(ctx context.Context, spec PRSpec) (PullRequest, error)
	// GetPullRequest reads a pull request's state.
	GetPullRequest(ctx context.Context, number int) (PullRequest, error)
	// SetCommitStatus sets a status on a commit.
	SetCommitStatus(ctx context.Context, st CommitStatus) error
	// DefaultBranchProtected reports whether the default branch is protected.
	DefaultBranchProtected(ctx context.Context) (bool, error)
	// PushBranch pushes a commit from the local repository in dir to the
	// agent branch. The branch must start with BranchPrefix.
	PushBranch(ctx context.Context, dir, commit, branch string) error
	// ManualPullRequestURL returns the web address where a person can open a
	// pull request from an agent branch into the default branch. It needs no
	// accept token and writes nothing.
	ManualPullRequestURL(ctx context.Context, branch string) (string, error)
	// PushStaging force pushes a commit to the staging branch. It is the only
	// way to write the staging branch. It refuses when the default branch is
	// not known, or is the staging branch.
	PushStaging(ctx context.Context, dir, commit string) error
	// DefaultBranch reads the name and the head commit of the default branch
	// from the host. It fails when either is missing or not valid, or when the
	// default branch is the staging branch. The name comes with the repository's
	// full name, which must be the configured one. The head commit is read in a
	// second request that carries no repository name: a rename of the
	// repository between the two requests, with a new repository created at the
	// old name, is not detected.
	DefaultBranch(ctx context.Context) (DefaultBranchInfo, error)
	// NOTE: LabelActor, and CreateSubIssues with its labels, decide by label
	// NAME. A name can be changed by anyone who may edit labels, so they are not
	// for the real-repository path until they use label ids.
	//
	// LabelActor tells who made the latest add of a label on an issue or pull
	// request, from the host's events. The label must be in FixedLabels, and
	// names are compared in ASCII letter case only. The answer is unknown
	// (Known false) when the label is not on the issue now, the events are out
	// of order, the actor is missing, not a valid login, "ghost" or a "[bot]"
	// login, or the events were cut short (then with a *TruncatedError).
	// An answer that comes from another repository is ErrRepositoryMoved.
	LabelActor(ctx context.Context, number int, label string) (LabelActorInfo, error)
	// ListAgentPullRequests lists the pull requests that the factory's own
	// user opened from a branch under BranchPrefix of this repository into
	// the staging branch or into the default branch (PullRequest.Base says
	// which), in the given state, oldest number first. The state
	// is PROpen, PRClosed (closed and not merged) or PRMerged; any other value
	// is refused. A label is not needed and not trusted.
	//
	// A *TruncatedError means the count is unknown: the pull requests read so
	// far come back with it, and a caller that counts them (for a cap) must
	// hold and not read the count as a lower bound it can act on. A pull
	// request that is closed or merged while the pages are being read can move
	// between the lists and be missed or seen twice; a count is a snapshot at
	// best. A pull request by the factory user from a non-fork head repository
	// with another name fails the whole call with ErrRepositoryMoved, so a
	// renamed repository is never counted as zero. A real fork is skipped.
	ListAgentPullRequests(ctx context.Context, state PRState) ([]PullRequest, error)
	// ListOwnPullRequestsOfBranch lists the factory's own pull requests whose
	// head is this agent branch of this repository, in ANY state (open, closed
	// or merged), oldest number first. The host is asked for that one head
	// only, so the read is small however many pull requests the repository
	// has ever had. The answer is checked item by item: a filter is a request,
	// not a promise. A pull request of another head, another author, a real
	// fork, or an answer that is cut short (*TruncatedError) or fails is never
	// read as "none": a cut or failed read is an error. A branch that is not an
	// agent branch is refused. A pull request whose head repository has another
	// name and is not a fork fails the call with ErrRepositoryMoved.
	ListOwnPullRequestsOfBranch(ctx context.Context, branch string) ([]PullRequest, error)
}

// Accepter is everything the accept token may do, and nothing else. Each
// method returns ErrNoAcceptToken when no accept token was given.
type Accepter interface {
	// MergeStaging merges the staging pull request into the default branch
	// with a merge commit, at the commit the person accepted. The pull
	// request must come from the staging branch of this repository (not a
	// fork), and its head must be the expected commit.
	MergeStaging(ctx context.Context, spec MergeSpec) error
	// OpenRevert opens a pull request from RevertBranch(spec.Commit) into the
	// default branch. It does not merge.
	OpenRevert(ctx context.Context, spec RevertSpec) (PullRequest, error)
	// MergeRevert merges a revert pull request opened by OpenRevert. The
	// pull request must come from RevertBranch(spec.Commit) of this
	// repository (not a fork) and its head must be spec.Commit.
	MergeRevert(ctx context.Context, spec MergeSpec) error
}

// Host is the whole git host: the propose side and the accept side.
type Host interface {
	Proposer
	Accepter
}

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, a...))
}

// permissionWrites says whether a repository permission or role counts as
// write access: admin, maintain and write do; triage, read and none do not.
func permissionWrites(perm string) bool {
	switch asciiLower(perm) {
	case "admin", "maintain", "write":
		return true
	}
	return false
}

func noAccept(action string) error { return &NoAcceptTokenError{Action: action} }
