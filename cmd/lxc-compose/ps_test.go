package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

type psTestBackend struct {
	*fakeBackend
	usage     map[int]proxmox.ResourceUsage
	usageErr  error
	snapshots int
	ipLookups []int
}

func (b *psTestBackend) LocalUsage() (map[int]proxmox.ResourceUsage, error) {
	b.snapshots++
	return b.usage, b.usageErr
}

func (b *psTestBackend) IPAddresses(id int) []string {
	b.ipLookups = append(b.ipLookups, id)
	return []string{"192.0.2.1", "2001:db8::1"}
}

func setupPS(t *testing.T) *psTestBackend {
	t.Helper()
	fake, cleanup := setupBackendTest(t)
	t.Cleanup(cleanup)
	previous := projectName
	t.Cleanup(func() { projectName = previous })
	projectName = "shop"
	t.Setenv("PROXMOX_VMID_BASE", "100")
	backend := &psTestBackend{fakeBackend: fake}
	proxmoxBackendFactory = func() (proxmox.Backend, error) { return backend, nil }

	store, state, err := namedProject("shop").load()
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []string{"web", "db", "reused", "gone"} {
		if _, err := store.Assign(service, nil); err != nil {
			t.Fatal(err)
		}
	}
	state.services["web"] = deploymentRecord{VMID: 100, Hostname: "frontend"}
	if err := state.save(); err != nil {
		t.Fatal(err)
	}
	legacy, err := namedProject("legacy").store()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Assign("web", []int{100, 101, 102, 103}); err != nil {
		t.Fatal(err)
	}
	fake.names = map[int]string{100: "frontend", 101: "db", 102: "replacement", 104: "web", 105: "unmanaged"}
	fake.status = map[int]proxmox.Status{
		100: proxmox.StatusPaused, 101: proxmox.StatusStopped, 102: proxmox.StatusRunning,
		104: proxmox.StatusRunning, 105: proxmox.StatusRunning,
	}
	return backend
}

func runPS(t *testing.T, args ...string) (string, string) {
	t.Helper()
	cmd := psCommand()
	var out, warnings bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&warnings)
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, cmd.Flags().Args()); err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(out.String()), " "), warnings.String()
}

func TestPSCurrentProject(t *testing.T) {
	b := setupPS(t)
	cpu := 0.125
	used, limit, zero := int64(256<<20), int64(1<<30), int64(0)
	b.usage = map[int]proxmox.ResourceUsage{
		100: {CPU: &cpu, Memory: &used, MaxMemory: &limit, Disk: &zero, MaxDisk: &limit},
		101: {MaxMemory: &limit},
	}
	out, warnings := runPS(t)
	if !strings.Contains(out, "shop web 100 paused 192.0.2.1, 2001:db8::1 12.5% 256M/1G 0/1G") ||
		!strings.Contains(out, "shop db 101 stopped - - -/1G -") {
		t.Errorf("missing status or resource data: %s", out)
	}
	for _, excluded := range []string{"replacement", "reused", "gone", "legacy", "unmanaged"} {
		if strings.Contains(out, excluded) {
			t.Errorf("unexpected guest %q in %s", excluded, out)
		}
	}
	if !strings.Contains(warnings, "VMID 102") {
		t.Errorf("missing warning for reused VMID: %q", warnings)
	}
	if b.snapshots != 1 || !slices.Equal(b.ipLookups, []int{100}) {
		t.Errorf("snapshots = %d, IP probes = %v", b.snapshots, b.ipLookups)
	}
}

func TestPSAllAndServiceSelection(t *testing.T) {
	b := setupPS(t)
	b.usageErr = errors.New("pvesh unavailable")
	out, warnings := runPS(t, "--all")
	for _, want := range []string{"shop web 100 paused", "legacy web 104 running", "- replacement 102 running", "- unmanaged 105 running"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if !strings.Contains(warnings, "pvesh unavailable") || !strings.Contains(out, "2001:db8::1 - - -") {
		t.Errorf("unexpected output without metrics: %s; %s", out, warnings)
	}
	b.ipLookups = nil
	out, _ = runPS(t, "--all", "web")
	if !slices.Equal(b.ipLookups, []int{100, 104}) || strings.Contains(out, "stopped") {
		t.Errorf("incorrect service selection %v: %s", b.ipLookups, out)
	}
}

func TestPSMissingServiceDoesNotProbeOtherGuests(t *testing.T) {
	b := setupPS(t)
	out, _ := runPS(t, "gone")
	if !strings.Contains(out, "shop") || !strings.Contains(out, "ps --all") || b.snapshots != 0 || len(b.ipLookups) != 0 {
		t.Errorf("unexpected empty selection: %q; snapshots=%d IPs=%v", out, b.snapshots, b.ipLookups)
	}
}
