package orchestrator

import (
	"strings"
	"testing"
)

func TestGoalEchoCommentRepeatsTheLinesAndSaysThereAreNoChecks(t *testing.T) {
	got, err := GoalEchoComment([]string{"A customer can move a booking to another day.", "The customer gets an email after a move."})
	if err != nil {
		t.Fatal(err)
	}
	want := "These are the lines the factory will build to:\n\n" +
		"1. A customer can move a booking to another day.\n" +
		"2. The customer gets an email after a move.\n\n" +
		"The factory has no checks for these lines yet. It will build, and it could not confirm any of them."
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestGoalEchoCommentIsSafeText(t *testing.T) {
	for _, line := range nasty {
		if !validLineForTest(line) {
			continue
		}
		got, err := GoalEchoComment([]string{line})
		if err != nil {
			continue // a line that cannot be echoed is refused, never posted
		}
		if why := forbiddenIn(got); why != "" {
			t.Errorf("line %q: %s in %q", line, why, got)
		}
	}
	// What CleanText changes: an at sign and a comment closer.
	got, err := GoalEchoComment([]string{"mail @alice about --> this"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "1. mail ＠alice about --&gt; this\n") {
		t.Fatalf("got %q", got)
	}
}

func TestGoalEchoCommentRefusesBadLines(t *testing.T) {
	cases := map[string][]string{
		"none":              nil,
		"four":              {"a", "b", "c", "d"},
		"empty":             {""},
		"space":             {" a"},
		"opener":            {"a <!-- b"},
		"newline":           {"a\nb"},
		"cleans to nothing": {" "},
	}
	for name, lines := range cases {
		if got, err := GoalEchoComment(lines); err == nil {
			t.Errorf("%s: accepted, got %q", name, got)
		}
	}
}

func TestGoalRefusalCommentsAreFixedAndSafe(t *testing.T) {
	if got := GoalUnreadableComment(); got != "These lines could not be read, so the goal is not approved." {
		t.Fatalf("got %q", got)
	}
	if got := GoalChangedLinesComment(); got != "The lines were changed after the goal was approved, so this approval is refused. Changed lines need a new goal." {
		t.Fatalf("got %q", got)
	}
	for _, s := range []string{GoalUnreadableComment(), GoalChangedLinesComment()} {
		if why := forbiddenIn(s); why != "" {
			t.Errorf("%s in %q", why, s)
		}
	}
}

func TestGoalMarkerID(t *testing.T) {
	id, err := GoalMarkerID(40, "echo")
	if err != nil || id != "goal-40.echo" {
		t.Fatalf("%q %v", id, err)
	}
	for _, c := range []struct {
		n    int
		slot string
	}{{0, "echo"}, {-1, "echo"}, {40, ""}, {40, "a b"}, {40, "a.b"}, {40, strings.Repeat("x", 33)}} {
		if id, err := GoalMarkerID(c.n, c.slot); err == nil {
			t.Errorf("accepted %d %q as %q", c.n, c.slot, id)
		}
	}
}

func validLineForTest(s string) bool { return s != "" }
