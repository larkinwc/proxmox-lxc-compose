package main

import (
	"cmp"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"strings"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/common"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/oci"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/validation"

	"github.com/spf13/cobra"
)

func init() {
	cmd := &cobra.Command{
		Use:   "config [service...]",
		Short: "Validate the compose file offline",
		Long: `Check YAML, resource settings and runtime overrides without contacting
Proxmox or pulling images. The entire file must follow the compose schema;
name services to limit validation of their settings. Use doctor for node checks.`,
		Example: `  lxc-compose config -f stack.yml
  lxc-compose config --quiet web`,
		RunE: configCmdRunE,
	}
	cmd.Flags().BoolP("quiet", "q", false, "Only report errors")
	addComposeCommand(cmd)
}

func configCmdRunE(cmd *cobra.Command, args []string) error {
	p, err := currentProject()
	if err != nil {
		return err
	}
	compose, err := loadProjectCompose()
	if err != nil {
		return err
	}
	services, err := selectedServices(compose, args)
	if err != nil {
		return err
	}
	services = compose.DependencyOrder(services)
	for _, name := range services {
		if _, err := validateService(name, compose.Services[name]); err != nil {
			return err
		}
	}
	quiet, _ := cmd.Flags().GetBool("quiet")
	if quiet {
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Configuration valid (offline). Project: %s. Services: %s\n", p.Name, strings.Join(services, ", "))
	return nil
}

var (
	storageID    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)
	linkName     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$`)
	registryPort = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+|\[[0-9A-Fa-f:]+\]):[0-9]+$`)
)

// validateService is shared by config, doctor and the up planner. It checks
// what will actually be sent to pct without resolving templates or node state.
func validateService(name string, svc common.Container) (proxmox.CreateOptions, error) {
	if name == "" || validation.ValidateSearchDomains([]string{name}) != nil {
		return proxmox.CreateOptions{}, fmt.Errorf("invalid service name %q: expected a DNS hostname", name)
	}
	if fields := unsupportedFields(svc); len(fields) != 0 {
		hint := ""
		if len(svc.Volumes) != 0 {
			hint = "; use storage.mounts for guest mounts"
		}
		return proxmox.CreateOptions{}, fmt.Errorf("service %q: unsupported settings: %s; refusing to ignore them%s", name, strings.Join(fields, ", "), hint)
	}
	_, _, err := serviceRuntime(name, svc)
	if err != nil {
		return proxmox.CreateOptions{}, err
	}
	defaults := translateOptions(name)
	opts, err := proxmox.Translate(&svc, defaults)
	if err != nil {
		return proxmox.CreateOptions{}, fmt.Errorf("service %q: %w", name, err)
	}
	if err := validateSettings(&svc, &opts, defaults.DefaultBridge); err != nil {
		return proxmox.CreateOptions{}, fmt.Errorf("service %q: %w", name, err)
	}
	return opts, nil
}

func validateServiceImage(image string) error {
	if strings.ContainsAny(image, " \t\r\n\x00") || strings.HasPrefix(image, "-") {
		return fmt.Errorf("invalid image reference")
	}
	if pool, archive, template := strings.Cut(image, ":vztmpl/"); template {
		if !storageID.MatchString(pool) || archive == "" || archive == "." || archive == ".." || strings.Contains(archive, "/") {
			return fmt.Errorf("invalid image: expected <storage>:vztmpl/<archive>")
		}
		return nil
	}
	// ParseImageReference treats the first colon as a tag separator, even
	// when it belongs to a registry port (registry:5000/team/image).
	if host, rest, ok := strings.Cut(image, "/"); ok && strings.Contains(host, ":") {
		if !registryPort.MatchString(host) {
			return fmt.Errorf("invalid image registry")
		}
		image = rest
	}
	if _, err := oci.ParseImageReference(image); err != nil {
		return fmt.Errorf("invalid OCI image reference")
	}
	return nil
}

