//go:build !unix

package engine

import "errors"

// processIdentity is not available on this system.
func processIdentity(pid int) (string, error) {
	return "", errors.New("engine: the identity of a process is not available on this system")
}
