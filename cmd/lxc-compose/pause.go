package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func init() {
	var pauseCmd = &cobra.Command{
		Use:   "pause SERVICE [SERVICE...]",
		Short: "Pause one or more containers",
		Args:  cobra.MinimumNArgs(1),
		RunE:  pauseCmdRunE,
	}

	addComposeCommand(pauseCmd)
}

func pauseCmdRunE(_ *cobra.Command, args []string) error {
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
		fmt.Printf("Pausing container '%s' (VMID %d)...\n", name, vmid)
		if err := backend.Suspend(vmid); err != nil {
			return fmt.Errorf("failed to pause container '%s': %w", name, err)
		}
	}

	return nil
}
