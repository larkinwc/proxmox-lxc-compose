package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"

	"github.com/spf13/cobra"
)

func init() {
	var upCmd = &cobra.Command{
		Use:   "up [service...]",
		Short: "Create and start containers",
		Long: `Create and start all services or just the named services in detached mode.
Preview proposed VMIDs and actions with --dry-run. A preview does not reserve
IDs, pull images, prepare templates, or change containers or saved state.
Use LXC_COMPOSE_OCI_ENGINE=podman to prefer Podman over Docker.`,
		Example: `  lxc-compose up --dry-run
  lxc-compose -f stack.yml up -d web
  lxc-compose up --dry-run --recreate web`,
		RunE: upCmdRunE,
	}

	upCmd.Flags().BoolP("detach", "d", true, "Run in the background (the default); use logs -f to follow output")
	upCmd.Flags().Bool("force-convert", false, "Re-convert OCI images even if a cached template exists")
	upCmd.Flags().Bool("pull", false, "Pull and re-convert OCI images, refreshing the cached template")
	upCmd.Flags().Bool("recreate", false, "Replace guests and disposable disks at the same VMIDs, retaining named volumes")
	upCmd.Flags().Bool("dry-run", false, "Preview actions and VMIDs without making changes")
	upCmd.Flags().Bool("wait", false, "Wait for running guests and successful configured health checks")
	upCmd.Flags().Int("wait-timeout", 120, "Maximum seconds for readiness and discovery after template preparation")
	upCmd.Flags().Bool("discover", false, "Update guest /etc/hosts with selected service names and addresses")
	addComposeCommand(upCmd)
}

