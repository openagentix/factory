package engine

import (
	"context"
	"errors"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// LabelIDs holds the stored host ids of the factory's fixed labels, keyed by
// the spelling in githost.FixedLabels. A caller matches label events by these
// ids and never by name.
type LabelIDs struct{ ids map[string]string }

// ID returns the stored id of a fixed label, or "" for a name that is not one.
func (l LabelIDs) ID(name string) string { return l.ids[name] }

// Codes of a failed label read.
const (
	CodeLabelsMissing  = "labels_missing"
	CodeLabelsStore    = "labels_store"
	CodeLabelsHost     = "labels_host"
	CodeLabelsMismatch = "labels_mismatch"
)

// ReadLabelIDs reads the stored ids and checks them against the host with one
// read (FixedLabelIDs, a lookup by the fixed names). The part is good only when
// every fixed label has a stored id, the host answers, and each stored id is
// the id that now carries the fixed name on the host. A label that was renamed
// or deleted and made again fails the check. Nothing falls back to names.
func ReadLabelIDs(ctx context.Context, st interface {
	GetFixedLabelIDs(ctx context.Context, names []string) (map[string]string, error)
}, h interface {
	FixedLabelIDs(ctx context.Context) (map[string]string, error)
}) orchestrator.Read[LabelIDs] {
	if ctx.Err() != nil {
		return orchestrator.Failed[LabelIDs](CodeCanceled)
	}
	names := githost.FixedLabels()
	stored, err := st.GetFixedLabelIDs(ctx, names)
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrLabelNamesMissing):
		return orchestrator.Failed[LabelIDs](CodeLabelsMissing)
	case err != nil:
		return orchestrator.Failed[LabelIDs](CodeLabelsStore)
	}
	own := LabelIDs{ids: make(map[string]string, len(names))}
	for _, n := range names {
		if stored[n] == "" {
			return orchestrator.Failed[LabelIDs](CodeLabelsMissing)
		}
		own.ids[n] = stored[n]
	}
	now, err := h.FixedLabelIDs(ctx)
	if err != nil {
		return orchestrator.Failed[LabelIDs](CodeLabelsHost)
	}
	for _, n := range names {
		if now[n] == "" || now[n] != own.ids[n] {
			return orchestrator.Failed[LabelIDs](CodeLabelsMismatch)
		}
	}
	return orchestrator.Ok(own)
}

// CodeCanceled is the code of a part that was not read because the context
// ended.
const CodeCanceled = "canceled"
