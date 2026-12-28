package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func init() {
	var unpauseCmd = &cobra.Command{
		Use:   "unpause SERVICE [SERVICE...]",
		Short: "Unpause one or more containers",
		Args:  cobra.MinimumNArgs(1),
		RunE:  unpauseCmdRunE,
	}

	addComposeCommand(unpauseCmd)
}

func unpauseCmdRunE(_ *cobra.Command, args []string) error {
	backend, err := newBackend()
	if err != nil {
		return err
	}
	targets, err := resolveTargets(backend, args)
	if err != nil {
		return err
	}

	for i, name := range args {
		vmid := targets[i].VMID
		fmt.Printf("Resuming container '%s' (VMID %d)...\n", name, vmid)
		if err := backend.Resume(vmid); err != nil {
			return fmt.Errorf("failed to resume container '%s': %w", name, err)
		}
	}

	return nil
}
