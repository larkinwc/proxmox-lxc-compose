package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/oci"

	"github.com/spf13/cobra"
)

func init() {
	var outputPath string
	var convertCmd = &cobra.Command{
		Use:   "convert IMAGE",
		Short: "Convert an OCI image to an LXC template with Docker or Podman",
		Long: `Pull and convert an OCI image using Docker or, if unavailable, Podman.
Set LXC_COMPOSE_OCI_ENGINE=docker or podman to select the engine explicitly.`,
		Example: `  lxc-compose convert nginx:alpine -o templates/nginx.tar.gz
  LXC_COMPOSE_OCI_ENGINE=podman lxc-compose convert alpine:latest`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			imageName := args[0]
			if outputPath == "" {
				outputPath = filepath.Join("templates", fmt.Sprintf("%s.tar.gz", imageName))
			}

			fmt.Printf("Converting image '%s' to LXC template at '%s'...\n", imageName, outputPath)
			result, err := oci.ConvertOCIToLXC(imageName, outputPath, oci.RuntimeOverrides{})
			if err != nil {
				return fmt.Errorf("failed to convert image: %w", err)
			}
			fmt.Printf("Conversion complete: %s\n", result.OutputPath)
			fmt.Printf("  distro: %s, log symlinks fixed: %d\n",
				result.PostProcess.Distro, result.PostProcess.LogLinksFixed)
			if result.InitWrapperPath != "" {
				fmt.Printf("  init command: %s (runs: %s)\n",
					result.InitWrapperPath,
					strings.Join(append(append([]string{}, result.Runtime.Entrypoint...), result.Runtime.Command...), " "))
			}
			return nil
		},
	}

	convertCmd.Flags().StringVarP(&outputPath, "output", "o", "", "Output path for the LXC template")
	rootCmd.AddCommand(convertCmd)
}
