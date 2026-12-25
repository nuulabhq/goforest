//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// Tests, package managers and the starter console start child processes.
// Cancel the whole local tool call if its client disconnects.
func cancelChildGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
}
