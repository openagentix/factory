//go:build !unix

package engine

import "errors"

func processCwd(pid int) (string, error) {
	return "", errors.New("engine: not available on this system")
}
func processProgram(pid int) (string, []string, error) {
	return "", nil, errors.New("engine: not available on this system")
}
