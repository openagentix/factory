package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestOnProcessGetsTheLeaderOfTheAgentGroup(t *testing.T) {
	f := newFixture(t)
	var got ProcInfo
	var ident string
	spec := f.spec(`{"delayMs":200}`)
	spec.OnProcess = func(p ProcInfo) error {
		got = p
		ident, _ = ProcessIdentity(p.Pid)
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

func TestProcessIdentityNamesOneProcess(t *testing.T) {
	a, err := ProcessIdentity(os.Getpid())
	if err != nil || a == "" {
		t.Fatalf("self: %q %v", a, err)
	}
	if b, _ := ProcessIdentity(os.Getpid()); a != b {
		t.Fatalf("not stable: %q %q", a, b)
	}
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	c, err := ProcessIdentity(cmd.Process.Pid)
	if err != nil || c == "" || c == a {
		t.Fatalf("child: %q %v (self %q)", c, err, a)
	}
	if _, err := ProcessIdentity(0); err == nil {
		t.Fatal("pid 0")
	}
	if _, err := ProcessIdentity(1); err == nil {
		t.Fatal("pid 1")
	}
	if ProcessAlive(0) || ProcessAlive(1) || !ProcessAlive(os.Getpid()) {
		t.Fatal("alive")
	}
	if SignalGroup(1, true) == nil || SignalGroup(0, true) == nil || SignalGroup(-5, false) == nil {
		t.Fatal("SignalGroup must refuse a group id of 1 or less")
	}
}
