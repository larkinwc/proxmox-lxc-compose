package main

import (
	"fmt"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/spf13/cobra"
)

const defaultShutdownTimeout = 10

func addShutdownTimeout(cmd *cobra.Command) {
	cmd.Flags().IntP("timeout", "t", defaultShutdownTimeout, "Seconds to wait for graceful shutdown before forcing a stop")
}

func init() {
	start := &cobra.Command{
		Use:   "start [SERVICE...]",
		Short: "Start existing containers without creating or updating them",
		RunE:  startCmdRunE,
	}
	stop := &cobra.Command{
		Use:   "stop [SERVICE...]",
		Short: "Stop existing containers without removing them",
		RunE:  stopCmdRunE,
	}
	restart := &cobra.Command{
		Use:   "restart [SERVICE...]",
		Short: "Restart existing containers, starting any that are stopped",
		RunE:  restartCmdRunE,
	}
	addShutdownTimeout(stop)
	addShutdownTimeout(restart)
	addComposeCommand(start)
	addComposeCommand(stop)
	addComposeCommand(restart)
}

type lifecycleAction int

const (
	startAction lifecycleAction = iota
	stopAction
	restartAction
	removeAction
)

func startCmdRunE(cmd *cobra.Command, args []string) error {
	return runLifecycle(cmd, args, startAction)
}

func stopCmdRunE(cmd *cobra.Command, args []string) error {
	return runLifecycle(cmd, args, stopAction)
}

func restartCmdRunE(cmd *cobra.Command, args []string) error {
	return runLifecycle(cmd, args, restartAction)
}

func runLifecycle(cmd *cobra.Command, args []string, action lifecycleAction) error {
	timeout := defaultShutdownTimeout
	if cmd != nil && action != startAction {
		var err error
		timeout, err = cmd.Flags().GetInt("timeout")
		if err != nil {
			return err
		}
		if timeout < 0 {
			return fmt.Errorf("--timeout must be non-negative")
		}
	}
	compose, err := loadProjectCompose()
	if err != nil {
		return err
	}
	services, err := selectedServices(compose, args)
	if err != nil {
		return err
	}
	lock, err := lockDeployments()
	if err != nil {
		return err
	}
	defer lock.Close()
	backend, err := newBackend()
	if err != nil {
		return err
	}
	// Only explicit removal can clear the mapping of a missing guest.
	if action == removeAction {
		return removeServices(backend, services, timeout)
	}
	inventory, err := loadInventory(services)
	if err != nil {
		return err
	}
	targets, err := inventory.targets(backend, services)
	if err != nil {
		return err
	}
	for i, target := range targets {
		if action != stopAction {
			if err := checkDisks(backend, inventory.state.services[services[i]], false); err != nil {
				return err
			}
		}
		if err := validateLifecycleState(services[i], target); err != nil {
			return err
		}
	}
	for i, target := range targets {
		name := services[i]
		if action == stopAction || action == restartAction {
			if err := stopTarget(backend, name, target, timeout); err != nil {
				return err
			}
		}
		if action == restartAction || (action == startAction && target.Status == proxmox.StatusStopped) {
			fmt.Printf("Starting container '%s' (VMID %d)...\n", name, target.VMID)
			if err := backend.Start(target.VMID); err != nil {
				return fmt.Errorf("failed to start container '%s': %w", name, err)
			}
		}
	}
	return nil
}

func validateLifecycleState(name string, target proxmox.ContainerInfo) error {
	switch target.Status {
	case proxmox.StatusRunning, proxmox.StatusStopped:
		return nil
	case proxmox.StatusPaused:
		return fmt.Errorf("container '%s' (VMID %d) is paused; unpause it first", name, target.VMID)
	default:
		return fmt.Errorf("container '%s' (VMID %d) has unknown status %q", name, target.VMID, target.Status)
	}
}

func stopTarget(backend proxmox.Backend, name string, target proxmox.ContainerInfo, timeout int) error {
	if target.Status == proxmox.StatusStopped {
		return nil
	}
	fmt.Printf("Shutting down container '%s' (VMID %d)...\n", name, target.VMID)
	if err := backend.Shutdown(target.VMID, timeout); err != nil {
		return fmt.Errorf("failed to stop container '%s': %w", name, err)
	}
	return nil
}
