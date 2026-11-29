package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/openagentix/factory/internal/githost"
)

// failHost is a host whose label read fails.
type failHost struct {
	*githost.Fake
	ids map[string]string
	err error
}

func (f failHost) FixedLabelIDs(context.Context) (map[string]string, error) { return f.ids, f.err }

func TestReadLabelIDsGood(t *testing.T) {
	h, s := newHost(t), newStore(t)
	ids := storeLabels(t, s, h)
	got := ReadLabelIDs(context.Background(), s, h)
	if !got.Good() {
		t.Fatalf("%+v", got)
	}
	for _, name := range githost.FixedLabels() {
		if got.V.ID(name) == "" || got.V.ID(name) != ids[name] {
			t.Errorf("%s: %q", name, got.V.ID(name))
		}
	}
	if got.V.ID("not-a-label") != "" {
		t.Error("an unknown name has an id")
	}
}

func TestReadLabelIDsFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("nothing stored", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		if got := ReadLabelIDs(ctx, s, h); got.Good() || got.Err != CodeLabelsMissing {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a fixed name has no stored id", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		ids := storeLabels(t, s, h)
		delete(ids, githost.LabelApproved)
		if err := s.ReplaceFixedLabelIDs(ctx, ids); err != nil {
			t.Fatal(err)
		}
		if got := ReadLabelIDs(ctx, s, h); got.Good() || got.Err != CodeLabelsMissing {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a stored id is not the id of the name on the host", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		ids := storeLabels(t, s, h)
		ids[githost.LabelGoal], ids[githost.LabelApproved] = ids[githost.LabelApproved], ids[githost.LabelGoal]
		if err := s.ReplaceFixedLabelIDs(ctx, ids); err != nil {
			t.Fatal(err)
		}
		if got := ReadLabelIDs(ctx, s, h); got.Good() || got.Err != CodeLabelsMismatch {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("the host read fails", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		storeLabels(t, s, h)
		got := ReadLabelIDs(ctx, s, failHost{Fake: h, err: errors.New("boom with host text")})
		if got.Good() || got.Err != CodeLabelsHost {
			t.Fatalf("%+v", got)
		}
		noSecrets(t, got.Err)
	})
	t.Run("the host answers with a missing label", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		ids := storeLabels(t, s, h)
		delete(ids, githost.LabelReady)
		if got := ReadLabelIDs(ctx, s, failHost{Fake: h, ids: ids}); got.Good() || got.Err != CodeLabelsMismatch {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("the host answers with an empty id", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		ids := storeLabels(t, s, h)
		ids[githost.LabelReady] = ""
		if got := ReadLabelIDs(ctx, s, failHost{Fake: h, ids: ids}); got.Good() {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("the store read fails", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		storeLabels(t, s, h)
		s.Close()
		if got := ReadLabelIDs(ctx, s, h); got.Good() || got.Err != CodeLabelsStore {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a cancelled context", func(t *testing.T) {
		h, s := newHost(t), newStore(t)
		storeLabels(t, s, h)
		c, cancel := context.WithCancel(ctx)
		cancel()
		if got := ReadLabelIDs(c, s, h); got.Good() {
			t.Fatalf("%+v", got)
		}
	})
}
