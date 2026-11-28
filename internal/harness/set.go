package harness

import (
	"errors"
	"sort"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/settings"
)

// Fixed errors. They never hold the name a task wrote, because that text
// comes from a repository.
var (
	// ErrStubOutsideDemo is returned for the stub harness when demo is off.
	ErrStubOutsideDemo = errors.New("harness: the stub harness is allowed only in demo mode")
	// ErrNotInstalled is returned for a harness the machine does not have.
	ErrNotInstalled = errors.New("harness: the harness named is not installed on this machine")
)

// Set is the adapters a run may use. It is the one place that decides which
// harness may run. A Set never changes after Adapters returns it.
type Set struct {
	byName map[string]Adapter
}

// Adapters returns the adapters for the harnesses installed on the machine.
// The stub is in the set only when demo is true, and then stubProgram, the
// program that runs the stub, must be set. The stub is never taken from the
// installed list: the machine settings refuse it, and so does this function.
// Outside demo mode an empty installed list is an error.
func Adapters(installed []settings.Harness, demo bool, stubProgram string) (*Set, error) {
	s := &Set{byName: map[string]Adapter{}}
	for _, h := range installed {
		var a Adapter
		switch h.Name {
		case api.HarnessClaudeCode:
			a = NewClaude()
		case api.HarnessCodex:
			a = NewCodex()
		case api.HarnessStub:
			return nil, ErrStubOutsideDemo
		default:
			return nil, errors.New("harness: an installed harness is not one this build knows")
		}
		if _, dup := s.byName[h.Name]; dup {
			return nil, errors.New("harness: a harness is listed twice")
		}
		s.byName[h.Name] = a
	}
	if demo {
		if stubProgram == "" {
			return nil, errors.New("harness: demo mode needs the program that runs the stub")
		}
		s.byName[api.HarnessStub] = NewStub(stubProgram)
	}
	if len(s.byName) == 0 {
		return nil, errors.New("harness: no harness is installed")
	}
	return s, nil
}

// Get returns the adapter for a name. There is no fallback: a name that is
// not in the set is an error, whatever else is installed.
func (s *Set) Get(name string) (Adapter, error) {
	if s != nil {
		if a, ok := s.byName[name]; ok {
			return a, nil
		}
	}
	if name == api.HarnessStub {
		return nil, ErrStubOutsideDemo
	}
	return nil, ErrNotInstalled
}

// Names lists the names in the set, sorted.
func (s *Set) Names() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.byName))
	for n := range s.byName {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
