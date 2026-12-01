package runner

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestOnProcessGetsTheLeaderOfTheAgentGroup(t *testing.T) {
	f := newFixture(t)
	var got ProcInfo
	var ident string
	spec := f.spec(`{"delayMs":200}`)
	spec.OnProcess = func(p ProcInfo) error {
		got = p
		ident = "unused"
		return nil
	}
	if o := f.do(spec); o.Status != StatusFailed && o.Status != StatusSucceeded && o.Status != StatusSucceededNoChange {
		t.Fatalf("outcome %+v", o)
	}
	if got.Pid <= 1 || got.Pgid != got.Pid || got.Dir == "" || ident == "" {
		t.Fatalf("info %+v ident %q", got, ident)
	}
}

func TestOnProcessErrorEndsTheAgentAndFailsTheStart(t *testing.T) {
	f := newFixture(t)
	pid := 0
	spec := f.spec(`{"delayMs":30000}`)
	spec.OnProcess = func(p ProcInfo) error {
		pid = p.Pid
		return errors.New("cannot record")
	}
	if _, err := NewLocal().Start(context.Background(), spec); err == nil {
		t.Fatal("Start must fail")
	}
	if pid <= 1 || !gone(pid) {
		t.Fatalf("the agent %d must be gone", pid)
	}
	if d := runDirs(f); len(d) != 0 {
		t.Fatalf("run directories left: %v", d)
	}
}

func TestProcessAliveAndSignalGroupRefuseWhatIsNotAgroup(t *testing.T) {
	if ProcessAlive(0) || ProcessAlive(1) || !ProcessAlive(os.Getpid()) {
		t.Fatal("alive")
	}
	if SignalGroup(1, true) == nil || SignalGroup(0, true) == nil || SignalGroup(-5, false) == nil {
		t.Fatal("SignalGroup must refuse a group id of 1 or less")
	}
}
