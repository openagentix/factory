package githost

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openagentix/factory/internal/api"
)

// Fixture seeds a Fake: a repository with a default branch, a goal issue,
// tickets and comments.
type Fixture struct {
	DefaultBranch string
	DefaultCommit string
	// FactoryLogin is the user the propose token acts as.
	FactoryLogin string
	// AcceptLogin is the user the accept token acts as.
	AcceptLogin string
	// Permissions maps a login to its repository permission: admin,
	// maintain, write, triage or read. A user not listed has none.
	Permissions map[string]string
	Issues      []FixtureIssue
}

// FixtureIssue is one seeded issue. Numbers are given in order, from 1.
type FixtureIssue struct {
	Title, Body string
	Labels      []string
	Author      string
	Association string
	Closed      bool
	Comments    []FixtureComment
}

// FixtureComment is one seeded comment.
type FixtureComment struct{ Author, Association, Body string }

// DemoFixture is a small repository for tests and demo mode.
func DemoFixture() Fixture {
	return Fixture{
		DefaultBranch: "main",
		DefaultCommit: strings.Repeat("a", 40),
		FactoryLogin:  "factory-bot",
		AcceptLogin:   "repo-owner",
		Permissions:   map[string]string{"repo-owner": "admin"},
		Issues: []FixtureIssue{
			{Title: "Let customers move a booking", Body: "Goal text.", Labels: []string{LabelGoal}, Author: "repo-owner", Association: "OWNER"},
			{Title: "Move endpoint", Body: "Ticket text.", Labels: []string{LabelPlanned}, Author: "factory-bot", Association: "NONE",
				Comments: []FixtureComment{{Author: "repo-owner", Association: "OWNER", Body: "Please keep it small."}}},
			{Title: "Confirmation email", Body: "Ticket text.", Labels: []string{LabelReady}, Author: "factory-bot", Association: "NONE"},
		},
	}
}

// fakeRepoName is the full name of the fake repository.
const fakeRepoName = "demo/demo"

type fakeItem struct {
	Issue
	pr       *fakePR
	comments []rawComment
	events   []labelEvent
	// created is when the issue was made, by the host's time.
	created time.Time
	// bodyEdited is true after a body edit; Issue.BodyEditedAt is then its time.
	bodyEdited bool
	// titleChanges are the title changes, oldest first. seq orders them with
	// the label events.
	titleChanges []titleChange
}

type titleChange struct {
	seq int64
	at  time.Time
}

type fakePR struct {
	head, base, headSHA string
	headRepo            string
	fork                bool
	draft               bool
	state               PRState
	mergedBy            string
	title, body         string
}

type fakeState struct {
	mu            sync.Mutex
	repo          Repo
	defaultBranch string
	factoryLogin  string
	acceptLogin   string
	clock         func() time.Time
	branches      map[string]string
	items         map[int]*fakeItem
	next          int
	nextComment   int64
	nextEvent     int64
	moved         bool
	isFork        bool // the repository is itself a fork
	statuses      map[string]CommitStatus
	protected     bool
	parents       map[int]int
	permissions   map[string]string
	failures      map[string]failure // op -> how the next call of it fails; one shot
	hostOffset    time.Duration      // host time minus the clock
	userIDs       map[string]int64   // lowercase login -> numeric id
	truncated     map[int]int        // issue number -> comments kept; the list is then cut short
	onSettle      func()             // runs at the claim settle time, between the two reads
	parentRefs    map[int]IssueRef   // issue number -> parent, in this repository or another
	userKinds     map[string]AccountKind
	factsCut      map[int]string // issue number -> what the one response cuts short
	visibility    Visibility
	accessKnown   bool // the host says what the user may do
	access        Access
	protection    ProtectionFacts
	userNames     map[string]string // lowercase login -> the spelling the host keeps
	labelIDs      map[string]string // lowercase label name -> node id
	labelNames    map[string]string // node id -> the name now
	nextLabel     int               // the last label id number given
	window        int               // how many label and title events one IssueFacts response holds; 0 means 100
}

// Fake is an in memory git host that follows the same rules as the real one,
// refusals included. It never runs git and never touches the network.
type Fake struct {
	*fakeState
	hasAccept bool
	// login is the user this view acts as. Empty means the factory login.
	login string
}

var _ Host = (*Fake)(nil)

// NewFake builds a fake from a fixture. The clock stamps comments; nil means
// time.Now. The fake starts with an accept token.
func NewFake(fx Fixture, clock func() time.Time) *Fake {
	if clock == nil {
		clock = time.Now
	}
	s := &fakeState{
		repo: Repo{"demo", "demo"}, defaultBranch: fx.DefaultBranch, factoryLogin: fx.FactoryLogin,
		acceptLogin: fx.AcceptLogin, clock: clock,
		branches: map[string]string{fx.DefaultBranch: fx.DefaultCommit},
		items:    map[int]*fakeItem{}, statuses: map[string]CommitStatus{}, parents: map[int]int{},
	}
	s.permissions = map[string]string{}
	for k, v := range fx.Permissions {
		s.permissions[asciiLower(k)] = v
	}
	f := &Fake{fakeState: s, hasAccept: true}
	for _, l := range FixedLabels() {
		s.labelID(l)
	}
	for _, fi := range fx.Issues {
		it := s.newItem(fi.Title, fi.Body, fi.Author, fi.Association)
		for _, l := range fi.Labels {
			s.setLabel(it, l, fi.Author, true)
		}
		if fi.Closed {
			it.State = "closed"
		}
		for _, c := range fi.Comments {
			s.addRawComment(it, c.Author, c.Association, c.Body)
		}
	}
	return f
}

