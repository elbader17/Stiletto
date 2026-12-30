//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// The npm launcher starts a child process. Stop both when the user cancels.
func cancelProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
