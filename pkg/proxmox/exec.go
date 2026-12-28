package proxmox

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
)

// Exec streams the guest process without a shell or host environment inheritance.
func (b *PCTBackend) Exec(ctx context.Context, vmid int, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(argv) == 0 || argv[0] == "" {
		return fmt.Errorf("a guest command is required")
	}
	args := append([]string{"exec", strconv.Itoa(vmid), "--keep-env", "0", "--"}, argv...)
	cmd := exec.CommandContext(ctx, b.binary, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if stdin == nil && ctx.Done() != nil {
		manageGuestStream(cmd)
	}
	return cmd.Run()
}
