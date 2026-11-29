package engine

import "github.com/openagentix/factory/internal/githost"

// LabelState is the effective state of a factory label on one issue.
type LabelState int

const (
	// LabelUnknown is the zero value: the history is not known. A caller holds.
	LabelUnknown LabelState = iota
	// LabelOff means the label is not in effect.
	LabelOff
	// LabelOn means the label is in effect.
	LabelOn
)

// Effective works out the effective state of a label (record 0003, "Labels")
// from the label events of one response: its state after its latest event by
// a trusted person or by the factory. An event by anyone else, by an unknown
// actor, by a bot, or of another or unknown label id changes nothing. The
// label is matched by its id, never by its name.
//
// personOnly is for the approval label: only a trusted person's add can put
// it in effect. When the latest event that counts is an add by the factory,
// the label is off.
//
// When older events were cut off and none of the label's events that count is
// in the window, the answer is LabelUnknown: an older add or removal may
// decide it. Events whose times go back, an empty label id and a nil Trust
// are LabelUnknown too. With LabelOn, the event returned is that latest add.
func Effective(f githost.IssueFacts, labelID string, t *Trust, personOnly bool) (LabelState, githost.LabelEvent) {
	if labelID == "" || t == nil {
		return LabelUnknown, githost.LabelEvent{}
	}
	var last githost.LabelEvent
	found, byFactory := false, false
	for i, e := range f.LabelEvents {
		if i > 0 && e.At.Before(f.LabelEvents[i-1].At) {
			return LabelUnknown, githost.LabelEvent{}
		}
		if !e.Is(labelID) || !e.ActorKnown {
			continue
		}
		person := t.IsPerson(e.Actor, e.ActorKind)
		factory := t.IsFactory(e.Actor, e.ActorKind)
		if !person && !factory {
			continue
		}
		last, found, byFactory = e, true, factory
	}
	if !found {
		if f.EventsCut {
			return LabelUnknown, githost.LabelEvent{}
		}
		return LabelOff, githost.LabelEvent{}
	}
	if !last.Added || (personOnly && byFactory) {
		return LabelOff, githost.LabelEvent{}
	}
	return LabelOn, last
}
