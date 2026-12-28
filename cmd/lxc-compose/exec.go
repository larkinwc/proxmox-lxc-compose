package main

import (
	"fmt"
	"os/exec"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/spf13/cobra"
)

func init() {
	addComposeCommand(execCommand())
}

// guestExit lets main relay the process status without printing a second error
// on the guest's stderr stream.
type guestExit struct{ *exec.ExitError }

func execCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exec [flags] SERVICE [--] COMMAND [ARG...]",
		Short: "Run a command in a running project service",
		Long: `Run a command directly in a service with stdin, stdout and stderr attached.
Put project flags before SERVICE. Arguments after SERVICE go to the guest.
Use an explicit shell for pipes, redirects or variable expansion.`,
		Example: `  lxc-compose exec web nginx -t
  lxc-compose exec -p staging db -- sh -c 'id && hostname'`,
		Args: cobra.MinimumNArgs(2),
		RunE: runExec,
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func runExec(cmd *cobra.Command, args []string) error {
	name, argv := args[0], args[1:]
	if argv[0] == "--" {
		argv = argv[1:]
	}
	if len(argv) == 0 || argv[0] == "" {
		return fmt.Errorf("a guest command is required after service %q", name)
	}
	backend, err := newBackend()
	if err != nil {
		return err
	}
	targets, err := resolveTargets(backend, args[:1])
	if err != nil {
		return err
	}
	info := targets[0]
	if info.Status != proxmox.StatusRunning {
		return fmt.Errorf("service %q (VMID %d) is %s; exec requires a running container", name, info.VMID, info.Status)
	}
	err = backend.Exec(cmd.Context(), info.VMID, argv, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
		cmd.SilenceErrors = true
		return &guestExit{exit}
	}
	if err != nil {
		return fmt.Errorf("exec in service %q (VMID %d): %w", name, info.VMID, err)
	}
	return nil
}
