//go:build linux

package engine

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// processCwd is the working directory of a process, from /proc/<pid>/cwd.
func processCwd(pid int) (string, error) {
	return os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
}

// processProgram is the program a process runs, from /proc/<pid>/exe, and its
// arguments, from /proc/<pid>/cmdline. For a script the program is the
// interpreter, and the first argument after it is the script.
func processProgram(pid int) (string, []string, error) {
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return "", nil, err
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(b) == 0 {
		return "", nil, errors.New("engine: the arguments of the process cannot be read")
	}
	return exe, strings.Split(strings.TrimRight(string(b), "\x00"), "\x00"), nil
}
