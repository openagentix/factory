package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/store"
)

// The ticket of a run that used its attempts gets the fixed needs-human
// comment once, through a stored action.
func TestMarkNeedsHumanIsCarriedOutOnce(t *testing.T) {
	for _, crash := range []string{"", "action.needs_human_comment.planned", "action.needs_human_comment.effect", "action.needs_human_comment.done"} {
		t.Run("crash="+crash, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", "  checks:\n    - { name: test, run: \"exit 1\" }\n  limits: { maxAttempts: 1 }\n")
			n := w.readyTicket()
			w.changes("One.", map[string]string{"feature.txt": "1\n"})
			w.cycle(w.driver(""))
			r := w.only(n)
			if r.Phase != api.PhaseFailed {
				t.Fatalf("run %+v", r)
			}
			d := w.driver(crash)
			if crash != "" {
				w.crashCycle(d, crash)
				d = w.driver("")
			}
			w.cycle(d)
			w.cycle(d)
			w.cycle(d)
			want, err := orchestrator.NeedsHumanComment(orchestrator.WhyAttempts, r.ID, 1, "nh0")
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, c := range w.factoryComments(n) {
				if c.RunID == r.ID+".nh0" {
					count++
					if c.Body != want {
						t.Errorf("comment %q, want %q", c.Body, want)
					}
				}
			}
			if count != 1 {
				t.Fatalf("%d needs-human comments", count)
			}
			if done, err := w.e.s.TicketActionDone(context.Background(), n, store.ActionNeedsHumanComment, 0); err != nil || !done {
				t.Errorf("action done = %v, %v", done, err)
			}
			if len(w.fake.Started()) != 1 {
				t.Errorf("a ticket out of attempts was started again")
			}
		})
	}
}

// A person removes the label from a ticket whose question has no answer: the
// factory puts it back and posts the fixed comment once.
func TestPutBackIsCarriedOutOnce(t *testing.T) {
	for _, crash := range []string{"", "action.put_back_label.effect", "action.put_back_comment.planned", "action.put_back_comment.effect"} {
		t.Run("crash="+crash, func(t *testing.T) {
			w := newPubWorld(t, "claude-code", "")
			n := w.readyTicket()
			w.fake.Outcome = runner.Outcome{Status: runner.StatusNeedsHuman, Result: &api.Result{
				SchemaVersion: 1, Status: api.StatusNeedsHuman, Summary: "Need an answer.", Questions: []string{"Which day?"}}}
			d := w.driver("")
			w.cycle(d)
			r := w.only(n)
			if r.Phase != api.PhaseNeedsHuman {
				t.Fatalf("run %+v", r)
			}
			w.e.h.SimulateUnlabelAs(n, githost.LabelNeedsHuman, w.id("alice"))
			if crash != "" {
				d = w.driver(crash)
				w.recover(d)
				func() {
					defer func() {
						if got, _ := recover().(crashed); got.step != crash {
							t.Fatalf("no crash at %q", crash)
						}
					}()
					for i := 0; i < 4; i++ {
						if _, err := d.Cycle(context.Background()); err != nil {
							t.Fatal(err)
						}
					}
				}()
				d = w.driver("")
			}
			for i := 0; i < 4; i++ {
				w.cycle(d)
			}
			iss, _ := w.e.h.GetIssue(context.Background(), n)
			if !iss.HasLabel(githost.LabelNeedsHuman) {
				t.Fatal("the label was not put back")
			}
			want, _ := orchestrator.NoAnswerComment(r.ID, 1, orchestrator.SlotNoAnswer+"1")
			count := 0
			for _, c := range w.factoryComments(n) {
				if strings.HasPrefix(c.RunID, r.ID+".noanswer") {
					count++
					if c.Body != want {
						t.Errorf("comment %q, want %q", c.Body, want)
					}
				}
			}
			if count != 1 || len(w.fake.Started()) != 1 {
				t.Fatalf("%d put-back comments, %d starts", count, len(w.fake.Started()))
			}
		})
	}
}

// A ticket that was closed gets nothing.
func TestTicketActionsNeedAnOpenTicket(t *testing.T) {
	w := newPubWorld(t, "claude-code", "  checks:\n    - { name: test, run: \"exit 1\" }\n  limits: { maxAttempts: 1 }\n")
	n := w.readyTicket()
	w.changes("One.", map[string]string{"feature.txt": "1\n"})
	d := w.driver("")
	w.cycle(d)
	w.e.h.CloseIssue(n)
	for i := 0; i < 3; i++ {
		w.cycle(d)
	}
	for _, c := range w.factoryComments(n) {
		if strings.HasSuffix(c.RunID, ".nh0") {
			t.Errorf("a comment was posted on a closed ticket: %+v", c)
		}
	}
}
