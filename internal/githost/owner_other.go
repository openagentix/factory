//go:build !unix

package githost

import "os"

// ownedByMe is false where the owner cannot be read, so nothing is removed.
func ownedByMe(os.FileInfo) bool { return false }
