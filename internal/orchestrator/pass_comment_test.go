package orchestrator

import (
	"strings"
	"testing"
)

func TestPassCommentIsAFixedText(t *testing.T) {
	got, err := PassComment("r_abc", 2, SlotComment, 17)
	if err != nil {
		t.Fatal(err)
	}
	marker, _ := RunMarkerLine("r_abc", SlotComment)
	want := "A draft pull request was opened for this ticket: #17.\n\n" +
		"A person marks it ready, approves it and merges it. The factory merges nothing.\n\n" +
		"Run `r_abc`, attempt `2`.\n\n" + marker
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if why := forbiddenIn(strings.TrimSuffix(got, marker)); why != "" {
		t.Errorf("not safe: %s", why)
	}
}

func TestPassCommentRefusesBadInput(t *testing.T) {
	for name, f := range map[string]func() (string, error){
		"pull request 0":  func() (string, error) { return PassComment("r_abc", 1, SlotComment, 0) },
		"negative number": func() (string, error) { return PassComment("r_abc", 1, SlotComment, -3) },
		"attempt 0":       func() (string, error) { return PassComment("r_abc", 0, SlotComment, 4) },
		"bad run":         func() (string, error) { return PassComment("r.abc", 1, SlotComment, 4) },
		"bad slot":        func() (string, error) { return PassComment("r_abc", 1, "a.b", 4) },
	} {
		if got, err := f(); err == nil || got != "" {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}
