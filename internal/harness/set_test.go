package harness

import (
	"errors"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/settings"
)

var bothInstalled = []settings.Harness{{Name: "claude-code", Path: "/usr/bin/claude"}, {Name: "codex", Path: "/usr/bin/codex"}}

func TestAdapters_StubOnlyInDemo(t *testing.T) {
	s, err := Adapters(bothInstalled, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.Names(), ","); got != "claude-code,codex" {
		t.Errorf("names = %q", got)
	}
	if _, err := s.Get("stub"); !errors.Is(err, ErrStubOutsideDemo) {
		t.Errorf("stub outside demo: %v", err)
	}
	d, err := Adapters(bothInstalled, true, "/bin/oxf")
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Get("stub")
	if err != nil || a.Name() != "stub" {
		t.Errorf("stub in demo: %v %v", a, err)
	}
	if got := strings.Join(d.Names(), ","); got != "claude-code,codex,stub" {
		t.Errorf("demo names = %q", got)
	}
}

func TestAdapters_Refusals(t *testing.T) {
	if _, err := Adapters(nil, false, ""); err == nil {
		t.Error("no installed harness outside demo must be an error")
	}
	if _, err := Adapters([]settings.Harness{{Name: "stub", Path: "/x"}}, false, ""); !errors.Is(err, ErrStubOutsideDemo) {
		t.Errorf("stub in the installed list: %v", err)
	}
	if _, err := Adapters([]settings.Harness{{Name: "stub", Path: "/x"}}, true, "/bin/oxf"); !errors.Is(err, ErrStubOutsideDemo) {
		t.Errorf("stub in the installed list, even in demo: %v", err)
	}
	if _, err := Adapters([]settings.Harness{{Name: "mystery", Path: "/x"}}, false, ""); err == nil {
		t.Error("an unknown harness must be an error")
	}
	if _, err := Adapters([]settings.Harness{bothInstalled[0], bothInstalled[0]}, false, ""); err == nil {
		t.Error("a harness listed twice must be an error")
	}
	if _, err := Adapters(bothInstalled, true, ""); err == nil {
		t.Error("demo with no stub program must be an error")
	}
}

func TestSet_GetNeverFallsBack(t *testing.T) {
	s, err := Adapters(bothInstalled[:1], false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "", "Claude-Code", "claude-code ", "other"} {
		if a, err := s.Get(name); err == nil || a != nil || !errors.Is(err, ErrNotInstalled) {
			t.Errorf("Get(%q) = %v, %v", name, a, err)
		}
	}
	if a, err := s.Get("claude-code"); err != nil || a.Name() != "claude-code" {
		t.Errorf("Get(claude-code) = %v, %v", a, err)
	}
	var nilSet *Set
	if _, err := nilSet.Get("claude-code"); err == nil {
		t.Error("a nil set must refuse everything")
	}
}

func TestSet_ErrorsAreFixed(t *testing.T) {
	s, _ := Adapters(bothInstalled[:1], false, "")
	_, e1 := s.Get("stub")
	_, e2 := s.Get("codex\nsecret")
	if e1.Error() != ErrStubOutsideDemo.Error() || e2.Error() != ErrNotInstalled.Error() {
		t.Errorf("errors must be fixed text: %q %q", e1, e2)
	}
}
