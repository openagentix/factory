//go:build !unix

package runner

import "errors"

// ProcessIdentity is not available on this system.
func ProcessIdentity(pid int) (string, error) {
	return "", errors.New("runner: the identity of a process is not available on this system")
}
