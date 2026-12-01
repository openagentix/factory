//go:build !unix

package main

import "os"

// openNoFollow is called only for a path that Lstat showed to be a regular
// file.
func openNoFollow(p string) (*os.File, error) { return os.Open(p) }
