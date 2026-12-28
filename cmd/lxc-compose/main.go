package main

import (
	"fmt"
	"os"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/logging"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var (
	cfgFile     string
	debugMode   bool
	development bool
)

// Build information injected at release time via -ldflags. Defaults are used
// for `go install` / source builds where these are not set.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func init() {
	cobra.OnInitialize(initConfig)
	composeFlags(rootCmd)

	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is $HOME/.lxc-compose.yaml)")
	rootCmd.PersistentFlags().BoolVar(&debugMode, "debug", false, "enable debug logging")
	rootCmd.PersistentFlags().BoolVar(&development, "dev", false, "enable development mode")
}

func initConfig() {
	// Initialize logging first
	logLevel := "info"
	if debugMode {
		logLevel = "debug"
	}

	if err := logging.Init(logging.Config{
		Level:       logLevel,
		Development: development,
	}); err != nil {
		fmt.Printf("Error initializing logger: %v\n", err)
		os.Exit(1)
	}

	// Load configuration file if specified
	if cfgFile != "" {
		viper.SetConfigFile(cfgFile)
	} else {
		home, err := os.UserHomeDir()
		cobra.CheckErr(err)

		viper.AddConfigPath(home)
		viper.SetConfigType("yaml")
		viper.SetConfigName(".lxc-compose")
	}

	if err := viper.ReadInConfig(); err == nil {
		logging.Info("Using config file", "path", viper.ConfigFileUsed())
	}
}

var rootCmd = &cobra.Command{
	Use:   "lxc-compose",
	Short: "Manage Proxmox LXC containers from a Compose file",
	Long: `Manage LXC services on this Proxmox node. Discover lxc-compose, compose,
or docker-compose YAML in this directory or a parent, or select a file with -f.
Run 'lxc-compose config' offline, then 'lxc-compose doctor' on the node.
Preview changes with 'lxc-compose up --dry-run'. Projects default to the
compose file path. Use -p NAME to share a project across paths, or -p legacy
to access mappings from before project support.

OCI images use Docker or Podman. Set LXC_COMPOSE_OCI_ENGINE to docker or
podman to select one explicitly (default: auto, Docker first).`,
	Version:          version,
	SilenceUsage:     true,
	TraverseChildren: true,
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		if exit, ok := err.(*guestExit); ok {
			os.Exit(exit.ExitCode())
		}
		os.Exit(1)
	}
}
