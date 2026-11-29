package harness

import (
	"errors"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/settings"
)

var bothInstalled = []settings.Harness{{Name: "claude-code", Path: "/opt/a/claude"}, {Name: "codex", Path: "/opt/b/codex"}}

func TestAdapters_ProgramComesFromTheSettings(t *testing.T) {
	s, err := Adapters(bothInstalled, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"claude-code": "/opt/a/claude", "codex": "/opt/b/codex"} {
		a, err := s.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := a.Command(baseSpec())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cmd.Program != want {
			t.Errorf("%s would start %q, want %q (never the first one on PATH)", name, cmd.Program, want)
		}
	}
}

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
}

func TestAdapters_DemoIsTheStubAlone(t *testing.T) {
	for _, installed := range [][]settings.Harness{nil, bothInstalled} {
		d, err := Adapters(installed, true, "/opt/oxf/oxf")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(d.Names(), ","); got != "stub" {
			t.Errorf("a demo must hold the stub alone: %q", got)
		}
		for _, n := range []string{"claude-code", "codex"} {
			if a, err := d.Get(n); err == nil || a != nil {
				t.Errorf("Get(%s) in demo = %v, %v", n, a, err)
			}
		}
		a, err := d.Get("stub")
		if err != nil || a.(*Stub).Program != "/opt/oxf/oxf" {
			t.Errorf("stub = %v, %v", a, err)
		}
	}
}

func TestAdapters_Refusals(t *testing.T) {
	if _, err := Adapters(nil, false, ""); err == nil {
		t.Error("no installed harness outside demo must be an error")
	}
	if _, err := Adapters([]settings.Harness{{Name: "stub", Path: "/x/y"}}, false, ""); !errors.Is(err, ErrStubOutsideDemo) {
		t.Errorf("stub in the installed list: %v", err)
	}
	if _, err := Adapters([]settings.Harness{{Name: "mystery", Path: "/x/y"}}, false, ""); err == nil {
		t.Error("an unknown harness must be an error")
	}
	if _, err := Adapters([]settings.Harness{bothInstalled[0], bothInstalled[0]}, false, ""); err == nil {
		t.Error("a harness listed twice must be an error")
	}
	for _, p := range []string{"", "claude", "./claude", "bin/claude", "/opt/../claude", "/opt//claude", "/opt/claude/", "/opt/cl\naude"} {
		_, err := Adapters([]settings.Harness{{Name: "claude-code", Path: p}}, false, "")
		if !errors.Is(err, ErrProgramPath) {
			t.Errorf("path %q: err = %v", p, err)
		}
	}
	for _, p := range []string{"", "oxf", "./oxf", "/opt/../oxf"} {
		if _, err := Adapters(nil, true, p); !errors.Is(err, ErrProgramPath) {
			t.Errorf("stub program %q: err = %v", p, err)
		}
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
