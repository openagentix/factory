//go:build !unix

package runner

import "errors"

// ProcessAlive is not known on this system, so it says false.
func ProcessAlive(pid int) bool { return false }

// SignalGroup is not available on this system.
func SignalGroup(pgid int, kill bool) error {
	return errors.New("runner: process groups are not available on this system")
}