// ProposeOnly returns a view of the same fake that holds no accept token.
func (f *Fake) ProposeOnly() *Fake { return &Fake{fakeState: f.fakeState, login: f.login} }

func (s *fakeState) newItem(title, body, author, assoc string) *fakeItem {
	s.next++
	it := &fakeItem{Issue: Issue{
		Number: s.next, ID: int64(1000 + s.next), Title: title, Body: body, State: "open",
		Author: author, Association: assoc, BodyEditedAt: s.hostNow(),
	}, created: s.hostNow()}
	s.items[s.next] = it
	return it
}

// setLabel adds or removes a label as actor and records the event, as a host
// does. Label names that differ only in ASCII letter case are one label, as on
// the host. Adding a label that is there, in any case, changes nothing and
// records no event: a repeat add never becomes the latest add, so an untrusted
// user cannot take over an add by repeating it. Removing one that is not there
// does nothing. An empty actor records an event with no actor name.
func (s *fakeState) setLabel(it *fakeItem, label, actor string, add bool) {
	id := int64(0)
	if actor != "" {
		id = s.idFor(actor)
	}
	s.setLabelID(it, label, actor, id, add)
}

// setLabelID is setLabel with the actor's numeric id given.
func (s *fakeState) setLabelID(it *fakeItem, label, actor string, actorID int64, add bool) {
	if hasLabelFold(it.Labels, label) == add {
		return
	}
	if add {
		it.Labels = append(it.Labels, label)
	} else {
		var keep []string
		for _, l := range it.Labels {
			if !asciiEqualFold(l, label) {
				keep = append(keep, l)
			}
		}
		it.Labels = keep
	}
	s.nextEvent++
	it.events = append(it.events, labelEvent{ID: s.nextEvent, Added: add, LabelID: s.labelID(label), Label: label, Actor: actor, ActorID: actorID, At: s.hostNow()})
}

// hostNow is the host's time: the clock plus the offset a test set. Every
// time the fake stamps, and every time it reports as the host's, is this one.
func (s *fakeState) hostNow() time.Time { return s.clock().Add(s.hostOffset) }

// idFor is the numeric id of a login. Logins that differ only in ASCII case
// share one id. An id is made up on first use unless SetUserID gave one.
func (s *fakeState) idFor(login string) int64 {
	k := asciiLower(login)
	if s.userIDs == nil {
		s.userIDs = map[string]int64{}
	}
	id, ok := s.userIDs[k]
	if !ok {
		id = 9000 + int64(len(s.userIDs))
		s.userIDs[k] = id
		if s.userNames == nil {
			s.userNames = map[string]string{}
		}
		s.userNames[k] = login
	}
	return id
}

func (s *fakeState) addRawComment(it *fakeItem, author, assoc, body string) {
	s.nextComment++
	now := s.hostNow()
	it.comments = append(it.comments, rawComment{ID: s.nextComment, Author: author, AuthorID: s.idFor(author), Assoc: assoc, Body: body, Created: now, Updated: now})
}

// self is the login this view of the fake acts as.
func (f *Fake) self() string {
	if f.login != "" {
		return f.login
	}
	return f.factoryLogin
}

// AsUser returns a view of the same fake that acts as another user, with the
// given numeric id: its comments, claims and label changes are that user's,
// and the markers it counts are that user's own. The view has no accept token.
func (f *Fake) AsUser(login string, id int64) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.userIDs == nil {
		f.userIDs = map[string]int64{}
	}
	f.idFor(login)
	f.userIDs[asciiLower(login)] = id
	return &Fake{fakeState: f.fakeState, login: login}
}

// SetUserID sets the numeric id the fake gives a login.
func (f *Fake) SetUserID(login string, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idFor(login)
	f.userIDs[asciiLower(login)] = id
}

// SetHostOffset makes the host's time differ from the clock the fake was
// built with. Stamps and HostTime follow the host's time. The fake never reads
// the plain clock for a claim.
func (f *Fake) SetHostOffset(d time.Duration) {
	f.mu.Lock()
	f.hostOffset = d
	f.mu.Unlock()
}

// SimulateTruncatedComments makes the comment list of an issue stop after
// keep raw comments, with a *TruncatedError, as when the host's size cap is
// hit. The cap counts every comment, strangers included, before any is
// dropped. A negative keep ends it.
func (f *Fake) SimulateTruncatedComments(number, keep int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if keep < 0 {
		delete(f.truncated, number)
		return
	}
	if f.truncated == nil {
		f.truncated = map[int]int{}
	}
	f.truncated[number] = keep
}

// SetClaimSettleHook sets a function that Claim runs at its settle time,
// between its two reads, in place of waiting. A test uses it to act while the
// claim is settling.
func (f *Fake) SetClaimSettleHook(h func()) {
	f.mu.Lock()
	f.onSettle = h
	f.mu.Unlock()
}

// SeedCommentAt adds a comment from any user with a given creation time.
func (f *Fake) SeedCommentAt(number int, author, assoc, body string, created time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		f.addRawComment(it, author, assoc, body)
		c := &it.comments[len(it.comments)-1]
		c.Created, c.Updated = created, created
	}
}

