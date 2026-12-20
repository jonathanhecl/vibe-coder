//go:build windows

package tools

import "os/exec"

// configureProcessGroup is a no-op on Windows; WaitDelay still bounds the
// wait if child processes keep the output pipes open after cancellation.
func configureProcessGroup(cmd *exec.Cmd) {}
