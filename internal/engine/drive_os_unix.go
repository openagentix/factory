//go:build unix

package engine

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedByUser says whether a file belongs to the user that runs the factory.
func ownedByUser(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// ownGroup is the process group of this process.
func ownGroup() int { return syscall.Getpgrp() }

// groupOf is the process group of a process.
func groupOf(pid int) (int, error) { return syscall.Getpgid(pid) }
