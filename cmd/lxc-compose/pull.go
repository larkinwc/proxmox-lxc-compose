package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func init() {
	cmd := &cobra.Command{
		Use:   "pull [service...]",
		Short: "Refresh OCI templates for all or selected services",
		Long: `Pull each distinct OCI image and rebuild the base template used by up.
Native Proxmox templates are skipped. Existing containers are not changed;
applying a refreshed image to one requires up --recreate, which deletes its managed disks.`,
		Example: `  lxc-compose pull
  lxc-compose pull -f stack.yml web worker`,
		RunE: pullCmdRunE,
	}
	addComposeCommand(cmd)
}

func pullCmdRunE(cmd *cobra.Command, args []string) error {
	compose, err := loadProjectCompose()
	if err != nil {
		return err
	}
	services, err := selectedServices(compose, args)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	seen := make(map[string]bool)
	pulls := services[:0]
	for _, name := range services {
		svc := compose.Services[name]
		if _, err := validateService(name, svc); err != nil {
			return err
		}
		if isProxmoxVolid(svc.Image) {
			fmt.Fprintf(out, "Skipping service %q: %s is a native Proxmox template.\n", name, svc.Image)
			continue
		}
		if !seen[svc.Image] {
			seen[svc.Image] = true
			pulls = append(pulls, name)
		}
	}
	if len(pulls) == 0 {
		return nil
	}

	lock, err := lockDeployments()
	if err != nil {
		return err
	}
	defer lock.Close()
	for _, name := range pulls {
		if _, err := prepareOCIBase(out, name, compose.Services[name].Image, true); err != nil {
			return err
		}
	}
	fmt.Fprintln(out, "Templates refreshed. Existing containers are unchanged. To apply an image, use up --recreate SERVICE (deletes managed disks).")
	return nil
}
