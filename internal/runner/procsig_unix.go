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
