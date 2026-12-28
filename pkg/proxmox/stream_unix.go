//go:build !windows

package proxmox

import (
	"os/exec"
	"syscall"
	"time"
)

// pct exec becomes lxc-attach. Stop its whole group on cancellation so that
// the guest follower cannot keep a pipe open after its parent exits.
func manageGuestStream(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
}
