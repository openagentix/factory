package engine

import (
	"context"
	"testing"

	"github.com/openagentix/factory/internal/config"
)

// The start gate is asked once for each start, after the gather and before
// the start, with the configuration of the commit the start is built on.
func TestStartGateRefusalHoldsEveryStart(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	var asked []string
	w.startGate = func(_ context.Context, c *config.Config) (bool, string) {
		asked = append(asked, c.Commit())
		return false, "check_5"
	}
	d := w.driver("")
	rep := w.cycle(d)
	if rep.GateRefused != "check_5" || rep.Started != nil {
		t.Fatalf("report %+v", rep)
	}
	if len(asked) != 1 || asked[0] != w.e.c2 {
		t.Fatalf("asked %v, want the commit %s", asked, w.e.c2)
	}
	if got := w.fake.Started(); len(got) != 0 {
		t.Fatalf("a run started: %+v", got)
	}
	if runs := w.runsOf(n); len(runs) != 0 {
		t.Fatalf("a row was written: %+v", runs)
	}
	if rep.Config == nil || rep.Config.Commit() != w.e.c2 {
		t.Fatalf("the report must carry the configuration of the cycle")
	}
}

func TestStartGatePassLetsTheStartGo(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	calls := 0
	w.startGate = func(context.Context, *config.Config) (bool, string) { calls++; return true, "" }
	d := w.driver("")
	rep := w.cycle(d)
	if rep.GateRefused != "" || rep.Started == nil || rep.Started.Ticket != n || calls != 1 {
		t.Fatalf("report %+v calls %d", rep, calls)
	}
}
