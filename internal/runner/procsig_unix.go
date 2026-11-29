//go:build unix

package runner

import (
	"errors"
	"syscall"
)

// ProcessAlive reports whether a process with this id exists. A process that
// belongs to another user still exists.
func ProcessAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// SignalGroup sends the terminating signal, or the kill signal, to every
// process of a process group. It refuses a group id of 1 or less, so it can
// never reach every process of the user or the system. A caller must prove
// that the group is its own first (see ProcessIdentity).
func SignalGroup(pgid int, kill bool) error {
	if pgid <= 1 {
		return errors.New("runner: not a process group id")
	}
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	return syscall.Kill(-pgid, sig)
}
