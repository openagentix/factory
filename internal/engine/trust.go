package engine

import (
	"errors"
	"slices"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
)

// Trust is the trusted list of record 0003 joined with the factory's own
// identity. It answers two questions about an actor of the host:
//
//   - IsPerson: is this a trusted person? On the list by the numeric id AND
//     the login (ASCII letter case ignored), an account of kind user, and not
//     the factory's own account.
//   - IsFactory: is this the factory's own account (id AND login, kind user)?
//
// The factory's account is on the list so that its claims and markers count
// (Identities). It is never a trusted person: what it adds or removes counts
// only as the factory's own act. IsPerson is the list check only. Person (in
// trustperm.go) adds the write permission, read from the host.
type Trust struct {
	list []githost.Identity
	self githost.Identity

	// perm is the host read behind Person (trustperm.go). Nil until set.
	perm *permState
}

// NewTrust joins the list from factory.yaml with the identity the propose
// token acts as. It fails when the list is empty, holds an entry with no login
// or an id below 1, holds a login or an id twice, when self has no login or an
// id below 1, or when self is not on the list with both its id and its login.
func NewTrust(logins []api.TrustedLogin, self githost.Identity) (*Trust, error) {
	if len(logins) == 0 {
		return nil, errors.New("engine: the trusted list is empty")
	}
	if self.ID < 1 || self.Login == "" {
		return nil, errors.New("engine: the factory's own identity is not known")
	}
	t := &Trust{self: self}
	seenLogin := map[string]bool{}
	seenID := map[int64]bool{}
	onList := false
	for _, l := range logins {
		if l.Login == "" || l.ID < 1 {
			return nil, errors.New("engine: a trusted entry has no login or no id")
		}
		low := asciiLower(l.Login)
		if seenLogin[low] || seenID[l.ID] {
			return nil, errors.New("engine: a login or an id is on the trusted list twice")
		}
		seenLogin[low], seenID[l.ID] = true, true
		t.list = append(t.list, githost.Identity{Login: l.Login, ID: l.ID})
		if l.ID == self.ID && low == asciiLower(self.Login) {
			onList = true
		}
	}
	if !onList {
		return nil, errors.New("engine: the factory's own account is not on the trusted list")
	}
	return t, nil
}

// Identities returns the identities whose claim markers count: the whole list,
// the factory's own account included. It is a copy.
func (t *Trust) Identities() []githost.Identity {
	if t == nil {
		return nil
	}
	return slices.Clone(t.list)
}

// Self is the factory's own identity.
func (t *Trust) Self() githost.Identity {
	if t == nil {
		return githost.Identity{}
	}
	return t.self
}

// IsPerson says whether the actor is a trusted person. A nil Trust says no.
func (t *Trust) IsPerson(actor githost.Identity, kind githost.AccountKind) bool {
	if t == nil || kind != githost.AccountUser || actor.ID < 1 || actor.Login == "" {
		return false
	}
	if t.isSelf(actor) {
		return false
	}
	for _, l := range t.list {
		if l.ID == actor.ID && asciiLower(l.Login) == asciiLower(actor.Login) {
			return true
		}
	}
	return false
}

// IsListedLogin says whether a login is on the trusted list by name alone,
// ASCII letter case ignored, and is not the factory's own account. It is the
// check for a text that carries no account id (an issue in a list read). A
// true answer is not trust: IsPerson, with the id, is still needed.
func (t *Trust) IsListedLogin(login string) bool {
	if t == nil || login == "" || asciiLower(login) == asciiLower(t.self.Login) {
		return false
	}
	for _, l := range t.list {
		if asciiLower(l.Login) == asciiLower(login) {
			return true
		}
	}
	return false
}

// IsFactory says whether the actor is the factory's own account. A nil Trust
// says no.
func (t *Trust) IsFactory(actor githost.Identity, kind githost.AccountKind) bool {
	if t == nil || kind != githost.AccountUser || actor.ID < 1 || actor.Login == "" {
		return false
	}
	return actor.ID == t.self.ID && asciiLower(actor.Login) == asciiLower(t.self.Login)
}

// isSelf is the wide test used to keep the factory out of the persons: the
// id alone or the login alone is enough.
func (t *Trust) isSelf(a githost.Identity) bool {
	return a.ID == t.self.ID || asciiLower(a.Login) == asciiLower(t.self.Login)
}

// asciiLower lower cases ASCII letters only, never with Unicode case folding.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
