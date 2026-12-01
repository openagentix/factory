//go:build unix && !linux

package engine

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// osRead runs a system program with a fixed environment, a timeout and a
// small output.
func osRead(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"LC_ALL=C", "LANG=C"}
	out := &capWriter{max: 16 << 10}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return "", errors.New("engine: a system program did not answer")
	}
	return out.buf.String(), nil
}

// processCwd is the working directory of a process, from lsof:
// "lsof -a -p <pid> -d cwd -Fn" prints "n<path>" for the directory.
func processCwd(pid int) (string, error) {
	out, err := osRead("/usr/sbin/lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "n"); ok && strings.HasPrefix(p, "/") {
			return p, nil
		}
	}
	return "", errors.New("engine: the working directory of the process cannot be read")
}

// processProgram is the program of a process and its arguments, from ps:
// "comm" is the path of the program (for a script, the interpreter), and
// "args" is the command line. A command line is split at single spaces, so
// a script path with a space cannot be proved and is refused by the caller.
func processProgram(pid int) (string, []string, error) {
	comm, err := osRead("/bin/ps", "-ww", "-o", "comm=", "-p", strconv.Itoa(pid))
	if err != nil {
		return "", nil, err
	}
	args, err := osRead("/bin/ps", "-ww", "-o", "args=", "-p", strconv.Itoa(pid))
	if err != nil {
		return "", nil, err
	}
	comm, args = strings.TrimSpace(comm), strings.TrimSpace(args)
	if comm == "" || args == "" {
		return "", nil, errors.New("engine: the program of the process cannot be read")
	}
	return comm, strings.Split(args, " "), nil
}