func (s *fakeState) writer(login string) bool {
	return isFactoryLogin(login, s.factoryLogin) || permissionWrites(s.permissions[asciiLower(login)])
}

func (s *fakeState) get(n int) (*fakeItem, error) {
	it, ok := s.items[n]
	if !ok {
		return nil, &APIError{Status: 404, Message: fmt.Sprintf("issue %d not found", n)}
	}
	return it, nil
}

func (s *fakeState) snapshot(it *fakeItem) Issue {
	c := it.Issue
	c.Labels = append([]string(nil), it.Labels...)
	c.Trusted = s.writer(it.Author)
	return c
}

// SetPermission sets the repository permission of a user.
func (f *Fake) SetPermission(login, perm string) {
	f.mu.Lock()
	f.permissions[asciiLower(login)] = perm
	f.mu.Unlock()
}

// EditComment changes the text of the index-th comment of an issue and
// stamps the edit time, as a person editing it would.
func (f *Fake) EditComment(number, index int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil && index < len(it.comments) {
		it.comments[index].Body = body
		it.comments[index].Updated = f.hostNow()
	}
}

// SimulateFork makes a pull request look as if it came from a fork of this
// repository: another repository name, and fork true.
func (f *Fake) SimulateFork(number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil && it.pr != nil {
		it.pr.headRepo = "someone-else/demo"
		it.pr.fork = true
	}
}

// SeedComment adds a comment from any user, for tests and demo scripts.
func (f *Fake) SeedComment(number int, author, assoc, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		f.addRawComment(it, author, assoc, body)
	}
}

// SeedIssue adds an issue from any user and returns its number.
func (f *Fake) SeedIssue(title, body, author, assoc string, labels ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	it := f.newItem(title, body, author, assoc)
	for _, l := range labels {
		f.setLabel(it, l, author, true)
	}
	return it.Number
}

// SimulateLabel puts a label on an issue as the user `by`, as a person on the
// host would. The label need not be in FixedLabels. An empty `by` records an
// event with no actor.
func (f *Fake) SimulateLabel(number int, label, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		f.setLabel(it, label, by, true)
	}
}

// SimulateUnlabel takes a label off an issue as the user `by`.
func (f *Fake) SimulateUnlabel(number int, label, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		f.setLabel(it, label, by, false)
	}
}

// SeedSubIssue adds an issue from any user as a sub-issue of a goal, for tests,
// and returns its number.
func (f *Fake) SeedSubIssue(goal int, title, body, author, assoc string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	it := f.newItem(title, body, author, assoc)
	f.parents[it.Number] = goal
	f.setParentRef(it.Number, IssueRef{Owner: f.repo.Owner, Name: f.repo.Name, Number: goal})
	return it.Number
}

// SeedPullRequest opens a pull request as any user, for tests. It follows the
// host's rule that both branches must exist, and none of the factory's rules:
// a person can open a pull request from any branch into any branch.
func (f *Fake) SeedPullRequest(author, head, base string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.branchesExist(head, base); err != nil {
		return 0, err
	}
	it := f.newItem("a pull request", "", author, "NONE")
	it.pr = &fakePR{head: head, base: base, headSHA: f.branches[head], headRepo: fakeRepoName, fork: f.isFork, state: PROpen, title: it.Title}
	return it.Number, nil
}

// branchesExist is the host's rule for a new pull request: the head and the
// base branch must both be there. The caller holds f.mu.
func (s *fakeState) branchesExist(head, base string) error {
	if _, ok := s.branches[head]; !ok {
		return &APIError{Status: 422, Message: "Validation Failed: the head branch does not exist"}
	}
	if _, ok := s.branches[base]; !ok {
		return &APIError{Status: 422, Message: "Validation Failed: the base branch does not exist"}
	}
	return nil
}

// SimulateMerge marks a pull request as merged by a user, as a person would.
func (f *Fake) SimulateMerge(number int, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil && it.pr != nil {
		it.pr.state, it.pr.mergedBy = PRMerged, by
	}
}

// SimulateClose marks a pull request as closed without a merge.
func (f *Fake) SimulateClose(number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil && it.pr != nil {
		it.pr.state = PRClosed
	}
}

// SetProtected sets whether the default branch counts as protected.
func (f *Fake) SetProtected(p bool) { f.mu.Lock(); f.protected = p; f.mu.Unlock() }

// BranchHead returns the commit of a branch, or "" if there is none.
func (f *Fake) BranchHead(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.branches[name]
}

// DefaultBranchName returns the name of the default branch.
func (f *Fake) DefaultBranchName() string { return f.defaultBranch }

// Status returns the last status set on a commit.
func (f *Fake) Status(sha string) (CommitStatus, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.statuses[sha]
	return st, ok
}

// Parent returns the goal a sub-issue was linked to, or 0.
func (f *Fake) Parent(number int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.parents[number]
}

func (f *Fake) ListIssues(ctx context.Context, label string) ([]Issue, error) {
	return f.listIssues(ctx, label, false)
}

func (f *Fake) ListOpenIssues(ctx context.Context, label string) ([]Issue, error) {
	return f.listIssues(ctx, label, true)
}

// WritePermission says whether a login may write. It makes the same rule as
// the list of issues: admin, maintain and write, and the factory's own user.
func (f *Fake) WritePermission(_ context.Context, login string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fail, _ := f.takeFailure("WritePermission"); fail {
		return false, errFakeFailure
	}
	if !loginRE.MatchString(login) {
		return false, nil
	}
	return f.writer(login), nil
}

