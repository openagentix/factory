package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// GoalHost is the part of the host the executor uses.
type GoalHost interface {
	ListComments(ctx context.Context, number int, since time.Time) ([]githost.Comment, error)
	PostComment(ctx context.Context, number int, runID, body string) (int64, error)
}

// ApplyGoal carries out one outcome of PlanGoal. The order is store first: the
// record is written, then the comment is posted, then the id of the comment is
// stored. A crash between the post and the store would post a second time, so
// before a post that may repeat an earlier one (the stored row exists and has
// no comment id) the executor looks for its own comment by marker. A list
// that is cut short stops the post: it is an error, and the next cycle tries
// again. Nothing here puts host text in an error.
func ApplyGoal(ctx context.Context, st GoalStore, h GoalHost, out GoalOutcome) error {
	switch out.Kind {
	case GoalKindUnknown, GoalNotAGoal, GoalIdle:
		return nil
	case GoalAlreadyApproved:
		if out.EchoDue {
			return echo(ctx, st, h, out.Number, out.Lines, true)
		}
		return nil
	case GoalUnapprove:
		return unapprove(ctx, st, out.Number)
	case GoalApproveAndEcho:
		if out.Number < 1 {
			return errors.New("engine: a goal number must be 1 or more")
		}
		res, err := st.RecordGoal(ctx, store.Goal{Number: out.Number, Lines: out.Lines, EventID: out.EventID, EventAt: out.EventAt})
		if err != nil {
			return fmt.Errorf("engine: record the goal: %w", err)
		}
		if !res.Approved {
			return errors.New("engine: the goal is stored and not approved")
		}
		// A row that was just made has no comment on the host. One that
		// existed before may have one.
		return echo(ctx, st, h, out.Number, out.Lines, !res.Created)
	case GoalReapprove:
		if _, err := st.ReapproveGoal(ctx, out.Number, out.Lines, out.EventID, out.EventAt); err != nil {
			return fmt.Errorf("engine: approve the goal again: %w", err)
		}
		if out.EchoDue {
			return echo(ctx, st, h, out.Number, out.Lines, true)
		}
		return nil
	case GoalRefuseUnreadable:
		return refuse(ctx, st, h, out, store.RefusedUnreadable, orchestrator.GoalUnreadableComment())
	case GoalRefuseChangedLines:
		return refuse(ctx, st, h, out, store.RefusedChangedLines, orchestrator.GoalChangedLinesComment())
	}
	return errors.New("engine: an outcome that is not known")
}

func unapprove(ctx context.Context, st GoalStore, number int) error {
	if err := st.UnapproveGoal(ctx, number); err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("engine: un-approve the goal: %w", err)
	}
	return nil
}

// echo posts the echo comment of a recorded goal, once.
func echo(ctx context.Context, st GoalStore, h GoalHost, number int, lines []string, search bool) error {
	g, err := st.GetGoal(ctx, number)
	if err != nil {
		return fmt.Errorf("engine: read the goal: %w", err)
	}
	if g.EchoComment != 0 {
		return nil
	}
	text, err := orchestrator.GoalEchoComment(g.Lines)
	if err != nil {
		return fmt.Errorf("engine: build the echo: %w", err)
	}
	id, err := orchestrator.GoalMarkerID(number, "echo")
	if err != nil {
		return err
	}
	comment, err := postOnce(ctx, h, number, id, text, search)
	if err != nil {
		return err
	}
	if err := st.SetGoalEcho(ctx, number, comment); err != nil {
		return fmt.Errorf("engine: store the echo id: %w", err)
	}
	return nil
}

// refuse records the refusal of one add of the label, then posts the fixed
// comment once.
func refuse(ctx context.Context, st GoalStore, h GoalHost, out GoalOutcome, why store.GoalRefusalReason, text string) error {
	if out.Number < 1 || out.EventID == "" {
		return errors.New("engine: a refusal needs a goal and an event")
	}
	if out.Unapprove {
		if err := unapprove(ctx, st, out.Number); err != nil {
			return err
		}
	}
	created, err := st.RecordGoalRefusal(ctx, store.GoalRefusal{EventID: out.EventID, Goal: out.Number, Reason: why})
	if err != nil {
		return fmt.Errorf("engine: record the refusal: %w", err)
	}
	if !created {
		r, err := st.GetGoalRefusal(ctx, out.EventID)
		if err != nil {
			return fmt.Errorf("engine: read the refusal: %w", err)
		}
		if r.Comment != 0 {
			return nil
		}
	}
	sum := sha256.Sum256([]byte(out.EventID))
	id, err := orchestrator.GoalMarkerID(out.Number, "r-"+hex.EncodeToString(sum[:8]))
	if err != nil {
		return err
	}
	comment, err := postOnce(ctx, h, out.Number, id, text, !created)
	if err != nil {
		return err
	}
	if err := st.SetGoalRefusalComment(ctx, out.EventID, comment); err != nil {
		return fmt.Errorf("engine: store the refusal comment id: %w", err)
	}
	return nil
}

// postOnce posts a comment with the marker id. With search set it first looks
// for a comment of the factory with that marker, so a post whose answer was
// lost is found and not made twice. A list that cannot be read in full and
// does not hold the comment is an error and nothing is posted.
func postOnce(ctx context.Context, h GoalHost, number int, markerID, text string, search bool) (int64, error) {
	// PostComment adds the marker line itself and breaks any comment opener in
	// the text. A text that already holds a marker would be sent mangled and
	// with two markers, so it is refused here.
	if strings.Contains(text, "<!--") {
		return 0, errors.New("engine: the text already holds a marker line, and PostComment adds its own")
	}
	if search {
		cs, err := h.ListComments(ctx, number, time.Time{})
		for _, c := range cs {
			if c.Kind == githost.KindFactory && c.RunID == markerID && c.ID > 0 {
				return c.ID, nil
			}
		}
		if err != nil {
			return 0, errors.New("engine: the comments could not be read in full, so nothing is posted")
		}
	}
	id, err := h.PostComment(ctx, number, markerID, text)
	if err != nil {
		return 0, errors.New("engine: the comment was not posted")
	}
	if id < 1 {
		return 0, errors.New("engine: the host gave no comment id")
	}
	return id, nil
}
