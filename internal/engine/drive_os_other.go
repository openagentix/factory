//go:build !unix

package engine

import (
	"errors"
	"io/fs"
)

func ownedByUser(fi fs.FileInfo) bool { return false }
func ownGroup() int                   { return 0 }
func groupOf(pid int) (int, error) {
	return 0, errors.New("engine: process groups are not available on this system")
}
