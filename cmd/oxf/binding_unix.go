//go:build unix

package main

import (
	"os"
	"syscall"
)

// openNoFollow opens a file for reading. It never follows a link and never
// waits for a writer.
func openNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