func validateSettings(svc *common.Container, opts *proxmox.CreateOptions, bridge string) error {
	if err := validateServiceImage(svc.Image); err != nil {
		return err
	}
	if cpu := svc.CPU; cpu != nil {
		if cpu.Cores != nil && opts.Cores <= 0 {
			return fmt.Errorf("cpu.cores must be positive")
		}
		if cpu.Shares != nil && opts.CPUUnits <= 0 {
			return fmt.Errorf("cpu.shares must be positive")
		}
		if (cpu.Quota == nil) != (cpu.Period == nil) || cpu.Quota != nil && (*cpu.Quota <= 0 || *cpu.Period <= 0) {
			return fmt.Errorf("cpu.quota and cpu.period must be positive and set together")
		}
	}
	if m := svc.Memory; m != nil {
		if m.Limit != "" && opts.MemoryMB <= 0 {
			return fmt.Errorf("memory.limit must be positive in MB")
		}
		if opts.SwapMB < 0 {
			return fmt.Errorf("memory.swap must be non-negative")
		}
	}
	if s := svc.Security; s != nil {
		if err := validation.ValidateSecurityProfile(&validation.SecurityProfile{Isolation: s.Isolation, Privileged: s.Privileged}); err != nil {
			return fmt.Errorf("security: %w", err)
		}
	}
	if !storageID.MatchString(opts.Storage) {
		return fmt.Errorf("invalid storage.pool or PROXMOX_STORAGE")
	}
	if s := svc.Storage; s != nil {
		// Translation rounds even zero up to a 1 GB volume.
		if s.Root != "" {
			if _, err := validation.ValidateStorageSize(s.Root); err != nil {
				return fmt.Errorf("storage.root: %w", err)
			}
		}
		targets := make(map[string]bool, len(s.Mounts))
		for i, mount := range s.Mounts {
			if strings.TrimSpace(mount.Source) == "" || strings.ContainsAny(mount.Source, ",\n\r\x00") {
				return fmt.Errorf("storage.mounts[%d].source must be a path or managed volume without commas", i)
			}
			target := path.Clean(mount.Target)
			if !path.IsAbs(target) || target == "/" || strings.ContainsAny(mount.Target, ",\n\r\x00") {
				return fmt.Errorf("storage.mounts[%d].target must be an absolute path below / without commas", i)
			}
			if targets[target] {
				return fmt.Errorf("duplicate storage.mounts[%d].target", i)
			}
			targets[target] = true
		}
	}
	if err := validateNamedVolumes(svc, opts); err != nil {
		return err
	}
	return validateServiceNetwork(svc.Network, bridge)
}

