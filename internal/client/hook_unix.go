//go:build unix

package client

import (
	"os/exec"
	"syscall"
)

// killGroup runs cmd in its own process group and makes its timeout end the
// whole group: "lock" holds the hook's lock in a background process, which
// would keep it if only the shell were killed. The returned function kills
// what is left of the group.
func killGroup(cmd *exec.Cmd) func() {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	return func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
}
