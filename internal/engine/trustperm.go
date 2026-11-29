package engine

import (
	"context"
	"sync"

	"github.com/openagentix/factory/internal/githost"
)

// PermissionReader is the one host read behind Trust.Person.
// githost.Proposer has it: WritePermission, the host's repository permission
// read (GET collaborators/{login}/permission).
type PermissionReader interface {
	WritePermission(ctx context.Context, login string) (bool, error)
}

type permState struct {
	mu    sync.Mutex
	r     PermissionReader
	cache map[int64]Permission
}

// UsePermissions sets the host read for Person and clears its cache. A Trust
// is made for one cycle, so the cache lives for one cycle.
func (t *Trust) UsePermissions(r PermissionReader) {
	if t == nil {
		return
	}
	t.perm = &permState{r: r, cache: map[int64]Permission{}}
}

// Person says whether the actor is a trusted person in the full sense of
// record 0003: on the list by id and login, of kind user, not the factory's
// own account, AND with write permission on the repository.
//
//   - ok is the answer when known is true.
//   - An actor that fails the list check is (false, true) with no host call.
//   - For a listed actor the host's permission read is made once per actor
//     per cycle (so at most the size of the list). A failed read, or no reader
//     set, gives (false, false): not known, and the caller must hold. A failed
//     read is remembered for the cycle, so a failing host is not asked again.
func (t *Trust) Person(ctx context.Context, actor githost.Identity, kind githost.AccountKind) (ok, known bool) {
	if t == nil || !t.IsPerson(actor, kind) {
		return false, true
	}
	p, _ := t.permission(ctx, actor, kind)
	return p.Write, p.Known
}

// permission reads (or recalls) the permission of a listed actor. For an
// actor that is not listed it returns the zero Permission and false.
func (t *Trust) permission(ctx context.Context, actor githost.Identity, kind githost.AccountKind) (Permission, bool) {
	if t == nil || !t.IsPerson(actor, kind) {
		return Permission{}, false
	}
	s := t.perm
	if s == nil {
		return Permission{}, true
	}
	s.mu.Lock()
	p, have := s.cache[actor.ID]
	s.mu.Unlock()
	if have {
		return p, true
	}
	write, err := s.r.WritePermission(ctx, actor.Login)
	p = Permission{Write: write && err == nil, Known: err == nil}
	s.mu.Lock()
	s.cache[actor.ID] = p
	s.mu.Unlock()
	return p, true
}
