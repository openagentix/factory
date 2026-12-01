//go:build !unix

package runner

// ProcessAlive is not known on this system, so it says false.
func ProcessAlive(pid int) bool { return false }
