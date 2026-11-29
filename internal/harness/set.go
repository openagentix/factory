package harness

import (
	"errors"
	"path/filepath"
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

// ErrProgramPath is returned for a program path that is empty, relative or
// not clean. A program is always started by the absolute path in the machine
// settings, never by a name looked up on PATH.
var ErrProgramPath = errors.New("harness: a program path must be absolute and clean")

func checkProgram(p string) error {
	if p == "" || !filepath.IsAbs(p) || p == "/" || filepath.Clean(p) != p || hasControl(p) {
		return ErrProgramPath
	}
	return nil
}

// Adapters returns the adapters for the harnesses installed on the machine.
// Each adapter starts the program at the path in the settings.
//
// In demo mode the set is the stub alone. The installed list is ignored, so
// no real harness can start in a demo, and stubProgram, the program that
// runs the stub, must be an absolute path. Outside demo mode the stub is
// never in the set, and an empty installed list is an error. The stub is not
// accepted in the installed list either: the machine settings refuse it, and
// so does this function.
func Adapters(installed []settings.Harness, demo bool, stubProgram string) (*Set, error) {
	if demo {
		if err := checkProgram(stubProgram); err != nil {
			return nil, err
		}
		return &Set{byName: map[string]Adapter{api.HarnessStub: NewStub(stubProgram)}}, nil
	}
	s := &Set{byName: map[string]Adapter{}}
	for _, h := range installed {
		if h.Name == api.HarnessStub {
			return nil, ErrStubOutsideDemo
		}
		if err := checkProgram(h.Path); err != nil {
			return nil, err
		}
		var a Adapter
		switch h.Name {
		case api.HarnessClaudeCode:
			c := NewClaude()
			c.Program = h.Path
			a = c
		case api.HarnessCodex:
			c := NewCodex()
			c.Program = h.Path
			a = c
		default:
			return nil, errors.New("harness: an installed harness is not one this build knows")
		}
		if _, dup := s.byName[h.Name]; dup {
			return nil, errors.New("harness: a harness is listed twice")
		}
		s.byName[h.Name] = a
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