func validateServiceNetwork(network *common.NetworkConfig, defaultBridge string) error {
	if network == nil {
		network = &common.NetworkConfig{}
	}
	if err := validation.ValidateDNSServers(network.DNS); err != nil {
		return fmt.Errorf("network.dns: %w", err)
	}
	// Match the legacy eth0 fallback and the precedence of interfaces[] in
	// Translate. serviceRuntime already checks IP/gateway syntax and names.
	interfaces := network.Interfaces
	if len(interfaces) == 0 {
		interfaces = []common.NetworkInterface{{
			Type: network.Type, Bridge: network.Bridge, IP: network.IP, Gateway: network.Gateway,
			DHCP: network.DHCP, MTU: network.MTU, MAC: network.MAC,
		}}
	}
	seen := make(map[string]bool, len(interfaces))
	for i, iface := range interfaces {
		name := iface.Interface
		if name == "" {
			name = fmt.Sprintf("eth%d", i)
		}
		if !linkName.MatchString(name) || name == "lo" || seen[name] {
			return fmt.Errorf("network interface %d: invalid or duplicate name %q", i, name)
		}
		seen[name] = true
		if iface.Type != "" && iface.Type != "bridge" && iface.Type != "veth" {
			return fmt.Errorf("network interface %d: type must be bridge or veth", i)
		}
		if !linkName.MatchString(cmp.Or(iface.Bridge, defaultBridge)) {
			return fmt.Errorf("network interface %d: invalid bridge or PROXMOX_BRIDGE", i)
		}
		if iface.DHCP && iface.IP != "" {
			return fmt.Errorf("network interface %d: cannot set both dhcp and ip", i)
		}
		if iface.IP != "" && iface.IP != "manual" {
			if prefix, err := netip.ParsePrefix(iface.IP); err != nil || !prefix.Addr().Is4() {
				return fmt.Errorf("network interface %d: ip must be IPv4/CIDR or manual", i)
			}
		}
		if iface.Gateway != "" {
			if addr, err := netip.ParseAddr(iface.Gateway); err != nil || !addr.Is4() || iface.IP == "" || iface.IP == "manual" {
				return fmt.Errorf("network interface %d: gateway requires a static IPv4 address and an IPv4 gateway", i)
			}
		}
		if err := validation.ValidateMTU(iface.MTU); err != nil {
			return fmt.Errorf("network interface %d: %w", i, err)
		}
		if err := validation.ValidateMAC(iface.MAC); err != nil {
			return fmt.Errorf("network interface %d: %w", i, err)
		}
		if err := validation.ValidateDNSServers(iface.DNS); err != nil {
			return fmt.Errorf("network interface %d: %w", i, err)
		}
	}
	return nil
}

func unsupportedFields(svc common.Container) []string {
	var fields []string
	add := func(field string, present bool) {
		if present {
			fields = append(fields, field)
		}
	}
	add("ports", len(svc.Ports) != 0)
	add("volumes", len(svc.Volumes) != 0)
	add("devices", len(svc.Devices) != 0)
	if s := svc.Security; s != nil {
		add("security.apparmor_profile", s.AppArmorProfile != "")
		add("security.seccomp_profile", s.SeccompProfile != "")
		add("security.selinux_context", s.SELinuxContext != "")
		add("security.capabilities", len(s.Capabilities) != 0)
	}
	if n := svc.Network; n != nil {
		add("network.port_forwards", len(n.PortForwards) != 0)
		add("network.hostname", n.Hostname != "")
		add("network.interface", n.Interface != "")
		if len(n.Interfaces) > 0 {
			add("network.type", n.Type != "")
			add("network.bridge", n.Bridge != "")
			add("network.ip", n.IP != "")
			add("network.gateway", n.Gateway != "")
			add("network.dhcp", n.DHCP)
		}
		if len(n.Interfaces) > 0 || (n.Type == "" && n.Bridge == "" && n.IP == "" && !n.DHCP) {
			add("network.mtu", n.MTU != 0)
			add("network.mac", n.MAC != "")
		}
		for i, iface := range n.Interfaces {
			if iface.Hostname != "" {
				fields = append(fields, fmt.Sprintf("network.interfaces[%d].hostname", i))
			}
			if iface.Bandwidth != nil {
				fields = append(fields, fmt.Sprintf("network.interfaces[%d].bandwidth", i))
			}
			if len(iface.DNS) != 0 && (i != 0 || len(n.DNS) != 0) {
				fields = append(fields, fmt.Sprintf("network.interfaces[%d].dns", i))
			}
		}
	}
	if s := svc.Storage; s != nil {
		add("storage.backend", s.Backend != "")
		add("storage.auto_mount", s.AutoMount)
		for i, mount := range s.Mounts {
			if mount.Type != "" {
				fields = append(fields, fmt.Sprintf("storage.mounts[%d].type", i))
			}
			for _, option := range mount.Options {
				if option != "ro" && option != "readonly" {
					fields = append(fields, fmt.Sprintf("storage.mounts[%d].options other than ro/readonly", i))
					break
				}
			}
		}
	}
	return fields
}