func upCmdRunE(cmd *cobra.Command, args []string) error {
	compose, err := loadProjectCompose()
	if err != nil {
		return err
	}

	services, err := selectedServices(compose, args)
	if err != nil {
		return err
	}
	forceConvert, recreate, dryRun := false, false, false
	wait, discover, timeout := false, false, 120
	ctx := context.Background()
	if cmd != nil {
		if detached, err := cmd.Flags().GetBool("detach"); err == nil && !detached {
			return fmt.Errorf("attached up is not supported; use up -d followed by logs -f")
		}
		force, _ := cmd.Flags().GetBool("force-convert")
		pull, _ := cmd.Flags().GetBool("pull")
		forceConvert = force || pull
		recreate, _ = cmd.Flags().GetBool("recreate")
		dryRun, _ = cmd.Flags().GetBool("dry-run")
		wait, _ = cmd.Flags().GetBool("wait")
		discover, _ = cmd.Flags().GetBool("discover")
		if cmd.Context() != nil {
			ctx = cmd.Context()
		}
		if cmd.Flags().Lookup("wait-timeout") != nil {
			timeout, _ = cmd.Flags().GetInt("wait-timeout")
			if timeout < 1 || timeout > 86400 {
				return fmt.Errorf("--wait-timeout must be between 1 and 86400 seconds")
			}
		}
	}

	explicit := make(map[string]bool, len(services))
	for _, name := range services {
		explicit[name] = true
	}
	services = compose.DependencyOrder(services)
	if discover {
		if err := validateDiscoveryNames(services); err != nil {
			return err
		}
	}
	type servicePlan struct {
		name     string
		vmid     int
		digest   string
		fields   map[string]string
		opts     proxmox.CreateOptions
		template preparedTemplate
		exists   bool
		replace  bool
		status   proxmox.Status
	}
	// Refuse unsafe or unsupported settings before touching state or the node.
	plans := make([]servicePlan, len(services))
	for i, name := range services {
		svc := compose.Services[name]
		opts, err := validateService(name, svc)
		if err != nil {
			return err
		}
		digest, fields, err := desiredConfigDigest(svc, opts)
		if err != nil {
			return fmt.Errorf("failed to fingerprint config for '%s': %w", name, err)
		}
		plans[i] = servicePlan{name: name, digest: digest, fields: fields, opts: opts, replace: recreate && explicit[name]}
	}

	if !dryRun {
		lock, err := lockDeployments()
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	inventory, err := loadInventory(services)
	if err != nil {
		return err
	}
	store, state, mappings := inventory.store, inventory.state, inventory.mappings
	backend, err := newBackend()
	if err != nil {
		return err
	}
	infos, err := backend.List()
	if err != nil {
		return fmt.Errorf("failed to list containers: %w", err)
	}
	guests, err := backend.ClusterGuests()
	if err != nil {
		return fmt.Errorf("cannot verify cluster VMIDs: %w", err)
	}
	existing := make(map[int]proxmox.ContainerInfo, len(infos))
	inUse := inventory.reserved
	for id := range guests {
		inUse = append(inUse, id)
	}
	for _, info := range infos {
		existing[info.VMID] = info
		if _, known := guests[info.VMID]; !known {
			inUse = append(inUse, info.VMID)
		}
	}

	for i := range plans {
		plan := &plans[i]
		name := plan.name
		vmid, mapped := mappings[name]
		info, exists := existing[vmid]
		exists = mapped && exists
		record, recorded := state.services[name]
		if guest, taken := guests[vmid]; mapped && taken && (!exists || guest.Type != "lxc") {
			return fmt.Errorf("service '%s' maps to VMID %d owned by %s on node %q, not a local container; check the mapping before retrying", name, vmid, guest.Type, guest.Node)
		}
		if exists {
			if err := validateMappedContainer(name, vmid, info, record, recorded, mappings); err != nil {
				return err
			}
			if forceConvert && explicit[name] && !plan.replace {
				return fmt.Errorf("service '%s' already exists; --pull/--force-convert requires --recreate", name)
			}
		}
		if exists && info.Status == proxmox.StatusPaused && (wait || discover || !explicit[name]) {
			return fmt.Errorf("service %q is paused; unpause before waiting or starting dependents", name)
		}
		if exists && plan.replace && len(record.Disks) > 0 {
			if err := validateLifecycleState(name, info); err != nil {
				return err
			}
		}
		if err := state.planVolumes(backend, name, vmid, exists, compose.Services[name].NamedVolumes, plan.opts); err != nil {
			return err
		}
		if mapped && !plan.replace && !record.Retained {
			if !recorded || record.Digest == "" {
				return fmt.Errorf("service '%s' has a legacy VMID mapping without desired state; use --recreate", name)
			}
			if record.VMID != vmid {
				return fmt.Errorf("service '%s' VMID mapping differs from recorded deployment; refusing to modify container", name)
			}
			if record.Digest != plan.digest {
				difference := "field-level differences unavailable in legacy deployment state"
				if len(record.Fields) > 0 {
					difference = "changed fields: " + strings.Join(changedDesiredFields(record.Fields, plan.fields), ", ")
				}
				return fmt.Errorf("desired configuration for service '%s' changed (%s); preview with up --dry-run --recreate before replacing managed disks", name, difference)
			}
		}
		if exists && info.Status != proxmox.StatusRunning && info.Status != proxmox.StatusStopped && info.Status != proxmox.StatusPaused {
			return fmt.Errorf("container '%s' (VMID %d) has unknown status %q; refusing to modify it", name, vmid, info.Status)
		}
		if dryRun && !mapped {
			vmid = store.NextFree(inUse)
			inUse = append(inUse, vmid)
		}
		plan.vmid, plan.exists, plan.status = vmid, exists, info.Status
	}
	if dryRun {
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Project: %s\n", inventory.Name)
		fmt.Fprintln(out, "Dry run: VMIDs are not reserved. Images and templates have not been checked.")
		w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "SERVICE\tVMID\tACTION")
		for _, plan := range plans {
			action := "create and start"
			switch {
			case !plan.exists:
			case plan.replace:
				action = "recreate (deletes managed disks)"
				if len(state.services[plan.name].Disks) > 0 {
					action = "recreate (deletes rootfs and disposable disks)"
				}
				record := state.services[plan.name]
				if len(record.Fields) > 0 && record.Digest != plan.digest {
					action += "; changed: " + strings.Join(changedDesiredFields(record.Fields, plan.fields), ", ")
				}
			case plan.status == proxmox.StatusStopped:
				action = "start"
			case plan.status == proxmox.StatusPaused:
				action = "leave paused"
			default:
				action = "unchanged (running)"
			}
			if !explicit[plan.name] {
				action += "; dependency"
			}
			if wait {
				action += "; wait for readiness"
			}
			if discover {
				action += "; update guest hosts"
			}
			for _, v := range compose.Services[plan.name].NamedVolumes {
				operation := "allocate"
				if _, ok := state.services[plan.name].Disks[v.Name]; ok {
					operation = "retain"
				}
				action += fmt.Sprintf("; %s %s (%d GiB on %s)", operation, v.Name, v.SizeGB, volumeStorage(v, plan.opts))
			}
			fmt.Fprintf(w, "%s\t%d\t%s\n", plan.name, plan.vmid, action)
		}
		return w.Flush()
	}
	// Template resolution and translation must succeed before recreation can
	// stop or destroy an existing service, including multi-service requests.
	for i := range plans {
		plan := &plans[i]
		if plan.exists && !plan.replace {
			continue
		}
		svc := compose.Services[plan.name]
		tmpl, err := prepareServiceTemplate(plan.name, svc, forceConvert && explicit[plan.name])
		if err != nil {
			return err
		}
		if tmpl.OSTemplate == "" {
			return fmt.Errorf("service '%s' has no usable template; refusing to provision or recreate", plan.name)
		}
		if err := templateReadinessFn(tmpl.OSTemplate); err != nil {
			return fmt.Errorf("template for service '%s' is not ready: %w", plan.name, err)
		}
		plan.opts.OSTemplate, plan.template = tmpl.OSTemplate, tmpl
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	ids := make(map[string]int, len(plans))
	for index, plan := range plans {
		name, vmid := plan.name, plan.vmid
		deps := compose.Services[name].DependsOn
		// Publish the started prefix only when a health gate needs it.
		// Otherwise write the complete service list once at the end.
		if discover {
			for _, condition := range deps {
				if condition == "service_healthy" {
					if err := discoverServices(ctx, backend, services[:index], ids); err != nil {
						return err
					}
					break
				}
			}
		}
		for _, dep := range slices.Sorted(maps.Keys(deps)) {
			check := compose.Services[dep].Healthcheck
			if deps[dep] != "service_healthy" {
				check = nil
			}
			if err := waitReady(ctx, backend, dep, ids[dep], check); err != nil {
				return fmt.Errorf("dependency of %q: %w", name, err)
			}
		}
		if plan.exists && !plan.replace {
			switch plan.status {
			case proxmox.StatusRunning:
				fmt.Printf("Container '%s' (VMID %d) is already running; unchanged.\n", name, vmid)
			case proxmox.StatusPaused:
				fmt.Printf("Container '%s' (VMID %d) is paused; leaving paused. Use unpause to resume.\n", name, vmid)
			case proxmox.StatusStopped:
				fmt.Printf("Starting container '%s' (VMID %d)...\n", name, vmid)
				if err := backend.Start(vmid); err != nil {
					return fmt.Errorf("failed to start container '%s': %w", name, err)
				}
			}
			ids[name] = vmid
			continue
		}
		vmid, err = store.Assign(name, inUse)
		if err != nil {
			return fmt.Errorf("failed to allocate VMID for '%s': %w", name, err)
		}
		missing := true
		if plan.exists {
			// Recheck ownership immediately before the destructive boundary.
			current, err := backend.List()
			if err != nil {
				return fmt.Errorf("failed to verify container '%s': %w", name, err)
			}
			for _, info := range current {
				if info.VMID == vmid {
					record, recorded := state.services[name]
					if err := validateMappedContainer(name, vmid, info, record, recorded, mappings); err != nil {
						return err
					}
					missing = false
					if len(record.Disks) > 0 {
						if err := validateLifecycleState(name, info); err != nil {
							return err
						}
						if err := stopTarget(backend, name, info, defaultShutdownTimeout); err != nil {
							return err
						}
						if err := state.retainDisks(backend, name); err != nil {
							return err
						}
					} else if info.Status != proxmox.StatusStopped {
						if err := backend.Stop(vmid); err != nil {
							return fmt.Errorf("failed to stop container '%s' for recreation: %w", name, err)
						}
					}
					if err := backend.Destroy(vmid); err != nil {
						return fmt.Errorf("failed to destroy container '%s' for recreation: %w", name, err)
					}
					break
				}
			}
		}
		if _, mapped := mappings[name]; mapped && missing {
			// A local absence can mean migration, not deletion. Template preparation
			// may have taken minutes; keep the last good record until we know.
			current, err := backend.ClusterGuests()
			if err != nil {
				return fmt.Errorf("cannot recheck VMID %d for '%s': %w", vmid, name, err)
			}
			if guest, taken := current[vmid]; taken {
				return fmt.Errorf("service '%s' VMID %d is now owned by %s on node %q; refusing to provision", name, vmid, guest.Type, guest.Node)
			}
		}
		// An interrupted provisioning attempt must not inherit a successful
		// digest from the container it replaced.
		if record, recorded := state.services[name]; recorded && len(record.Disks) == 0 {
			if err := state.remove(name); err != nil {
				return fmt.Errorf("failed to clear deployment state for '%s': %w", name, err)
			}
		}
		fmt.Printf("Creating container '%s' (VMID %d)...\n", name, vmid)
		if err := backend.Create(vmid, plan.opts); err != nil {
			return fmt.Errorf("failed to create container '%s': %w", name, err)
		}
		if volumes := compose.Services[name].NamedVolumes; len(volumes) > 0 {
			if err := state.attachDisks(backend, name, vmid, volumes, plan.opts); err != nil {
				return err
			}
		}
		if plan.template.InitCmd != "" {
			if err := backend.SetInitCommand(vmid, plan.template.InitCmd); err != nil {
				return fmt.Errorf("failed to set init command for '%s': %w", name, err)
			}
		}
		fmt.Printf("Starting container '%s' (VMID %d)...\n", name, vmid)
		if err := backend.Start(vmid); err != nil {
			return fmt.Errorf("failed to start container '%s': %w", name, err)
		}
		record := state.services[name]
		record.VMID, record.Digest, record.Hostname, record.Fields = vmid, plan.digest, plan.opts.Hostname, plan.fields
		state.services[name] = record
		if err := state.save(); err != nil {
			return fmt.Errorf("failed to save deployment state for '%s': %w", name, err)
		}
		ids[name] = vmid
	}
	if discover {
		if err := discoverServices(ctx, backend, services, ids); err != nil {
			return err
		}
	}
	if wait {
		for _, name := range services {
			if err := waitReady(ctx, backend, name, ids[name], compose.Services[name].Healthcheck); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s ready (VMID %d)\n", name, ids[name])
		}
	}
	return nil
}
