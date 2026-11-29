package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// A line that the record accepts is echoed byte for byte, except that "@" is
// shown as the full width sign.
func TestEchoRepeatsEveryValidLineByteForByte(t *testing.T) {
	lines := []string{
		"A customer can move a booking to another day.",
		"Café menu, naïve résumé, Zürich, Ærø, ß, Ł",
		"日本語のテキストと한국어와 中文",
		"combining é and ä and ñ",
		"plain emoji 🙂 and 🚀 and ✅",
		"Cyrillic Привет and Arabic مرحبا and Hebrew שלום",
		"quotes “curly” ‘single’ and – dash — and … ellipsis",
		"markup <b>bold</b> [link](x) `code` # not a heading",
		"a -- b > c < d <! e",
		"1. not a list marker inside text",
		"mail @alice about it",
		strings.Repeat("é", api.MaxGoalLineRune),
	}
	for _, line := range lines {
		if !api.ValidGoalLine(line) {
			t.Errorf("%q was refused", line)
			continue
		}
		got, err := orchestrator.GoalEchoComment([]string{line})
		if err != nil {
			t.Errorf("%q: %v", line, err)
			continue
		}
		want := "\n1. " + strings.ReplaceAll(line, "@", "＠") + "\n"
		if !strings.Contains(got, want) {
			t.Errorf("echo of %q is %q", line, got)
		}
	}
}

// api cannot import orchestrator, so this test keeps the two rules in step:
// a rune that ValidGoalLine accepts is never changed by CleanText, except "@".
func TestValidGoalLineAndCleanTextAgreeOnEveryRune(t *testing.T) {
	accepted := 0
	for r := rune(0); r <= 0x10FFFF; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		s := "a" + string(r) + "b"
		if !api.ValidGoalLine(s) {
			continue
		}
		accepted++
		if got, want := orchestrator.CleanText(s), strings.ReplaceAll(s, "@", "＠"); got != want {
			t.Fatalf("U+%04X is accepted by ValidGoalLine and changed by CleanText: %q", r, got)
		}
	}
	if accepted < 100000 {
		t.Fatalf("only %d runes accepted: the test sweeps nothing", accepted)
	}
	// Short sequences that CleanText breaks.
	for _, s := range []string{"a-->b", "a<!--b", "<!-", "--", "-->", "a<!-" + "-b", "x️", "x y"} {
		if api.ValidGoalLine(s) && orchestrator.CleanText(s) != s {
			t.Errorf("%q is accepted and changed", s)
		}
	}
}

// Each class of line that cannot be echoed is refused as unreadable, and
// nothing is recorded.
func TestLinesThatCannotBeEchoedAreRefusedBeforeAnythingIsRecorded(t *testing.T) {
	classes := map[string]string{
		"no-break space":    "a b",
		"private use":       "ab",
		"unassigned":        "a͸b",
		"noncharacter":      "a﷐b",
		"variation select":  "a️b",
		"ideographic space": "a　b",
		"zero width joiner": "a‍b",
		"comment closer":    "a --> b",
		"comment opener":    "a <!-- b",
		"line separator":    "a b",
	}
	for name, line := range classes {
		w := newGoalWorld(t, "## How we will know it works\n1. "+line+"\n")
		w.approve(alice)
		out := w.plan()
		if out.Kind != GoalRefuseUnreadable {
			t.Errorf("%s: %+v", name, out)
			continue
		}
		if err := w.apply(out); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := w.s.GetGoal(context.Background(), w.num); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: a goal was recorded: %v", name, err)
		}
		cs := w.factoryComments()
		if len(cs) != 1 || !strings.HasPrefix(cs[0].Body, orchestrator.GoalUnreadableComment()) {
			t.Errorf("%s: %+v", name, cs)
		}
	}
}

// Every approved goal can be echoed: the echo builder accepts what the store
// accepted.
func TestEveryLineTheStoreAcceptsCanBeEchoed(t *testing.T) {
	for _, line := range []string{"a", "é", "日", "🙂", "a@b", "x y"} {
		if !api.ValidGoalLine(line) {
			t.Fatalf("%q", line)
		}
		if _, err := orchestrator.GoalEchoComment([]string{line}); err != nil {
			t.Errorf("%q: %v", line, err)
		}
	}
}
