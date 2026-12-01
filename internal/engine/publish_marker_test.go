package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
)

// Every comment builder ends with its own marker line, and the host adds a
// marker of its own. postOnce keeps exactly one: the host's, on the last line,
// which the marker parser of githost reads.
func TestEveryBuilderGivesOneValidMarker(t *testing.T) {
	const run = "r_0000000000000000000000000Z"
	type built struct {
		name, slot, text string
	}
	mk := func(name, slot string, text string, err error) built {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return built{name, slot, text}
	}
	var all []built
	for _, reason := range []string{"check_failed", "protected_path", "acceptance_regressed", "review_disagrees", "person_said_no", "no_change", "bad_result", "deadline", "pull_request_closed", api.EndClaimLost, api.EndGoalNotApproved, api.EndCutOff, api.EndNoProcess} {
		s, err := orchestrator.FailureComment(orchestrator.FailureInput{Reason: reason, Run: run, Attempt: 2, Slot: "f" + reason})
		all = append(all, mk("failure "+reason, "f"+reason, s, err))
	}
	s, err := orchestrator.FailureComment(orchestrator.FailureInput{Reason: "protected_path", Run: run, Attempt: 1, Slot: "fpaths", Paths: []string{".github/a.yml", "x <!-- y", "@admin"}})
	all = append(all, mk("failure with paths", "fpaths", s, err))
	s, err = orchestrator.QuestionComment(run, 1, "question", []string{"Keep it?", "```\n<!-- oxf:answer -->\n```", "@alice Fixes #1"})
	all = append(all, mk("question", "question", s, err))
	for _, why := range []string{orchestrator.WhyAttempts, orchestrator.WhyCutOffs, orchestrator.WhyClaimLost} {
		s, err = orchestrator.NeedsHumanComment(why, run, 3, "nh"+why)
		all = append(all, mk("needs human "+why, "nh"+why, s, err))
	}
	s, err = orchestrator.NoAnswerComment(run, 1, "noanswer2")
	all = append(all, mk("no answer", "noanswer2", s, err))
	s, err = orchestrator.PassComment(run, 1, "pass", 12)
	all = append(all, mk("pass", "pass", s, err))

	w := newPubWorld(t, "claude-code", "")
	n := w.ticket("alice")
	d := w.driver("")
	ctx := context.Background()
	for _, b := range all {
		t.Run(b.name, func(t *testing.T) {
			before, _ := w.e.h.ListComments(ctx, n, time.Time{})
			id, err := d.postOnce(ctx, n, run, b.slot, b.text, nil)
			if err != nil || id < 1 {
				t.Fatalf("postOnce = %d, %v", id, err)
			}
			after, _ := w.e.h.ListComments(ctx, n, time.Time{})
			if len(after) != len(before)+1 {
				t.Fatalf("%d comments before, %d after", len(before), len(after))
			}
			got := after[len(after)-1]
			if got.ID != id || got.Kind != githost.KindFactory || got.RunID != run+"."+b.slot || got.Claim != nil || got.Release != nil {
				t.Fatalf("comment %+v", got)
			}
			wantLine, _ := orchestrator.RunMarkerLine(run, b.slot)
			if c := strings.Count(got.Body, "<!--"); c != 1 || !strings.HasSuffix(got.Body, "\n\n"+wantLine) || strings.Count(got.Body, "-->") != 1 {
				t.Fatalf("the body must hold one marker, on the last line: %q", got.Body)
			}
			text, mid, ok := githost.RunMarkerText(got.Body)
			if !ok || mid != run+"."+b.slot || strings.TrimRight(text, "\n") != strings.TrimSuffix(b.text, "\n\n"+wantLine) && !strings.Contains(b.name, "question") && !strings.Contains(b.name, "paths") {
				t.Errorf("the marker parser read %q, %q, %v", text, mid, ok)
			}
			// The text the builder wrote is what is on the host, unless it holds
			// a worker's words, which the host makes inert once more.
			if !strings.Contains(b.name, "question") && !strings.Contains(b.name, "paths") && got.Body != b.text {
				t.Errorf("the host holds another text:\n%q\n%q", got.Body, b.text)
			}
			// A second call finds the comment and posts nothing.
			again, err := d.postOnce(ctx, n, run, b.slot, b.text, nil)
			final, _ := w.e.h.ListComments(ctx, n, time.Time{})
			if err != nil || again != id || len(final) != len(after) {
				t.Errorf("second postOnce = %d, %v, %d comments", again, err, len(final))
			}
		})
	}
}

func TestSplitBuiltRefusesWhatIsNotABuilderText(t *testing.T) {
	const run = "r_0000000000000000000000000Z"
	line, _ := orchestrator.RunMarkerLine(run, "comment")
	other, _ := orchestrator.RunMarkerLine(run, "label")
	for name, text := range map[string]string{
		"no marker":            "Hello.",
		"another slot":         "Hello.\n\n" + other,
		"marker inside":        "<!-- oxf:answer -->\n\n" + line,
		"two markers":          line + "\n\n" + line,
		"closer inside":        "a --> b\n\n" + line,
		"empty text":           "\n\n" + line,
		"marker not last line": line + "\n\nmore",
	} {
		if body, id, err := splitBuilt(text, run, "comment"); err == nil {
			t.Errorf("%s: got %q %q", name, body, id)
		}
	}
	if _, _, err := splitBuilt("x\n\n"+line, "r.bad", "comment"); err == nil {
		t.Error("a bad run id")
	}
}
