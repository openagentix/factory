package githost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/api"
)

// rawComment is a comment as the host gave it, before it is classified.
type rawComment struct {
	ID       int64
	Author   string
	AuthorID int64
	Assoc    string
	Body     string
	Created  time.Time
	Updated  time.Time
}

// labelEvent is one add or removal of a label, as the host's events list it.
type labelEvent struct {
	// ID is the host's id of the event. Events come in ascending ID order.
	ID    int64
	Added bool
	// LabelID is the node id of the label. The name in Label is the name now.
	LabelID string
	Label   string
	// Actor is empty when the host gave no actor name for the event.
	Actor string
	// ActorID is the numeric id of the actor, 0 when the host did not say.
	ActorID int64
	At      time.Time
}

// isRefusedActor reports whether a login is a placeholder or a bot. Record
// 0003 refuses "ghost" (the host's stand-in for a deleted account) and any
// login with "[bot]", so an add by one of them is never an answer, whatever
// permission it has. This holds for the factory's own user too: record 0003
// requires that user to be a person on the trusted list.
func isRefusedActor(login string) bool {
	l := asciiLower(login)
	return l == "ghost" || strings.HasSuffix(l, "[bot]")
}

// latestAdd finds who made the latest add of label. present is whether the
// label is on the issue now. It returns false (unknown) unless the label is
// present, the events are in strict ascending ID order and in time order, the
// latest event for the label is an add, and that event names an actor with a
// valid login that is not "ghost" or a "[bot]" login. A label name that differs only by ASCII letter case is the
// same label, as on the host. Unicode folding is not used.
func latestAdd(events []labelEvent, label string, present bool) (labelEvent, bool) {
	if !present {
		return labelEvent{}, false
	}
	var last labelEvent
	found := false
	var prev labelEvent
	for i, e := range events {
		if i > 0 && (e.ID <= prev.ID || e.At.Before(prev.At)) {
			return labelEvent{}, false // out of order: ambiguous
		}
		prev = e
		if asciiEqualFold(e.Label, label) {
			last, found = e, true
		}
	}
	if !found || !last.Added || last.At.IsZero() || !loginRE.MatchString(last.Actor) || isRefusedActor(last.Actor) {
		return labelEvent{}, false
	}
	return last, true
}

