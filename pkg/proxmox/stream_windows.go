package proxmox

import (
	"os/exec"
	"time"
)

func manageGuestStream(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}
