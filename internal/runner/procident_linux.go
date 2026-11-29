//go:build linux

package runner

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// ProcessIdentity is a fact that, with the process id, names one process for
// its whole life: on Linux the boot id and the start time of the process in
// clock ticks since boot, from /proc/<pid>/stat (field 22). A process id that
// the system reuses later gets another start time.
func ProcessIdentity(pid int) (string, error) {
	if pid <= 1 {
		return "", errors.New("runner: not a process id")
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	s := string(b)
	// The command name is in brackets and may hold spaces and brackets. The
	// fields that follow it start after the last closing bracket.
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", errors.New("runner: unreadable process status")
	}
	f := strings.Fields(s[i+1:])
	// f[0] is field 3 (the state), so field 22 is f[19].
	if len(f) < 20 {
		return "", errors.New("runner: unreadable process status")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return "linux:" + strings.TrimSpace(string(boot)) + ":" + f[19], nil
}
