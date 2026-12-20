//go:build !windows

package tools

import (
	"os/exec"
	"syscall"
)

// configureProcessGroup makes the command a process-group leader and makes
// context cancellation kill the whole group. Killing only the shell leaves
// grandchildren alive holding stdout/stderr pipes open, which blocks Wait
// (and the timeout) forever.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
