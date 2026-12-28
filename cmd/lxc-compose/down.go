package main

import (
	"fmt"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/spf13/cobra"
)

var removeContainers bool

func init() {
	downCmd := &cobra.Command{
		Use:   "down [SERVICE...]",
		Short: "Stop and optionally remove containers",
		Long: `Stop containers defined in the selected Compose file.
If service names are provided, only those services will be stopped.
Use --rm to remove containers and disposable disks. Named volumes retain their VMID.`,
		RunE: downCmdRunE,
	}

	addShutdownTimeout(downCmd)
	downCmd.Flags().BoolVar(&removeContainers, "rm", false, "Remove containers after stopping")
	addComposeCommand(downCmd)
}

func downCmdRunE(cmd *cobra.Command, args []string) error {
	if removeContainers {
		return runLifecycle(cmd, args, removeAction)
	}
	return stopCmdRunE(cmd, args)
}

func removeServices(backend proxmox.Backend, services []string, timeout int) error {
	inventory, err := loadInventory(services)
	if err != nil {
		return err
	}
	infos, err := backend.List()
	if err != nil {
		return fmt.Errorf("failed to list containers: %w", err)
	}
	existing := make(map[int]proxmox.ContainerInfo, len(infos))
	for _, info := range infos {
		existing[info.VMID] = info
	}
	// Validate the entire selection before stopping a guest or clearing state.
	for _, name := range services {
		vmid, ok := inventory.mappings[name]
		if !ok {
			return fmt.Errorf("no VMID mapping found for service '%s' (was it started?)", name)
		}
		record, recorded := inventory.state.services[name]
		if record.Incomplete {
			return fmt.Errorf("refusing to remove %q with incomplete volume state", name)
		}
		if info, exists := existing[vmid]; exists {
			if err := checkDisks(backend, record, false); err != nil {
				return err
			}
			if err := validateMappedContainer(name, vmid, info, record, recorded, inventory.mappings); err != nil {
				return err
			}
			if err := validateLifecycleState(name, info); err != nil {
				return err
			}
		}
	}

	for _, name := range services {
		vmid := inventory.mappings[name]
		if info, exists := existing[vmid]; exists {
			if err := stopTarget(backend, name, info, timeout); err != nil {
				return err
			}
			if err := destroyStopped(backend, inventory, name, vmid); err != nil {
				return err
			}
		}
		if len(inventory.state.services[name].Disks) > 0 {
			fmt.Printf("Keeping named volumes and VMID %d for %q.\n", vmid, name)
			continue
		}
		if err := inventory.state.remove(name); err != nil {
			return fmt.Errorf("failed to remove deployment state for '%s': %w", name, err)
		}
		if err := inventory.store.Remove(name); err != nil {
			return fmt.Errorf("failed to remove VMID mapping for '%s': %w", name, err)
		}
	}
	return nil
}

// Recheck identity and state at the destructive boundary, even if the guest
// was already stopped during preflight.
func destroyStopped(backend proxmox.Backend, inventory *projectInventory, name string, vmid int) error {
	current, err := backend.List()
	if err != nil {
		return fmt.Errorf("failed to verify container '%s': %w", name, err)
	}
	for _, info := range current {
		if info.VMID != vmid {
			continue
		}
		record, recorded := inventory.state.services[name]
		if err := validateMappedContainer(name, vmid, info, record, recorded, inventory.mappings); err != nil {
			return err
		}
		if info.Status != proxmox.StatusStopped {
			return fmt.Errorf("container '%s' (VMID %d) is not stopped; refusing to remove it", name, vmid)
		}
		if err := inventory.state.retainDisks(backend, name); err != nil {
			return err
		}
		fmt.Printf("Removing container '%s' (VMID %d)...\n", name, vmid)
		if err := backend.Destroy(vmid); err != nil {
			return fmt.Errorf("failed to remove container '%s': %w", name, err)
		}
		break
	}
	return nil
}
