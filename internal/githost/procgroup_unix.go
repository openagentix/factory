//go:build unix

package githost

import (
	"os/exec"
	"syscall"
	"time"
)

// ownProcessGroup puts the command in its own process group and kills the
// whole group when the context ends. git starts helper programs, such as
// git-remote-http, and they hold the token in their environment: killing git
// alone would leave them running until the server closes the connection.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
}
