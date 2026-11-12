//go:build unix

package execx

import (
	"os/exec"
	"syscall"
)

// setProcessGroup puts the child in a new process group and makes context
// cancellation kill the whole group (the child plus anything it spawned).
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
