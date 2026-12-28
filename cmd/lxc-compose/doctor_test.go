package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Restrict PATH to a node fixture accepting only read-only queries.
func doctorNode(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("LXC_COMPOSE_OCI_ENGINE", "auto")
	t.Setenv("PROXMOX_BRIDGE", "vmbr1")
	t.Setenv("PROXMOX_STORAGE", "fast")
	t.Setenv("PROXMOX_ROOTFS_GB", "8")
	t.Setenv("NODE_STATUS", `[{"type":"node","name":"here","local":1,"online":1}]`)
	t.Setenv("GUESTS", `[]`)
	t.Setenv("POOLS", `[
		{"node":"here","storage":"fast","status":"available","content":"images,rootdir"},
		{"node":"here","storage":"archive","status":"available","content":"vztmpl"}]`)
	t.Setenv("BRIDGES", `[{"iface":"vmbr1","active":1},{"iface":"vmbr2","active":"1"}]`)
	t.Setenv("TEMPLATE", filepath.Join(dir, "base.tar.xz"))
	if err := os.WriteFile(os.Getenv("TEMPLATE"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"pct": `[ "$*" = list ]`,
		"pvesh": `case "$*" in
			'get /cluster/status --output-format json') echo "$NODE_STATUS" ;;
			'get /cluster/resources --type vm --output-format json') echo "$GUESTS" ;;
			'get /cluster/resources --type storage --output-format json') echo "$POOLS" ;;
			'get /nodes/localhost/network --type any_bridge --output-format json') echo "$BRIDGES" ;;
			*) exit 2 ;;
		esac`,
		"pvesm":    `[ "$*" = 'path archive:vztmpl/base.tar.xz' ] && echo "$TEMPLATE"`,
		"lxc-info": "exit 2", "lxc-freeze": "exit 2", "lxc-unfreeze": "exit 2",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runDoctor(t *testing.T, path string) (string, error) {
	t.Helper()
	prev := configFile
	configFile = path
	defer func() { configFile = prev }()
	var output strings.Builder
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := doctorCmdRunE(cmd, nil)
	return output.String(), err
}

func TestDoctorNativeTemplateAndEffectiveBridges(t *testing.T) {
	doctorNode(t)
	t.Setenv("PROXMOX_STORAGE", "unused")
	t.Setenv("PROXMOX_BRIDGE", "unused")
	path := writeComposeFile(t, `services:
  web:
    image: archive:vztmpl/base.tar.xz
    storage: {pool: fast}
    network:
      interfaces:
        - {bridge: vmbr1, dhcp: true}
        - {bridge: vmbr2, dhcp: true}
`)
	out, err := runDoctor(t, path)
	if err != nil || strings.Contains(out, "unused") {
		t.Fatalf("native-only node: %v\n%s", err, out)
	}
	for _, want := range []string{"Standalone", "WARN  No usable OCI engine", `"fast" available for rootdir`, `"vmbr1" active`, `"vmbr2" active`, `"archive:vztmpl/base.tar.xz" readable`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	t.Setenv("TEMPLATE", t.TempDir())
	if out, err := runDoctor(t, path); err == nil || !strings.Contains(out, `"archive:vztmpl/base.tar.xz" unavailable`) {
		t.Fatalf("directory accepted as a template: %v\n%s", err, out)
	}
}

func TestDoctorMissingDefaultVersusExplicitFile(t *testing.T) {
	dir := doctorNode(t)
	missing := filepath.Join(dir, "missing.yml")
	var report strings.Builder
	d := doctor{ctx: context.Background(), out: &report}
	n := d.requirements(missing, false)
	d.storage("here", n)
	d.network(n.bridges)
	if d.failures != 0 || !strings.Contains(report.String(), `"fast" available`) || !strings.Contains(report.String(), `"vmbr1" active`) {
		t.Fatalf("default node checks: %s", report.String())
	}
	if out, err := runDoctor(t, missing); err == nil || !strings.Contains(out, "Cannot load") {
		t.Fatalf("explicit file ignored: %v\n%s", err, out)
	}
}

func TestDoctorCollectsIndependentFailures(t *testing.T) {
	doctorNode(t)
	t.Setenv("NODE_STATUS", `[{"type":"node","name":"here","local":1,"online":1},{"type":"cluster","quorate":0}]`)
	t.Setenv("GUESTS", `[{"node":"here","vmid":101,"type":"lxc"},{"node":"away","vmid":101,"type":"qemu"}]`)
	t.Setenv("POOLS", `[
		{"node":"away","storage":"fast","status":"available","content":"rootdir"},
		{"node":"here","storage":"local","status":"available","content":"iso"}]`)
	t.Setenv("BRIDGES", `[{"iface":"vmbr1","active":0}]`)
	path := writeComposeFile(t, `services:
  web:
    image: registry:5000/team/app
    environment: {TOKEN: private-value}
  invalid:
    image: alpine
    memory: {limit: invalid}
`)
	out, err := runDoctor(t, path)
	if err == nil || strings.Contains(out, "private-value") {
		t.Fatalf("expected safe failures: %v\n%s", err, out)
	}
	for _, want := range []string{`Invalid service "invalid"`, "FAIL  OCI engine unavailable", "lacks quorum", "Invalid cluster VMID inventory", `"fast" unavailable`, `"local" does not allow vztmpl`, `"vmbr1" missing or inactive`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestDoctorRespectsSelectedEngineAndRedactsErrors(t *testing.T) {
	dir := doctorNode(t)
	t.Setenv("LXC_COMPOSE_OCI_ENGINE", "podman")
	t.Setenv("POOLS", `[
		{"node":"here","storage":"fast","status":"available","content":"rootdir"},
		{"node":"here","storage":"local","status":"available","content":"vztmpl"}]`)
	for _, name := range []string{"docker", "podman", "tar", "gzip"} {
		script := "#!/bin/sh\nexit 0\n"
		if name == "podman" {
			script = "#!/bin/sh\necho private-value >&2\nexit 1\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runDoctor(t, writeComposeFile(t, nginxCompose))
	if err == nil || !strings.Contains(out, "podman info failed") || strings.Contains(out+err.Error(), "private-value") {
		t.Fatalf("wrong engine or unsafe output: %v\n%s", err, out)
	}
}