func (f *Fake) listIssues(_ context.Context, label string, openOnly bool) ([]Issue, error) {
	if err := checkLabel(label); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Issue
	for _, it := range f.items {
		if it.pr == nil && f.writer(it.Author) && it.HasLabel(label) && (!openOnly || it.State == "open") {
			out = append(out, f.snapshot(it))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

func (f *Fake) GetIssue(_ context.Context, n int) (Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(n)
	if err != nil {
		return Issue{}, err
	}
	return f.snapshot(it), nil
}

func (f *Fake) ListComments(_ context.Context, n int, since time.Time) ([]Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raws, err, trunc := f.rawSince(n, since)
	if err != nil {
		return nil, err
	}
	self := Identity{Login: f.self(), ID: f.idFor(f.self())}
	return classify(raws, self, since, func(l string) bool { return f.writer(l) || isFactoryLogin(l, self.Login) }), trunc
}

type failure struct {
	skip  int  // calls of the op that go through first
	after bool // fail after the write
}

// FailNext makes the next call of op fail once. With afterWrite false the
// call fails before it writes anything. With afterWrite true it writes, then
// reports a failure, as a host does when its answer is lost. op is a method
// name: PostComment, PostAnswer, PostConsequenceAnswer, AddLabel,
// RemoveLabel, Claim and Release (the post of the marker), MergeStaging, CreateSubIssues, OpenPullRequest, PushBranch,
// PushStaging, and the reads DefaultBranch, IssueFacts, User, CanPush,
// Visibility, BranchProtection, LabelActor, ListAgentPullRequests
// and GetPullRequest (a read writes nothing, so afterWrite changes nothing for
// it). A call that breaks a rule, or that the host would answer with
// a 404 or a 422, gets that answer first and does not use up the planned
// failure. The error holds no text from the caller.
func (f *Fake) FailNext(op string, afterWrite bool) { f.FailAfter(op, 0, afterWrite) }

// FailAfter is FailNext for the call after the next `calls` calls of op.
func (f *Fake) FailAfter(op string, calls int, afterWrite bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures == nil {
		f.failures = map[string]failure{}
	}
	f.failures[op] = failure{skip: calls, after: afterWrite}
}

// takeFailure reports whether op must fail, and when. The caller holds f.mu.
func (s *fakeState) takeFailure(op string) (fail, afterWrite bool) {
	fl, ok := s.failures[op]
	if !ok {
		return false, false
	}
	if fl.skip > 0 {
		fl.skip--
		s.failures[op] = fl
		return false, false
	}
	delete(s.failures, op)
	return true, fl.after
}

var errFakeFailure = errors.New("githost: the fake host failed on purpose")

// EditIssueBody changes the body of an issue, as a person editing it would.
func (f *Fake) EditIssueBody(number int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		it.Body = body
		it.BodyEditedAt = f.hostNow()
		it.bodyEdited = true
	}
}

// CloseIssue closes an issue, as a person would.
func (f *Fake) CloseIssue(number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		it.State = "closed"
	}
}

// postRaw posts body exactly as given, under op's failure hook.
func (f *Fake) postRaw(op string, n int, body string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(n)
	if err != nil {
		return 0, err
	}
	fail, after := f.takeFailure(op)
	if fail && !after {
		return 0, errFakeFailure
	}
	f.addRawComment(it, f.self(), "NONE", body)
	if fail {
		return 0, errFakeFailure
	}
	return f.nextComment, nil
}

func (f *Fake) post(op string, n int, text, marker string) (int64, error) {
	return f.postRaw(op, n, withMarker(text, marker))
}

func (f *Fake) PostComment(_ context.Context, n int, runID, body string) (int64, error) {
	m, err := RunMarker(runID)
	if err != nil {
		return 0, err
	}
	return f.post("PostComment", n, body, m)
}

func (f *Fake) PostAnswer(_ context.Context, n int, body string) (int64, error) {
	return f.postRaw("PostAnswer", n, AnswerBody(body))
}

func (f *Fake) PostConsequenceAnswer(_ context.Context, n int, m ConsequenceMarker) (int64, error) {
	body, err := ConsequenceAnswerBody(m.Run, m.Attempt, m.Commit, m.Yes)
	if err != nil {
		return 0, err
	}
	return f.postRaw("PostConsequenceAnswer", n, body)
}

func (f *Fake) AddLabel(_ context.Context, n int, label string) error {
	if err := checkLabel(label); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(n)
	if err != nil {
		return err
	}
	fail, after := f.takeFailure("AddLabel")
	if fail && !after {
		return errFakeFailure
	}
	f.setLabel(it, label, f.self(), true)
	if fail {
		return errFakeFailure
	}
	return nil
}

func (f *Fake) RemoveLabel(_ context.Context, n int, label string) error {
	if err := checkLabel(label); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(n)
	if err != nil {
		return err
	}
	fail, after := f.takeFailure("RemoveLabel")
	if fail && !after {
		return errFakeFailure
	}
	f.setLabel(it, label, f.self(), false)
	if fail {
		return errFakeFailure
	}
	return nil
}

// HostTime is the fake's host time: its clock plus the offset.
func (f *Fake) HostTime(context.Context) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hostNow(), nil
}

