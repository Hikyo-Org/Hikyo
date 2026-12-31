//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// stopWithChildren makes a timed-out step take its children with it. Killing
// only bash would leave them running and holding the job's output open.
func stopWithChildren(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
