package githost

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (f *Fake) IssueFacts(_ context.Context, number int) (IssueFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if number <= 0 {
		return IssueFacts{}, refuse("an issue number must be above 0")
	}
	it, err := f.get(number)
	if err != nil {
		return IssueFacts{}, err
	}
	if it.pr != nil { // a pull request is not an issue for this read
		return IssueFacts{}, &APIError{Status: 404, Message: "issue not found"}
	}
	if f.moved {
		return IssueFacts{}, ErrRepositoryMoved
	}
	if fail, _ := f.takeFailure("IssueFacts"); fail {
		return IssueFacts{}, errFakeFailure
	}
	if what := f.factsCut[number]; what != "" {
		return IssueFacts{}, &TruncatedError{Reason: "the " + what + " hold more than one response"}
	}
	if it.Author == "" || !loginRE.MatchString(it.Author) {
		return IssueFacts{}, oddFacts("the author is gone or has no valid login")
	}
	facts := IssueFacts{
		Number: it.Number, State: it.State, Title: it.Title, Body: it.Body,
		Author: Identity{Login: f.hostSpelling(it.Author), ID: f.idFor(it.Author)}, AuthorKind: f.kindOf(it.Author),
		Created: it.created, BodyEditedAt: it.created, TitleChangedAt: it.created, Complete: true, Labels: []LabelRef{},
	}
	if it.bodyEdited {
		facts.BodyEdited, facts.BodyEditedAt = true, it.BodyEditedAt
	}
	for _, l := range it.Labels {
		if l == "" {
			return IssueFacts{}, oddFacts("a label with no name")
		}
		facts.Labels = append(facts.Labels, LabelRef{ID: f.labelID(l), Name: l})
	}
	// The timeline: label events and title changes in the order they happened.
	// One response holds the newest f.window of them.
	type entry struct {
		seq   int64
		label *labelEvent
		title *titleChange
	}
	var all []entry
	for i := range it.events {
		all = append(all, entry{seq: it.events[i].ID, label: &it.events[i]})
	}
	for i := range it.titleChanges {
		all = append(all, entry{seq: it.titleChanges[i].seq, title: &it.titleChanges[i]})
	}
	sort.Slice(all, func(a, b int) bool { return all[a].seq < all[b].seq })
	window := f.window
	if window <= 0 {
		window = 100
	}
	if len(all) > window {
		facts.EventsCut = true
		all = all[len(all)-window:]
	}
	titleSeen := false
	for _, e := range all {
		at := time.Time{}
		if e.label != nil {
			at = e.label.At
		} else {
			at = e.title.at
		}
		if facts.OldestEventAt.IsZero() {
			facts.OldestEventAt = at
		}
		if e.title != nil {
			titleSeen = true
			facts.TitleChanged, facts.TitleChangedAt = true, e.title.at
			continue
		}
		le := e.label
		ev := LabelEvent{ID: "event-" + itoa(le.ID), Added: le.Added, At: le.At}
		if name, ok := f.labelNames[le.LabelID]; ok && f.labelIDs[asciiLower(name)] == le.LabelID {
			ev.LabelID, ev.Label, ev.LabelKnown = le.LabelID, name, true
		}
		if le.Actor != "" { // an event with no actor is a deleted user's
			if le.ActorID <= 0 || !loginRE.MatchString(le.Actor) {
				return IssueFacts{}, oddFacts("the actor of a label event has no numeric id or no valid login")
			}
			kind := f.kindOf(le.Actor)
			login := le.Actor
			if kind == AccountBot {
				login = strings.TrimSuffix(login, "[bot]") // the host spells it so
			}
			ev.Actor, ev.ActorKind, ev.ActorKnown = Identity{Login: login, ID: le.ActorID}, kind, true
		}
		facts.LabelEvents = append(facts.LabelEvents, ev)
	}
	if facts.OldestEventAt.IsZero() {
		facts.OldestEventAt = facts.Created // nothing happened since the creation
	}
	facts.TitleChangeKnown = !facts.EventsCut || titleSeen
	if !facts.TitleChangeKnown {
		facts.TitleChangedAt = facts.OldestEventAt
	}
	if ref, ok := f.parentRefs[number]; ok {
		r := ref
		facts.Parent = &r
	}
	return facts, nil
}

// hostSpelling is how the host's GraphQL spells a login: the account's own
// spelling, and a bot's login without the "[bot]" suffix.
func (s *fakeState) hostSpelling(login string) string {
	l := s.spell(login)
	if s.kindOf(login) == AccountBot {
		l = strings.TrimSuffix(l, "[bot]")
	}
	return l
}

// spell is the spelling of a login the host keeps.
func (s *fakeState) spell(login string) string {
	if n, ok := s.userNames[asciiLower(login)]; ok {
		return n
	}
	return login
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
func (f *Fake) User(_ context.Context, login string) (Identity, AccountKind, error) {
	if err := checkUserLogin(login); err != nil {
		return Identity{}, 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moved {
		return Identity{}, 0, ErrRepositoryMoved
	}
	k := asciiLower(login)
	_, seen := f.userIDs[k]
	_, hasPerm := f.permissions[k]
	if !seen && !hasPerm && !isFactoryLogin(login, f.factoryLogin) && !isFactoryLogin(login, f.acceptLogin) {
		return Identity{}, 0, &APIError{Status: 404, Message: "Not Found"}
	}
	f.idFor(login) // makes sure the spelling is kept
	// The host answers with its own spelling of the login.
	return Identity{Login: f.userNames[k], ID: f.idFor(login)}, f.kindOf(login), nil
}

func (f *Fake) Access(context.Context) (Access, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accessLocked()
}

func (f *Fake) accessLocked() (Access, error) {
	if f.moved {
		return Access{}, ErrRepositoryMoved
	}
	if !f.accessKnown {
		return Access{}, errors.New("githost: the host did not say what the token's user may do")
	}
	return f.access, nil
}

func (f *Fake) CanPush(ctx context.Context) (bool, error) {
	a, err := f.Access(ctx)
	return a.Push, err
}

func (f *Fake) Visibility(context.Context) (Visibility, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moved {
		return 0, ErrRepositoryMoved
	}
	if f.visibility == 0 {
		return 0, errors.New("githost: the host did not say whether the repository is public")
	}
	return f.visibility, nil
}

func (f *Fake) BranchProtection(context.Context) (ProtectionFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc, err := f.accessLocked()
	if err != nil {
		return ProtectionFacts{}, err
	}
	if fail, _ := f.takeFailure("BranchProtection"); fail {
		return ProtectionFacts{}, errFakeFailure
	}
	if !f.protection.Readable {
		return ProtectionFacts{}, nil
	}
	p := f.protection
	p.Branch, p.TokenAdmin = f.defaultBranch, acc.Admin
	if p.Source == ProtectionRulesets {
		p.BypassUnknown = true // a user without rights over the settings cannot see them
	}
	return p, nil
}

func (f *Fake) FixedLabelIDs(context.Context) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moved {
		return nil, ErrRepositoryMoved
	}
	out := map[string]string{}
	for _, l := range FixedLabels() {
		id, ok := f.labelIDs[asciiLower(l)]
		if !ok {
			return nil, oddFacts("a fixed label is missing on the host")
		}
		out[l] = id
	}
	return out, nil
}