// The claim flow talks to the fake through these.
func (f *Fake) hostTime(ctx context.Context) (time.Time, error) { return f.HostTime(ctx) }

// rawSince is the raw comments of an item that are neither older than since by
// creation nor by edit, and the cut the host's size cap makes: the first keep
// raw comments, every author counted. The caller holds f.mu.
func (f *Fake) rawSince(n int, since time.Time) ([]rawComment, error, error) {
	it, err := f.get(n)
	if err != nil {
		return nil, err, nil
	}
	var raws []rawComment
	for _, r := range it.comments {
		upd := r.Updated
		if upd.Before(r.Created) {
			upd = r.Created
		}
		if since.IsZero() || !upd.Before(since) {
			raws = append(raws, r)
		}
	}
	if keep, ok := f.truncated[n]; ok && keep < len(raws) {
		return raws[:keep], nil, &TruncatedError{Read: keep, Reason: "the fake was told to cut the list"}
	}
	return raws, nil, nil
}

func (f *Fake) listRaw(_ context.Context, n int, since time.Time) ([]rawComment, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raws, err, trunc := f.rawSince(n, since)
	if err != nil {
		return nil, time.Time{}, err
	}
	if trunc != nil {
		return nil, time.Time{}, trunc
	}
	return raws, f.hostNow(), nil
}

func (f *Fake) postMarked(_ context.Context, op string, n int, text, marker string) (int64, error) {
	return f.post(op, n, text, marker)
}

func (f *Fake) settle(ctx context.Context) error {
	f.mu.Lock()
	h := f.onSettle
	f.mu.Unlock()
	if h != nil {
		h()
	}
	return ctx.Err()
}

// Claim claims a ticket (see Proposer). On any error the caller must call
// Release for the same machine and run.
func (f *Fake) Claim(ctx context.Context, n int, machineID, runID string, expiry time.Duration, trusted []Identity) (ClaimResult, error) {
	return claimFlow(ctx, f, n, machineID, runID, expiry, trusted)
}

func (f *Fake) Release(ctx context.Context, n int, machineID, runID string, expiry time.Duration, trusted []Identity) error {
	return releaseFlow(ctx, f, n, machineID, runID, expiry, trusted)
}

func (f *Fake) CheckClaim(ctx context.Context, n int, machineID, runID string, expiry time.Duration, trusted []Identity) (ClaimState, error) {
	return checkFlow(ctx, f, n, machineID, runID, expiry, trusted)
}

// Backend for createSubIssues. These methods lock for themselves.
func (f *Fake) createIssue(_ context.Context, title, body string) (Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshot(f.newItem(title, body, f.factoryLogin, "NONE")), nil
}

func (f *Fake) linkSubIssue(_ context.Context, goal, child Issue) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.parents[child.Number] = goal.Number
	return nil
}

func (f *Fake) CreateSubIssues(ctx context.Context, goal int, p []api.IssueProposal) ([]Issue, error) {
	// What the host or a rule would refuse comes first, so a refused call does
	// not use up the planned failure.
	if _, err := planSubIssues(p); err != nil {
		return nil, err
	}
	if g, err := f.GetIssue(ctx, goal); err != nil {
		return nil, err
	} else if !g.HasLabel(LabelGoal) || !g.Trusted {
		return nil, refuse("issue %d is not a trusted goal", goal)
	}
	f.mu.Lock()
	fail, after := f.takeFailure("CreateSubIssues")
	f.mu.Unlock()
	if fail && !after {
		return nil, errFakeFailure
	}
	out, err := createSubIssues(ctx, f, goal, p)
	if err == nil && fail {
		return nil, errFakeFailure // the issues exist, the reply is lost
	}
	return out, err
}

