package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/validation"
	"github.com/spf13/cobra"
)

func init() {
	addComposeCommand(psCommand())
}

func psCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ps [SERVICE...]",
		Short: "List local containers for this project, including stopped services",
		RunE:  psCmdRunE,
	}
	cmd.Flags().BoolP("all", "a", false, "Show all projects and unmanaged containers on this node")
	return cmd
}

// Resource probes are optional: only the backend inventory determines which
// containers exist and whether they are running, stopped or frozen.
type psInspector interface {
	LocalUsage() (map[int]proxmox.ResourceUsage, error)
	IPAddresses(vmid int) []string
}

type psOwner struct {
	project string
	service string
}

func psOwners(w io.Writer, projects []project, all bool, containers []proxmox.ContainerInfo) (map[int]psOwner, error) {
	local := make(map[int]proxmox.ContainerInfo, len(containers))
	for _, c := range containers {
		local[c.VMID] = c
	}
	owners := make(map[int]psOwner)
	for _, p := range projects {
		store, state, err := p.load()
		if err != nil {
			if !all {
				return nil, fmt.Errorf("cannot load project %q: %w", p.Name, err)
			}
			fmt.Fprintf(w, "warning: cannot load project %q: %v\n", p.Name, err)
			continue
		}
		mappings := store.All()
		for name, id := range mappings {
			c, ok := local[id]
			if !ok {
				continue // A reserved VMID need not have a local container.
			}
			record, recorded := state.services[name]
			if err := validateMappedContainer(name, id, c, record, recorded, mappings); err != nil {
				fmt.Fprintf(w, "warning: VMID %d does not match project %q service %q; ignoring mapping\n", id, p.Name, name)
				continue
			}
			if _, exists := owners[id]; exists {
				fmt.Fprintf(w, "warning: VMID %d belongs to multiple projects; ignoring mappings\n", id)
				owners[id] = psOwner{}
				continue
			}
			owners[id] = psOwner{project: p.Name, service: name}
		}
	}
	return owners, nil
}

func psCmdRunE(cmd *cobra.Command, args []string) error {
	all, _ := cmd.Flags().GetBool("all")
	var projects []project
	if all {
		var err error
		projects, err = allProjects()
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot list projects: %v\n", err)
		}
	} else {
		p, err := currentProject()
		if err != nil {
			return err
		}
		projects = []project{p}
	}
	backend, err := newBackend()
	if err != nil {
		return err
	}
	containers, err := backend.List()
	if err != nil {
		return fmt.Errorf("failed to list containers: %w", err)
	}
	owners, err := psOwners(cmd.ErrOrStderr(), projects, all, containers)
	if err != nil {
		return err
	}

	inspector, _ := backend.(psInspector)
	var usage map[int]proxmox.ResourceUsage
	var table *tabwriter.Writer
	for _, c := range containers {
		owner := owners[c.VMID]
		if owner.service == "" {
			if !all {
				continue
			}
			owner = psOwner{project: "-", service: c.Name}
		}
		if len(args) > 0 && !slices.Contains(args, owner.service) {
			continue
		}
		if table == nil {
			table = tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(table, "PROJECT\tNAME\tVMID\tSTATE\tIP ADDRESSES\tCPU\tMEMORY\tDISK")
			if inspector != nil {
				usage, err = inspector.LocalUsage()
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: resource usage unavailable: %v\n", err)
				}
			}
		}
		ips, cpu := "-", "-"
		if inspector != nil && (c.Status == proxmox.StatusRunning || c.Status == proxmox.StatusPaused) {
			if addresses := inspector.IPAddresses(c.VMID); len(addresses) > 0 {
				ips = strings.Join(addresses, ", ")
			}
		}
		u := usage[c.VMID]
		if u.CPU != nil {
			cpu = fmt.Sprintf("%.1f%%", *u.CPU*100)
		}
		fmt.Fprintf(table, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n", owner.project, owner.service, c.VMID, c.Status,
			ips, cpu, psUsage(u.Memory, u.MaxMemory), psUsage(u.Disk, u.MaxDisk))
	}
	if table != nil {
		return table.Flush()
	}
	if all {
		fmt.Fprintln(cmd.OutOrStdout(), "No matching local containers.")
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "No matching local containers for project %q. Use 'lxc-compose ps --all' to list all local containers.\n", projects[0].Name)
	}
	return nil
}

func psUsage(used, limit *int64) string {
	value := "-"
	if used != nil {
		value = validation.FormatBytes(*used)
	}
	if limit != nil && *limit > 0 {
		value += "/" + validation.FormatBytes(*limit)
	}
	return value
}
