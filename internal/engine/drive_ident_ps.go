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

// processIdentity is a fact that, with the process id, names one process for
// its whole life: on macOS and the other systems without /proc, the start
// time of the process as the system's ps prints it (lstart, to the second),
// read with a fixed program path and a fixed environment. A reused process id
// gets another start time.
func processIdentity(pid int) (string, error) {
	if pid <= 1 {
		return "", errors.New("engine: not a process id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = []string{"LC_ALL=C", "LANG=C"}
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("engine: the start time of the process could not be read")
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	if s == "" || len(s) > 64 {
		return "", errors.New("engine: the start time of the process could not be read")
	}
	return "ps:" + s, nil
}
