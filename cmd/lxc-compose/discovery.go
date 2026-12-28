package main

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

type discoveryInspector interface {
	IPAddresses(int) []string
}

var discoveryLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9_-]{0,61}[a-zA-Z0-9])?$`)

func validateDiscoveryNames(names []string) error {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		key := strings.ToLower(name)
		if len(name) > 253 || strings.Trim(key, "0123456789.") == "" || key == "localhost" || strings.HasSuffix(key, ".localhost") {
			return fmt.Errorf("unsafe discovery name %q", name)
		}
		for _, label := range strings.Split(name, ".") {
			if !discoveryLabel.MatchString(label) {
				return fmt.Errorf("unsafe discovery name %q", name)
			}
		}
		if seen[key] {
			return fmt.Errorf("duplicate discovery name %q (case insensitive)", name)
		}
		seen[key] = true
	}
	return nil
}

func discoveryAddress(ctx context.Context, inspector discoveryInspector, id int) (netip.Addr, error) {
	for {
		if err := ctx.Err(); err != nil {
			return netip.Addr{}, err
		}
		var ipv6 netip.Addr
		for _, raw := range inspector.IPAddresses(id) {
			ip, err := netip.ParseAddr(raw)
			if err != nil || ip.Zone() != "" || !ip.IsGlobalUnicast() {
				continue
			}
			if ip = ip.Unmap(); ip.Is4() {
				return ip, nil
			}
			if !ipv6.IsValid() {
				ipv6 = ip
			}
		}
		if ipv6.IsValid() {
			return ipv6, nil
		}
		select {
		case <-ctx.Done():
			return netip.Addr{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func discoverServices(ctx context.Context, backend proxmox.Backend, names []string, ids map[string]int) error {
	if len(names) == 0 {
		return nil
	}
	if err := validateDiscoveryNames(names); err != nil {
		return err
	}
	inspector, ok := backend.(discoveryInspector)
	if !ok {
		return fmt.Errorf("--discover requires backend IP address support")
	}
	verify := func() error {
		targets, err := resolveTargets(backend, names)
		if err != nil {
			return err
		}
		for i, target := range targets {
			name := names[i]
			if target.VMID != ids[name] || target.Status != proxmox.StatusRunning {
				return fmt.Errorf("discovery requires service %q running at VMID %d; found %s at VMID %d", name, ids[name], target.Status, target.VMID)
			}
		}
		return nil
	}
	if err := verify(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var entries strings.Builder
	owners := make(map[netip.Addr]string, len(names))
	for _, name := range names {
		ip, err := discoveryAddress(ctx, inspector, ids[name])
		if err != nil {
			return fmt.Errorf("no usable IP available for %q (VMID %d): %w", name, ids[name], err)
		}
		if prior, exists := owners[ip]; exists {
			return fmt.Errorf("services %q and %q share discovery address %s", prior, name, ip)
		}
		owners[ip] = name
		fmt.Fprintf(&entries, "%s\t%s\n", ip, name)
	}
	// DHCP may have taken several seconds. Recheck ownership before writing.
	if err := verify(); err != nil {
		return err
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		var stderr strings.Builder
		argv := []string{"/bin/sh", "-c", discoveryScript, "lxc-compose", "/etc/hosts", name}
		if err := backend.Exec(ctx, ids[name], argv, strings.NewReader(entries.String()), io.Discard, &stderr); err != nil {
			return fmt.Errorf("update /etc/hosts in %q (VMID %d): %w: %s", name, ids[name], err, strings.TrimSpace(stderr.String()))
		}
	}
	return nil
}

// Stage the entire file in the guest before touching the original. Write in
// place for bind-mounted hosts files. Proxmox may already manage the guest's
// own hostname; preserve it, but never shadow an unmanaged peer alias.
const discoveryScript = `set -eu
hosts=$1
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
LC_ALL=C awk -v self="$2" '
BEGIN { begin = "# BEGIN lxc-compose"; finish = "# END lxc-compose" }
function fail(reason) { print reason > "/dev/stderr"; failed = 1; exit 1 }
FILENAME == "-" { names[++n] = tolower($2); lines[n] = $0; wanted[names[n]] = 1; next }
$0 == begin { if (inside || done) fail("duplicate hosts block"); inside = 1; next }
$0 == finish { if (!inside) fail("unexpected hosts block end"); inside = 0; done = 1; next }
inside { next }
{
    print
    sub(/#.*/, "")
    for (i = 2; i <= NF; i++) {
        alias = tolower($i)
        sub(/\.$/, "", alias)
        if (alias in wanted) {
            if (alias != tolower(self)) fail("existing hosts alias: " alias)
            delete wanted[alias]
        }
    }
}
END {
    if (failed) exit 1
    if (inside) fail("unterminated hosts block")
    print begin
    for (i = 1; i <= n; i++) if (names[i] in wanted) print lines[i]
    print finish
}' - "$hosts" > "$tmp"
cat "$tmp" > "$hosts"`
