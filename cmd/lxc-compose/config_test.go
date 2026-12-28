package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"

	"github.com/spf13/cobra"
)

func runOfflineConfig(t *testing.T, file string, quiet bool, services ...string) (string, string, error) {
	t.Helper()
	previous, factory := configFile, proxmoxBackendFactory
	defer func() { configFile, proxmoxBackendFactory = previous, factory }()
	configFile = file
	proxmoxBackendFactory = func() (proxmox.Backend, error) {
		t.Fatal("offline validation accessed the node")
		return nil, nil
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("PROXMOX_STORAGE", "local-lvm")
	t.Setenv("PROXMOX_BRIDGE", "vmbr0")
	var out, warnings bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().Bool("quiet", quiet, "")
	cmd.SetOut(&out)
	cmd.SetErr(&warnings)
	err := configCmdRunE(cmd, services)
	return out.String(), warnings.String(), err
}

func TestConfigExamplesOffline(t *testing.T) {
	for file, service := range map[string]string{"alpine-template.yml": "app", "nginx-oci.yml": "web"} {
		out, warnings, err := runOfflineConfig(t, filepath.Join("..", "..", "examples", file), false)
		if err != nil || !strings.Contains(out, service) || warnings != "" {
			t.Errorf("%s: summary %q, warnings %q, error %v", file, out, warnings, err)
		}
	}
}

func TestConfigSelectionQuietAndUnsupportedSettings(t *testing.T) {
	file := writeComposeFile(t, `services:
  web:
    image: registry.example.org:5000/site/web:latest
    environment: {TOKEN: super-secret}
  unsupported:
    image: nginx
    volumes: ["/private:/secret"]
    security: {isolation: default, apparmor_profile: private-profile}
    network:
      interfaces: [{ip: manual}]
      port_forwards: [{protocol: tcp, host: 8080, guest: 80}]
  db:
    image: postgres
    cpu: {cores: 0}
`)
	out, warnings, err := runOfflineConfig(t, file, false, "web", "web")
	if err != nil || strings.Count(out, "web") != 1 || strings.Contains(out, "db") {
		t.Fatalf("summary %q, error %v", out, err)
	}
	_, _, unsupported := runOfflineConfig(t, file, true, "unsupported")
	if unsupported == nil {
		t.Fatal("quiet validation accepted unsupported settings")
	}
	for _, field := range []string{"volumes", "security.apparmor_profile", "network.port_forwards"} {
		if !strings.Contains(unsupported.Error(), field) {
			t.Errorf("missing unsupported setting %s: %v", field, unsupported)
		}
	}
	for _, secret := range []string{"super-secret", "/private", "private-profile"} {
		if strings.Contains(out+warnings+unsupported.Error(), secret) {
			t.Fatal("summary disclosed a service value")
		}
	}
	if out, warnings, err := runOfflineConfig(t, file, true, "web"); err != nil || out != "" || warnings != "" {
		t.Fatalf("quiet: summary %q, warnings %q, error %v", out, warnings, err)
	}
	if _, _, err := runOfflineConfig(t, file, true); err == nil || !strings.Contains(err.Error(), "db") || !strings.Contains(err.Error(), "cpu.cores") {
		t.Fatalf("expected db validation error, got %v", err)
	}
	if _, _, err := runOfflineConfig(t, file, true, "unknown"); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("expected unknown service error, got %v", err)
	}
}

func TestConfigRejectsAmbiguousYAML(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"", "no services"},
		{"services: {}", "no services"},
		{"services: {web: {image: app, memroy: {limit: 1G}}}", "memroy"},
		{"services: {web: {image: app, memory: {limti: 1G}}}", "limti"},
		{"services: {web: {image: app}, web: {image: other}}", "already defined"},
		{multiServiceCompose + "---\nservices: {}", "single YAML document"},
		{"services: {web: {image: app, environment: private}}", "line 1"},
	} {
		_, _, err := runOfflineConfig(t, writeComposeFile(t, tc.body), true)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
			t.Errorf("expected %q without service values, got %v", tc.want, err)
		}
	}
}

func TestConfigRejectsInvalidServiceSettings(t *testing.T) {
	for _, tc := range []struct{ settings, want string }{
		{"command: [\"bad\\0arg\"]", "NUL"},
		{"env: {BAD-KEY: secret}", "environment"},
		{"cpu: {period: 100000}", "cpu.quota"},
		{"memory: {limit: 0M}", "memory.limit"},
		{"memory: {swap: invalid}", "memory.swap"},
		{"storage: {root: 0G}", "storage.root"},
		{"storage: {pool: 'pool:5'}", "storage.pool"},
		{"storage: {mounts: [{source: /host, target: relative}]}", "target"},
		{"storage: {mounts: [{source: data, target: /data}, {source: /host, target: /data/}]}", "duplicate"},
		{"security: {isolation: strict, privileged: true}", "security"},
		{"network: {ip: 10.0.0.3/24, dhcp: true}", "dhcp"},
		{"network: {interfaces: [{interface: eth1}, {dhcp: true}]}", "duplicate"},
		{"network: {bridge: 'vmbr0,tag=4'}", "bridge"},
		{"network: {interfaces: [{dns: [bad]}]}", "DNS"},
	} {
		file := writeComposeFile(t, "services:\n  web:\n    image: nginx\n    "+tc.settings+"\n")
		_, _, err := runOfflineConfig(t, file, true)
		if err == nil || !strings.Contains(err.Error(), "web") || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: expected service and %q, got %v", tc.settings, tc.want, err)
		}
	}
	for _, name := range []string{"", "bad_name", "-web", "web..prod", strings.Repeat("a", 64)} {
		if _, err := validateService(name, commonUbuntu); err == nil || !strings.Contains(err.Error(), "hostname") {
			t.Errorf("expected invalid hostname error for %q, got %v", name, err)
		}
	}
}