func (f *Fake) OpenPullRequest(_ context.Context, spec PRSpec) (PullRequest, error) {
	if err := checkPRBranches(spec.Head, spec.Base, f.defaultBranch); err != nil {
		return PullRequest{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	draft := spec.Head != StagingBranch
	var existing *fakeItem
	self := Identity{Login: f.self(), ID: f.idFor(f.self())}
	for _, it := range f.items {
		if p := it.pr; p != nil && p.state == PROpen && p.head == spec.Head && p.base == spec.Base {
			// Only the factory's own draft is taken over. Anything else is left
			// as it is, and the call is refused.
			own := isFactoryLogin(it.Author, self.Login) && f.idFor(it.Author) == self.ID
			if !own || (strings.HasPrefix(spec.Head, BranchPrefix) && !p.draft) {
				return PullRequest{}, &PullRequestTakenError{Number: it.Number, Head: spec.Head, Base: spec.Base}
			}
			existing = it
		}
	}
	// The host refuses a new pull request when either branch is missing. That
	// comes before the planned failure.
	if existing == nil {
		if err := f.branchesExist(spec.Head, spec.Base); err != nil {
			return PullRequest{}, err
		}
	}
	fail, after := f.takeFailure("OpenPullRequest")
	if fail && !after {
		return PullRequest{}, errFakeFailure
	}
	if existing != nil {
		p := existing.pr
		p.title, p.body, p.headSHA = safeTitle(spec.Title), safeBodyFor(spec), f.branches[spec.Head]
		existing.Title, existing.Body = p.title, p.body
		if fail {
			return PullRequest{}, errFakeFailure
		}
		return f.prView(existing), nil
	}
	title, body := safeTitle(spec.Title), safeBodyFor(spec)
	it := f.newItem(title, body, f.factoryLogin, "NONE")
	it.pr = &fakePR{head: spec.Head, base: spec.Base, headSHA: f.branches[spec.Head], headRepo: fakeRepoName, fork: f.isFork, draft: draft, state: PROpen, title: title, body: body}
	if fail {
		return PullRequest{}, errFakeFailure // the pull request exists, the reply is lost
	}
	return f.prView(it), nil
}

func (f *Fake) prView(it *fakeItem) PullRequest {
	p := it.pr
	return PullRequest{Number: it.Number, State: p.state, MergedBy: p.mergedBy, Head: p.head, HeadSHA: p.headSHA,
		Base: p.base, Draft: p.draft, Title: p.title, Body: p.body, Author: it.Author}
}

func (f *Fake) GetPullRequest(_ context.Context, n int) (PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(n)
	if err != nil {
		return PullRequest{}, err
	}
	if it.pr == nil {
		return PullRequest{}, &APIError{Status: 404, Message: fmt.Sprintf("pull request %d not found", n)}
	}
	if fail, _ := f.takeFailure("GetPullRequest"); fail {
		return PullRequest{}, errFakeFailure
	}
	return f.prView(it), nil
}

func (f *Fake) SetCommitStatus(_ context.Context, st CommitStatus) error {
	if err := checkStatus(st); err != nil {
		return err
	}
	st.Description = clip(st.Description, 140)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[st.SHA] = st
	return nil
}

func (f *Fake) DefaultBranchProtected(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.protected, nil
}

func (f *Fake) PushBranch(_ context.Context, _, commit, branch string) error {
	if err := checkBranchPush(branch, f.defaultBranch); err != nil {
		return err
	}
	if err := checkCommit(commit); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fail, after := f.takeFailure("PushBranch")
	if fail && !after {
		return errFakeFailure
	}
	f.branches[branch] = commit
	if fail {
		return errFakeFailure
	}
	return nil
}

func (f *Fake) PushStaging(_ context.Context, _, commit string) error {
	if err := checkStagingPush(f.defaultBranch); err != nil {
		return err
	}
	if err := checkCommit(commit); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fail, after := f.takeFailure("PushStaging")
	if fail && !after {
		return errFakeFailure
	}
	f.branches[StagingBranch] = commit
	if fail {
		return errFakeFailure
	}
	return nil
}

// checkHead makes sure a pull request is the one the caller expects: open,
// from this repository, from the expected branch at the expected commit, into
// the default branch.
func (f *Fake) checkHead(it *fakeItem, headRef, commit string) error {
	p := it.pr
	switch {
	case p == nil || p.head != headRef || p.base != f.defaultBranch:
		return refuse("pull request %d is not the expected pull request from %q", it.Number, headRef)
	case p.headRepo != fakeRepoName:
		return refuse("pull request %d comes from another repository", it.Number)
	case p.state != PROpen:
		return refuse("pull request %d is not open", it.Number)
	case f.branches[headRef] != commit:
		return refuse("the branch %q is not at the expected commit", headRef)
	}
	return nil
}

func (f *Fake) mergeLocked(it *fakeItem, headRef, commit string) error {
	if err := f.checkHead(it, headRef, commit); err != nil {
		return err
	}
	f.branches[f.defaultBranch] = commit
	it.pr.state, it.pr.mergedBy = PRMerged, f.acceptLogin
	return nil
}

func (f *Fake) MergeStaging(_ context.Context, spec MergeSpec) error {
	if !f.hasAccept {
		return noAccept("merging the staging pull request")
	}
	if err := checkCommit(spec.Commit); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(spec.PullRequest)
	if err != nil {
		return err
	}
	if err := f.checkHead(it, StagingBranch, spec.Commit); err != nil {
		return err
	}
	fail, after := f.takeFailure("MergeStaging")
	if fail && !after {
		return errFakeFailure
	}
	if err := f.mergeLocked(it, StagingBranch, spec.Commit); err != nil {
		return err
	}
	if fail {
		return errFakeFailure
	}
	return nil
}

func (f *Fake) OpenRevert(_ context.Context, spec RevertSpec) (PullRequest, error) {
	if !f.hasAccept {
		return PullRequest{}, noAccept("opening a revert pull request")
	}
	if err := checkCommit(spec.Commit); err != nil {
		return PullRequest{}, err
	}
	branch := RevertBranch(spec.Commit)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.branches[branch] != spec.Commit {
		return PullRequest{}, refuse("the revert branch %q is not at the commit", branch)
	}
	title, body := safeTitle(spec.Title), safeBody(spec.Body)
	it := f.newItem(title, body, f.acceptLogin, "OWNER")
	it.pr = &fakePR{head: branch, base: f.defaultBranch, headSHA: spec.Commit, headRepo: fakeRepoName, fork: f.isFork, state: PROpen, title: title, body: body}
	return f.prView(it), nil
}

func (f *Fake) MergeRevert(_ context.Context, spec MergeSpec) error {
	if !f.hasAccept {
		return noAccept("merging a revert pull request")
	}
	if err := checkCommit(spec.Commit); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(spec.PullRequest)
	if err != nil {
		return err
	}
	return f.mergeLocked(it, RevertBranch(spec.Commit), spec.Commit)
}

func (f *Fake) ManualPullRequestURL(_ context.Context, branch string) (string, error) {
	if err := checkBranchPush(branch, f.defaultBranch); err != nil {
		return "", err
	}
	return "https://example.invalid/" + f.repo.String() + "/compare/" + f.defaultBranch + "..." + branch + "?expand=1", nil
}

func (f *Fake) DefaultBranch(context.Context) (DefaultBranchInfo, error) {
	name := f.defaultBranch
	if err := checkStagingPush(name); err != nil {
		return DefaultBranchInfo{}, err
	}
	if err := checkBranchName(name); err != nil {
		return DefaultBranchInfo{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moved {
		return DefaultBranchInfo{}, ErrRepositoryMoved
	}
	commit := f.branches[name]
	if err := checkCommit(commit); err != nil {
		return DefaultBranchInfo{}, errors.New("githost: the host gave no valid commit for the default branch")
	}
	if fail, _ := f.takeFailure("DefaultBranch"); fail {
		return DefaultBranchInfo{}, errFakeFailure
	}
	return DefaultBranchInfo{Name: name, Commit: commit}, nil
}

func (f *Fake) LabelActor(_ context.Context, n int, label string) (LabelActorInfo, error) {
	if err := checkLabel(label); err != nil {
		return LabelActorInfo{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.get(n)
	if err != nil {
		return LabelActorInfo{}, err
	}
	if f.moved {
		return LabelActorInfo{}, ErrRepositoryMoved
	}
	if fail, _ := f.takeFailure("LabelActor"); fail {
		return LabelActorInfo{}, errFakeFailure
	}
	e, ok := latestAdd(it.events, label, hasLabelFold(it.Labels, label))
	if !ok {
		return LabelActorInfo{}, nil
	}
	return LabelActorInfo{Known: true, Login: e.Actor, At: e.At, ActorCanWrite: f.writer(e.Actor)}, nil
}

func (f *Fake) ListAgentPullRequests(_ context.Context, state PRState) ([]PullRequest, error) {
	if err := checkListState(state); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moved {
		return nil, ErrRepositoryMoved
	}
	var out []PullRequest
	for _, it := range f.items {
		p := it.pr
		if p == nil || p.state != state || !isFactoryLogin(it.Author, f.factoryLogin) || (p.base != StagingBranch && p.base != f.defaultBranch) ||
			!isAgentBranch(p.head) {
			continue
		}
		// As the real client: the name decides, the fork flag alone does not.
		if p.headRepo != fakeRepoName {
			if p.fork {
				continue // a real fork, with another name
			}
			return nil, ErrRepositoryMoved
		}
		v := f.prView(it)
		v.Title, v.Body = clip(v.Title, maxListTitle), clip(v.Body, maxListBody)
		out = append(out, v)
	}
	if fail, _ := f.takeFailure("ListAgentPullRequests"); fail {
		return nil, errFakeFailure
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// SimulateMovedHeadRepository makes a pull request look as if its head
// repository, not a fork, has another full name.
func (f *Fake) SimulateMovedHeadRepository(number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil && it.pr != nil {
		it.pr.headRepo = "demo/renamed"
		it.pr.fork = false
	}
}

// SimulateRepositoryMoved makes the repository look renamed: DefaultBranch,
// LabelActor and ListAgentPullRequests fail with ErrRepositoryMoved, as the
// real client does when the host answers from the new repository.
func (f *Fake) SimulateRepositoryMoved() {
	f.mu.Lock()
	f.moved = true
	f.mu.Unlock()
}

// SimulateRepositoryIsFork makes the repository itself a fork of another one.
// On the host, every pull request of its own then says head.repo.fork is true,
// with the repository's own name. They must still count as its own.
func (f *Fake) SimulateRepositoryIsFork() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.isFork = true
	for _, it := range f.items {
		if it.pr != nil && it.pr.headRepo == fakeRepoName {
			it.pr.fork = true
		}
	}
}

// Self is the login this view acts as, with its numeric id.
func (f *Fake) Self(context.Context) (Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Identity{Login: f.self(), ID: f.idFor(f.self())}, nil
}

// UserID is the numeric id the fake gives a login. A login the fake has not
// seen gets a made-up id and is then known.
func (f *Fake) UserID(login string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idFor(login)
}

// SetUserKind sets what kind of account a login is. The default is a user.
func (f *Fake) SetUserKind(login string, kind AccountKind) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idFor(login)
	if f.userKinds == nil {
		f.userKinds = map[string]AccountKind{}
	}
	f.userKinds[asciiLower(login)] = kind
}

func (s *fakeState) kindOf(login string) AccountKind {
	if k, ok := s.userKinds[asciiLower(login)]; ok {
		return k
	}
	return AccountUser
}

// SimulateLabelAs puts a label on an issue as a user with a given login and
// numeric id, as a person on the host would. It is SimulateLabel with an id
// that need not be the one the fake gives the login, so a renamed account
// whose login was reused can be played.
func (f *Fake) SimulateLabelAs(number int, label string, actor Identity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		f.setLabelID(it, label, actor.Login, actor.ID, true)
	}
}

// SimulateUnlabelAs takes a label off an issue as a user with a given login
// and numeric id.
func (f *Fake) SimulateUnlabelAs(number int, label string, actor Identity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		f.setLabelID(it, label, actor.Login, actor.ID, false)
	}
}

// RenameIssue changes the title of an issue, as a person would, and records
// the time of the change.
func (f *Fake) RenameIssue(number int, title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, err := f.get(number); err == nil {
		it.Title = title
		f.nextEvent++
		it.titleChanges = append(it.titleChanges, titleChange{seq: f.nextEvent, at: f.hostNow()})
	}
}

// SetParentRef makes ref the parent issue of an issue. The parent may be in
// another repository.
func (f *Fake) SetParentRef(number int, ref IssueRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setParentRef(number, ref)
}

func (s *fakeState) setParentRef(number int, ref IssueRef) {
	if s.parentRefs == nil {
		s.parentRefs = map[int]IssueRef{}
	}
	s.parentRefs[number] = ref
	if ref.SameRepository(s.repo) {
		s.parents[number] = ref.Number
	} else {
		delete(s.parents, number)
	}
}

// SimulateCutIssueFacts makes the one response of IssueFacts for an issue
// hold a cut list (what is "labels", "events" or "timeline"), so the read
// fails with a *TruncatedError, as when the host's page is not the whole list.
// An empty what ends it.
func (f *Fake) SimulateCutIssueFacts(number int, what string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if what == "" {
		delete(f.factsCut, number)
		return
	}
	if f.factsCut == nil {
		f.factsCut = map[int]string{}
	}
	f.factsCut[number] = what
}

// SetVisibility sets what the repository read says. The zero value makes the
// host not say, which Visibility reports as an error.
func (f *Fake) SetVisibility(v Visibility) { f.mu.Lock(); f.visibility = v; f.mu.Unlock() }

// SetPushAccess sets whether the propose user may push. Before it is called
// the host does not say, which CanPush reports as an error.
func (f *Fake) SetPushAccess(can bool) { f.SetAccess(Access{Push: can}) }

// SetAccess sets what the propose user may do. Before it is called the host
// does not say, which Access and CanPush report as an error.
func (f *Fake) SetAccess(a Access) { f.mu.Lock(); f.accessKnown, f.access = true, a; f.mu.Unlock() }

// SetProtectionFacts sets what the protection read gives. Set
// ProtectionFacts{} (Readable false) for rules the token cannot read.
func (f *Fake) SetProtectionFacts(p ProtectionFacts) { f.mu.Lock(); f.protection = p; f.mu.Unlock() }

// labelID is the node id of the label with this name. A new name gets a new
// id. The caller holds f.mu, or is the constructor.
func (s *fakeState) labelID(name string) string {
	if s.labelIDs == nil {
		s.labelIDs, s.labelNames = map[string]string{}, map[string]string{}
	}
	k := asciiLower(name)
	id, ok := s.labelIDs[k]
	if !ok {
		s.nextLabel++ // only goes up: an id is never given twice
		id = fmt.Sprintf("LA_%d", s.nextLabel)
		s.labelIDs[k] = id
		s.labelNames[id] = name
	}
	return id
}

// RenameLabel gives a label of the repository another name, as a person who
// may edit labels can. The label keeps its id, and the host shows the new name
// everywhere, in the events of the past too. A new name that is taken is
// ignored, as the host refuses it.
func (f *Fake) RenameLabel(oldName, newName string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.labelIDs[asciiLower(oldName)]
	if _, taken := f.labelIDs[asciiLower(newName)]; !ok || taken {
		return
	}
	delete(f.labelIDs, asciiLower(oldName))
	f.labelIDs[asciiLower(newName)] = id
	f.labelNames[id] = newName
	for _, it := range f.items {
		for i, l := range it.Labels {
			if asciiEqualFold(l, oldName) {
				it.Labels[i] = newName
			}
		}
		for i := range it.events {
			if it.events[i].LabelID == id {
				it.events[i].Label = newName
			}
		}
	}
}

// DeleteRepositoryLabel removes a label from the repository and from every
// issue, so that FixedLabelIDs cannot find it. Old events stay, and show the
// label as unknown.
func (f *Fake) DeleteRepositoryLabel(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.labelIDs[asciiLower(name)]
	if !ok {
		return
	}
	delete(f.labelIDs, asciiLower(name))
	delete(f.labelNames, id)
	for _, it := range f.items {
		var keep []string
		for _, l := range it.Labels {
			if !asciiEqualFold(l, name) {
				keep = append(keep, l)
			}
		}
		it.Labels = keep
	}
}

// SetTimelineWindow sets how many label and title events one IssueFacts
// response holds. The newest ones are read. The default is 100, as on the host.
func (f *Fake) SetTimelineWindow(n int) { f.mu.Lock(); f.window = n; f.mu.Unlock() }

func (f *Fake) ListOwnPullRequestsOfBranch(_ context.Context, branch string) ([]PullRequest, error) {
	if !isAgentBranch(branch) {
		return nil, refuse("%q is not an agent branch", branch)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moved {
		return nil, ErrRepositoryMoved
	}
	var out []PullRequest
	for _, it := range f.items {
		p := it.pr
		if p == nil || p.head != branch || !isFactoryLogin(it.Author, f.factoryLogin) {
			continue
		}
		// As the real client: the name decides, the fork flag alone does not.
		if p.headRepo != fakeRepoName {
			if p.fork {
				continue
			}
			return nil, ErrRepositoryMoved
		}
		v := f.prView(it)
		v.Title, v.Body = clip(v.Title, maxListTitle), clip(v.Body, maxListBody)
		out = append(out, v)
	}
	if fail, _ := f.takeFailure("ListOwnPullRequestsOfBranch"); fail {
		return nil, errFakeFailure
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}
