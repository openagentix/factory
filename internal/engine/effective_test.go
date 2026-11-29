package engine

import (
	"testing"
	"time"

	"github.com/openagentix/factory/internal/githost"
)

var t0 = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func ev(id, label string, added bool, actor githost.Identity, sec int) githost.LabelEvent {
	return githost.LabelEvent{
		ID: id, LabelID: label, Label: "name-now", LabelKnown: true, Added: added,
		Actor: actor, ActorKind: githost.AccountUser, ActorKnown: true, At: at(sec),
	}
}

// writers says that alice and bob have write permission.
var writers = Permissions{1001: {Write: true, Known: true}, 1002: {Write: true, Known: true}}

var mallory = githost.Identity{Login: "mallory", ID: 6666}

func factsWith(events ...githost.LabelEvent) githost.IssueFacts {
	return githost.IssueFacts{Number: 40, State: "open", Complete: true, LabelEvents: events}
}

func TestEffectiveLabelState(t *testing.T) {
	tr := mustTrust(t)
	const L = "label-approved"
	cases := []struct {
		name       string
		facts      githost.IssueFacts
		personOnly bool
		want       LabelState
		wantEvent  string
	}{
		{"no events, no cut", factsWith(), false, LabelOff, ""},
		{"person adds", factsWith(ev("e1", L, true, alice, 1)), false, LabelOn, "e1"},
		{"person adds then removes", factsWith(ev("e1", L, true, alice, 1), ev("e2", L, false, alice, 2)), false, LabelOff, ""},
		{"person adds, stranger removes", factsWith(ev("e1", L, true, alice, 1), ev("e2", L, false, mallory, 2)), false, LabelOn, "e1"},
		{"stranger adds", factsWith(ev("e1", L, true, mallory, 1)), false, LabelOff, ""},
		{"person adds, stranger adds later: the person's add is the latest that counts",
			factsWith(ev("e1", L, true, alice, 1), ev("e2", L, true, mallory, 5)), false, LabelOn, "e1"},
		{"person removes, stranger adds", factsWith(ev("e1", L, true, alice, 1), ev("e2", L, false, alice, 2), ev("e3", L, true, mallory, 3)), false, LabelOff, ""},
		{"person adds again after a removal", factsWith(ev("e1", L, true, alice, 1), ev("e2", L, false, bob, 2), ev("e3", L, true, bob, 3)), false, LabelOn, "e3"},
		{"factory adds, goal label: counts", factsWith(ev("e1", L, true, factory, 1)), false, LabelOn, "e1"},
		{"factory adds, person only: never counts", factsWith(ev("e1", L, true, factory, 1)), true, LabelOff, ""},
		{"person adds, factory adds later, person only: off", factsWith(ev("e1", L, true, alice, 1), ev("e2", L, true, factory, 2)), true, LabelOff, ""},
		{"person adds, factory removes", factsWith(ev("e1", L, true, alice, 1), ev("e2", L, false, factory, 2)), true, LabelOff, ""},
		{"other label ignored", factsWith(ev("e1", "other", true, alice, 1)), false, LabelOff, ""},
		{"renamed label: the name equals but the id does not", func() githost.IssueFacts {
			e := ev("e1", "label-other", true, alice, 1)
			e.Label = "factory:approved"
			return factsWith(e)
		}(), false, LabelOff, ""},
		{"label of the event unknown", func() githost.IssueFacts {
			e := ev("e1", "", true, alice, 1)
			e.LabelKnown = false
			return factsWith(e)
		}(), false, LabelOff, ""},
		{"actor unknown", func() githost.IssueFacts {
			e := ev("e1", L, true, githost.Identity{}, 1)
			e.ActorKnown = false
			return factsWith(e)
		}(), false, LabelOff, ""},
		{"a bot with a listed id", func() githost.IssueFacts {
			e := ev("e1", L, true, alice, 1)
			e.ActorKind = githost.AccountBot
			return factsWith(e)
		}(), false, LabelOff, ""},
		{"person's login with another id", factsWith(ev("e1", L, true, githost.Identity{Login: "alice", ID: 77}, 1)), false, LabelOff, ""},
		{"events go back in time", factsWith(ev("e1", L, true, alice, 5), ev("e2", L, false, alice, 2)), false, LabelUnknown, ""},
		{"cut, no event of the label in the tail", func() githost.IssueFacts {
			f := factsWith(ev("e1", "other", true, alice, 1))
			f.EventsCut = true
			return f
		}(), false, LabelUnknown, ""},
		{"cut, only a stranger's event of the label", func() githost.IssueFacts {
			f := factsWith(ev("e1", L, false, mallory, 1))
			f.EventsCut = true
			return f
		}(), false, LabelUnknown, ""},
		{"cut, an event of the label by a person in the tail", func() githost.IssueFacts {
			f := factsWith(ev("e1", L, true, alice, 1))
			f.EventsCut = true
			return f
		}(), false, LabelOn, "e1"},
		{"cut, person's removal in the tail", func() githost.IssueFacts {
			f := factsWith(ev("e1", L, false, alice, 1))
			f.EventsCut = true
			return f
		}(), false, LabelOff, ""},
	}
	for _, c := range cases {
		got, e := Effective(c.facts, L, tr, writers, c.personOnly)
		if got != c.want || e.ID != c.wantEvent {
			t.Errorf("%s: got state %d event %q, want %d %q", c.name, got, e.ID, c.want, c.wantEvent)
		}
	}
	if got, _ := Effective(factsWith(ev("e1", L, true, alice, 1)), "", tr, writers, false); got != LabelUnknown {
		t.Error("an empty label id must be unknown")
	}
	if got, _ := Effective(factsWith(ev("e1", L, true, alice, 1)), L, nil, writers, false); got != LabelUnknown {
		t.Error("no trust must be unknown")
	}
}

func TestEffectiveNeedsHumanIgnoresTheFactorysRemoval(t *testing.T) {
	tr := mustTrust(t)
	self := tr.Self()
	const L = "label-needs-human"
	cases := []struct {
		name  string
		facts githost.IssueFacts
		want  LabelState
	}{
		{"the factory adds", factsWith(ev("e1", L, true, self, 1)), LabelOn},
		{"the factory adds and removes", factsWith(ev("e1", L, true, self, 1), ev("e2", L, false, self, 2)), LabelOn},
		{"a person removes after the factory added", factsWith(ev("e1", L, true, self, 1), ev("e2", L, false, alice, 2)), LabelOff},
		{"a person removes, the factory removes again", factsWith(ev("e1", L, true, self, 1), ev("e2", L, false, alice, 2), ev("e3", L, true, self, 3), ev("e4", L, false, self, 4)), LabelOn},
		{"a stranger removes", factsWith(ev("e1", L, true, self, 1), ev("e2", L, false, mallory, 2)), LabelOn},
		{"a stranger adds", factsWith(ev("e1", L, true, mallory, 1)), LabelOff},
		{"only the factory's removal, history cut", func() githost.IssueFacts {
			f := factsWith(ev("e1", L, false, self, 1))
			f.EventsCut = true
			return f
		}(), LabelUnknown},
	}
	for _, c := range cases {
		if got, _ := EffectiveNeedsHuman(c.facts, L, tr, writers); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
	// Effective itself is unchanged: there the factory's removal counts.
	f := factsWith(ev("e1", L, true, self, 1), ev("e2", L, false, self, 2))
	if got, _ := Effective(f, L, tr, writers, false); got != LabelOff {
		t.Errorf("Effective changed: %d", got)
	}
}
