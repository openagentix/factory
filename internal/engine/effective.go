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

// Permission is what the host said of a listed person's write permission.
// Known is false when the read failed: Write then means nothing.
type Permission struct{ Write, Known bool }

// Permissions maps the numeric id of an actor to what the host said. An actor
// that is not in the map was not read, which counts as not known.
type Permissions map[int64]Permission

// Effective works out the effective state of a label (record 0003, "Labels")
// from the label events of one response: its state after its latest event by
// a trusted person or by the factory. An event by anyone else, by an unknown
// actor, by a bot, or of another or unknown label id changes nothing. The
// label is matched by its id, never by its name.
//
// A trusted person is on the list (by id and login, kind user) AND has write
// permission (perms). A listed actor with no write permission counts like a
// stranger. A listed actor whose permission is not known, when that actor's
// event is the latest that could count, makes the answer LabelUnknown.
//
// personOnly is for the approval label: only a trusted person's add can put
// it in effect. When the latest event that counts is an add by the factory,
// the label is off.
//
// When older events were cut off and none of the label's events that count is
// in the window, the answer is LabelUnknown: an older add or removal may
// decide it. Events whose times go back, an empty label id and a nil Trust
// are LabelUnknown too. With LabelOn, the event returned is that latest add.
func Effective(f githost.IssueFacts, labelID string, t *Trust, perms Permissions, personOnly bool) (LabelState, githost.LabelEvent) {
	return effective(f, labelID, t, perms, personOnly, false)
}

// EffectiveNeedsHuman is Effective for factory:needs-human in the first
// version on a real repository (record 0003): the factory's own add counts, a
// removal counts only when a trusted person made it, and a removal by the
// factory's own account is ignored, because an agent that took the token could
// make it. Everything else is as in Effective.
func EffectiveNeedsHuman(f githost.IssueFacts, labelID string, t *Trust, perms Permissions) (LabelState, githost.LabelEvent) {
	return effective(f, labelID, t, perms, false, true)
}

func effective(f githost.IssueFacts, labelID string, t *Trust, perms Permissions, personOnly, ignoreFactoryRemoval bool) (LabelState, githost.LabelEvent) {
	if labelID == "" || t == nil {
		return LabelUnknown, githost.LabelEvent{}
	}
	var last githost.LabelEvent
	found, byFactory, unsure := false, false, false
	for i, e := range f.LabelEvents {
		if i > 0 && e.At.Before(f.LabelEvents[i-1].At) {
			return LabelUnknown, githost.LabelEvent{}
		}
		if !e.Is(labelID) || !e.ActorKnown {
			continue
		}
		factory := t.IsFactory(e.Actor, e.ActorKind)
		if factory && !e.Added && ignoreFactoryRemoval {
			continue
		}
		person := false
		sure := true
		if !factory && t.IsPerson(e.Actor, e.ActorKind) {
			p := perms[e.Actor.ID]
			switch {
			case !p.Known:
				sure = false
			default:
				person = p.Write
			}
			if sure && !person {
				continue // on the list, with no write permission: a stranger's act
			}
		} else if !factory {
			continue
		}
		last, found, byFactory, unsure = e, true, factory, !sure
	}
	if !found {
		if f.EventsCut {
			return LabelUnknown, githost.LabelEvent{}
		}
		return LabelOff, githost.LabelEvent{}
	}
	if unsure {
		return LabelUnknown, githost.LabelEvent{}
	}
	if !last.Added || (personOnly && byFactory) {
		return LabelOff, githost.LabelEvent{}
	}
	return LabelOn, last
}
