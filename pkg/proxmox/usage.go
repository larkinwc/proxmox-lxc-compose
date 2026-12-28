package proxmox

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
)

// ResourceUsage holds the CPU fraction and byte counts reported by Proxmox.
// Missing measurements are distinct from measured zeroes.
type ResourceUsage struct {
	CPU       *float64 `json:"cpu"`
	Memory    *int64   `json:"mem"`
	MaxMemory *int64   `json:"maxmem"`
	Disk      *int64   `json:"disk"`
	MaxDisk   *int64   `json:"maxdisk"`
}

// LocalUsage reads a single node-wide snapshot, not one API request per CT.
func (b *PCTBackend) LocalUsage() (map[int]ResourceUsage, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	node, _, _ := strings.Cut(host, ".")
	out, err := execCommand("pvesh", "get", "/nodes/"+node+"/lxc", "--output-format", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("pvesh get /nodes/%s/lxc: %w", node, err)
	}
	var rows []struct {
		VMID json.Number `json:"vmid"`
		ResourceUsage
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("invalid pvesh resource data: %w", err)
	}
	usage := make(map[int]ResourceUsage, len(rows))
	for _, row := range rows {
		id, err := strconv.Atoi(row.VMID.String())
		if err == nil && id > 0 {
			usage[id] = row.ResourceUsage
		}
	}
	return usage, nil
}

// IPAddresses queries LXC on the host, including for frozen guests. No tools
// or running processes inside the guest are needed.
func (b *PCTBackend) IPAddresses(vmid int) []string {
	out, err := execCommand("lxc-info", "-n", strconv.Itoa(vmid), "-iH").Output()
	if err != nil {
		return nil
	}
	var addresses []string
	for _, field := range strings.Fields(string(out)) {
		ip, err := netip.ParseAddr(field)
		if err != nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
			continue
		}
		if !slices.Contains(addresses, field) {
			addresses = append(addresses, field)
		}
	}
	return addresses
}
