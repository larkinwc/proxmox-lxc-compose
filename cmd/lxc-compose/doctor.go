package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/common"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/oci"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"

	"github.com/spf13/cobra"
)

func init() {
	addComposeCommand(&cobra.Command{
		Use:   "doctor",
		Short: "Check Proxmox node and service prerequisites without making changes",
		Long: `Check dependencies, cluster readiness, storage, bridges and native templates.
Uses the compose file if present, otherwise checks the node defaults. An explicit
-f file must exist. No containers, images, templates or mappings are changed.`,
		Args: cobra.NoArgs,
		RunE: doctorCmdRunE,
	})
}

type doctor struct {
	ctx      context.Context
	out      io.Writer
	failures int
}

func (d *doctor) report(level, format string, args ...any) {
	if level == "FAIL" {
		d.failures++
	}
	fmt.Fprintf(d.out, level+"  "+format+"\n", args...)
}

// Keep diagnostic commands bounded even if a subprocess inherits their pipes.
// Never include tool output in errors: it may contain environment or auth data.
func (d *doctor) run(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

type doctorNeeds struct {
	rootGiB        map[string]int
	bridges        map[string]bool
	templates      map[string]bool
	templateStores map[string]bool
	tools          map[string]bool
	oci            bool
}

func (d *doctor) requirements(path string, explicit bool) doctorNeeds {
	n := doctorNeeds{
		rootGiB:        make(map[string]int),
		bridges:        make(map[string]bool),
		templates:      make(map[string]bool),
		templateStores: make(map[string]bool),
		tools:          map[string]bool{"pvesm": true, "lxc-info": true, "lxc-freeze": false, "lxc-unfreeze": false},
	}
	compose, err := common.Load(path)
	if err != nil {
		if explicit || !errors.Is(err, os.ErrNotExist) {
			d.report("FAIL", "Cannot load %q; check the path, permissions and YAML with lxc-compose config", path)
			return n
		}
		d.report("PASS", "No compose file found; checking node defaults")
		defaults := translateOptions("")
		n.rootGiB[defaults.DefaultStorage] = defaults.DefaultRootFSGB
		n.bridges[defaults.DefaultBridge] = false
		return n
	}
	d.report("PASS", "Loaded %q (%d services)", path, len(compose.Services))
	for _, name := range slices.Sorted(maps.Keys(compose.Services)) {
		svc := compose.Services[name]
		opts, err := validateService(name, svc)
		if err != nil {
			d.report("FAIL", "Invalid service %q; run lxc-compose config for details", name)
			continue
		}
		n.rootGiB[opts.Storage] += opts.RootFSSize
		for _, volume := range svc.NamedVolumes {
			n.rootGiB[volumeStorage(volume, opts)] += volume.SizeGB
		}
		var bridges []string
		for _, network := range opts.Nets {
			if _, rest, ok := strings.Cut(network, ",bridge="); ok {
				bridge, _, _ := strings.Cut(rest, ",")
				bridges = append(bridges, bridge)
				n.bridges[bridge] = false
			}
		}
		image := "OCI image"
		native := isProxmoxVolid(svc.Image)
		if native {
			image = fmt.Sprintf("template %q", svc.Image)
		}
		d.report("PASS", "Service %q: valid config (%s, %d GiB on %q, bridges: %s)", name, image, opts.RootFSSize, opts.Storage, strings.Join(bridges, ", "))
		if native {
			pool, _, _ := strings.Cut(svc.Image, ":")
			n.templateStores[pool] = true
			n.templates[svc.Image] = true
			if svc.Command == nil && svc.Entrypoint == nil && len(svc.Env) == 0 && len(svc.Environment) == 0 {
				continue
			}
			switch {
			case strings.HasSuffix(svc.Image, ".xz"):
				n.tools["xz"] = true
			case strings.HasSuffix(svc.Image, ".zst"), strings.HasSuffix(svc.Image, ".zstd"):
				n.tools["zstd"] = true
			}
		} else {
			n.oci = true
		}
		// Both converted images and derived native templates go into local:vztmpl.
		n.templateStores["local"] = true
		n.tools["tar"], n.tools["gzip"] = true, true
	}
	return n
}

func (d *doctor) dependencies(n doctorNeeds) {
	if os.Geteuid() != 0 {
		d.report("WARN", "Run as root on the Proxmox node for full access")
	}
	if _, err := d.run("pct", "list"); err != nil {
		d.report("FAIL", "pct list: %v; check Proxmox installation and permissions", err)
	} else {
		d.report("PASS", "pct list: local container inventory accessible")
	}
	for _, tool := range slices.Sorted(maps.Keys(n.tools)) {
		if _, err := exec.LookPath(tool); err == nil {
			d.report("PASS", "Dependency %s found", tool)
		} else if n.tools[tool] {
			d.report("FAIL", "Missing dependency %s; install it or correct PATH", tool)
		} else {
			d.report("WARN", "Install %s for pause/unpause support", tool)
		}
	}
	engine, err := oci.ResolveEngine()
	switch {
	case err != nil && n.oci:
		d.report("FAIL", "OCI engine unavailable; install Docker or Podman and check LXC_COMPOSE_OCI_ENGINE")
	case err != nil:
		d.report("WARN", "No usable OCI engine; Docker or Podman is optional for native templates")
	case !n.oci:
		d.report("PASS", "Optional OCI engine %s found", engine)
	default:
		if _, err := d.run(engine, "info"); err != nil {
			d.report("FAIL", "OCI engine: %s info failed (%v); check engine availability and permissions", engine, err)
		} else {
			d.report("PASS", "OCI engine %s accessible", engine)
		}
	}
}

func (d *doctor) cluster() string {
	out, err := d.run("pvesh", "get", "/cluster/resources", "--type", "vm", "--output-format", "json")
	if err != nil {
		d.report("FAIL", "Cluster VMID inventory: %v; check pvesh get /cluster/resources --type vm", err)
	} else if guests, err := proxmox.ParseClusterGuests(out); err != nil {
		d.report("FAIL", "Invalid cluster VMID inventory; check pvesh get /cluster/resources --type vm for missing or duplicate IDs")
	} else {
		d.report("PASS", "Cluster VMID inventory: %d guests", len(guests))
	}

	var status []struct {
		Type, Name             string
		Local, Online, Quorate int
	}
	out, err = d.run("pvesh", "get", "/cluster/status", "--output-format", "json")
	if err != nil || json.Unmarshal(out, &status) != nil {
		d.report("FAIL", "Cannot read cluster status; check pvesh get /cluster/status and pve-cluster")
		return ""
	}
	var local string
	clustered := false
	for _, entry := range status {
		switch {
		case entry.Type == "cluster":
			clustered = true
			if entry.Quorate != 1 {
				d.report("FAIL", "Cluster lacks quorum; inspect pvecm status and corosync connectivity")
			} else {
				d.report("PASS", "Cluster has quorum")
			}
		case entry.Type == "node" && entry.Local == 1:
			local = entry.Name
			if entry.Online != 1 {
				d.report("FAIL", "Local node offline; check pve-cluster and /etc/pve")
			}
		}
	}
	switch {
	case local == "":
		d.report("FAIL", "No local node in cluster status; check pve-cluster and hostname resolution")
	case !clustered && len(status) > 1:
		d.report("FAIL", "Cannot verify quorum for multiple nodes; check pvecm status")
	case !clustered && status[0].Online == 1:
		d.report("PASS", "Standalone Proxmox node %q online", local)
	}
	return local
}

func (d *doctor) storage(node string, n doctorNeeds) {
	// Read cached cluster statistics: probing each storage backend directly can
	// activate or mount a datastore. Only this node's enabled stores count.
	type pool struct {
		Node, Storage, Status, Content string
		Disk, MaxDisk                  float64
	}
	var pools []pool
	out, err := d.run("pvesh", "get", "/cluster/resources", "--type", "storage", "--output-format", "json")
	if node == "" || err != nil || json.Unmarshal(out, &pools) != nil || pools == nil {
		d.report("FAIL", "Cannot verify local storage; check cluster status and pvesh get /cluster/resources --type storage")
		return
	}
	local := make(map[string]pool)
	for _, p := range pools {
		if p.Node == node {
			local[p.Storage] = p
		}
	}
	check := func(name, content string, gib int) {
		p, found := local[name]
		switch {
		case !found || p.Status != "available":
			d.report("FAIL", "Storage %q unavailable for %s; check node access, enabled state and pvestatd", name, content)
		case !slices.Contains(strings.Split(p.Content, ","), content):
			d.report("FAIL", "Storage %q does not allow %s; enable this content type or change storage", name, content)
		case p.MaxDisk > 0 && gib > 0 && (p.MaxDisk-p.Disk)/(1<<30) < float64(gib):
			d.report("WARN", "Storage %q has less than %d GiB free for requested root filesystems; check capacity before creating", name, gib)
		default:
			d.report("PASS", "Storage %q available for %s", name, content)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(n.rootGiB)) {
		check(name, "rootdir", n.rootGiB[name])
	}
	for _, name := range slices.Sorted(maps.Keys(n.templateStores)) {
		check(name, "vztmpl", 0)
	}
}

func (d *doctor) network(bridges map[string]bool) {
	var networks []struct {
		Iface  string
		Active json.Number // pvesh mixes 1 and "1" even within a single node.
	}
	out, err := d.run("pvesh", "get", "/nodes/localhost/network", "--type", "any_bridge", "--output-format", "json")
	if err != nil || json.Unmarshal(out, &networks) != nil || networks == nil {
		d.report("FAIL", "Cannot inspect networking; check pvesh get /nodes/localhost/network --type any_bridge")
		return
	}
	for _, network := range networks {
		if _, requested := bridges[network.Iface]; requested {
			bridges[network.Iface] = network.Active == "1"
		}
	}
	for _, name := range slices.Sorted(maps.Keys(bridges)) {
		if bridges[name] {
			d.report("PASS", "Network bridge %q active", name)
		} else {
			d.report("FAIL", "Network bridge %q missing or inactive; check node networking, network.bridge or PROXMOX_BRIDGE", name)
		}
	}
}

func doctorCmdRunE(cmd *cobra.Command, _ []string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
	defer cancel()
	d := doctor{ctx: ctx, out: cmd.OutOrStdout()}
	path, err := resolveConfigFile()
	if err != nil {
		return err
	}
	n := d.requirements(path, configFile != "" || os.Getenv("COMPOSE_FILE") != "" || cmd.Flags().Changed("file"))
	d.dependencies(n)
	node := d.cluster()
	if len(n.rootGiB) > 0 {
		d.storage(node, n)
		d.network(n.bridges)
	}
	for _, volid := range slices.Sorted(maps.Keys(n.templates)) {
		out, err := d.run("pvesm", "path", volid)
		if err != nil || validateTemplatePath(volid, out) != nil {
			d.report("FAIL", "Template %q unavailable; check pvesm path and archive permissions", volid)
		} else {
			d.report("PASS", "Template %q readable", volid)
		}
	}
	if d.failures != 0 {
		return fmt.Errorf("doctor: %d checks failed", d.failures)
	}
	return nil
}