// classify drops comments from users who are not writers (the factory's own
// user always counts), sorts the rest oldest first, and tells whose each one
// is. A marker counts only when the author is the factory's own user, so text
// from anyone else cannot forge one. A non-zero since drops comments neither
// created nor edited at or after it.
func classify(raw []rawComment, factory Identity, since time.Time, writer func(login string) bool) []Comment {
	var out []Comment
	for _, r := range raw {
		own := factory.ID > 0 && r.AuthorID == factory.ID && isFactoryLogin(r.Author, factory.Login)
		if !own && !writer(r.Author) {
			continue
		}
		upd := r.Updated
		if upd.Before(r.Created) {
			upd = r.Created
		}
		if !since.IsZero() && upd.Before(since) {
			continue
		}
		c := Comment{ID: r.ID, Author: r.Author, AuthorID: r.AuthorID, Association: r.Assoc, Body: r.Body, Created: r.Created,
			Updated: upd, Edited: upd.After(r.Created), Kind: KindPerson}
		if own {
			switch kind, run, claim := parseMarker(r.Body); kind {
			case markerRun:
				c.Kind, c.RunID = KindFactory, run
			case markerClaim:
				if exactClaimBody(r.Body, markerClaim, *claim) {
					c.Kind, c.RunID, c.Claim = KindFactory, run, claim
				}
			case markerRelease:
				if exactClaimBody(r.Body, markerRelease, *claim) {
					c.Kind, c.RunID, c.Release = KindFactory, run, claim
				}
			case markerAnswer:
				c.Kind = KindAnswer
			case markerConsequence:
				if cm, ok := ParseConsequence(r.Body); ok {
					c.Kind, c.Consequence = KindConsequence, &cm
				}
			}
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.Before(out[j].Created)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// The fixed texts of a claim and of a release. A claim or release comment
// counts only when its whole body is exactly what the factory writes.
const (
	claimText   = "Claimed by a factory run."
	releaseText = "Claim released by a factory run."
)

// claimBody is the exact body of a claim comment.
func claimBody(m ClaimMarker) string {
	mk, _ := ClaimMarkerText(m.Machine, m.Run)
	return withMarker(claimText, mk)
}

// releaseBody is the exact body of a release comment.
func releaseBody(m ClaimMarker) string {
	mk, _ := ReleaseMarkerText(m.Machine, m.Run)
	return withMarker(releaseText, mk)
}

// exactClaimBody reports whether body, after one optional trailing newline
// ("\n" or "\r\n") is removed, is exactly the body of a claim or release of m.
func exactClaimBody(body string, kind markerKind, m ClaimMarker) bool {
	body = strings.ReplaceAll(body, "\r\n", "\n") // a host may rewrite line ends; nothing else is repaired
	body = strings.TrimSuffix(body, "\n")
	if kind == markerRelease {
		return body == releaseBody(m)
	}
	return body == claimBody(m)
}

// inSet reports whether the comment's author is one of the identities: the
// numeric id and the login (ASCII letter case folded) must both match.
func inSet(c rawComment, set []Identity) bool {
	if c.AuthorID <= 0 {
		return false
	}
	for _, id := range set {
		if id.ID == c.AuthorID && asciiEqualFold(id.Login, c.Author) {
			return true
		}
	}
	return false
}

// claimComments turns raw comments into the comments the claim flow reads.
// No permission is asked: a claim or release marker counts only when its
// author is in the set (id and login) and its body is exact. Everything else
// is a plain comment. A non-zero since drops comments neither created nor
// edited at or after it.
func claimComments(raw []rawComment, trusted []Identity, since time.Time) []Comment {
	var out []Comment
	for _, r := range raw {
		upd := r.Updated
		if upd.Before(r.Created) {
			upd = r.Created
		}
		if !since.IsZero() && upd.Before(since) {
			continue
		}
		c := Comment{ID: r.ID, Author: r.Author, AuthorID: r.AuthorID, Association: r.Assoc, Body: r.Body,
			Created: r.Created, Updated: upd, Edited: upd.After(r.Created), Kind: KindPerson}
		if inSet(r, trusted) {
			switch kind, run, m := parseMarker(r.Body); kind {
			case markerClaim:
				if exactClaimBody(r.Body, kind, *m) {
					c.Kind, c.RunID, c.Claim = KindFactory, run, m
				}
			case markerRelease:
				if exactClaimBody(r.Body, kind, *m) {
					c.Kind, c.RunID, c.Release = KindFactory, run, m
				}
			}
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// checkTrusted refuses an empty set, a bad entry, and a set that does not
// hold the client's own identity (id and login).
func checkTrusted(self Identity, trusted []Identity) error {
	if len(trusted) == 0 {
		return errors.New("githost: the set of identities for claims is empty")
	}
	own := false
	for _, id := range trusted {
		if id.ID <= 0 || !loginRE.MatchString(id.Login) {
			return errors.New("githost: the set of identities for claims has a bad entry")
		}
		if id.ID == self.ID && asciiEqualFold(id.Login, self.Login) {
			own = true
		}
	}
	if !own {
		return errors.New("githost: the set of identities for claims does not hold the client's own identity")
	}
	return nil
}

// claimWindowExtra is added to the claim expiry when comments are read, so a
// claim that has just expired is still seen as expired and not as missing.
const claimWindowExtra = 5 * time.Minute

// claimBackend is what the claim flow needs from a host.
type claimBackend interface {
	AddLabel(ctx context.Context, number int, label string) error
	Self(ctx context.Context) (Identity, error)
	// hostTime reads the host's time on its own.
	hostTime(ctx context.Context) (time.Time, error)
	// listRaw reads the comments since a time, every author, with no
	// permission call, and the host's time from the same response. Any error,
	// a cut-short list included, is an error.
	listRaw(ctx context.Context, n int, since time.Time) ([]rawComment, time.Time, error)
	// postMarked posts text with a marker line and returns the comment id.
	// op names the call for failure hooks.
	postMarked(ctx context.Context, op string, n int, text, marker string) (int64, error)
	// settle waits the time between the two reads.
	settle(ctx context.Context) error
}

// readClaims reads the claim window: comments from the host's time minus the
// expiry minus five minutes. The first host time only sets the start of the
// window; the time used for expiry is the Date of the list response itself.
func readClaims(ctx context.Context, b claimBackend, n int, expiry time.Duration, trusted []Identity) ([]Comment, time.Time, error) {
	t0, err := b.hostTime(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	since := t0.Add(-expiry - claimWindowExtra)
	raws, now, err := b.listRaw(ctx, n, since)
	if err != nil {
		return nil, time.Time{}, err
	}
	if now.IsZero() {
		return nil, time.Time{}, errors.New("githost: the host gave no time with the comments")
	}
	return claimComments(raws, trusted, since), now, nil
}

// releasedBy reports whether an unedited release of the same machine and run,
// by the same user that posted the claim, stands later than the claim.
func releasedBy(cs []Comment, claim Comment) bool {
	for _, r := range cs {
		if r.Release != nil && !r.Edited && r.ID > claim.ID && r.AuthorID == claim.AuthorID && *r.Release == *claim.Claim {
			return true
		}
	}
	return false
}

// validClaim reports whether c is an unedited claim marker of a trusted user.
func validClaim(c Comment) bool {
	return c.Claim != nil && c.Kind == KindFactory && !c.Edited
}

// liveClaims returns the live claims, lowest comment id first. A claim is live
// while it counts, was created less than expiry before the host's time, and
// has no later release by its own poster for the same machine and run.
func liveClaims(cs []Comment, hostNow time.Time, expiry time.Duration) []Comment {
	var out []Comment
	for _, c := range cs {
		if !validClaim(c) || !c.Created.Add(expiry).After(hostNow) || releasedBy(cs, c) {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// claimFlow is the one claim flow for both hosts. After the claim comment is
// posted, every error comes back with the comment id in the result, so the
// caller can release it later.
func claimFlow(ctx context.Context, b claimBackend, n int, machine, run string, expiry time.Duration, trusted []Identity) (ClaimResult, error) {
	if err := checkClaimArgs(machine, run, expiry); err != nil {
		return ClaimResult{}, err
	}
	self, err := b.Self(ctx)
	if err != nil {
		return ClaimResult{}, err
	}
	if err := checkTrusted(self, trusted); err != nil {
		return ClaimResult{}, err
	}
	// Know the host's time before anything is posted: with no time, no claim.
	if _, err := b.hostTime(ctx); err != nil {
		return ClaimResult{}, err
	}
	if err := b.AddLabel(ctx, n, LabelClaimed); err != nil {
		return ClaimResult{}, err
	}
	m, _ := ClaimMarkerText(machine, run)
	id, err := b.postMarked(ctx, "Claim", n, claimText, m)
	if err != nil {
		return ClaimResult{}, err
	}
	mine := ClaimMarker{Machine: machine, Run: run}
	fail := func(err error) (ClaimResult, error) { return ClaimResult{Comment: id}, err }
	isMine := func(c Comment) bool { return c.AuthorID == self.ID && c.Claim != nil && *c.Claim == mine }
	winnerOf := func() (Comment, error) {
		cs, now, err := readClaims(ctx, b, n, expiry, trusted)
		if err != nil {
			return Comment{}, err
		}
		found := false
		for _, c := range cs {
			if c.ID == id && validClaim(c) && isMine(c) {
				found = true
			}
		}
		if !found {
			return Comment{}, fmt.Errorf("githost: the claim posted as comment %d is not among the claims read", id)
		}
		live := liveClaims(cs, now, expiry)
		ownLive := false
		for _, c := range live {
			ownLive = ownLive || c.ID == id
		}
		if !ownLive {
			return Comment{}, fmt.Errorf("githost: the claim posted as comment %d is not live", id)
		}
		return live[0], nil
	}
	w1, err := winnerOf()
	if err != nil {
		return fail(err)
	}
	if err := b.settle(ctx); err != nil {
		return fail(err)
	}
	w2, err := winnerOf()
	if err != nil {
		return fail(err)
	}
	res := ClaimResult{Winner: *w2.Claim, Comment: id, WinnerComment: w2.ID}
	res.Won = w1.ID == w2.ID && isMine(w2)
	if !res.Won {
		if err := releaseFlow(ctx, b, n, machine, run, expiry, trusted); err != nil {
			return res, fmt.Errorf("githost: the claim was lost, and releasing it failed: %w", err)
		}
	}
	return res, nil
}

// releaseFlow posts the release marker unless the client's own is there.
func releaseFlow(ctx context.Context, b claimBackend, n int, machine, run string, expiry time.Duration, trusted []Identity) error {
	if err := checkClaimArgs(machine, run, expiry); err != nil {
		return err
	}
	self, err := b.Self(ctx)
	if err != nil {
		return err
	}
	if err := checkTrusted(self, trusted); err != nil {
		return err
	}
	cs, _, err := readClaims(ctx, b, n, expiry, trusted)
	if err != nil {
		return err
	}
	mine := ClaimMarker{Machine: machine, Run: run}
	var lastClaim int64
	for _, c := range cs {
		if validClaim(c) && c.AuthorID == self.ID && *c.Claim == mine && c.ID > lastClaim {
			lastClaim = c.ID
		}
	}
	for _, c := range cs {
		if c.Release != nil && c.Kind == KindFactory && !c.Edited && c.AuthorID == self.ID && *c.Release == mine && c.ID > lastClaim {
			return nil
		}
	}
	m, _ := ReleaseMarkerText(machine, run)
	_, err = b.postMarked(ctx, "Release", n, releaseText, m)
	return err
}

// checkFlow says whether the run still holds its claim.
func checkFlow(ctx context.Context, b claimBackend, n int, machine, run string, expiry time.Duration, trusted []Identity) (ClaimState, error) {
	if err := checkClaimArgs(machine, run, expiry); err != nil {
		return 0, err
	}
	self, err := b.Self(ctx)
	if err != nil {
		return 0, err
	}
	if err := checkTrusted(self, trusted); err != nil {
		return 0, err
	}
	cs, now, err := readClaims(ctx, b, n, expiry, trusted)
	if err != nil {
		return 0, err
	}
	mine := ClaimMarker{Machine: machine, Run: run}
	var own []Comment
	for _, c := range cs {
		if c.Claim != nil && c.Kind == KindFactory && c.AuthorID == self.ID && *c.Claim == mine {
			own = append(own, c)
		}
	}
	if len(own) == 0 {
		return 0, ErrClaimMissing
	}
	live := liveClaims(cs, now, expiry)
	for _, c := range live {
		if c.AuthorID == self.ID && *c.Claim == mine {
			w := live[0]
			if w.AuthorID == self.ID && *w.Claim == mine {
				return ClaimHeld, nil
			}
			return ClaimLost, nil
		}
	}
	for _, c := range own {
		if validClaim(c) && !c.Created.Add(expiry).After(now) && !releasedBy(cs, c) {
			return ClaimExpired, nil
		}
	}
	return ClaimLost, nil
}

func checkClaimArgs(machineID, runID string, expiry time.Duration) error {
	if _, err := ClaimMarkerText(machineID, runID); err != nil {
		return err
	}
	if expiry <= 0 {
		return errors.New("githost: claim expiry must be positive")
	}
	return nil
}

// planSubIssues checks the proposals with the shared parser and returns the
// order to create them in: every issue after the issues it depends on.
func planSubIssues(p []api.IssueProposal) ([]int, error) {
	data, err := json.Marshal(api.IssuesFile{SchemaVersion: api.SchemaVersion, Issues: p})
	if err != nil {
		return nil, err
	}
	if _, err := api.ParseIssues(data); err != nil {
		return nil, refuse("%v", err)
	}
	var order []int
	seen := make([]bool, len(p))
	var visit func(i int)
	visit = func(i int) {
		if seen[i] {
			return
		}
		seen[i] = true
		for _, d := range p[i].DependsOn {
			visit(d)
		}
		order = append(order, i)
	}
	for i := range p {
		visit(i)
	}
	return order, nil
}

// subIssueBackend is what createSubIssues needs from a host.
type subIssueBackend interface {
	GetIssue(ctx context.Context, number int) (Issue, error)
	createIssue(ctx context.Context, title, body string) (Issue, error)
	linkSubIssue(ctx context.Context, goal, child Issue) error
}

// createSubIssues is the one flow for both implementations. If it fails part
// way it returns a *PartialCreateError that lists what was made.
func createSubIssues(ctx context.Context, b subIssueBackend, goal int, p []api.IssueProposal) ([]Issue, error) {
	order, err := planSubIssues(p)
	if err != nil {
		return nil, err
	}
	g, err := b.GetIssue(ctx, goal)
	if err != nil {
		return nil, err
	}
	if !g.HasLabel(LabelGoal) || !g.Trusted {
		return nil, refuse("issue %d is not a trusted goal", goal)
	}
	made := make([]Issue, len(p))
	var created []CreatedIssue
	partial := func(err error) ([]Issue, error) {
		return made, &PartialCreateError{Created: created, Err: err}
	}
	for _, i := range order {
		deps := Deps{Criteria: p[i].Criteria}
		for _, d := range p[i].DependsOn {
			deps.DependsOn = append(deps.DependsOn, made[d].Number)
		}
		body, err := withDeps(p[i].Body, deps)
		if err != nil {
			return partial(err)
		}
		is, err := b.createIssue(ctx, safeTitle(p[i].Title), body)
		if err != nil {
			return partial(fmt.Errorf("issue %d of %d: %w", i+1, len(p), err))
		}
		made[i] = is
		created = append(created, CreatedIssue{Index: i, Issue: is})
		if err := b.linkSubIssue(ctx, g, is); err != nil {
			return partial(fmt.Errorf("linking issue %d: %w", is.Number, err))
		}
		created[len(created)-1].Linked = true
	}
	return made, nil
}

func checkStatus(st CommitStatus) error {
	if err := checkCommit(st.SHA); err != nil {
		return err
	}
	switch st.State {
	case StatusPending, StatusSuccess, StatusFailure, StatusError:
	default:
		return refuse("bad status state %q", st.State)
	}
	if st.Context == "" || len(st.Context) > 255 {
		return refuse("status context must be 1 to 255 characters")
	}
	return nil
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
