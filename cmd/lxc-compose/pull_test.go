package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/oci"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/spf13/cobra"
)

func runPull(t *testing.T, services ...string) (string, error) {
	t.Helper()
	cmd := &cobra.Command{}
	var out strings.Builder
	cmd.SetOut(&out)
	err := pullCmdRunE(cmd, services)
	return out.String(), err
}

func TestPullRefreshesSharedBaseWithoutChangingGuests(t *testing.T) {
	fake, record := provisionWeb(t)
	configFile = writeComposeFile(t, nginxCompose+`  worker:
    image: nginx:alpine
    environment: {TOKEN: worker-secret}
  native:
    image: local:vztmpl/base.tar.xz
  other:
    image: postgres:latest
`)
	calls := 0
	ociConvertFn = func(image, path string, overrides oci.RuntimeOverrides) (*oci.ConvertResult, error) {
		calls++
		if image != "nginx:alpine" || calls > 1 {
			t.Fatalf("unexpected conversion of %q (call %d)", image, calls)
		}
		runtime, err := oci.ResolveRuntime(oci.RuntimeConfig{
			Command:     []string{"/bin/sh", "-c", `printf 'new:%s' "$TOKEN" >"$OUTPUT"`},
			Environment: map[string]string{"TOKEN": "image-default"},
			Network:     []oci.RuntimeNetwork{},
		}, overrides)
		if err != nil {
			t.Fatal(err)
		}
		return packTestRuntime(t, path, runtime), nil
	}
	out, err := runPull(t, "worker", "native", "web", "worker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Skipping") || !strings.Contains(out, "native Proxmox template") || !strings.Contains(out, "up --recreate") || strings.Contains(out, "worker-secret") {
		t.Fatalf("pull output: %s", out)
	}
	assertDeploymentRecord(t, record)
	store, err := testProject(t).store()
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := store.Get("web"); !ok || id != record.VMID || len(store.All()) != 1 || len(fake.created) != 1 || fake.status[id] != proxmox.StatusRunning {
		t.Fatalf("pull changed mappings or guests: %v, %v", store.All(), fake.status)
	}
	base, ok := cachedRuntime(ociTemplatePath("nginx:alpine"))
	if !ok || base.Runtime.Environment["TOKEN"] != "image-default" {
		t.Fatal("shared template lost image defaults or inherited service secrets")
	}
	info, err := os.Stat(base.OutputPath + ".json")
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("image metadata not private: %v, %v", info, err)
	}
	if err := upCmdRunE(nil, []string{"worker"}); err != nil {
		t.Fatal(err)
	}
	store, err = testProject(t).store()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := store.Get("worker")
	worker := preparedTemplate{OSTemplate: fake.created[id].OSTemplate, InitCmd: fake.initCmds[id]}
	if got := executeCachedTemplate(t, worker, filepath.Join(t.TempDir(), "worker")); got != "new:worker-secret" {
		t.Fatalf("worker runtime = %q", got)
	}
}

func TestPullValidatesEveryServiceBeforeRefresh(t *testing.T) {
	_, cleanup := setupBackendTest(t)
	defer cleanup()
	configFile = writeComposeFile(t, nginxCompose+`  worker:
    image: nginx:alpine
    memory: {limit: invalid}
`)
	ociConvertFn = func(string, string, oci.RuntimeOverrides) (*oci.ConvertResult, error) {
		t.Fatal("refreshed an image before validating all services")
		return nil, nil
	}
	if _, err := runPull(t); err == nil || !strings.Contains(err.Error(), "worker") {
		t.Fatalf("invalid service sharing an image: %v", err)
	}
	if _, err := runPull(t, "web", "missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("unknown selection: %v", err)
	}
}

func TestPullRespectsDeploymentLock(t *testing.T) {
	_, cleanup := setupBackendTest(t)
	defer cleanup()
	configFile = writeComposeFile(t, nginxCompose+"  native:\n    image: local:vztmpl/base.tar.xz\n")
	lock, err := lockDeployments()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := runPull(t, "web"); err == nil || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("concurrent cache writer: %v", err)
	}
	if out, err := runPull(t, "native"); err != nil || !strings.Contains(out, "Skipping") {
		t.Fatalf("native-only pull should not need a cache lock: %s, %v", out, err)
	}
}

func TestFailedPullPreservesLastUsableTemplate(t *testing.T) {
	fake, cleanup := setupBackendTest(t)
	defer cleanup()
	configFile = writeComposeFile(t, nginxCompose)
	archive := seedImageRuntime(t, "nginx:alpine", oci.RuntimeConfig{
		Command: []string{"/bin/sh", "-c", `printf old >"$OUTPUT"`}, Network: []oci.RuntimeNetwork{},
	})
	failure := errors.New("interrupted conversion")
	ociConvertFn = func(_, path string, _ oci.RuntimeOverrides) (*oci.ConvertResult, error) {
		if err := os.WriteFile(path, []byte("replacement archive"), 0600); err != nil {
			t.Fatal(err)
		}
		return nil, failure
	}
	if _, err := runPull(t); !errors.Is(err, failure) {
		t.Fatalf("pull error: %v", err)
	}
	if err := upCmdRunE(nil, nil); err != nil || len(fake.created) != 1 {
		t.Fatalf("could not use prior image after failed refresh: %v, %v", err, fake.created)
	}
	base, ok := cachedRuntime(archive)
	if !ok || executeCachedTemplate(t, prepared(base), filepath.Join(t.TempDir(), "proof")) != "old" {
		t.Fatal("failed refresh replaced the cached image")
	}
}
