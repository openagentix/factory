package githost

import (
	"context"
	"errors"
	"strconv"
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
	facts := IssueFacts{
		Number: it.Number, State: it.State, Title: it.Title, Body: it.Body,
		Author: Identity{Login: it.Author, ID: f.idFor(it.Author)}, AuthorKind: f.kindOf(it.Author),
		Created: it.created, BodyEditedAt: it.created, TitleChangedAt: it.created, Complete: true, Labels: []string{},
	}
	if it.bodyEdited {
		facts.BodyEdited, facts.BodyEditedAt = true, it.BodyEditedAt
	}
	if n := len(it.titleChanges); n > 0 {
		facts.TitleChanged, facts.TitleChangedAt = true, it.titleChanges[n-1]
	}
	for _, l := range it.Labels {
		if c, ok := canonicalFactoryLabel(l); ok {
			l = c
		}
		facts.Labels = append(facts.Labels, l)
	}
	for _, e := range it.events {
		label, ok := canonicalFactoryLabel(e.Label)
		if !ok {
			continue
		}
		if e.Actor == "" || e.ActorID <= 0 || !loginRE.MatchString(e.Actor) {
			return IssueFacts{}, oddFacts("the actor of a label event has no login and numeric id")
		}
		facts.LabelEvents = append(facts.LabelEvents, LabelEvent{ID: "event-" + itoa(e.ID), Added: e.Added, Label: label,
			Actor: Identity{Login: e.Actor, ID: e.ActorID}, ActorKind: f.kindOf(e.Actor), At: e.At})
	}
	if ref, ok := f.parentRefs[number]; ok {
		r := ref
		facts.Parent = &r
	}
	return facts, nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
func (f *Fake) User(_ context.Context, login string) (Identity, AccountKind, error) {
	if err := checkUserLogin(login); err != nil {
		return Identity{}, 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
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

func (f *Fake) CanPush(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.pushKnown {
		return false, errors.New("githost: the host did not say whether the token's user may push")
	}
	return f.canPush, nil
}

func (f *Fake) Visibility(context.Context) (Visibility, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.visibility == 0 {
		return 0, errors.New("githost: the host did not say whether the repository is public")
	}
	return f.visibility, nil
}

func (f *Fake) BranchProtection(context.Context) (ProtectionFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fail, _ := f.takeFailure("BranchProtection"); fail {
		return ProtectionFacts{}, errFakeFailure
	}
	if !f.protection.Readable {
		return ProtectionFacts{}, nil
	}
	p := f.protection
	p.Branch = f.defaultBranch
	return p, nil
}
