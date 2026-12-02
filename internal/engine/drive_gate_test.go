package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/orchestrator"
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

// The gate speaks for the commit of the configuration. A start whose base is
// another commit, or a cycle with no configuration, is refused and the gate
// is not asked.
func TestStartGateRefusesAStartOnAnotherCommitThanTheConfig(t *testing.T) {
	w := newDriveWorld(t)
	w.readyTicket()
	w.succeeds()
	asked := 0
	w.startGate = func(context.Context, *config.Config) (bool, string) { asked++; return false, "check_3" }
	d := w.driver("")
	w.cycle(d) // the mirror now holds the default branch and its history
	ctx := context.Background()
	cfg1, err := config.Load(ctx, w.e.mirror, config.Request{Commit: w.e.c1, Repository: "demo/demo", Harnesses: w.e.src.Harnesses})
	if err != nil {
		t.Fatal(err)
	}
	asked = 0
	c := &cycleState{cfg: cfg1, rep: &CycleReport{}}
	if d.gateAllows(ctx, c, &orchestrator.StartWork{Base: w.e.c2}) || c.rep.GateRefused != "config_commit" || asked != 0 {
		t.Fatalf("base differs from the config commit: %q asked %d", c.rep.GateRefused, asked)
	}
	c = &cycleState{rep: &CycleReport{}}
	if d.gateAllows(ctx, c, &orchestrator.StartWork{Base: w.e.c2}) || c.rep.GateRefused != "config_commit" || asked != 0 {
		t.Fatalf("no config: %q asked %d", c.rep.GateRefused, asked)
	}
	// The same commit goes to the gate.
	c = &cycleState{cfg: cfg1, rep: &CycleReport{}}
	d.gateAllows(ctx, c, &orchestrator.StartWork{Base: w.e.c1})
	if asked != 1 || c.rep.GateRefused != "check_3" {
		t.Fatalf("asked %d, refused %q", asked, c.rep.GateRefused)
	}
}

// A refusal for a start that reuses a held row leaves the row as it was: no
// claim is posted, no row is written, no attempt is used, nothing runs.
func TestStartGateRefusalLeavesAHeldRowAndPostsNothing(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	ctx := context.Background()
	if err := w.e.s.SetPaused(ctx, true); err != nil {
		t.Fatal(err)
	}
	w.cycle(w.driver(""))
	before := w.runsOf(n)
	if len(before) != 1 || before[0].Phase != api.PhaseHeld {
		t.Fatalf("setup: %+v", before)
	}
	if err := w.e.s.SetPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	w.startGate = func(context.Context, *config.Config) (bool, string) { return false, "check_5" }
	rep := w.cycle(w.driver(""))
	if rep.GateRefused != "check_5" || rep.Started != nil {
		t.Fatalf("report %+v", rep)
	}
	after := w.runsOf(n)
	if len(after) != 1 || after[0].ID != before[0].ID || after[0].Phase != api.PhaseHeld || after[0].Attempt != before[0].Attempt {
		t.Fatalf("the row changed: before %+v after %+v", before[0], after)
	}
	if c, rel := w.claims(n); c != 0 || rel != 0 {
		t.Fatalf("claims %d releases %d", c, rel)
	}
	if got := w.fake.Started(); len(got) != 0 {
		t.Fatalf("a run started: %+v", got)
	}
	if k, _, err := w.e.s.CountAttempts(ctx, n); err != nil || k != 0 {
		t.Fatalf("attempts %d %v", k, err)
	}
}

// A gate that panics holds the start, as a refusal does. The cycle goes on, and
// the next cycle asks again.
func TestStartGatePanicIsARefusalAndTheNextCycleAsksAgain(t *testing.T) {
	w := newDriveWorld(t)
	n := w.readyTicket()
	w.succeeds()
	explode := true
	w.startGate = func(context.Context, *config.Config) (bool, string) {
		if explode {
			panic("the gate broke " + driveToken)
		}
		return true, ""
	}
	d := w.driver("")
	rep := w.cycle(d)
	if rep.GateRefused != "gate_panic" || rep.Started != nil {
		t.Fatalf("report %+v", rep)
	}
	if got := w.fake.Started(); len(got) != 0 {
		t.Fatalf("a run started: %+v", got)
	}
	if c, _ := w.claims(n); c != 0 {
		t.Fatalf("claims %d", c)
	}
	if strings.Contains(w.logs.all(), driveToken) {
		t.Error("the log holds the token")
	}
	explode = false
	rep, err := d.Cycle(context.Background())
	if err != nil || rep.Started == nil || rep.Started.Ticket != n {
		t.Fatalf("next cycle %+v %v", rep, err)
	}
}
